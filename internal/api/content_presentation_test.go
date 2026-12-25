package api

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect"
	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/store/kanban"
	"github.com/dbpprt/dieter/internal/testkit"
	"google.golang.org/protobuf/proto"
)

func TestConnectContentPresentationSnapshotAndDelta(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), testkit.Budget(30*time.Second))
	defer cancel()
	data := testkit.Store(t)
	project, err := data.Kanban.CreateProject(kanban.CreateProjectInput{Path: testkit.CheckoutDir(t), Name: "Presentation"})
	if err != nil {
		t.Fatal(err)
	}
	card, err := data.Kanban.CreateChat(kanban.CreateCardInput{Project: project.ID, Title: "Present", WorkspaceMode: "project"})
	if err != nil {
		t.Fatal(err)
	}
	client, _ := newConnectTestClient(t, data, newFakeRunner())
	before, err := client.GetConversation(ctx, &dieterv1.GetConversationRequest{CardId: card.ID})
	if err != nil {
		t.Fatal(err)
	}
	shown, err := client.PresentConversationContent(ctx, &dieterv1.PresentConversationContentRequest{CardId: card.ID, Path: "README.md", Title: "Read me"})
	if err != nil || shown.GetId() == "" {
		t.Fatalf("shown=%v err=%v", shown, err)
	}
	seq := before.GetConversation().GetLastSeq()
	update, err := client.PollConversation(ctx, &dieterv1.PollConversationRequest{CardId: card.ID, AfterSeq: &seq})
	if err != nil {
		t.Fatal(err)
	}
	if update.GetSnapshot() != nil || update.GetPresentedContent().GetId() != shown.GetId() || len(update.GetPresentations()) != 1 || len(update.GetChangedMessages()) != 0 || update.GetLastSeq() <= seq {
		t.Fatalf("presentation delta=%v", update)
	}
	stream, err := client.WatchConversation(ctx, &dieterv1.WatchConversationRequest{CardId: card.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if !stream.Receive() || stream.Msg().GetSnapshot().GetConversation().GetPresentedContent().GetId() != shown.Id {
		t.Fatalf("presentation not in reconnect snapshot: %v", stream.Err())
	}
	_, err = client.PresentConversationContent(ctx, &dieterv1.PresentConversationContentRequest{CardId: card.ID, Url: "javascript:bad"})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("invalid URL code: %v", err)
	}
}

func TestReadPresentedVersion(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), testkit.Budget(30*time.Second))
	defer cancel()
	data := testkit.Store(t)
	project, err := data.Kanban.CreateProject(kanban.CreateProjectInput{Path: testkit.CheckoutDir(t), Name: "Presentation"})
	if err != nil {
		t.Fatal(err)
	}
	cards := make([]model.Card, 2)
	for index := range cards {
		if cards[index], err = data.Kanban.CreateChat(kanban.CreateCardInput{Project: project.ID, Title: "Present", WorkspaceMode: "project"}); err != nil {
			t.Fatal(err)
		}
	}
	card, other := cards[0], cards[1]
	client, _ := newConnectTestClient(t, data, newFakeRunner())
	file := filepath.Join(project.Path, "report.md")
	present := func(content string) *dieterv1.ContentPresentation {
		t.Helper()
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		shown, err := client.PresentConversationContent(ctx, &dieterv1.PresentConversationContentRequest{CardId: card.ID, Path: "report.md"})
		if err != nil {
			t.Fatal(err)
		}
		return shown
	}
	first, second := present("# One\n"), present("# Two\n")
	conversation, err := client.GetConversation(ctx, &dieterv1.GetConversationRequest{CardId: card.ID})
	if err != nil {
		t.Fatal(err)
	}
	if history := conversation.GetConversation().GetPresentations(); len(history) != 2 || !proto.Equal(history[0], first) || !proto.Equal(history[1], second) {
		t.Fatalf("history=%v", history)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	version, err := client.ReadFile(ctx, &dieterv1.ReadFileRequest{CardId: card.ID, Path: "report.md", PresentationId: first.GetId()})
	if err != nil || version.GetContent() != "# One\n" || version.GetRevision() != first.GetRevision() || version.GetSize() != first.GetSize() || version.GetMimeType() != first.GetMimeType() {
		t.Fatalf("version=%v err=%v", version, err)
	}
	for name, test := range map[string]struct {
		request *dieterv1.ReadFileRequest
		code    connect.Code
	}{
		"another conversation": {&dieterv1.ReadFileRequest{CardId: other.ID, Path: "report.md", PresentationId: first.GetId()}, connect.CodeNotFound},
		"another path":         {&dieterv1.ReadFileRequest{CardId: card.ID, Path: "README.md", PresentationId: first.GetId()}, connect.CodeInvalidArgument},
		"outside":              {&dieterv1.ReadFileRequest{CardId: card.ID, Path: "../report.md", PresentationId: first.GetId()}, connect.CodeInvalidArgument},
		"unknown":              {&dieterv1.ReadFileRequest{CardId: card.ID, Path: "report.md", PresentationId: "presentation_missing"}, connect.CodeNotFound},
		"without its card":     {&dieterv1.ReadFileRequest{ProjectId: project.ID, Path: "report.md", PresentationId: first.GetId()}, connect.CodeInvalidArgument},
	} {
		if _, err := client.ReadFile(ctx, test.request); connect.CodeOf(err) != test.code {
			t.Errorf("%s: %v", name, err)
		}
	}
}
