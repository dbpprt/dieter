package conversations

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/platform/fault"
	"github.com/dbpprt/dieter/internal/store/home"
	"github.com/dbpprt/dieter/internal/store/kanban"
)

const ProjectionVersion = 6

const maxConversationEventBytes = 16 << 20

func newConversation(cardID string) model.Conversation {
	return model.Conversation{ProjectionVersion: ProjectionVersion, CardID: cardID, Status: "idle", Messages: []model.UIMessage{}, DraftAttachments: []model.UIMessagePart{}, PendingTools: []model.PendingTool{}, Queue: []model.QueuedMessage{}}
}

func (s *Store) Path(cardID string) string {
	return filepath.Join(s.home.ConversationDir(), cardID)
}

func (s *Store) Get(cardRef string) (model.Conversation, error) {
	card, err := s.kanban.ResolveCard(cardRef)
	if err != nil {
		return model.Conversation{}, err
	}
	return s.loadConversation(card.ID)
}

// ByID avoids a full card-directory scan when the caller already
// holds a canonical card ID from the global projection.
func (s *Store) ByID(cardID string) (model.Conversation, error) {
	if !home.ValidFileID(cardID) {
		return model.Conversation{}, fmt.Errorf("card %q: %w", cardID, home.ErrNotFound)
	}
	if _, err := s.kanban.ResolveCard(cardID); err != nil {
		return model.Conversation{}, err
	}
	return s.loadConversation(cardID)
}

// InitializeFork copies a completed prefix into a newly created
// standalone chat. The source session is deliberately not copied: lifecycle
// payloads identify one provider session and cannot safely back two chats.
func (s *Store) InitializeFork(targetRef string, messages []model.UIMessage) (model.Conversation, error) {
	if len(messages) == 0 {
		return model.Conversation{}, fault.New(fault.Invalid, "fork requires at least one message")
	}
	cloned := append([]model.UIMessage(nil), messages...)
	_, conversation, err := s.Append(targetRef, "fork", "", "", cloned)
	return conversation, err
}

// ForkChat creates a provider-neutral transcript fork. The target gets its
// own card ID, workspace, runtime lease, and harness lifecycle.
func (s *Store) ForkChat(sourceRef, messageID, title string) (model.Card, error) {
	source, err := s.kanban.CardDetail(sourceRef)
	if err != nil {
		return model.Card{}, err
	}
	conversation, err := s.Get(source.Card.ID)
	if err != nil {
		return model.Card{}, err
	}
	if conversation.Status == "running" || conversation.Status == "starting" || conversation.ActiveTurn != nil {
		return model.Card{}, fault.New(fault.Invalid, "cannot fork a conversation with an active turn")
	}
	end := len(conversation.Messages)
	if strings.TrimSpace(messageID) != "" {
		end = 0
		for index, message := range conversation.Messages {
			if message.ID == messageID {
				end = index + 1
				break
			}
		}
		if end == 0 {
			return model.Card{}, fault.Invalidf("message %q is not in the source conversation", messageID)
		}
	}
	if end == 0 {
		return model.Card{}, fault.New(fault.Invalid, "cannot fork an empty conversation")
	}
	if strings.TrimSpace(title) == "" {
		title = "Fork of " + source.Card.Title
	}
	target, err := s.kanban.CreateChat(kanban.CreateCardInput{
		CheckoutID: source.Card.CheckoutID, Project: source.Project.ID, Title: title, Provider: source.Card.Provider,
		Model: source.Card.Model, Effort: source.Card.Effort,
		ProviderOptions: source.Card.ProviderOptions,
		WorkspaceMode:   source.Card.WorkspaceMode, WorkspaceBaseRemote: source.Card.WorkspaceBaseRemote,
		RemotePublishMode: source.Card.RemotePublishMode,
		// A fork keeps the agent memory switch, never a dream's role.
		Memory: source.Card.Memory,
	})
	if err != nil {
		return model.Card{}, err
	}
	if _, err = s.InitializeFork(target.ID, conversation.Messages[:end]); err != nil {
		return target, err
	}
	if _, err = s.kanban.MarkPromptSent(target.ID); err != nil {
		return target, err
	}
	return s.kanban.ResolveCard(target.ID)
}

// Revision is a cheap change token for the durable transcript.
// It lets read-only pollers avoid decoding snapshot.json when neither the
// snapshot nor its append-only event source has changed.
func (s *Store) Revision(cardRef string) (string, error) {
	card, err := s.kanban.ResolveCard(cardRef)
	if err != nil {
		return "", err
	}
	return s.RevisionByID(card.ID)
}

// RevisionByID is the constant-time form used by WatchChanges to
// refresh the activity of a conversation only when its files changed.
func (s *Store) RevisionByID(cardID string) (string, error) {
	if !home.ValidFileID(cardID) {
		return "", fmt.Errorf("card %q: %w", cardID, home.ErrNotFound)
	}
	parts := make([]string, 0, 2)
	for _, name := range []string{"snapshot.json", "events.ndjson"} {
		info, statErr := os.Stat(filepath.Join(s.Path(cardID), name))
		if errors.Is(statErr, os.ErrNotExist) {
			parts = append(parts, name+":missing")
			continue
		}
		if statErr != nil {
			return "", statErr
		}
		parts = append(parts, fmt.Sprintf("%s:%d:%d", name, info.Size(), info.ModTime().UnixNano()))
	}
	return strings.Join(parts, "|"), nil
}

