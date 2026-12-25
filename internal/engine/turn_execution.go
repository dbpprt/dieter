package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dbpprt/dieter/internal/harness"
	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/store/conversations"
	"github.com/dbpprt/dieter/internal/store/kanban"
	"github.com/dbpprt/dieter/internal/store/leases"
)

// This is part of Service's single turn owner. Service.mu, durable runtime leases,
// dispatch admission and finishActive retain their existing ordering and identity checks.

const (
	workerStartupTimeout   = 5 * time.Minute
	workerHeartbeatTimeout = 30 * time.Second
)

type capabilityProgressFilter struct {
	fingerprints map[string]string
}

func newCapabilityProgressFilter() *capabilityProgressFilter {
	return &capabilityProgressFilter{fingerprints: map[string]string{}}
}

// shouldPersist is a second line of defense around third-party runtimes. A
// subagent heartbeat that only advances wall-clock fields does not change the
// durable conversation projection and must not trigger an event fsync plus a
// full snapshot rewrite.
func (filter *capabilityProgressFilter) shouldPersist(capability json.RawMessage) bool {
	var envelope struct {
		ID        string         `json:"id"`
		Operation string         `json:"operation"`
		Subagent  map[string]any `json:"subagent"`
	}
	if json.Unmarshal(capability, &envelope) != nil || envelope.ID != "subagents" || envelope.Operation != "upsert" || len(envelope.Subagent) == 0 {
		return true
	}
	id, ok := envelope.Subagent["id"].(string)
	if !ok || strings.TrimSpace(id) == "" {
		return true
	}
	durationMinute := int64(0)
	if duration, ok := envelope.Subagent["durationMs"].(float64); ok && duration > 0 {
		durationMinute = int64(duration) / int64(time.Minute/time.Millisecond)
	}
	delete(envelope.Subagent, "updatedAt")
	delete(envelope.Subagent, "durationMs")
	delete(envelope.Subagent, "recentOutput")
	material, err := json.Marshal(envelope.Subagent)
	if err != nil {
		return true
	}
	fingerprint := fmt.Sprintf("%s:%d", material, durationMinute)
	if filter.fingerprints[id] == fingerprint {
		return false
	}
	filter.fingerprints[id] = fingerprint
	return true
}

