package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	gatewayv1 "github.com/dbpprt/dieter/internal/gen/dieter/gateway/v1"
	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"github.com/dbpprt/dieter/internal/inbox"
	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/store"
	"github.com/dbpprt/dieter/internal/store/kanban"
	"github.com/dbpprt/dieter/internal/testkit"
	"github.com/dbpprt/dieter/internal/transport/dieterclient"
)

// inboxChat creates a chat whose agent answered with parts and is now in
// runtime.
func inboxChat(t *testing.T, data *store.Store, project, title, runtime string, parts ...model.UIMessagePart) model.Card {
	t.Helper()
	chat, err := data.Kanban.CreateChat(kanban.CreateCardInput{Project: project, Title: title, Prompt: "p", Provider: "mock", Model: "mock", WorkspaceMode: model.WorkspaceModeProject})
	if err == nil && len(parts) > 0 {
		_, err = data.Conversations.InitializeFork(chat.ID, []model.UIMessage{
			{ID: "u", Role: "user", Parts: []model.UIMessagePart{{Type: "text", Text: "p"}}}, {ID: "a", Role: "assistant", Parts: parts},
		})
		if err == nil {
			_, _, err = data.Conversations.Append(chat.ID, "ui-chunk", "turn", "a", map[string]string{"type": "finish", "messageId": "a"})
		}
	}
	if err == nil {
		chat, err = data.Kanban.UpdateCardCache(chat.ID, kanban.CardCacheInput{Runtime: runtime})
	}
	if err != nil {
		t.Fatal(err)
	}
	return chat
}