func (s *Store) loadConversation(cardID string) (model.Conversation, error) {
	return s.loadConversationView(cardID, nil)
}

// view must return independently owned mutable data. It runs only after a full
// projection is available; reducers and the cache always retain full histories.
func (s *Store) loadConversationView(cardID string, view func(model.Conversation) model.Conversation) (model.Conversation, error) {
	if err := s.kanban.RequireLocalConversation(cardID); err != nil {
		return model.Conversation{}, err
	}

	snapshotPath := filepath.Join(s.Path(cardID), "snapshot.json")
	eventsPath := filepath.Join(s.Path(cardID), "events.ndjson")
	snapshotInfo, err := os.Stat(snapshotPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return model.Conversation{}, err
	}
	eventsInfo, err := os.Stat(eventsPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return model.Conversation{}, err
	}
	conversation := newConversation(cardID)
	offset := int64(0)
	s.conversations.mu.Lock()
	cached, ok := s.conversations.entries[cardID]
	if ok && sameFileRevision(cached.snapshot, snapshotInfo) {
		if sameFileRevision(cached.events, eventsInfo) {
			s.conversations.clock++
			cached.used = s.conversations.clock
			s.conversations.entries[cardID] = cached
			var result model.Conversation
			if view == nil {
				result = cloneConversation(cached.conversation)
			} else {
				result = view(cached.conversation)
			}
			s.conversations.mu.Unlock()
			return result, nil
		}
		// Only an append to the same journal can extend a cached projection.
		if cached.events != nil && eventsInfo != nil && os.SameFile(cached.events, eventsInfo) && eventsInfo.Size() > cached.events.Size() && cached.offset == cached.events.Size() {
			conversation = cloneConversation(cached.conversation)
			offset = cached.offset
		}
	}
	s.conversations.mu.Unlock()
	if offset == 0 {
		if raw, err := os.ReadFile(snapshotPath); err == nil {
			var checkpoint conversationCheckpointWire
			if err := json.Unmarshal(raw, &checkpoint); err != nil {
				return model.Conversation{}, fmt.Errorf("decode conversation snapshot: %w", err)
			}
			conversation = checkpoint.Conversation
			normalizeAssistantMessageParts(&conversation)
			if conversation.ProjectionVersion == ProjectionVersion && checkpoint.EventOffset > 0 && eventsInfo != nil && checkpoint.EventOffset <= eventsInfo.Size() {
				boundary, err := conversationEventBoundary(eventsPath, checkpoint.EventOffset)
				if err == nil && boundary != "" && boundary == checkpoint.EventBoundary {
					offset = checkpoint.EventOffset
				}
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return model.Conversation{}, err
		}
		if conversation.ProjectionVersion < ProjectionVersion {
			conversation = newConversation(cardID)
		}
	}
	file, err := os.Open(eventsPath)
	if errors.Is(err, os.ErrNotExist) {
		conversation.ProjectionVersion = ProjectionVersion
		if view != nil {
			conversation = view(conversation)
		}
		return conversation, nil
	}
	if err != nil {
		return model.Conversation{}, err
	}
	defer file.Close()
	if eventsInfo == nil {
		eventsInfo, err = file.Stat()
		if err != nil {
			return model.Conversation{}, err
		}
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return model.Conversation{}, err
	}
	scanner := bufio.NewScanner(io.NewSectionReader(file, offset, eventsInfo.Size()-offset))
	scanner.Buffer(make([]byte, 64*1024), maxConversationEventBytes)
	for scanner.Scan() {
		line := scanner.Bytes()
		offset += int64(len(line) + 1)
		if offset > eventsInfo.Size() {
			// A complete JSON value without its newline is still a torn record.
			// The next append repairs that suffix, so it must not enter the projection.
			break
		}
		// Decode just the sequence before deciding whether to decode a large payload.
		// New snapshots record a validated journal offset; old snapshots still replay.
		sequence, valid := conversationEventSequence(line)
		if !valid || sequence <= conversation.LastSeq {
			continue
		}
		var event model.ConversationEvent
		if json.Unmarshal(line, &event) != nil {
			continue
		}
		reduceConversation(&conversation, event)
	}
	if err := scanner.Err(); err != nil {
		return model.Conversation{}, err
	}
	conversation.ProjectionVersion = ProjectionVersion
	afterEvents, _ := os.Stat(eventsPath)
	afterSnapshot, _ := os.Stat(snapshotPath)
	if sameFileRevision(eventsInfo, afterEvents) && sameFileRevision(snapshotInfo, afterSnapshot) && afterEvents != nil && offset == afterEvents.Size() {
		s.cacheConversation(cardID, conversation, snapshotInfo, eventsInfo, offset)
	}
	if view != nil {
		conversation = view(conversation)
	}
	return conversation, nil
}

func (s *Store) Append(cardRef, eventType, turnID, messageID string, data any) (model.ConversationEvent, model.Conversation, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return model.ConversationEvent{}, model.Conversation{}, err
	}
	writeKind := conversationEventWriteKind(eventType, raw)
	release, err := s.home.BeginWriteFor("turn.append", writeKind)
	if err != nil {
		return model.ConversationEvent{}, model.Conversation{}, err
	}
	defer release()
	card, err := s.kanban.ResolveCard(cardRef)
	if err != nil {
		return model.ConversationEvent{}, model.Conversation{}, err
	}
	conversation, err := s.loadConversation(card.ID)
	if err != nil {
		return model.ConversationEvent{}, model.Conversation{}, err
	}
	return s.appendConversationEvent(card, conversation, eventType, turnID, messageID, data)
}

