package api

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	hostfolders "github.com/dbpprt/dieter/internal/host/folders"
	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/store/home"
	"google.golang.org/protobuf/proto"
)

const (
	// Recently active conversations keep their latest turn in the stream after
	// it ends, for result previews and delivery confirmation.
	recentActivities = 8
	// Bounds of one activity: its latest turn, without payload bodies.
	activityMessages  = 24
	activityTextBytes = 4 << 10
	activityBytes     = 256 << 10
	// Of each message an activity keeps the tool calls still in flight, this
	// many trailing parts (step boundaries aside) and trailing text up to
	// activityTextBytes. That is all clients read from it: what the agent does
	// now, a result preview and which messages arrived. A long turn is one
	// message with hundreds of parts, resent whenever it changes.
	activityTailParts = 4
	// Subagent briefs are shown from the conversation; activities only count
	// and name them.
	activityBriefBytes = 512
	peerSyncKey        = "peer-sync"
)

// Peer replication diagnostics change without a store write, so the index
// rereads them at this interval.
const localDiagnosticsInterval = 10 * time.Second

// localChanges indexes what only this daemon knows: owner-only details of the
// cards it runs and of its checkouts, the activity of its conversations, the
// headers of its mail and its peer replication diagnostics. Changes are
// detected by content, so no writer declares what it touched. Change streams
// bring it current whenever the store changes, so every frame's local half
// matches its records. The index lives as long as the process; a restart
// changes the epoch and clients replay it.
type localChanges struct {
	server *Server
	// diagnosticsInterval is localDiagnosticsInterval; tests shorten it.
	diagnosticsInterval time.Duration

	mu       sync.Mutex
	epoch    string
	sequence uint64
	entries  map[string]*localEntry
	advanced chan struct{}

	// Inputs of the last refresh, so unchanged parts are not rebuilt.
	scanned   bool
	metadata  home.Revision
	owned     []model.Card
	checkouts []model.Checkout
	// The owned cards and checkouts as streamed, rebuilt with the scan, so an
	// unchanged one keeps its value and apply skips it without encoding it.
	ownedValues  map[string]proto.Message
	transcripts  map[string]string
	mail         []*dieterv1.MailHeader
	mailScanned  bool
	mailRevision uint64
	diagnosed    time.Time

	folders         []*dieterv1.FolderHead
	foldersScanned  bool
	foldersRevision uint64
}

type localEntry struct {
	sequence uint64
	digest   [sha256.Size]byte
	size     int
	removed  bool
	card     *dieterv1.Card
	checkout *dieterv1.Checkout
	activity *dieterv1.Conversation
	peerSync *dieterv1.PeerSyncStatus
	privacy  *dieterv1.MachinePrivacy
	mail     *dieterv1.MailHeader
	folder   *dieterv1.FolderHead
}

// value is the message the entry holds.
func (e *localEntry) value() proto.Message {
	switch {
	case e.card != nil:
		return e.card
	case e.checkout != nil:
		return e.checkout
	case e.activity != nil:
		return e.activity
	case e.peerSync != nil:
		return e.peerSync
	case e.privacy != nil:
		return e.privacy
	case e.mail != nil:
		return e.mail
	case e.folder != nil:
		return e.folder
	}
	return nil
}

// hold stores value, of the entry's kind, as the message the entry holds.
func (e *localEntry) hold(value proto.Message) {
	switch value := value.(type) {
	case *dieterv1.Card:
		e.card = value
	case *dieterv1.Checkout:
		e.checkout = value
	case *dieterv1.Conversation:
		e.activity = value
	case *dieterv1.PeerSyncStatus:
		e.peerSync = value
	case *dieterv1.MachinePrivacy:
		e.privacy = value
	case *dieterv1.MailHeader:
		e.mail = value
	case *dieterv1.FolderHead:
		e.folder = value
	}
}

type localChange struct {
	key   string
	entry localEntry
}

func newLocalChanges(server *Server) *localChanges {
	return &localChanges{
		server: server, diagnosticsInterval: localDiagnosticsInterval, epoch: newLocalEpoch(), entries: map[string]*localEntry{},
		advanced: make(chan struct{}), transcripts: map[string]string{},
	}
}

func newLocalEpoch() string {
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	return "local_" + hex.EncodeToString(raw)
}

// current brings the index up to the store. A writer that died before its
// commit left a pending marker; crossing the writer boundary recovers it
// first, so its changes are counted.
func (l *localChanges) current(ctx context.Context) error {
	if l.server.store.SyncMutationPending() {
		if err := l.server.store.WaitForWriter(ctx); err != nil {
			return err
		}
	}
	return l.refresh(ctx)
}