// A daemon that never enrolled is the whole account: nothing is missing, so
// the Inbox warns about nothing. Reading an empty one creates nothing either.
func TestInboxOfAMachineThatNeverEnrolled(t *testing.T) {
	t.Parallel()
	client, output, data := daemonCLIWithRunner(t, &testkit.FakeRunner{})
	before, err := data.MetadataRevision()
	if err != nil {
		t.Fatal(err)
	}
	if empty := runDaemonCLI(t, client, output, "inbox"); empty != "All caught up (as seen by this machine)\n" {
		t.Fatalf("empty Inbox: %q", empty)
	}
	if after, err := data.MetadataRevision(); err != nil || after != before {
		t.Fatalf("reading an empty Inbox changed the store: %v -> %v (%v)", before, after, err)
	}
	if _, err := os.Stat(filepath.Join(data.Root, "peers")); !os.IsNotExist(err) {
		t.Fatalf("reading an empty Inbox created a replica: %v", err)
	}

	project, err := data.Kanban.CreateProject(kanban.CreateProjectInput{Path: testkit.CheckoutDir(t), Name: "Notes"})
	if err != nil {
		t.Fatal(err)
	}
	inboxChat(t, data, project.ID, "A\nquestion", "failed")
	var page inboxPage
	if err := json.Unmarshal([]byte(runDaemonCLI(t, client, output, "inbox", "--format", "json")), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Headline != "1 needs you" || page.Incomplete || len(page.Warnings) != 0 {
		t.Fatalf("page: %+v", page)
	}
	if item := page.Items[0]; item.Title != "A question" || !item.Chat || item.State != "failed" || item.Machine != "this machine" || item.Stale != "" {
		t.Fatalf("row: %+v", item)
	}
	for _, args := range [][]string{{"--limit", "0"}, {"--limit", "101"}, {"--format", "xml"}, {"--status", "todo"}, {"--project", "none"}, {"--runs-on", "none"}, {"--cursor", "x"}, {"extra"}, {"show"}, {"show", "none"}} {
		output.Reset()
		if err := client.Run(append([]string{"inbox"}, args...)); err == nil {
			t.Fatalf("inbox %v was accepted", args)
		}
	}
}

func TestInboxShowReadsTheFinalTextAndLeavesItUnread(t *testing.T) {
	t.Parallel()
	client, output, data := daemonCLIWithRunner(t, &testkit.FakeRunner{})
	project, err := data.Kanban.CreateProject(kanban.CreateProjectInput{Path: testkit.CheckoutDir(t), Name: "Notes"})
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("ä", inboxReplyBytes)
	chat := inboxChat(t, data, project.ID, "Question", "idle",
		model.UIMessagePart{Type: "text", Text: "Let me look."},
		model.UIMessagePart{Type: "tool-Bash", State: "output-available", Output: json.RawMessage(`"TOOL-OUTPUT"`)},
		model.UIMessagePart{Type: "text", Text: "Done.\x1b[2J"}, model.UIMessagePart{Type: "text", Text: long})
	show := func(args ...string) string {
		t.Helper()
		return runDaemonCLI(t, client, output, append([]string{"inbox", "show", chat.ID}, args...)...)
	}
	text := show()
	for _, want := range []string{"Question\nunread · now · this machine · Notes\n", "\nDone.[2J\n\nää", "Cut after 7999 of 16011 bytes; --full prints all.", "dieter card send " + chat.ID, fmt.Sprintf("card read --response-seq %d %s", chat.ResponseSeq, chat.ID)} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q: %.400s", want, text)
		}
	}
	for _, never := range []string{"Let me look", "TOOL-OUTPUT", "\x1b"} {
		if strings.Contains(text, never) {
			t.Errorf("text shows %q", never)
		}
	}
	var detail inboxDetail
	if err := json.Unmarshal([]byte(show("--full", "--format", "json")), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Reply == nil || detail.Reply.Truncated || !strings.HasSuffix(detail.Reply.Text, long) || detail.ResponseSeq != chat.ResponseSeq || detail.Failure != "" {
		t.Fatalf("detail: %+v", detail)
	}

	// A delegated agent reports back: the turn goes on in the same message.
	if _, err := data.Kanban.UpdateCardCache(chat.ID, kanban.CardCacheInput{Runtime: "running"}); err != nil {
		t.Fatal(err)
	}
	if text = show(); !strings.Contains(text, "The reply, which the agent did not finish or still adds to:\n\nDone.") || strings.Contains(text, "Mark read") {
		t.Fatalf("continued reply: %.400s", text)
	}

	// A newer failed turn: the reason, then the reply that still stands.
	if _, _, err := data.Conversations.Append(chat.ID, "user-message", "turn-2", "u2", model.UIMessage{ID: "u2", Role: "user", Parts: []model.UIMessagePart{{Type: "text", Text: "And now?"}}}); err != nil {
		t.Fatal(err)
	}
	if text = show(); !strings.Contains(text, "The reply before that turn:\n\nDone.") {
		t.Fatalf("a newer turn without an answer: %.400s", text)
	}
	for _, event := range []map[string]string{{"type": "start", "messageId": "b"}, {"type": "error", "errorText": "rate limit reached"}} {
		if _, _, err := data.Conversations.Append(chat.ID, "ui-chunk", "turn-2", "b", event); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := data.Kanban.UpdateCardCache(chat.ID, kanban.CardCacheInput{Runtime: "failed"}); err != nil {
		t.Fatal(err)
	}
	if text = show(); !strings.Contains(text, "The last turn failed: rate limit reached\n\nThe reply before that turn:\n\nDone.") {
		t.Fatalf("failed turn: %.400s", text)
	}
	if card, err := data.Kanban.ResolveCard(chat.ID); err != nil || card.SeenResponseSeq != 0 || card.ResponseSeq != chat.ResponseSeq {
		t.Fatalf("showing the reply marked it read: %+v %v", card, err)
	}
	// The reason and the reply stay reachable after more failed turns and a
	// review the user asked for.
	for index := range 40 {
		id := fmt.Sprintf("m_%d", index)
		for _, event := range []map[string]string{{"type": "start", "messageId": id}, {"type": "error", "errorText": "still limited"}} {
			if _, _, err := data.Conversations.Append(chat.ID, "ui-chunk", "turn-"+id, id, event); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := data.Conversations.AppendCodeReview(chat.ID, "turn-review", "", model.CodeReview{ID: "rev_1"}); err != nil {
		t.Fatal(err)
	}
	if text = show(); !strings.Contains(text, "The last turn failed: still limited\n\nThe reply before that turn:\n\nDone.") {
		t.Fatalf("after more failed turns: %.400s", text)
	}

	// A first turn that broke off left text, but no reply.
	broken := inboxChat(t, data, project.ID, "Broken", "running")
	for _, event := range []map[string]string{{"type": "start", "messageId": "c"}, {"type": "text-start", "id": "t"}, {"type": "text-delta", "id": "t", "delta": "I will first"}, {"type": "error", "errorText": "connection lost"}} {
		if _, _, err := data.Conversations.Append(broken.ID, "ui-chunk", "turn", "c", event); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := data.Kanban.UpdateCardCache(broken.ID, kanban.CardCacheInput{Runtime: "failed"}); err != nil {
		t.Fatal(err)
	}
	if text := runDaemonCLI(t, client, output, "inbox", "show", broken.ID); !strings.Contains(text, "The last turn failed: connection lost\n\nNo finished reply yet.\n") || strings.Contains(text, "I will first") || strings.Contains(text, "Mark read") {
		t.Fatalf("broken first turn: %s", text)
	}
	if waiting := inboxChat(t, data, project.ID, "Nothing yet", "running"); !strings.Contains(runDaemonCLI(t, client, output, "inbox", "show", waiting.ID), "No finished reply yet.") {
		t.Fatalf("running without a reply: %s", output)
	}
}

func TestInboxFinalText(t *testing.T) {
	t.Parallel()
	text := func(value string) *dieterv1.MessagePart { return &dieterv1.MessagePart{Type: "text", Text: value} }
	tool, thought := &dieterv1.MessagePart{Type: "dynamic-tool"}, &dieterv1.MessagePart{Type: "reasoning", Text: "hm"}
	for want, parts := range map[string][]*dieterv1.MessagePart{
		"":        {thought, tool},
		"a\n\nb":  {text("a"), thought, text("b\n")},
		"after":   {text("before"), tool, text("after")},
		"before":  {text("before"), tool, text(" ")},
		"partial": {text("partial"), {Type: "text", Text: "it broke", State: "error"}},
	} {
		if got := finalText(&dieterv1.UiMessage{Parts: parts}); got != want {
			t.Errorf("final text %q, want %q", got, want)
		}
	}
}

func TestInboxMachinesSayWhyTheirRowsMayBeOld(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const compatible, outdated = gatewayv1.CompatibilityStatus_COMPATIBILITY_STATUS_COMPATIBLE, gatewayv1.CompatibilityStatus_COMPATIBILITY_STATUS_UPDATE_REQUIRED
	ago := func(age time.Duration) string { return now.Add(-age).UTC().Format(time.RFC3339Nano) }
	source := &inboxSource{}
	source.self, source.now, source.directory = inboxMachine{ID: "self", Name: "Self"}, now, []*gatewayv1.Daemon{}
	source.observe(&dieterv1.PeerStoreStatus{Peers: []*dieterv1.PeerSyncDiagnostic{
		{PeerId: "fresh", Direction: "complete", LastSuccessAt: ago(time.Minute)},
		{PeerId: "quiet", Direction: "complete", LastSuccessAt: ago(time.Hour)},
		{PeerId: "unreachable", Direction: "connect", FailureCode: "Unavailable", LastAttemptAt: ago(time.Second)},
		{PeerId: "behind", Direction: "catchup", LastAttemptAt: ago(time.Second), LastSuccessAt: ago(time.Hour)},
		{PeerId: "blocked", Direction: "pull", RecordId: "c_1.summary", LastAttemptAt: ago(time.Second), LastSuccessAt: ago(time.Second)},
		// It refuses a field it does not know, after giving us all it has.
		{PeerId: "refusing", Direction: "push", RecordId: "p_1.memoryEnabled", LastAttemptAt: ago(time.Second), LastSuccessAt: ago(time.Hour)},
		{PeerId: "off", Direction: "complete", LastSuccessAt: ago(time.Minute)},
	}})
	want := map[string]string{
		"self": "", "fresh": "", "quiet": "not responding", "unreachable": "not responding", "behind": "catching up", "blocked": "sync blocked",
		"refusing": "", "new": "not synced", "off": "offline", "old": "needs update", "retired": "needs update",
	}
	for id := range want {
		daemon := &gatewayv1.Daemon{Id: id, Online: id != "off" && id != "retired", Compatibility: compatible}
		if id == "old" || id == "retired" {
			daemon.Compatibility = outdated
		}
		source.directory = append(source.directory, daemon)
	}
	for id, stale := range want {
		if got := source.machine(id).Stale; got != stale {
			t.Errorf("%s is %q, want %q", id, got, stale)
		}
	}

	// Machines without a row still count: their conversations are what may be
	// missing. One that is switched off has no news, outdated or not.
	page, err := source.page(nil, "", 50)
	if err != nil || !page.Incomplete || len(page.StaleMachines) != 8 || len(page.Warnings) != 6 {
		t.Fatalf("page: %+v %v", page, err)
	}
	if got := source.machine("revoked").Stale; got != "removed" {
		t.Errorf("a machine that left the account is %q", got)
	}
	source.directory = slices.DeleteFunc(source.directory, func(daemon *gatewayv1.Daemon) bool { return want[daemon.GetId()] != "" && daemon.GetOnline() })
	for index := range 30 {
		source.directory = append(source.directory, &gatewayv1.Daemon{Id: fmt.Sprintf("off_%d", index), Compatibility: compatible})
	}
	if page, _ = source.page(nil, "", 50); page.Incomplete || len(page.StaleMachines) != inboxStaleMachines {
		t.Fatalf("only machines that are switched off: %+v", page)
	}
	source.observe(&dieterv1.PeerStoreStatus{Held: []*dieterv1.HeldPeerRecord{{Kind: "checkout"}, {Kind: "kv.navigation"}, {Kind: "schedule"}}})
	source.directory = source.directory[:0]
	if page, _ = source.page(nil, "", 50); !page.Incomplete || !strings.HasPrefix(page.Warnings[0], "2 shared records") {
		t.Fatalf("held records: %+v", page)
	}

	// Without sync times or the gateway no machine is accused, but the page
	// says that it cannot know.
	source.held, source.peers, source.directory = 0, nil, []*gatewayv1.Daemon{{Id: "quiet", Online: true, Compatibility: compatible}}
	if page, _ = source.page(nil, "", 50); len(page.StaleMachines) != 0 || len(page.Warnings) != 1 || !page.Incomplete {
		t.Fatalf("unknown sync times: %+v", page)
	}
	source.directory = nil
	if page, _ = source.page(nil, "", 50); len(page.Warnings) != 1 || !strings.Contains(page.Warnings[0], "gateway does not answer") {
		t.Fatalf("no gateway: %+v", page)
	}
	source.state = &dieterv1.State{Cards: []*dieterv1.Card{{Id: "c_1", OwnerDaemonId: "d_1"}}}
	if id, err := source.machineID("d_1"); err != nil || id != "d_1" {
		t.Fatalf("an owner ID needs the gateway: %q %v", id, err)
	}
	if _, err := source.machineID("desktop"); err == nil {
		t.Fatal("a name that cannot be looked up matched nothing without saying so")
	}
}

// A page always fits a connector's reply, however long and hostile the titles
// are, and its cursor continues after the last row it holds.
func TestInboxPagesFitAConnectorReply(t *testing.T) {
	t.Parallel()
	source := &inboxSource{state: &dieterv1.State{Projects: []*dieterv1.Project{{Id: "p", Name: "a\tb\n\u202eunread  now"}}}}
	source.self, source.now = inboxMachine{ID: "self", Name: "Self"}, time.Now()
	source.peers = map[string]*dieterv1.PeerSyncDiagnostic{}
	for index := range 60 {
		source.directory = append(source.directory, &gatewayv1.Daemon{Id: fmt.Sprintf("d_%02d", index), Online: true, Name: strings.Repeat("<", 80)})
	}
	for index := range 100 {
		source.state.Chats = append(source.state.Chats, &dieterv1.Card{Id: fmt.Sprintf("c_%03d", index), ProjectId: "p", Scope: "chat", Lane: "to\ndo\x1b", Runtime: "failed", Title: "\x1b[31m\u009b" + strings.Repeat("<", 30_000)})
	}
	rows := inbox.Build(source.state, source.settings).Rows
	var seen []string
	pages := 0
	for cursor := ""; pages == 0 || cursor != ""; pages++ {
		page, err := source.page(rows, cursor, 100)
		if err != nil {
			t.Fatal(err)
		}
		var output strings.Builder
		page.Headline, page.Counts = inbox.Count(rows).Headline(), inbox.Count(rows)
		if err := jsonOut(&output, page); err != nil || output.Len() > inboxPageBytes || len(page.Items) == 0 || len(page.StaleMachines) != inboxStaleMachines {
			t.Fatalf("page of %d rows and %d bytes: %v", len(page.Items), output.Len(), err)
		}
		for _, item := range page.Items {
			seen = append(seen, item.ID)
			if item.Project != "a b unread now" || item.Lane != "to do" || strings.ContainsAny(item.Title, "\x1b\u009b") || len([]rune(item.Title)) != displayNameRunes {
				t.Fatalf("row: %+v", item)
			}
		}
		cursor = page.Next
	}
	if pages < 2 || len(seen) != 100 || len(slices.Compact(seen)) != 100 {
		t.Fatalf("%d pages, %d rows", pages, len(seen))
	}
}

// This machine's own daemon may hold more than a remote route carries.
func TestInboxOfALargeLocalWorkspace(t *testing.T) {
	t.Parallel()
	client, output, data := daemonCLIWithRunner(t, &testkit.FakeRunner{})
	project, err := data.Kanban.CreateProject(kanban.CreateProjectInput{Path: testkit.CheckoutDir(t), Name: "Notes"})
	if err != nil {
		t.Fatal(err)
	}
	prompt := strings.Repeat("p", 1<<20)
	var last model.Card
	for range 17 {
		if last, err = data.Kanban.CreateChat(kanban.CreateCardInput{Project: project.ID, Title: "Large", Prompt: prompt, Provider: "mock", Model: "mock", WorkspaceMode: model.WorkspaceModeProject}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := data.Kanban.UpdateCardCache(last.ID, kanban.CardCacheInput{Runtime: "failed"}); err != nil {
		t.Fatal(err)
	}
	if ids := runDaemonCLI(t, client, output, "inbox", "--format", "ids"); ids != last.ID+"\n" {
		t.Fatalf("ids=%q", ids)
	}
}

// inboxReads is a daemon whose workspace does not fit one message and whose
// account changes between any two reads.
type inboxReads struct {
	dieterclient.Client
	settings int
}

func (*inboxReads) GetState(_ context.Context, request *dieterv1.GetStateRequest, _ ...grpc.CallOption) (*dieterv1.State, error) {
	if request.GetAllProjects() {
		return nil, status.Error(codes.ResourceExhausted, "received message larger than max")
	}
	id := request.GetProjectId()
	if id == "" {
		id = "p_1"
	}
	project := &dieterv1.Project{Id: id}
	return &dieterv1.State{
		Projects: []*dieterv1.Project{{Id: "p_1"}, {Id: "p_2"}, {Id: "p_3"}}, Project: project,
		Boards: []*dieterv1.Board{{Id: "b" + id}}, Cards: []*dieterv1.Card{{Id: "c" + id}}, Chats: []*dieterv1.Card{{Id: "h" + id}},
	}, nil
}

func (r *inboxReads) ListKV(_ context.Context, request *dieterv1.KVListRequest, _ ...grpc.CallOption) (*dieterv1.KVPage, error) {
	if request.GetSnapshot() != nil {
		return nil, status.Error(codes.Aborted, "peer store revision conflict")
	}
	r.settings++
	page := &dieterv1.KVPage{Cursor: &dieterv1.KVCursor{Sequence: uint64(r.settings)}}
	page.Entries = []*dieterv1.KVEntry{{Key: fmt.Sprintf("inbox-pin.c_%d.pinned", r.settings), ValueJson: []byte("true")}}
	if r.settings < 3 {
		page.NextKey = fmt.Sprintf("kv.navigation/%d", r.settings)
	}
	return page, nil
}

func TestInboxReadsLargeAndBusyAccounts(t *testing.T) {
	t.Parallel()
	reads := &inboxReads{}
	state, err := readInboxState(t.Context(), reads)
	if err != nil || len(state.GetProjects()) != 3 || len(state.GetBoards()) != 3 || len(state.GetCards()) != 3 || len(state.GetChats()) != 3 {
		t.Fatalf("large workspace: %v %v", state, err)
	}
	settings, err := readInboxSettings(t.Context(), reads)
	if err != nil || len(settings.Pins) != 3 {
		t.Fatalf("settings of a busy account: %+v %v", settings, err)
	}
}