func conversationEventWriteKind(eventType string, raw json.RawMessage) string {
	writeKind := home.MetadataChange
	if eventType == "ui-chunk" || eventType == "capability" || eventType == "present-content" {
		writeKind = home.ConversationChange
		if eventType == "ui-chunk" {
			var chunk struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(raw, &chunk)
			// Usage updates change the Kanban directory projection; text deltas
			// continue using the inexpensive conversation-only sync route.
			if chunk.Type == "message-metadata" || chunk.Type == "finish" {
				writeKind = home.MetadataChange
			}
		}
	}
	return writeKind
}

// appendConversationEvent persists an event while the caller holds Dieter's
// cross-process write lock. Keeping the loaded projection and append in the
// same critical section lets conditional queue operations avoid racing the
// automatic transition into the next turn.
func (s *Store) appendConversationEvent(card model.Card, conversation model.Conversation, eventType, turnID, messageID string, data any) (model.ConversationEvent, model.Conversation, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return model.ConversationEvent{}, model.Conversation{}, err
	}
	events, conversation, err := s.appendConversationEvents(card, conversation, []model.ConversationEvent{{Type: eventType, TurnID: turnID, MessageID: messageID, Data: raw}})
	if err != nil {
		return model.ConversationEvent{}, model.Conversation{}, err
	}
	return events[0], conversation, nil
}

// The caller holds the central writer lock. Validate the entire batch before
// appending, then fsync its journal once before publishing any projection.
func (s *Store) appendConversationEvents(card model.Card, conversation model.Conversation, events []model.ConversationEvent) ([]model.ConversationEvent, model.Conversation, error) {
	var records bytes.Buffer
	for i := range events {
		event := &events[i]
		event.Seq = conversation.LastSeq + int64(i) + 1
		event.CreatedAt = home.Timestamp()
		line, err := json.Marshal(event)
		if err != nil {
			return nil, model.Conversation{}, err
		}
		if len(line)+1 >= maxConversationEventBytes {
			return nil, model.Conversation{}, fault.Invalidf("conversation event exceeds %d bytes", maxConversationEventBytes)
		}
		records.Write(line)
		records.WriteByte('\n')
	}
	dir := s.Path(card.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, model.Conversation{}, err
	}
	if err := s.appendJournalRecords(filepath.Join(dir, "events.ndjson"), records.Bytes()); err != nil {
		return nil, model.Conversation{}, err
	}
	checkpoint, activity := false, false
	for _, event := range events {
		reduceConversation(&conversation, event)
		// Checkpoint at the end even when a batch crosses the 128-event boundary.
		checkpoint = checkpoint || event.Seq == 1 || event.Seq%128 == 0 || event.Type != "ui-chunk"
		var chunk struct {
			Type string `json:"type"`
		}
		if event.Type == "ui-chunk" {
			_ = json.Unmarshal(event.Data, &chunk)
			checkpoint = checkpoint || chunk.Type == "finish" || chunk.Type == "abort" || chunk.Type == "error"
		}
		// Preserve semantic activity and response receipts while writing the
		// derived card only once for the batch. Token activity remains throttled.
		if shouldPublishConversationActivity(card.LastActivityAt, event) {
			if chunk.Type == "finish" && len(conversation.Messages) > 0 {
				message := conversation.Messages[len(conversation.Messages)-1]
				if message.Role == "assistant" {
					for _, part := range message.Parts {
						if (part.Type == "text" && strings.TrimSpace(part.Text) != "") || part.Type == "file" {
							card.ResponseSeq, card.ResponseMessageID = event.Seq, message.ID
							break
						}
					}
				}
				// The reply is complete in this commit. The turn keeps its lease
				// while the worker exits and the workspace refreshes, but it is
				// no longer working on the user's behalf.
				if conversation.Status == "idle" && (card.Runtime == model.RuntimeRunning || card.Runtime == model.RuntimeStarting) {
					card.Runtime, card.RuntimeUpdatedAt = model.RuntimeFinishing, event.CreatedAt
				}
			}
			card.LastActivityAt, card.UpdatedAt = event.CreatedAt, event.CreatedAt
			activity = true
		}
	}
	// The fsynced journal is authoritative. Checkpoints are optional and are
	// encoded outside the writer lock; every individual event remains replayable.
	if checkpoint {
		s.queueConversationCheckpoint(card.ID, conversation)
	}
	snapshotInfo, _ := os.Stat(filepath.Join(dir, "snapshot.json"))
	eventsInfo, _ := os.Stat(filepath.Join(dir, "events.ndjson"))
	if eventsInfo != nil {
		s.cacheConversation(card.ID, conversation, snapshotInfo, eventsInfo, eventsInfo.Size())
	}
	s.rememberTokenUsage(card.ID, conversation)
	if activity {
		if err := s.kanban.WriteCard(card); err != nil {
			return nil, model.Conversation{}, err
		}
	}
	return events, conversation, nil
}

// streamedActivityInterval bounds how often streamed text rewrites a card's
// replicated activity time.
const streamedActivityInterval = 30 * time.Second