// refresh rebuilds what may have changed and records every entry whose
// content differs from the index.
func (l *localChanges) refresh(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	revision, err := l.server.store.MetadataRevision()
	if err != nil {
		return err
	}
	if !l.scanned || revision != l.metadata {
		owned, err := l.server.store.Kanban.OwnedCards(ctx)
		if err != nil {
			return err
		}
		checkouts, err := l.server.store.Kanban.OwnedCheckouts()
		if err != nil {
			return err
		}
		l.owned, l.checkouts, l.metadata, l.scanned = owned, checkouts, revision, true
		l.ownedValues = make(map[string]proto.Message, len(owned)+len(checkouts))
		for _, card := range owned {
			l.ownedValues["card/"+card.ID] = protoOwnedCard(card)
		}
		for _, checkout := range checkouts {
			l.ownedValues["checkout/"+checkout.ID] = protoCheckout(checkout)
		}
	}
	next := make(map[string]proto.Message, len(l.ownedValues)+len(l.owned)+8)
	for key, value := range l.ownedValues {
		next[key] = value
	}
	// A conversation is reread only when its files change. One that cannot be
	// read is skipped until it changes again, so it never stalls the others.
	transcripts := map[string]string{}
	for _, id := range activityCards(l.owned) {
		key := "activity/" + id
		transcript, err := l.server.store.Conversations.RevisionByID(id)
		if err != nil {
			continue
		}
		transcripts[id] = transcript
		if read, ok := l.transcripts[id]; ok && read == transcript {
			if entry := l.entries[key]; entry != nil && !entry.removed {
				next[key] = entry.activity
			}
			continue
		}
		conversation, err := l.server.store.Conversations.Activity(id, activityMessages)
		if err != nil {
			if !errors.Is(err, home.ErrNotFound) && !errors.Is(err, os.ErrNotExist) {
				l.server.log.Warn("conversation activity unavailable", "card", id, "error", err)
			}
			continue
		}
		next[key] = protoActivity(conversation, l.server.previews)
	}
	if entry := l.entries[peerSyncKey]; entry == nil || time.Since(l.diagnosed) >= l.diagnosticsInterval {
		status, err := l.server.peerSyncStatus()
		if err != nil {
			return err
		}
		next[peerSyncKey] = status
		l.diagnosed = time.Now()
	} else if !entry.removed {
		next[peerSyncKey] = entry.peerSync
	}
	next["machine-privacy"] = l.server.privacyState(ctx)
	// Mail headers are reread only when the mailbox changed. A mailbox that
	// cannot be read keeps its last headers, so it never stalls the rest.
	if revision, err := l.server.store.Mail.Revision(); err != nil {
		l.server.log.Warn("mail headers unavailable", "error", err)
	} else if !l.mailScanned || revision != l.mailRevision {
		headers, revision, err := l.server.store.Mail.Headers()
		if err != nil {
			l.server.log.Warn("mail headers unavailable", "error", err)
		} else {
			l.mail, l.mailRevision, l.mailScanned = make([]*dieterv1.MailHeader, len(headers)), revision, true
			for index, header := range headers {
				l.mail[index] = protoMailHeader(header)
				// An unchanged header keeps its value, so apply skips it.
				if entry := l.entries["mail/"+header.ID]; entry != nil && !entry.removed && proto.Equal(entry.mail, l.mail[index]) {
					l.mail[index] = entry.mail
				}
			}
		}
	}
	for _, header := range l.mail {
		next["mail/"+header.GetId()] = header
	}
	// Folder heads are rebuilt only when the folder engine moved.
	if revision := l.server.folders.Revision(); !l.foldersScanned || revision != l.foldersRevision {
		l.folders, l.foldersRevision, l.foldersScanned = nil, revision, true
		for _, head := range l.server.folders.Heads() {
			l.folders = append(l.folders, protoFolderHead(head))
		}
	}
	for _, head := range l.folders {
		next["folder/"+head.GetFolderId()] = head
	}
	if err := l.apply(next); err != nil {
		return err
	}
	l.transcripts = transcripts
	return nil
}