func (s *Service) runTurn(ctx context.Context, detail model.CardDetail, turnID string, request harness.Request, updates chan TurnUpdate, done chan struct{}) {
	if s.BackgroundProcesses != nil {
		request.BackgroundProcessesEnabled = true
		request.ProcessCommand = s.CLIWord() + " remote exec --card " + detail.Card.ID + " --detach --"
		request.BackgroundProcess = func(ctx context.Context, call harness.ProcessCall) (json.RawMessage, error) {
			endHostWork, _ := s.beginTurnHostWork(detail.Card.ID, turnID)
			defer endHostWork()
			return s.BackgroundProcesses(ctx, detail.Card.ID, call)
		}
	}
	if detail.Card.CodeReview && request.Adapter != strixAdapter {
		s.enableCodeReview(detail, turnID, &request)
	}
	if s.Memory != nil && MemoryActive(detail.Project, detail.Card, request.Adapter) {
		s.enableMemory(detail, turnID, &request)
	}
	s.channelTurnBegin(detail, turnID, &request)
	finished := false
	finish := func(startQueued bool, finalCache kanban.CardCacheInput) error {
		if finished {
			return nil
		}
		finished = true
		releaseClaims := s.turnHasChannel(detail.Card.ID, turnID) && !s.turnIsSuspending(detail.Card.ID, turnID)
		refreshCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = s.Workspaces.Refresh(refreshCtx, detail.Card.ID, false)
		updateErr := s.finishActive(detail.Card.ID, turnID, func() error {
			if finalCache.Runtime == "" {
				return nil
			}
			_, err := s.Store.Kanban.UpdateCardCache(detail.Card.ID, finalCache)
			return err
		})
		if releaseClaims {
			// Waiters may be woken, which starts turns; never under this turn's state.
			s.channels.work.Add(1)
			go func() {
				defer s.channels.work.Add(-1)
				s.channelTurnEnd(detail.Card.ID)
			}()
		}
		// A turn that reached its end (not a restart suspension) is indexed
		// when the conversation uses memory.
		if startQueued {
			s.memoryTurnFinished(detail, request.Adapter)
			s.startNextQueued(detail.Card.ID)
		}
		return updateErr
	}
	defer func() {
		_ = finish(false, kanban.CardCacheInput{})
		close(done)
		close(updates)
	}()
	streamFailed := false
	var reportedFailure error
	capabilityFilter := newCapabilityProgressFilter()
	// Admission/recovery publishes the selection; this turn owns subsequent
	// runtime transitions. Cancellation cancels this same context before writing
	// cancelling, and recovery cannot replace a live runtime lease. Publish the
	// first observed state (a first turn starts as starting), then transitions
	// only: a no-op UpdateCardCache still resolves replicas under the writer.
	publishedRuntime := ""
	persistChunks := func(chunks []json.RawMessage) error {
		endHostWork, ok := s.beginTurnHostWork(detail.Card.ID, turnID)
		if !ok {
			return context.Canceled
		}
		defer endHostWork()
		chunks = s.redactVaultSecrets(detail.Card.ID, turnID, chunks)
		var conversation model.Conversation
		err := retryWhileStoreBusy(ctx, func() (err error) {
			if len(chunks) == 1 {
				_, conversation, err = s.Store.Conversations.AppendUIChunk(detail.Card.ID, turnID, chunks[0])
			} else {
				_, conversation, err = s.Store.Conversations.AppendUIChunks(detail.Card.ID, turnID, chunks)
			}
			return err
		})
		if err != nil {
			return err
		}
		if conversation.Status == "failed" {
			streamFailed = true
		}
		if request.SteerEnabled {
			for _, chunk := range chunks {
				if bytes.Contains(chunk, []byte(`"tool-input-available"`)) {
					s.channelObservedWrite(detail.Card.ID, chunk)
				}
			}
		}
		runtimeStatus := conversation.Status
		switch {
		case runtimeStatus == "idle":
			// The finish commit already recorded the complete reply. Session and
			// capability outputs can still follow, and the active-turn barrier
			// stays up until they and Run complete.
			runtimeStatus = model.RuntimeFinishing
		case ctx.Err() != nil && runtimeStatus == model.RuntimeRunning:
			runtimeStatus = model.RuntimeCancelling
		}
		if runtimeStatus != publishedRuntime {
			if err := retryWhileStoreBusy(ctx, func() error {
				_, err := s.Store.Kanban.UpdateCardCache(detail.Card.ID, kanban.CardCacheInput{Provider: request.Harness, Model: request.ConfiguredModel, Runtime: runtimeStatus})
				return err
			}); err != nil {
				return err
			}
			publishedRuntime = runtimeStatus
		}
		for _, chunk := range chunks {
			select {
			case updates <- TurnUpdate{Chunk: chunk}:
			case <-ctx.Done():
				// Persist accepted deltas on cancellation too. Continue consuming
				// the runner's final session state without waiting on a client.
				return nil
			}
		}
		return nil
	}
	err := runBatchedTurnOutputs(ctx, s.Runner, request, persistChunks, func(output harness.Output) error {
		endHostWork, ok := s.beginTurnHostWork(detail.Card.ID, turnID)
		if !ok {
			return context.Canceled
		}
		defer endHostWork()
		switch output.Type {
		case "heartbeat":
			return nil
		case "chunk":
			return persistChunks([]json.RawMessage{output.Chunk})
		case "session":
			return retryWhileStoreBusy(ctx, func() error {
				_, err := s.Store.Conversations.SetSession(detail.Card.ID, turnID, output.State)
				return err
			})
		case "capability":
			if !capabilityFilter.shouldPersist(output.Capability) {
				return nil
			}
			return retryWhileStoreBusy(ctx, func() error {
				_, _, err := s.Store.Conversations.AppendCapability(detail.Card.ID, turnID, output.Capability)
				return err
			})
		case "steer-result":
			return s.completeSteer(detail.Card.ID, turnID, request.ResponseMessageID, output)
		case "provider-usage":
			if s.Accounts != nil && request.ProviderAccountID != "" && len(output.Data) > 0 {
				s.Accounts.ObserveUsage(request.ProviderAccountID, output.Data)
			}
			return nil
		case "auth-failure":
			if s.Accounts != nil && request.ProviderAccountID != "" {
				s.Accounts.MarkExpired(request.ProviderAccountID, output.Reason)
			}
			return nil
		case "present-content":
			var presentation model.ContentPresentation
			if err := json.Unmarshal(output.Presentation, &presentation); err != nil {
				return err
			}
			// The result belongs to this turn's reply, whatever the worker sent.
			presentation.MessageID = request.ResponseMessageID
			return retryWhileStoreBusy(ctx, func() error {
				_, err := s.PresentConversationContent(ctx, detail.Card.ID, turnID, presentation)
				return err
			})
		case "error":
			// Keep consuming the worker protocol after its structured error frame.
			// SubprocessRunner appends stderr and non-protocol stdout diagnostics
			// only after the child exits; returning here used to kill the child and
			// discard the logs that explain the failure.
			if message := strings.TrimSpace(output.Message); message != "" {
				reportedFailure = errors.New(message)
			}
			return nil
		}
		return nil
	})
	if err == nil && reportedFailure != nil {
		err = reportedFailure
	}
	s.recordTurnTokens(detail.Card.ID, request)
	suspending := s.turnIsSuspending(detail.Card.ID, turnID)
	if !suspending {
		if cleaner, ok := s.Runner.(harness.Cleaner); ok {
			if cleanupErr := cleaner.Cleanup(detail.Card.ID, request.RuntimeRoot); cleanupErr != nil {
				if err == nil {
					err = fmt.Errorf("clean provider bridge: %w", cleanupErr)
				} else {
					err = errors.Join(err, fmt.Errorf("clean provider bridge: %w", cleanupErr))
				}
			}
		}
	}
	if recoveryErr := s.turnRecoveryFailure(detail.Card.ID, turnID); recoveryErr != nil {
		chunk, _ := json.Marshal(map[string]any{"type": "error", "errorText": recoveryErr.Error()})
		if _, _, appendErr := s.Store.Conversations.AppendUIChunk(detail.Card.ID, turnID, chunk); appendErr != nil {
			recoveryErr = errors.Join(recoveryErr, appendErr)
		}
		if updateErr := finish(true, kanban.CardCacheInput{Runtime: "failed"}); updateErr != nil {
			recoveryErr = errors.Join(recoveryErr, updateErr)
		}
		select {
		case updates <- TurnUpdate{Chunk: chunk, Err: recoveryErr, Done: true}:
		default:
		}
		return
	}
	if suspending {
		conversation, conversationErr := s.Store.Conversations.Get(detail.Card.ID)
		if conversationErr == nil && hasTurnContinuation(conversation.Session) {
			conversation, _ = s.Store.Conversations.SetStatus(detail.Card.ID, turnID, "running")
			if conversation.ActiveTurn == nil {
				userMessageID := ""
				for index := len(conversation.Messages) - 1; index >= 0; index-- {
					if conversation.Messages[index].Role == "user" {
						userMessageID = conversation.Messages[index].ID
						break
					}
				}
				conversation, _ = s.Store.Conversations.SetActiveTurn(detail.Card.ID, model.ConversationTurn{
					ID: turnID, UserMessageID: userMessageID, ResponseMessageID: request.ResponseMessageID,
					HarnessRuntimeDigest: request.RuntimeDigest, HarnessRuntimeProtocol: harness.RuntimeProtocolVersion,
					Instructions: request.Instructions,
					Selection:    &model.HarnessSelection{Provider: request.Harness, Model: request.ConfiguredModel, Effort: request.Effort, ProviderOptions: request.Options},
				})
			}
			_, _ = s.Store.Kanban.UpdateCardCache(detail.Card.ID, kanban.CardCacheInput{Provider: request.Harness, Model: request.ConfiguredModel, Runtime: "running"})
			_ = finish(false, kanban.CardCacheInput{})
			select {
			case updates <- TurnUpdate{Done: true}:
			default:
			}
			return
		}
	}
	if err == nil && !streamFailed {
		conversation, conversationErr := s.Store.Conversations.Get(detail.Card.ID)
		if conversationErr == nil && assistantResponseEmpty(conversation) {
			message := emptyHarnessResponseMessage(request)
			chunk, _ := json.Marshal(map[string]any{"type": "error", "errorText": message})
			_, _, _ = s.Store.Conversations.AppendUIChunk(detail.Card.ID, turnID, chunk)
			streamFailed = true
			select {
			case updates <- TurnUpdate{Chunk: chunk}:
			case <-ctx.Done():
			}
		}
	}
	if ctx.Err() != nil {
		chunk, _ := json.Marshal(map[string]any{"type": "abort"})
		_, _, _ = s.Store.Conversations.AppendUIChunk(detail.Card.ID, turnID, chunk)
		// ACP implementations can persist the interrupted prompt inside their
		// own session even when the Harness continuation envelope is discarded.
		// A queued message must replace that prompt, so restart ACP cleanly.
		if request.Adapter == "omp-acp" || request.Adapter == "dsh-acp" {
			_, _ = s.Store.Conversations.SetSession(detail.Card.ID, turnID, json.RawMessage("null"))
		}
		_ = finish(true, kanban.CardCacheInput{Provider: request.Harness, Model: request.ConfiguredModel, Runtime: "idle"})
		select {
		case updates <- TurnUpdate{Chunk: chunk, Done: true}:
		default:
		}
		return
	}
	if err != nil {
		chunk, _ := json.Marshal(map[string]any{"type": "error", "errorText": err.Error()})
		_, _, _ = s.Store.Conversations.AppendUIChunk(detail.Card.ID, turnID, chunk)
		_ = finish(true, kanban.CardCacheInput{Runtime: "failed"})
		select {
		case updates <- TurnUpdate{Chunk: chunk, Err: err, Done: true}:
		case <-ctx.Done():
		}
		return
	}
	finalRuntime := "idle"
	if streamFailed {
		finalRuntime = "failed"
	}
	reviewScan := request.Adapter == strixAdapter && finalRuntime == "idle" && !s.hasQueuedMessages(detail.Card.ID)
	_ = finish(true, kanban.CardCacheInput{Provider: request.Harness, Model: request.ConfiguredModel, Runtime: finalRuntime})
	if reviewScan {
		s.moveFinishedScanToReview(detail.Card.ID)
	}
	select {
	case updates <- TurnUpdate{Done: true}:
	case <-ctx.Done():
	}
}