func shouldPublishConversationActivity(previous string, event model.ConversationEvent) bool {
	if event.Type != "ui-chunk" {
		return true
	}
	var chunk struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(event.Data, &chunk) != nil {
		return true
	}
	switch chunk.Type {
	case "text-delta", "reasoning-delta", "tool-input-delta":
		// Streamed text refreshes the replicated activity time only coarsely;
		// live progress reaches clients through the owner's activity stream.
		before, err := time.Parse(time.RFC3339Nano, previous)
		at, atErr := time.Parse(time.RFC3339Nano, event.CreatedAt)
		return err != nil || atErr != nil || at.Before(before) || at.Sub(before) >= streamedActivityInterval
	default:
		return true
	}
}

func (s *Store) StartTurn(cardRef, turnID, messageID, text string) (model.Conversation, error) {
	return s.StartTurnParts(cardRef, turnID, messageID, []model.UIMessagePart{{Type: "text", Text: strings.TrimSpace(text)}})
}

func (s *Store) SetDraftAttachments(cardRef string, parts []model.UIMessagePart) (model.Conversation, error) {
	attachments := append([]model.UIMessagePart(nil), parts...)
	_, conversation, err := s.Append(cardRef, "draft-attachments", "", "", attachments)
	return conversation, err
}

// userMessageMetadata is a user message's metadata. A message a channel wake
// started carries origin "channel" so clients do not attribute it to a human.
func userMessageMetadata(messageID string) json.RawMessage {
	metadata := map[string]string{"createdAt": home.Timestamp()}
	if model.IsChannelWakeMessage(messageID) {
		metadata["origin"] = "channel"
	}
	raw, _ := json.Marshal(metadata)
	return raw
}

func (s *Store) StartTurnParts(cardRef, turnID, messageID string, parts []model.UIMessagePart) (model.Conversation, error) {
	metadata := userMessageMetadata(messageID)
	message := model.UIMessage{ID: messageID, Role: "user", Metadata: metadata, Parts: parts}
	_, conversation, err := s.Append(cardRef, "user-message", turnID, messageID, message)
	return conversation, err
}

func (s *Store) StartQueuedTurnParts(cardRef, turnID, messageID, queueID string, parts []model.UIMessagePart) (model.Conversation, error) {
	release, err := s.home.BeginWriteKind(home.MetadataChange)
	if err != nil {
		return model.Conversation{}, err
	}
	defer release()
	card, err := s.kanban.ResolveCard(cardRef)
	if err != nil {
		return model.Conversation{}, err
	}
	conversation, err := s.loadConversation(card.ID)
	if err != nil {
		return model.Conversation{}, err
	}
	if !slices.ContainsFunc(conversation.Queue, func(item model.QueuedMessage) bool { return item.ID == queueID }) {
		return model.Conversation{}, fmt.Errorf("%w: queued message %q", home.ErrNotFound, queueID)
	}
	metadata := userMessageMetadata(messageID)
	data := struct {
		QueueID string          `json:"queueId"`
		Message model.UIMessage `json:"message"`
	}{QueueID: queueID, Message: model.UIMessage{ID: messageID, Role: "user", Metadata: metadata, Parts: parts}}
	_, conversation, err = s.appendConversationEvent(card, conversation, "queued-user-message", turnID, messageID, data)
	return conversation, err
}

func (s *Store) QueueMessageParts(cardRef string, parts []model.UIMessagePart) (model.QueuedMessage, model.Conversation, error) {
	return s.QueueMessagePartsWithID(cardRef, "", parts)
}

func (s *Store) QueueMessagePartsWithID(cardRef, messageID string, parts []model.UIMessagePart) (model.QueuedMessage, model.Conversation, error) {
	return s.QueueMessageWithSelection(cardRef, messageID, parts, nil)
}

func (s *Store) QueueMessageWithSelection(cardRef, messageID string, parts []model.UIMessagePart, selection *model.HarnessSelection) (model.QueuedMessage, model.Conversation, error) {
	text := ""
	for _, part := range parts {
		if part.Type == "text" {
			text += part.Text
		}
	}
	text = strings.TrimSpace(text)
	if text == "" && len(parts) == 0 {
		return model.QueuedMessage{}, model.Conversation{}, fault.New(fault.Invalid, "message is required")
	}
	if strings.TrimSpace(messageID) == "" {
		messageID = home.NewID("queued_")
	}
	if conversation, err := s.Get(cardRef); err == nil {
		for _, queued := range conversation.Queue {
			if queued.ID == messageID {
				return queued, conversation, nil
			}
		}
		for _, message := range conversation.Messages {
			if message.ID == messageID {
				return model.QueuedMessage{ID: messageID, Text: text, Parts: parts, CreatedAt: conversation.UpdatedAt}, conversation, nil
			}
		}
	}
	queued := model.QueuedMessage{ID: messageID, Text: text, Parts: parts, CreatedAt: home.Timestamp(), Selection: selection}
	_, conversation, err := s.Append(cardRef, "queue-message", "", "", queued)
	return queued, conversation, err
}