// apply must hold mu. Every changed or removed key gets the next sequence.
func (l *localChanges) apply(next map[string]proto.Message) error {
	changed := false
	keys := make([]string, 0, len(next))
	for key := range next {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		// A value the index already holds is unchanged; refreshes run for
		// every stream after every write, so skip encoding it again.
		if entry := l.entries[key]; entry != nil && !entry.removed && entry.value() == next[key] {
			continue
		}
		raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(next[key])
		if err != nil {
			return err
		}
		digest := sha256.Sum256(raw)
		if entry := l.entries[key]; entry != nil && !entry.removed && entry.digest == digest {
			// Equal content: hold the new value, so the next refresh skips it.
			entry.hold(next[key])
			continue
		}
		l.sequence++
		entry := &localEntry{sequence: l.sequence, digest: digest, size: len(raw)}
		entry.hold(next[key])
		l.entries[key] = entry
		changed = true
	}
	for key, entry := range l.entries {
		if _, ok := next[key]; !ok && !entry.removed {
			l.sequence++
			l.entries[key] = &localEntry{sequence: l.sequence, size: len(key), removed: true}
			changed = true
		}
	}
	if changed {
		close(l.advanced)
		l.advanced = make(chan struct{})
	}
	return nil
}

// since returns the entries changed after a cursor, oldest first: at most
// limit of them within budget bytes, though always the first when alone is
// set. A cursor from another epoch resets to the beginning, where removals are
// not needed.
func (l *localChanges) since(epoch string, after uint64, limit, budget int, alone bool) (changes []localChange, current string, next uint64, reset, more bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if epoch != l.epoch || after > l.sequence {
		after, reset = 0, true
	}
	var pending []localChange
	for key, entry := range l.entries {
		if entry.sequence > after && !(after == 0 && entry.removed) {
			pending = append(pending, localChange{key, *entry})
		}
	}
	slices.SortFunc(pending, func(a, b localChange) int { return cmp.Compare(a.entry.sequence, b.entry.sequence) })
	size := 0
	for _, change := range pending {
		fits := len(changes) < limit && size+change.entry.size <= budget
		if !fits && !(alone && len(changes) == 0) {
			more = true
			break
		}
		changes = append(changes, change)
		size += change.entry.size
	}
	next = l.sequence
	if more {
		next = after
		if len(changes) > 0 {
			next = changes[len(changes)-1].entry.sequence
		}
	}
	return changes, l.epoch, next, reset, more
}

// changed is closed when the index next advances.
func (l *localChanges) changed() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.advanced
}

// activityCards are the conversations whose latest turn the stream carries:
// every turn in progress and the most recently active others.
func activityCards(owned []model.Card) []string {
	recent := make([]model.Card, 0, len(owned))
	var ids []string
	for _, card := range owned {
		if model.RuntimeHoldsTurn(card.Runtime) {
			ids = append(ids, card.ID)
		} else if card.InitialPromptSentAt != "" {
			recent = append(recent, card)
		}
	}
	sort.SliceStable(recent, func(i, j int) bool {
		if recent[i].LastActivityAt != recent[j].LastActivityAt {
			return recent[i].LastActivityAt > recent[j].LastActivityAt
		}
		return recent[i].ID < recent[j].ID
	})
	for index := 0; index < len(recent) && index < recentActivities; index++ {
		ids = append(ids, recent[index].ID)
	}
	return ids
}

// protoOwnedCard keeps only what the owner alone knows; shared fields come
// from the peer records.
func protoOwnedCard(card model.Card) *dieterv1.Card {
	full := protoCard(card)
	return &dieterv1.Card{
		Id: full.Id, OwnerDaemonId: full.OwnerDaemonId, CheckoutId: full.CheckoutId,
		InitialPrompt: full.InitialPrompt, Summary: full.Summary, Origin: full.Origin,
		ProviderOptions: full.ProviderOptions, ProviderAccountId: full.ProviderAccountId,
		WorkspaceMode: full.WorkspaceMode, WorkspaceBranch: full.WorkspaceBranch, WorkspaceBaseBranch: full.WorkspaceBaseBranch,
		WorkspaceBaseRemote: full.WorkspaceBaseRemote, RemotePublishMode: full.RemotePublishMode, VaultAccess: full.VaultAccess, MailAccess: full.MailAccess, CodeReview: full.CodeReview,
		Memory: full.Memory, MemoryRole: full.MemoryRole,
		Workspace: full.Workspace, PullRequest: full.PullRequest, TokenUsage: full.TokenUsage, UpdatedAt: full.UpdatedAt,
	}
}