func emptyHarnessResponseMessage(request harness.Request) string {
	if request.Adapter == "claude-code" || request.Harness == "claude-code" {
		return "Claude Code completed without producing output; the durable session is preserved and can be resumed with another message"
	}
	return fmt.Sprintf("%s completed without a response; verify that the local harness is authenticated and that model %q is available", request.Harness, request.ConfiguredModel)
}

func (s *Service) turnHasChannel(cardID, turnID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.active[cardID]
	return current != nil && current.turnID == turnID && current.channel != nil
}

func (s *Service) turnIsSuspending(cardID, turnID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.active[cardID]
	return current != nil && current.cardID == cardID && current.turnID == turnID && current.suspend
}

func (s *Service) MergeCard(source, target string) (model.Card, error) {
	card, err := s.Store.Conversations.MergeCard(source, target)
	if err == nil {
		s.startNextQueued(card.MergedIntoCardID)
	}
	return card, err
}

func (s *Service) startNextQueued(cardID string) {
	conversation, err := s.Store.Conversations.Get(cardID)
	if err != nil || len(conversation.Queue) == 0 {
		return
	}
	next := conversation.Queue[0]
	parts := next.Parts
	if len(parts) == 0 {
		parts = []model.UIMessagePart{{Type: "text", Text: next.Text}}
	}
	var selection model.HarnessSelection
	if next.Selection != nil {
		selection = *next.Selection
	}
	if next.Selection != nil {
		selection.Effort = selectionEffort(selection)
	}
	updates, err := s.startCard(cardID, next.Text, parts, selection, next.ID, next.ID)
	if err == nil {
		go drainTurnUpdates(updates)
	}
}