// RemoveQueuedMessage atomically removes one not-yet-started
// message and returns its full contents so a client can restore it to an
// editor without losing attachments.
func (s *Store) RemoveQueuedMessage(cardRef, messageID string) (model.QueuedMessage, model.Conversation, error) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return model.QueuedMessage{}, model.Conversation{}, fault.New(fault.Invalid, "queued message id is required")
	}
	release, err := s.home.BeginWriteKind(home.MetadataChange)
	if err != nil {
		return model.QueuedMessage{}, model.Conversation{}, err
	}
	defer release()
	card, err := s.kanban.ResolveCard(cardRef)
	if err != nil {
		return model.QueuedMessage{}, model.Conversation{}, err
	}
	conversation, err := s.loadConversation(card.ID)
	if err != nil {
		return model.QueuedMessage{}, model.Conversation{}, err
	}
	index := slices.IndexFunc(conversation.Queue, func(item model.QueuedMessage) bool { return item.ID == messageID })
	if index < 0 {
		return model.QueuedMessage{}, model.Conversation{}, fmt.Errorf("%w: queued message %q", home.ErrNotFound, messageID)
	}
	removed := conversation.Queue[index]
	_, conversation, err = s.appendConversationEvent(card, conversation, "remove-queued-message", "", messageID, removed)
	return removed, conversation, err
}

func (s *Store) SetSession(cardRef, turnID string, state json.RawMessage) (model.Conversation, error) {
	if len(bytes.TrimSpace(state)) == 0 {
		state = json.RawMessage("null")
	}
	_, conversation, err := s.Append(cardRef, "session", turnID, "", state)
	return conversation, err
}

func (s *Store) SetActiveTurn(cardRef string, turn model.ConversationTurn) (model.Conversation, error) {
	_, conversation, err := s.Append(cardRef, "turn-start", turn.ID, turn.UserMessageID, turn)
	return conversation, err
}

func (s *Store) SetStatus(cardRef, turnID, status string) (model.Conversation, error) {
	_, conversation, err := s.Append(cardRef, "status", turnID, "", status)
	return conversation, err
}

func (s *Store) AppendUIChunk(cardRef, turnID string, chunk json.RawMessage) (model.ConversationEvent, model.Conversation, error) {
	return s.Append(cardRef, "ui-chunk", turnID, "", chunk)
}

// PeerNoticePartType is the message part of a channel message that joined a
// running turn (agent channels).
const PeerNoticePartType = "data-peer-notice"

// AppendPeerNotice records a channel message that the harness accepted into
// the running turn: a data-peer-notice part of the turn's assistant message
// (responseMessageID), at the position the steer-result reached the stream.
func (s *Store) AppendPeerNotice(cardRef, turnID, responseMessageID string, part model.UIMessagePart) (model.Conversation, error) {
	part.Type = PeerNoticePartType
	_, conversation, err := s.Append(cardRef, "peer-notice", turnID, responseMessageID, part)
	return conversation, err
}

// AppendCodeReview records a code review as a data-code-review part. A review
// already in the conversation (same ID) is replaced where it is, so a running
// review becomes its final form in place. A new review joins messageID (the
// turn's assistant message for agent reviews), or a new assistant message
// when messageID is empty.
func (s *Store) AppendCodeReview(cardRef, turnID, messageID string, review model.CodeReview) (model.Conversation, error) {
	data, err := json.Marshal(review)
	if err != nil {
		return model.Conversation{}, err
	}
	part := model.UIMessagePart{Type: model.CodeReviewPartType, Data: data}
	_, conversation, err := s.Append(cardRef, "code-review", turnID, messageID, part)
	return conversation, err
}

// CodeReviews returns the conversation's reviews in transcript order.
func CodeReviews(conversation model.Conversation) []model.CodeReview {
	var reviews []model.CodeReview
	for _, message := range conversation.Messages {
		for _, part := range message.Parts {
			if part.Type != model.CodeReviewPartType {
				continue
			}
			var review model.CodeReview
			if json.Unmarshal(part.Data, &review) == nil && review.ID != "" {
				review.MessageID = message.ID
				reviews = append(reviews, review)
			}
		}
	}
	return reviews
}

func (s *Store) AppendCapability(cardRef, turnID string, capability json.RawMessage) (model.ConversationEvent, model.Conversation, error) {
	return s.Append(cardRef, "capability", turnID, "", capability)
}

func (s *Store) PresentContent(cardRef, turnID string, presentation model.ContentPresentation) (model.ContentPresentation, error) {
	presentation.ID = home.NewID("presentation_")
	_, _, err := s.Append(cardRef, "present-content", turnID, "", presentation)
	return presentation, err
}

// Interrupt durably closes a turn whose worker is no longer
// owned by this process. It is deliberately idempotent so cancellation and
// startup recovery can race safely.
func (s *Store) Interrupt(cardRef string) (bool, error) {
	card, err := s.kanban.ResolveCard(cardRef)
	if err != nil {
		return false, err
	}
	conversation, err := s.Get(card.ID)
	if err != nil {
		return false, err
	}
	activeConversation := conversation.Status == "running" || conversation.Status == "starting"
	activeCard := model.RuntimeHoldsTurn(card.Runtime)
	if !activeConversation && !activeCard {
		return false, nil
	}
	if activeConversation {
		chunk, _ := json.Marshal(map[string]any{"type": "abort", "reason": "agent turn interrupted"})
		if _, _, err := s.AppendUIChunk(card.ID, "", chunk); err != nil {
			return false, err
		}
	}
	if activeCard {
		runtime := "idle"
		if conversation.Status == "failed" {
			runtime = "failed"
		}
		if _, err := s.kanban.UpdateCardCache(card.ID, kanban.CardCacheInput{Runtime: runtime}); err != nil {
			return false, err
		}
	}
	return true, nil
}