// protoActivity is a preview of the latest turn, without payload bodies: of
// each message the tool calls in flight, its last parts and enough trailing
// text for a result preview (previewParts); pending tools the transcript
// already finished are left out, since their finished calls are; subagents
// without their output. The full transcript comes from WatchConversation.
func protoActivity(conversation model.Conversation, previews *payloadPreviewCache) *dieterv1.Conversation {
	value := protoConversation(conversation, previews)
	value.DraftAttachments = nil
	value.PresentedContent = nil
	value.Presentations = nil
	finished := map[string]bool{}
	for _, message := range value.Messages {
		for _, part := range message.Parts {
			if part.GetToolCallId() != "" && isToolPart(part) && toolFinished(part) {
				finished[part.GetToolCallId()] = true
			}
		}
		message.Parts = previewParts(message.Parts)
		for _, part := range message.Parts {
			stripPayload(part)
		}
	}
	for _, queued := range value.Queue {
		queued.Text = boundedText(queued.Text)
		for _, part := range queued.Parts {
			stripPayload(part)
		}
	}
	pending := value.PendingTools[:0]
	for _, tool := range value.PendingTools {
		if tool.GetToolCallId() != "" && finished[tool.GetToolCallId()] {
			continue
		}
		tool.InputJson = nil
		pending = append(pending, tool)
	}
	value.PendingTools = pending
	for _, agent := range value.Subagents {
		agent.RecentOutput = nil
		agent.Task = boundedPrefix(agent.Task, activityBriefBytes)
		agent.Assignment = boundedPrefix(agent.Assignment, activityBriefBytes)
		agent.Description = boundedPrefix(agent.Description, activityBriefBytes)
		agent.CurrentToolArgs = boundedPrefix(agent.CurrentToolArgs, activityBriefBytes)
	}
	plans := value.TaskPlans[:0]
	for _, plan := range value.TaskPlans {
		if plan.GetState() == "active" {
			plans = append(plans, plan)
		}
	}
	value.TaskPlans = plans
	for proto.Size(value) > activityBytes && len(value.Messages) > 1 {
		value.Messages = value.Messages[1:]
	}
	return value
}

// previewParts keeps, in order, every tool call still in flight, the last
// activityTailParts parts that are not step boundaries (with any after them)
// and trailing text parts until activityTextBytes of text.
func previewParts(parts []*dieterv1.MessagePart) []*dieterv1.MessagePart {
	keep := make([]bool, len(parts))
	tail, text := 0, 0
	for index := len(parts) - 1; index >= 0; index-- {
		part := parts[index]
		if tail < activityTailParts {
			keep[index] = true
			if part.GetType() != "step-start" {
				tail++
			}
		}
		if part.GetType() == "text" && text < activityTextBytes {
			keep[index] = true
			text += len(part.GetText())
		}
		if isToolPart(part) && !toolFinished(part) {
			keep[index] = true
		}
	}
	kept := make([]*dieterv1.MessagePart, 0, min(len(parts), activityTailParts+8))
	for index, part := range parts {
		if keep[index] {
			kept = append(kept, part)
		}
	}
	return kept
}

// isToolPart matches the clients' tool call parts.
func isToolPart(part *dieterv1.MessagePart) bool {
	kind := strings.ToLower(part.GetType())
	return kind == "tool" || kind == "tool_call" || kind == "dynamic-tool" || strings.HasPrefix(kind, "tool-")
}

// toolFinished is a tool call with a result, an error or a final state.
func toolFinished(part *dieterv1.MessagePart) bool {
	if part.GetHasOutput() || part.GetErrorText() != "" {
		return true
	}
	switch strings.ToLower(part.GetState()) {
	case "output-available", "output-error", "output-denied", "completed", "success", "done", "error", "failed", "denied":
		return true
	}
	return false
}

func stripPayload(part *dieterv1.MessagePart) {
	part.InputJson, part.OutputJson, part.Data, part.DataJson = nil, nil, nil, nil
	part.Url = ""
	part.Text = boundedText(part.Text)
}

func boundedText(text string) string {
	return boundedPrefix(text, activityTextBytes)
}

// boundedPrefix cuts text to at most limit bytes on a rune boundary.
func boundedPrefix(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

func (s *Server) peerSyncStatus() (*dieterv1.PeerSyncStatus, error) {
	status := &dieterv1.PeerSyncStatus{}
	identity, err := s.store.Replica.PeerIdentity()
	if errors.Is(err, os.ErrNotExist) {
		return status, nil
	}
	if err != nil {
		return nil, err
	}
	diagnostics, err := s.store.Replica.PeerSyncDiagnostics(identity.Account)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for _, value := range diagnostics {
		if value.IsCurrentIssue(now) {
			status.Issues = append(status.Issues, protoPeerDiagnostic(value))
		}
	}
	return status, nil
}

func protoFolderHead(head hostfolders.Head) *dieterv1.FolderHead {
	return &dieterv1.FolderHead{
		FolderId: head.FolderID, IndexId: head.IndexID, Sequence: head.Sequence, State: protoFolderState(head.State), StateDetail: head.Detail,
		NeedFiles: head.NeedFiles, NeedBytes: head.NeedBytes, Conflicts: int32(head.Conflicts), LastSyncAt: folderTime(head.LastSyncAt),
	}
}