func assistantResponseEmpty(conversation model.Conversation) bool {
	if len(conversation.Messages) == 0 {
		return true
	}
	last := conversation.Messages[len(conversation.Messages)-1]
	if last.Role != "assistant" {
		return false
	}
	// A channel message that joined the turn is not part of the reply.
	return !slices.ContainsFunc(last.Parts, func(part model.UIMessagePart) bool {
		return part.Type != conversations.PeerNoticePartType
	})
}

func drainTurnUpdates(updates <-chan TurnUpdate) {
	for range updates {
	}
}

func (s *Service) CancelCard(ref string) error {
	card, err := s.Store.Kanban.ResolveCard(ref)
	if err != nil {
		return err
	}
	s.mu.Lock()
	active := s.active[card.ID]
	s.mu.Unlock()
	if active == nil || active.cardID != card.ID {
		lease, hasLease, leaseErr := s.Store.Leases.ForCard(card.ID)
		if leaseErr != nil {
			return leaseErr
		}
		if canceller, ok := s.Runner.(harness.Canceller); ok {
			err = canceller.Cancel(card.ID, filepath.Join(s.Store.RuntimeDir(), "sessions", card.ProjectID))
			if err != nil && !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, harness.ErrNoActiveTurn) {
				return err
			}
		}
		interrupted, err := s.Store.Conversations.Interrupt(card.ID)
		if err != nil {
			return err
		}
		if hasLease {
			if err := s.releaseLease(lease); err != nil {
				return err
			}
			s.mu.Lock()
			if current, ok := s.strandedLeases[card.ID]; ok && current.Token == lease.Token {
				delete(s.strandedLeases, card.ID)
			}
			s.mu.Unlock()
		}
		if interrupted {
			s.startNextQueued(card.ID)
		}
		return nil
	}
	// Cancellation is an admission command, not a join. Some providers only
	// return from an in-flight tool call after their own bounded cleanup. The
	// owning runTurn goroutine keeps the active-turn barrier in place and starts
	// the next queued message once that cleanup actually finishes. Holding the
	// lock orders the stopping state before the turn's final runtime write.
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active[card.ID] != active || active.finishing {
		return nil
	}
	active.cancel()
	current, err := s.Store.Kanban.ResolveCard(card.ID)
	if err != nil {
		return err
	}
	if current.Runtime == model.RuntimeStarting || current.Runtime == model.RuntimeRunning {
		_, err = s.Store.Kanban.UpdateCardCache(card.ID, kanban.CardCacheInput{Runtime: model.RuntimeCancelling})
	}
	return err
}