func reduceConversation(conversation *model.Conversation, event model.ConversationEvent) {
	conversation.LastSeq = event.Seq
	conversation.UpdatedAt = event.CreatedAt
	switch event.Type {
	case "present-content":
		var presentation model.ContentPresentation
		if json.Unmarshal(event.Data, &presentation) == nil && presentation.ID != "" {
			conversation.PresentedContent = &presentation
		}
	case "draft-attachments":
		var parts []model.UIMessagePart
		if json.Unmarshal(event.Data, &parts) == nil {
			conversation.DraftAttachments = append(conversation.DraftAttachments[:0], parts...)
		}
	case "fork":
		var messages []model.UIMessage
		if json.Unmarshal(event.Data, &messages) == nil {
			conversation.Messages = append(conversation.Messages[:0], messages...)
			conversation.ForkSeed = append(conversation.ForkSeed[:0], messages...)
			conversation.Status = "idle"
		}
	case "user-message":
		var message model.UIMessage
		if json.Unmarshal(event.Data, &message) == nil {
			conversation.Messages = append(conversation.Messages, message)
			conversation.DraftAttachments = nil
			conversation.Status = "running"
		}
	case "queued-user-message":
		var data struct {
			QueueID string          `json:"queueId"`
			Message model.UIMessage `json:"message"`
		}
		if json.Unmarshal(event.Data, &data) == nil {
			for index := range conversation.Queue {
				if conversation.Queue[index].ID == data.QueueID {
					conversation.Queue = append(conversation.Queue[:index], conversation.Queue[index+1:]...)
					break
				}
			}
			conversation.Messages = append(conversation.Messages, data.Message)
			conversation.Status = "running"
		}
	case "queue-message":
		var queued model.QueuedMessage
		if json.Unmarshal(event.Data, &queued) == nil {
			conversation.Queue = append(conversation.Queue, queued)
			if queued.MergeSourceID != "" {
				conversation.MergedSourceIDs = append(conversation.MergedSourceIDs, queued.MergeSourceID)
			}
		}
	case "remove-queued-message":
		var removed model.QueuedMessage
		if json.Unmarshal(event.Data, &removed) == nil {
			conversation.Queue = slices.DeleteFunc(conversation.Queue, func(item model.QueuedMessage) bool {
				return item.ID == removed.ID
			})
		}
	case "session":
		var state json.RawMessage
		if json.Unmarshal(event.Data, &state) == nil {
			conversation.Session = append(conversation.Session[:0], state...)
			conversation.ForkSeed = nil
		}
	case "turn-start":
		var turn model.ConversationTurn
		if json.Unmarshal(event.Data, &turn) == nil && turn.ID != "" {
			conversation.ActiveTurn = &turn
			conversation.ProviderStatus = nil
		}
	case "status":
		var status string
		if json.Unmarshal(event.Data, &status) == nil {
			conversation.Status = status
		}
	case "ui-chunk":
		var raw json.RawMessage
		if json.Unmarshal(event.Data, &raw) == nil {
			reduceUIChunk(conversation, raw, event.CreatedAt)
		}
	case "capability":
		var raw json.RawMessage
		if json.Unmarshal(event.Data, &raw) == nil {
			reduceCapability(conversation, raw)
		}
	case "peer-notice":
		var part model.UIMessagePart
		if json.Unmarshal(event.Data, &part) == nil && part.Type == PeerNoticePartType {
			reducePeerNotice(conversation, event.MessageID, part, event.CreatedAt)
		}
	case "code-review":
		var part model.UIMessagePart
		if json.Unmarshal(event.Data, &part) == nil && part.Type == model.CodeReviewPartType {
			reduceCodeReview(conversation, event.MessageID, part, event.CreatedAt)
		}
	}
	// Provider connectivity only describes a running turn.
	if conversation.Status != "running" {
		conversation.ProviderStatus = nil
	}
}

// reducePeerNotice appends the notice to the turn's assistant message,
// creating it under the response ID the stream's start chunk reuses later.
func reducePeerNotice(conversation *model.Conversation, messageID string, part model.UIMessagePart, createdAt string) {
	if len(conversation.Messages) > 0 {
		last := &conversation.Messages[len(conversation.Messages)-1]
		if last.Role == "assistant" && (messageID == "" || last.ID == messageID) {
			last.Parts = append(last.Parts, part)
			return
		}
	}
	if messageID == "" {
		messageID = home.NewID("msg_")
	}
	metadata, _ := json.Marshal(map[string]string{"createdAt": createdAt})
	conversation.Messages = append(conversation.Messages, model.UIMessage{ID: messageID, Role: "assistant", Metadata: metadata, Parts: []model.UIMessagePart{part}})
}

// reduceCodeReview replaces the review's existing part, or adds it to the
// named assistant message (created under that ID when the stream has not
// started it yet), or to a new assistant message.
func reduceCodeReview(conversation *model.Conversation, messageID string, part model.UIMessagePart, createdAt string) {
	var review struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(part.Data, &review) != nil || review.ID == "" {
		return
	}
	for index := len(conversation.Messages) - 1; index >= 0; index-- {
		parts := conversation.Messages[index].Parts
		for partIndex := range parts {
			if parts[partIndex].Type != model.CodeReviewPartType {
				continue
			}
			var existing struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(parts[partIndex].Data, &existing) == nil && existing.ID == review.ID {
				parts[partIndex] = part
				return
			}
		}
	}
	if messageID != "" {
		for index := len(conversation.Messages) - 1; index >= 0; index-- {
			if conversation.Messages[index].ID == messageID {
				conversation.Messages[index].Parts = append(conversation.Messages[index].Parts, part)
				return
			}
		}
	} else {
		messageID = "msg_review_" + review.ID
	}
	metadata, _ := json.Marshal(map[string]string{"createdAt": createdAt})
	conversation.Messages = append(conversation.Messages, model.UIMessage{ID: messageID, Role: "assistant", Metadata: metadata, Parts: []model.UIMessagePart{part}})
}

