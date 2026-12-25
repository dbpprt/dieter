//go:build e2e

package cli

import (
	"bytes"
	"strconv"
	"testing"

	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/platform/fsx"
	"github.com/dbpprt/dieter/internal/store"
	"github.com/dbpprt/dieter/internal/store/kanban"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestDaemonCLIContentPresentation(t *testing.T) {
	t.Parallel()
	client, output, data := daemonCLIForTest(t)
	project, err := data.Kanban.CreateProject(kanban.CreateProjectInput{Path: initTestRepository(t, "presentation"), Name: "Presentation"})
	if err != nil {
		t.Fatal(err)
	}
	assertContentPresentationCLI(t, client, output, data, project.ID)
}

// The same assertions run against loopback, verified direct TLS, and relay.
func assertContentPresentationCLI(t *testing.T, client *CLI, output *bytes.Buffer, data *store.Store, projectID string) {
	t.Helper()
	board, err := data.Kanban.CreateBoard(kanban.CreateBoardInput{Project: projectID, Name: "Present", Workflow: "review"})
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"card", "chat"} {
		input := kanban.CreateCardInput{Project: projectID, Board: board.ID, Title: "Present", WorkspaceMode: model.WorkspaceModeProject}
		var card model.Card
		if scope == "chat" {
			card, err = data.Kanban.CreateChat(input)
		} else {
			card, err = data.Kanban.CreateCard(input)
		}
		if err != nil {
			t.Fatal(err)
		}
		var connections dieterv1.MCPConnections
		if err := protojson.Unmarshal([]byte(runDaemonCLI(t, client, output, scope, "mcp", card.ID)), &connections); err != nil || len(connections.Connections) != 0 {
			t.Fatal("unexpected MCP connections on fixture runner")
		}
		raw := runDaemonCLI(t, client, output, scope, "present", card.ID, "--path", "README.md", "--line", "2", "--title", "Deliverable")
		var file dieterv1.ContentPresentation
		if err := protojson.Unmarshal([]byte(raw), &file); err != nil {
			t.Fatal(err)
		}
		if file.GetId() == "" || file.GetPath() != "README.md" || file.GetLine() != 2 || file.GetTitle() != "Deliverable" || file.GetVersion() != 1 {
			t.Fatalf("presentation: %s", raw)
		}
		conversation, err := data.Conversations.Get(card.ID)
		if err != nil || conversation.PresentedContent == nil || conversation.PresentedContent.ID != file.Id || len(conversation.Messages) != 0 || conversation.Status != "idle" {
			t.Fatalf("presentation changed conversation: %#v %v", conversation, err)
		}
		shown := runDaemonCLI(t, client, output, "file", "read", "--card", card.ID, "--presentation", file.GetId(), "README.md")
		if fsx.Revision([]byte(shown)) != file.GetRevision() {
			t.Fatalf("presented version: %q", shown)
		}
		raw = runDaemonCLI(t, client, output, scope, "present", "--url", "https://example.test/results", card.ID)
		var browser dieterv1.ContentPresentation
		if err := protojson.Unmarshal([]byte(raw), &browser); err != nil {
			t.Fatal(err)
		}
		if browser.GetId() == file.GetId() || browser.GetUrl() != "https://example.test/results" {
			t.Fatalf("browser presentation: %s", raw)
		}
		raw = runDaemonCLI(t, client, output, scope, "poll", card.ID)
		var update dieterv1.ConversationUpdate
		if err := protojson.Unmarshal([]byte(raw), &update); err != nil {
			t.Fatal(err)
		}
		if update.GetSnapshot().GetConversation().GetPresentedContent().GetId() != browser.GetId() {
			t.Fatalf("poll lost presentation: %s", raw)
		}
		seq := update.GetSnapshot().GetConversation().GetLastSeq()
		if seq <= 0 {
			t.Fatal("presentation must establish a resumable cursor")
		}
		runDaemonCLI(t, client, output, scope, "rename", card.ID, "--title", "Fresh metadata on resume")
		raw = runDaemonCLI(t, client, output, scope, "watch", "--after-seq", strconv.FormatInt(seq, 10), "--count", "1", card.ID)
		var resumed dieterv1.ConversationUpdate
		if err := protojson.Unmarshal([]byte(raw), &resumed); err != nil {
			t.Fatal(err)
		}
		if resumed.GetSnapshot() != nil || len(resumed.GetChangedMessages()) != 0 || resumed.GetLastSeq() != seq ||
			resumed.GetPresentedContent().GetId() != browser.GetId() || resumed.GetDetail().GetCard().GetTitle() != "Fresh metadata on resume" {
			t.Fatalf("resume did not acknowledge fresh metadata without replay: %s", raw)
		}
		output.Reset()
		if err := client.Run([]string{scope, "present", "--path", "../outside.md", card.ID}); err == nil {
			t.Fatal("accepted an outside-workspace path")
		}
		unchanged, err := data.Conversations.Get(card.ID)
		if err != nil || unchanged.PresentedContent.ID != browser.Id {
			t.Fatalf("invalid presentation replaced latest: %#v %v", unchanged, err)
		}
	}
}
