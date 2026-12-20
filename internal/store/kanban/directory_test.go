package kanban_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/replication/crdt"
	"github.com/dbpprt/dieter/internal/store"
	"github.com/dbpprt/dieter/internal/store/home"
	"github.com/dbpprt/dieter/internal/store/kanban"
	"github.com/dbpprt/dieter/internal/store/replica"
	"github.com/dbpprt/dieter/internal/testkit"
)

func TestPlacementAndDirectoryReadOnlyMatchingOwnerDetails(t *testing.T) {
	t.Parallel()
	s, p, b := testkit.BoardStore(t, model.WorkflowReview)
	defer s.Close()
	create := func(title, lane string) model.Card {
		c, err := s.Kanban.CreateCard(kanban.CreateCardInput{Project: p.ID, Board: b.ID, Title: title, Lane: lane, Prompt: "private " + title})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	archived := create("archived", "done")
	if _, err := s.Kanban.ArchiveCard(archived.ID, true); err != nil {
		t.Fatal(err)
	}
	first := create("first", "todo")
	_ = create("running", "running")
	chat, err := s.Kanban.CreateChat(kanban.CreateCardInput{Project: p.ID, Title: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	var details []string
	s.Kanban.SetHooks(kanban.Hooks{TokenUsage: func(id string) *model.TokenUsage {
		if st := s.Replica.Resources(); st.Snapshots != 0 {
			t.Fatalf("owner details pinned a snapshot: %+v", st)
		}
		details = append(details, id)
		return &model.TokenUsage{Partial: true}
	}})
	var sample home.WriterSample
	s.SetWriterObserver(func(w home.WriterSample) { sample = w })
	last := create("last", "todo")
	if last.Position != 2048 || last.OrderKey <= first.OrderKey || len(details) != 0 || sample.Scanned != 4 || sample.Matched != 1 || sample.Commits != 1 {
		t.Fatalf("append details=%v position=%d phases=%+v", details, last.Position, sample)
	}
	state, err := s.Kanban.State(p.ID, kanban.CardFilter{Board: b.Name, Lane: "todo", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Cards) != 1 || state.Cards[0].ID != first.ID || state.Cards[0].InitialPrompt != "private first" || state.Cards[0].TokenUsage == nil || len(state.Chats) != 1 || state.Projects[0].CardCount != 3 || state.Projects[0].ChatCount != 1 || !reflect.DeepEqual(details, []string{first.ID, chat.ID}) {
		t.Fatalf("wrong projection or repeated owner details: %v", details)
	}
	withArchive, err := s.Kanban.State(p.ID, kanban.CardFilter{IncludeArchived: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(withArchive.Cards) != 4 || withArchive.Chats[0].Position != state.Chats[0].Position {
		t.Fatal("archive query changed active chat ranks")
	}
	details = nil
	global, err := s.Kanban.GlobalState()
	if err != nil {
		t.Fatal(err)
	}
	if len(details) != 4 || len(global.Cards) != 3 || len(global.Chats) != 1 {
		t.Fatal(details)
	}
	for _, item := range global.Cards {
		for _, full := range withArchive.Cards {
			if item.ID == full.ID && item.Position != full.Position {
				t.Fatalf("rank changed for %s", item.ID)
			}
		}
	}
	if _, err := s.Kanban.GlobalState(); err != nil || len(details) != 4 {
		t.Fatalf("cache miss: %v %v", details, err)
	}
}

func TestAppendUsesReplicaOnlyItemsAndExcludesMovingItem(t *testing.T) {
	t.Parallel()
	a, b := testkit.PeerStore(t, "machine_a"), testkit.PeerStore(t, "machine_b")
	defer a.Close()
	defer b.Close()
	p, err := a.Kanban.CreateProject(kanban.CreateProjectInput{Name: "shared", Path: testkit.ProjectDir(t), InitialBoardName: "main"})
	if err != nil {
		t.Fatal(err)
	}
	board, err := a.Kanban.InitialBoard(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	input := kanban.CreateCardInput{Project: p.ID, Board: board.ID, Title: "remote"}
	remote, err := a.Kanban.CreateCard(input)
	if err != nil {
		t.Fatal(err)
	}
	testkit.JoinPeers(t, a, b)
	if _, err = b.Kanban.AttachCheckout(p.ID, testkit.ProjectDir(t), "other"); err != nil {
		t.Fatal(err)
	}
	input.Title = "local"
	local, err := b.Kanban.CreateCard(input)
	if err != nil {
		t.Fatal(err)
	}
	if local.Position != 2048 || local.OrderKey <= remote.OrderKey {
		t.Fatal("remote placement skipped")
	}
	moved, err := b.Kanban.MoveCard(local.ID, "todo", nil)
	if err != nil {
		t.Fatal(err)
	}
	if moved.OrderKey[:12] != local.OrderKey[:12] {
		t.Fatal("last item counted itself")
	}
	if _, err = b.Kanban.MoveCardBetween(local.ID, "done", "", "", local.PlacementRevision); !errors.Is(err, crdt.ErrConflict) {
		t.Fatalf("stale placement accepted: %v", err)
	}
	testkit.JoinPeers(t, b, a)
	again := store.New(a.Root)
	defer again.Close()
	cards, err := again.Kanban.ListCards(kanban.CardFilter{Board: board.ID})
	if err != nil || len(cards) != 2 || cards[0].ID != remote.ID || cards[1].OrderKey != moved.OrderKey {
		t.Fatalf("order after merge and reopen: %v %v", cards, err)
	}
}

func TestDirectoryArchiveWinsConcurrentFalse(t *testing.T) {
	t.Parallel()
	record := crdt.Record{Kind: "item", ID: "item.archived", Versions: []crdt.Version{
		{Clock: crdt.Clock{"a": 1}, Value: replica.RawValue(true)}, {Clock: crdt.Clock{"b": 1}, Value: replica.RawValue(false)},
	}}
	if got := string(replica.SelectedField(record, "archived")); got != "true" {
		t.Fatal(got)
	}
}

func TestAppendWaitsForCompletePeerItem(t *testing.T) {
	t.Parallel()
	a, b := testkit.PeerStore(t, "machine_a"), testkit.PeerStore(t, "machine_b")
	defer a.Close()
	defer b.Close()
	p, err := a.Kanban.CreateProject(kanban.CreateProjectInput{Name: "shared", Path: testkit.ProjectDir(t), InitialBoardName: "main"})
	if err != nil {
		t.Fatal(err)
	}
	board, err := a.Kanban.InitialBoard(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	testkit.JoinPeers(t, a, b)
	if _, err := b.Kanban.AttachCheckout(p.ID, testkit.ProjectDir(t), "other"); err != nil {
		t.Fatal(err)
	}
	input := kanban.CreateCardInput{Project: p.ID, Board: board.ID, Title: "arriving in pieces"}
	remote, err := a.Kanban.CreateCard(input)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := b.Replica.PeerIdentity()
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"placement", "archived", "identity"} {
		r, err := a.Replica.ReadPeerRecord(t.Context(), identity.Account, "item", remote.ID+"."+field)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.Replica.MergePeerRecords(identity, []crdt.Record{r}); err != nil {
			t.Fatal(err)
		}
	}
	input.Title = "first ready"
	first, err := b.Kanban.CreateCard(input)
	if err != nil || first.Position != 1024 {
		t.Fatalf("incomplete peer counted: %d %v", first.Position, err)
	}
	testkit.JoinPeers(t, a, b)
	input.Title = "after arrival"
	last, err := b.Kanban.CreateCard(input)
	if err != nil || last.Position != 3072 || last.OrderKey <= max(first.OrderKey, remote.OrderKey) {
		t.Fatalf("complete peer missing: %d %v", last.Position, err)
	}
}

func TestExplicitPositionKeepsRanksAcrossLanesAndChats(t *testing.T) {
	t.Parallel()
	s, p, board := testkit.BoardStore(t, model.WorkflowReview)
	defer s.Close()
	if _, err := s.Kanban.CreateChat(kanban.CreateCardInput{Project: p.ID, Title: "chat"}); err != nil {
		t.Fatal(err)
	}
	create := func(lane, title string) model.Card {
		c, err := s.Kanban.CreateCard(kanban.CreateCardInput{Project: p.ID, Board: board.ID, Title: title, Lane: lane})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	create("done", "other lane")
	left := create("todo", "left")
	right := create("todo", "right")
	moving := create("todo", "last")
	position := int64(4 * 1024)
	moved, err := s.Kanban.MoveCard(moving.ID, "todo", &position)
	if err != nil || moved.OrderKey <= left.OrderKey || moved.OrderKey >= right.OrderKey {
		t.Fatalf("numeric position lost its global rank: %q %v", moved.OrderKey, err)
	}
	anchored, err := s.Kanban.MoveCardBetween(moving.ID, "todo", "", left.ID, moved.PlacementRevision)
	if err != nil || anchored.OrderKey >= left.OrderKey {
		t.Fatalf("explicit anchor ignored: %q %v", anchored.OrderKey, err)
	}
}