func reduceCapability(conversation *model.Conversation, raw json.RawMessage) {
	var envelope struct {
		ID        string               `json:"id"`
		Operation string               `json:"operation"`
		Subagent  model.Subagent       `json:"subagent"`
		Plan      model.TaskPlan       `json:"plan"`
		Status    model.ProviderStatus `json:"status"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return
	}
	if envelope.ID == "provider-status" {
		reduceProviderStatus(conversation, envelope.Operation, envelope.Status)
		return
	}
	if envelope.ID == "task-plan" && envelope.Operation == "replace" && envelope.Plan.ID != "" && envelope.Plan.MessageID != "" {
		for index := range conversation.TaskPlans {
			current := conversation.TaskPlans[index]
			if current.ID == envelope.Plan.ID && current.MessageID == envelope.Plan.MessageID && current.Provider == envelope.Plan.Provider {
				if envelope.Plan.Revision >= current.Revision {
					conversation.TaskPlans[index] = envelope.Plan
				}
				return
			}
		}
		conversation.TaskPlans = append(conversation.TaskPlans, envelope.Plan)
		return
	}
	if envelope.ID != "subagents" || envelope.Operation != "upsert" || envelope.Subagent.ID == "" {
		return
	}
	for index := range conversation.Subagents {
		current := conversation.Subagents[index]
		if current.ID == envelope.Subagent.ID && current.MessageID == envelope.Subagent.MessageID && current.Provider == envelope.Subagent.Provider {
			conversation.Subagents[index] = envelope.Subagent
			return
		}
	}
	conversation.Subagents = append(conversation.Subagents, envelope.Subagent)
}

// A worker tails provider notices beside its stream, so a report can arrive
// after the turn settled. Accept replacements only for the running response.
func reduceProviderStatus(conversation *model.Conversation, operation string, status model.ProviderStatus) {
	if operation == "clear" {
		conversation.ProviderStatus = nil
		return
	}
	turn := conversation.ActiveTurn
	if operation != "replace" || status.State == "" || conversation.Status != "running" || turn == nil ||
		(status.MessageID != "" && status.MessageID != turn.ResponseMessageID) {
		return
	}
	conversation.ProviderStatus = &status
}

func reduceUIChunk(conversation *model.Conversation, raw json.RawMessage, createdAt string) {
	var chunk map[string]json.RawMessage
	if json.Unmarshal(raw, &chunk) != nil {
		return
	}
	var chunkType string
	_ = json.Unmarshal(chunk["type"], &chunkType)
	stringValue := func(name string) string {
		var value string
		_ = json.Unmarshal(chunk[name], &value)
		return value
	}
	ensureAssistant := func() *model.UIMessage {
		id := stringValue("messageId")
		if len(conversation.Messages) > 0 {
			last := &conversation.Messages[len(conversation.Messages)-1]
			if last.Role == "assistant" && (id == "" || last.ID == id) {
				return last
			}
		}
		if id == "" {
			id = home.NewID("msg_")
		}
		metadata, _ := json.Marshal(map[string]string{"createdAt": createdAt})
		conversation.Messages = append(conversation.Messages, model.UIMessage{ID: id, Role: "assistant", Metadata: metadata, Parts: []model.UIMessagePart{}})
		return &conversation.Messages[len(conversation.Messages)-1]
	}
	applyMetadata := func(message *model.UIMessage) {
		if metadata := chunk["messageMetadata"]; len(metadata) > 0 && string(metadata) != "null" {
			message.Metadata = append(message.Metadata[:0], metadata...)
		}
	}
	findStreamingPart := func(message *model.UIMessage, kind string) *model.UIMessagePart {
		// ACP providers may close and immediately reopen a text or reasoning
		// stream for each content block, even though no semantic boundary was
		// emitted. Continue the adjacent part, but never reach across a tool or
		// a different visible part in the message timeline.
		if len(message.Parts) > 0 {
			last := &message.Parts[len(message.Parts)-1]
			if last.Type == kind && (last.State == "streaming" || last.State == "done") {
				last.State = "streaming"
				return last
			}
		}
		message.Parts = append(message.Parts, model.UIMessagePart{Type: kind, State: "streaming"})
		return &message.Parts[len(message.Parts)-1]
	}
	switch chunkType {
	case "start":
		applyMetadata(ensureAssistant())
		conversation.Status = "running"
	case "message-metadata":
		applyMetadata(ensureAssistant())
	case "text-start", "reasoning-start":
		kind := strings.TrimSuffix(chunkType, "-start")
		findStreamingPart(ensureAssistant(), kind)
	case "text-delta", "reasoning-delta":
		kind := strings.TrimSuffix(chunkType, "-delta")
		findStreamingPart(ensureAssistant(), kind).Text += stringValue("delta")
	case "text-end", "reasoning-end":
		kind := strings.TrimSuffix(chunkType, "-end")
		findStreamingPart(ensureAssistant(), kind).State = "done"
	case "tool-input-available", "tool-approval-request", "tool-output-available", "tool-output-error":
		message := ensureAssistant()
		toolCallID := stringValue("toolCallId")
		state := map[string]string{
			"tool-input-available":  "input-available",
			"tool-approval-request": "approval-requested",
			"tool-output-available": "output-available",
			"tool-output-error":     "output-error",
		}[chunkType]
		part := model.UIMessagePart{Type: "dynamic-tool", ToolCallID: toolCallID, ToolName: stringValue("toolName"), State: state}
		part.Input, part.Output = chunk["input"], chunk["output"]
		part.ErrorText = stringValue("errorText")
		for index := range message.Parts {
			if message.Parts[index].ToolCallID == toolCallID && toolCallID != "" {
				previous := message.Parts[index]
				if part.ToolName == "" {
					part.ToolName = previous.ToolName
				}
				if len(part.Input) == 0 {
					part.Input = previous.Input
				}
				if len(part.Output) == 0 {
					part.Output = previous.Output
				}
				message.Parts[index] = part
				return
			}
		}
		message.Parts = append(message.Parts, part)
	case "error":
		message := ensureAssistant()
		message.Parts = append(message.Parts, model.UIMessagePart{Type: "text", Text: stringValue("errorText"), State: "error"})
		conversation.Status = "failed"
		conversation.ActiveTurn = nil
		finishConversationCapabilities(conversation, "failed", "Failed", "failed", createdAt)
	case "abort":
		conversation.Status = "interrupted"
		conversation.ActiveTurn = nil
		finishConversationCapabilities(conversation, "aborted", "Stopped", "interrupted", createdAt)
	case "finish":
		applyMetadata(ensureAssistant())
		conversation.Status = "idle"
		conversation.ActiveTurn = nil
	}
}

// A worker can die before sending terminal capability frames. Derive their
// terminal state from the durable error/abort as well, including during replay
// of histories written by older workers. Completed results remain available.
func finishConversationCapabilities(conversation *model.Conversation, status, activity, planState, createdAt string) {
	for index := range conversation.Subagents {
		agent := &conversation.Subagents[index]
		if agent.Status == "running" || agent.Status == "pending" {
			agent.Status = status
			agent.Activity = activity
			agent.EndedAt = createdAt
			agent.UpdatedAt = createdAt
		}
	}
	for planIndex := range conversation.TaskPlans {
		plan := &conversation.TaskPlans[planIndex]
		if plan.State != "active" {
			continue
		}
		plan.State = planState
		plan.UpdatedAt = createdAt
		for phaseIndex := range plan.Phases {
			for taskIndex := range plan.Phases[phaseIndex].Tasks {
				task := &plan.Phases[phaseIndex].Tasks[taskIndex]
				if task.Status == "in_progress" {
					task.Status = "abandoned"
				}
			}
		}
	}
}

func normalizeAssistantMessageParts(conversation *model.Conversation) {
	for messageIndex := range conversation.Messages {
		message := &conversation.Messages[messageIndex]
		if message.Role != "assistant" || len(message.Parts) < 2 {
			continue
		}
		parts := make([]model.UIMessagePart, 0, len(message.Parts))
		for _, part := range message.Parts {
			if len(parts) > 0 && canCoalesceAssistantPart(parts[len(parts)-1], part) {
				last := &parts[len(parts)-1]
				last.Text += part.Text
				if part.State != "" {
					last.State = part.State
				}
				continue
			}
			parts = append(parts, part)
		}
		message.Parts = parts
	}
}

func canCoalesceAssistantPart(left, right model.UIMessagePart) bool {
	if left.Type != right.Type || (left.Type != "text" && left.Type != "reasoning") {
		return false
	}
	return left.State != "error" && right.State != "error"
}

func conversationEventSequence(line []byte) (int64, bool) {
	if bytes.HasPrefix(line, []byte(`{"seq":`)) {
		end := bytes.IndexByte(line, ',')
		if end > 7 {
			sequence, err := strconv.ParseInt(string(line[7:end]), 10, 64)
			return sequence, err == nil
		}
	}
	var header struct {
		Seq int64 `json:"seq"`
	}
	err := json.Unmarshal(line, &header)
	return header.Seq, err == nil
}

// MarkRead acknowledges exactly the response rendered by a client.
// A delayed receipt must never clear a newer reply, nor change activity ordering.
func (s *Store) MarkRead(ref string, responseSeq int64) (model.Card, error) {
	write, err := s.home.BeginConditionalWrite()
	if err != nil {
		return model.Card{}, err
	}
	defer write.Finish()
	card, err := s.kanban.ResolveCard(ref)
	if err != nil {
		return model.Card{}, err
	}
	if err := s.kanban.RequireLocalCard(card); err != nil {
		return model.Card{}, err
	}
	if responseSeq <= 0 || responseSeq > card.ResponseSeq {
		return model.Card{}, fault.New(fault.Invalid, "response sequence is invalid")
	}
	// An already acknowledged or superseded reply records no change.
	if responseSeq != card.ResponseSeq || responseSeq <= card.SeenResponseSeq {
		return card, nil
	}
	if err := write.Prepare(home.MetadataChange); err != nil {
		return model.Card{}, err
	}
	card.SeenResponseSeq = responseSeq
	card.UpdatedAt = home.Timestamp()
	return card, s.kanban.WriteCard(card)
}
