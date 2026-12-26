package kanban_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dbpprt/dieter/internal/model"
	"github.com/dbpprt/dieter/internal/store"
	"github.com/dbpprt/dieter/internal/store/home"
	"github.com/dbpprt/dieter/internal/store/kanban"
	"github.com/dbpprt/dieter/internal/testkit"
)

// Reopen the store on every iteration to include cold owner summaries.
// Report writer occupancy separately from the end-to-end read.
func BenchmarkColdGlobalState(b *testing.B) {
	for _, n := range []int{1, 16, 106} {
		b.Run(fmt.Sprintf("%d-cards", n), func(b *testing.B) {
			s, p, board := testkit.BoardStore(b, model.WorkflowReview)
			delta := json.RawMessage(`{"type":"text-delta","id":"part","delta":"` + strings.Repeat("x", 1<<20) + `"}`)
			for i := range n {
				c, err := s.Kanban.CreateCard(kanban.CreateCardInput{Project: p.ID, Board: board.ID, Title: fmt.Sprint(i)})
				if err != nil {
					b.Fatal(err)
				}
				for _, chunk := range []json.RawMessage{json.RawMessage(`{"type":"start","messageId":"answer"}`), delta, json.RawMessage(`{"type":"finish","messageMetadata":{"totalUsage":{"inputTokens":8,"outputTokens":2}}}`)} {
					if _, _, err = s.Conversations.AppendUIChunk(c.ID, "turn", chunk); err != nil {
						b.Fatal(err)
					}
				}
				s.Conversations.FlushCheckpoints()
			}
			if err := s.Close(); err != nil {
				b.Fatal(err)
			}
			var held time.Duration
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				data := store.New(s.Root)
				data.SetWriterObserver(func(w home.WriterSample) { held += w.Held })
				state, err := data.Kanban.GlobalStateContext(context.Background())
				if err != nil || len(state.Cards) != n {
					b.Fatalf("cards %d, err %v", len(state.Cards), err)
				}
				for _, c := range state.Cards {
					if c.TokenUsage == nil || c.TokenUsage.TotalTokens != 10 {
						b.Fatalf("usage %+v", c.TokenUsage)
					}
				}
				if err = data.Close(); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(held.Microseconds())/float64(b.N), "writer-us/op")
		})
	}
}

func TestGlobalStateRechecksMetadataAfterOwnerReads(t *testing.T) {
	t.Parallel()
	s, p, board := testkit.BoardStore(t, model.WorkflowReview)
	defer s.Close()
	c, err := s.Kanban.CreateCard(kanban.CreateCardInput{Project: p.ID, Board: board.ID, Title: "before"})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	s.Kanban.SetHooks(kanban.Hooks{TokenUsage: func(id string) *model.TokenUsage {
		if s.WriterQueued() {
			t.Fatal("owner read held writer admission")
		}
		calls++
		if calls == 1 {
			release, err := s.BeginWrite()
			if err != nil {
				t.Fatal(err)
			}
			c.Title = "after"
			err = s.Kanban.WriteCard(c)
			release()
			if err != nil {
				t.Fatal(err)
			}
		}
		return &model.TokenUsage{TotalTokens: int64(calls)}
	}})
	for range 2 {
		state, err := s.Kanban.GlobalState()
		if err != nil || len(state.Cards) != 1 || state.Cards[0].Title != "after" || state.Cards[0].TokenUsage.TotalTokens != 2 || calls != 2 {
			t.Fatalf("calls=%d state=%+v err=%v", calls, state.Cards, err)
		}
	}
}

func TestGlobalStateFinishesDuringMetadataChurn(t *testing.T) {
	t.Parallel()
	s, p, board := testkit.BoardStore(t, model.WorkflowReview)
	defer s.Close()
	c, err := s.Kanban.CreateCard(kanban.CreateCardInput{Project: p.ID, Board: board.ID, Title: "initial"})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	s.Kanban.SetHooks(kanban.Hooks{TokenUsage: func(string) *model.TokenUsage {
		calls++
		if calls > 3 {
			t.Fatal("unbounded directory retry")
		}
		if !s.WriterQueued() {
			release, err := s.BeginWrite()
			if err != nil {
				t.Fatal(err)
			}
			c.Title = fmt.Sprint(calls)
			err = s.Kanban.WriteCard(c)
			release()
			if err != nil {
				t.Fatal(err)
			}
		}
		return &model.TokenUsage{TotalTokens: int64(calls)}
	}})
	state, err := s.Kanban.GlobalState()
	if err != nil || calls != 3 || len(state.Cards) != 1 || state.Cards[0].Title != "2" || state.Cards[0].TokenUsage.TotalTokens != 3 {
		t.Fatalf("calls=%d state=%+v err=%v", calls, state.Cards, err)
	}
}
