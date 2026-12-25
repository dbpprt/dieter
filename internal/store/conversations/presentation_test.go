package conversations_test

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/platform/fault"
	"github.com/dbpprt/dieter/internal/platform/fsx"
	"github.com/dbpprt/dieter/internal/store"
	"github.com/dbpprt/dieter/internal/store/conversations"
	"github.com/dbpprt/dieter/internal/store/kanban"
	"github.com/dbpprt/dieter/internal/testkit"
)

func TestPresentationReplaysLatestWithStableID(t *testing.T) {
	t.Parallel()
	data, project, board := testkit.BoardStore(t, model.WorkflowReview)
	card, err := data.Kanban.CreateCard(kanban.CreateCardInput{Project: project.ID, Board: board.ID, Title: "Present"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := data.Conversations.PresentContent(card.ID, "turn-1", model.ContentPresentation{Path: "first.md"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	latest, err := data.Conversations.PresentContent(card.ID, "turn-2", model.ContentPresentation{URL: "https://example.test", Title: "Result"}, nil)
	if err != nil || first.ID == latest.ID {
		t.Fatalf("IDs first=%q latest=%q err=%v", first.ID, latest.ID, err)
	}
	if err := os.Remove(filepath.Join(data.Conversations.Path(card.ID), "snapshot.json")); err != nil {
		t.Fatal(err)
	}
	conversation, err := store.New(data.Root).Conversations.Get(card.ID)
	if err != nil || conversation.PresentedContent == nil || *conversation.PresentedContent != latest || conversation.LastSeq != 2 || len(conversation.Messages) != 0 || conversation.Status != "idle" {
		t.Fatalf("replay=%#v err=%v", conversation, err)
	}
	if !slices.Equal(conversation.Presentations, []model.ContentPresentation{first, latest}) {
		t.Fatalf("history=%#v", conversation.Presentations)
	}
}

func TestPresentedVersionsStayReadable(t *testing.T) {
	t.Parallel()
	data, project, board := testkit.BoardStore(t, model.WorkflowReview)
	card, err := data.Kanban.CreateCard(kanban.CreateCardInput{Project: project.ID, Board: board.ID, Title: "Present"})
	if err != nil {
		t.Fatal(err)
	}
	present := func(messageID, content string) model.ContentPresentation {
		t.Helper()
		value, err := data.Conversations.PresentContent(card.ID, "", model.ContentPresentation{
			Path: "report.md", MessageID: messageID, Revision: fsx.Revision([]byte(content)), Size: int64(len(content)), MimeType: "text/markdown",
		}, []byte(content))
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	first := present("", "# One\n")
	if _, _, err := data.Conversations.Append(card.ID, "user-message", "", "message-1", model.UIMessage{ID: "message-1", Role: "user", Parts: []model.UIMessagePart{{Type: "text", Text: "Again"}}}); err != nil {
		t.Fatal(err)
	}
	second, reply := present("", "# Two\n"), present("reply-1", "# Three\n")
	if first.MessageID != "" || second.MessageID != "message-1" || reply.MessageID != "reply-1" || first.CreatedAt == "" {
		t.Fatalf("anchors first=%#v second=%#v reply=%#v", first, second, reply)
	}
	for value, want := range map[model.ContentPresentation]string{first: "# One\n", second: "# Two\n", reply: "# Three\n"} {
		found, content, err := data.Conversations.PresentedFile(card.ID, value.ID)
		if err != nil || found != value || string(content) != want {
			t.Fatalf("version=%#v content=%q err=%v", found, content, err)
		}
	}
	other, err := data.Kanban.CreateCard(kanban.CreateCardInput{Project: project.ID, Board: board.ID, Title: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := data.Conversations.PresentedFile(other.ID, first.ID); !notFound(err) {
		t.Fatalf("another conversation read the version: %v", err)
	}
	directory := filepath.Join(data.Conversations.Path(card.ID), "presented")
	if err := os.Remove(filepath.Join(directory, first.Revision)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := data.Conversations.PresentedFile(card.ID, first.ID); !notFound(err) {
		t.Fatalf("removed version: %v", err)
	}
	// Sizes in the history bound the copies: the oldest go first.
	const huge = 40 << 20
	for _, name := range []string{"a", "b"} {
		if _, err := data.Conversations.PresentContent(card.ID, "", model.ContentPresentation{Path: name, Revision: fsx.Revision([]byte(name)), Size: huge}, []byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 1 || entries[0].Name() != fsx.Revision([]byte("b")) {
		t.Fatalf("kept=%v err=%v", entries, err)
	}
}

func TestOverlappingPresentationsKeepEveryCopy(t *testing.T) {
	t.Parallel()
	data, project, board := testkit.BoardStore(t, model.WorkflowReview)
	card, err := data.Kanban.CreateCard(kanban.CreateCardInput{Project: project.ID, Board: board.ID, Title: "Present"})
	if err != nil {
		t.Fatal(err)
	}
	var wait sync.WaitGroup
	for index := range 24 {
		wait.Go(func() {
			content := []byte("content " + strconv.Itoa(index))
			shown, err := data.Conversations.PresentContent(card.ID, "", model.ContentPresentation{
				Path: strconv.Itoa(index) + ".md", Revision: fsx.Revision(content), Size: int64(len(content)),
			}, content)
			if err != nil {
				t.Error(err)
				return
			}
			if _, _, err := data.Conversations.PresentedFile(card.ID, shown.ID); err != nil {
				t.Errorf("%s: %v", shown.Path, err)
			}
		})
	}
	wait.Wait()
	conversation, err := data.Conversations.Get(card.ID)
	if err != nil || len(conversation.Presentations) != 24 {
		t.Fatalf("history=%d err=%v", len(conversation.Presentations), err)
	}
	for _, shown := range conversation.Presentations {
		if _, _, err := data.Conversations.PresentedFile(card.ID, shown.ID); err != nil {
			t.Errorf("%s was pruned: %v", shown.Path, err)
		}
	}
}

func notFound(err error) bool {
	kind, ok := fault.KindOf(err)
	return ok && kind == fault.NotFound
}

func TestPresentationHistoryIsBounded(t *testing.T) {
	t.Parallel()
	conversation := model.Conversation{}
	for index := range 130 {
		conversations.ReducePresentation(&conversation, model.ContentPresentation{ID: strconv.Itoa(index), Path: "report.md", Revision: strconv.Itoa(index)})
	}
	first := conversation.Presentations[0]
	if len(conversation.Presentations) != 100 || first.ID != "30" || conversation.PresentedContent.ID != "129" {
		t.Fatalf("history=%d first=%#v", len(conversation.Presentations), first)
	}
	// What a reader calls version 31 keeps that name when older ones are dropped.
	if first.Version != 31 || conversation.PresentedContent.Version != 130 {
		t.Fatalf("versions first=%d latest=%d", first.Version, conversation.PresentedContent.Version)
	}
}

func TestPresentationVersionsCountContentPerPath(t *testing.T) {
	t.Parallel()
	conversation := model.Conversation{}
	versions := []int{}
	for _, value := range []model.ContentPresentation{
		{Path: "a.md", Revision: "1"},
		{Path: "b.md", Revision: "1"},
		{Path: "a.md", Revision: "1"},
		{Path: "a.md", Revision: "2"},
		{URL: "https://example.test"},
		{URL: "https://example.test"},
		{Path: "a.md", Revision: "1", Version: 40},
	} {
		conversations.ReducePresentation(&conversation, value)
		versions = append(versions, conversation.PresentedContent.Version)
	}
	if want := []int{1, 1, 1, 2, 1, 1, 3}; !slices.Equal(versions, want) {
		t.Fatalf("versions=%v want %v", versions, want)
	}
}