func (s *Service) clearActive(cardID, turnID string) {
	_ = s.finishActive(cardID, turnID, nil)
}

// finishActive keeps the in-process turn visible until its runtime lease is
// released and its last durable update is complete. Callers can therefore use
// the active map as a teardown barrier without racing the final store write.
func (s *Service) finishActive(cardID, turnID string, finalize func() error) error {
	s.mu.Lock()
	var lease leases.RuntimeLease
	claimed := false
	current := s.active[cardID]
	if current != nil && current.cardID == cardID && current.turnID == turnID && !current.finishing {
		current.finishing = true
		lease = current.lease
		claimed = true
	}
	s.mu.Unlock()
	if !claimed {
		return nil
	}
	var releaseErr error
	if lease.Token != "" {
		releaseErr = s.releaseLease(lease)
	}
	var finalizeErr error
	if finalize != nil {
		finalizeErr = finalize()
	}
	s.mu.Lock()
	if releaseErr != nil {
		s.strandedLeases[cardID] = lease
	}
	if s.active[cardID] == current {
		delete(s.active, cardID)
	}
	s.mu.Unlock()
	return errors.Join(releaseErr, finalizeErr)
}

// recordTurnTokens adds the reply's provider-reported usage to the token
// ledger of the turn's provider account.
func (s *Service) recordTurnTokens(cardID string, request harness.Request) {
	if s.Accounts == nil || request.ProviderAccountID == "" {
		return
	}
	usage, ok := s.Store.Conversations.MessageTokenUsage(cardID, request.ResponseMessageID)
	if !ok || usage.TotalTokens <= 0 && usage.InputTokens <= 0 && usage.OutputTokens <= 0 {
		return
	}
	s.Accounts.RecordTurnTokens(request.ProviderAccountID, time.Now(), usage.InputTokens, usage.OutputTokens, usage.TotalTokens)
}
