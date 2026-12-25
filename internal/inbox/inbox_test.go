package inbox

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
)

type vectorCard struct {
	ID, Scope, Project, Lane, Runtime string
	Labels                            []string
	Activity, Updated, Sent           *int
	Response, Seen                    int64
	Archived                          bool
}

type vectorCase struct {
	Name     string
	Cards    []vectorCard
	Settings map[string]json.RawMessage
	Rows     [][]any
	Hidden   int
	Counts   Counts
	Headline string
}

func (c vectorCase) feed() Feed {
	stamp := func(minutes *int) string {
		if minutes == nil {
			return ""
		}
		return time.Date(2026, 12, 25, 9, *minutes, 0, 0, time.UTC).Format(time.RFC3339Nano)
	}
	state := &dieterv1.State{}
	for _, card := range c.Cards {
		value := &dieterv1.Card{
			Id: card.ID, Scope: "board", BoardId: "b", ProjectId: card.Project, Lane: card.Lane, Runtime: card.Runtime, LabelIds: card.Labels,
			LastActivityAt: stamp(card.Activity), RuntimeUpdatedAt: stamp(card.Updated), InitialPromptSentAt: stamp(card.Sent),
			ResponseSeq: card.Response, SeenResponseSeq: card.Seen, Archived: card.Archived,
		}
		if card.Scope == "chat" {
			value.Scope, value.BoardId = "chat", ""
			state.Chats = append(state.Chats, value)
		} else {
			state.Cards = append(state.Cards, value)
		}
	}
	var entries []*dieterv1.KVEntry
	for key, value := range c.Settings {
		entries = append(entries, &dieterv1.KVEntry{Key: key, ValueJson: value})
	}
	return Build(state, ReadSettings(entries))
}

func vectors(t *testing.T) []vectorCase {
	t.Helper()
	raw, err := os.ReadFile("../../tests/fixtures/inbox/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct{ Cases []vectorCase }
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no vectors")
	}
	return file.Cases
}

// The Kotlin core checks the same file (InboxVectorsTest), so the CLI and
// the apps cannot drift apart unnoticed.
func TestSharedVectors(t *testing.T) {
	t.Parallel()
	for _, c := range vectors(t) {
		t.Run(c.Name, func(t *testing.T) {
			feed := c.feed()
			var got, want []string
			for _, row := range feed.Rows {
				got = append(got, fmt.Sprintf("%s %s %s %t", row.Card.GetId(), row.Kind, row.Section, row.Pinned))
			}
			for _, row := range c.Rows {
				want = append(want, fmt.Sprintf("%s %s %s %t", row[0], row[1], row[2], len(row) > 3))
			}
			if !slices.Equal(got, want) {
				t.Errorf("rows\n got %q\nwant %q", got, want)
			}
			if counts := Count(feed.Rows); feed.Hidden != c.Hidden || counts != c.Counts || counts.Headline() != c.Headline {
				t.Errorf("hidden=%d counts=%+v headline=%q", feed.Hidden, counts, counts.Headline())
			}
		})
	}
}

func TestPagesCoverEveryRowOnce(t *testing.T) {
	t.Parallel()
	rows := vectors(t)[0].feed().Rows
	for limit := 1; limit <= len(rows)+1; limit++ {
		var seen []string
		cursor := ""
		for {
			page, next, err := Page(rows, cursor, limit)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range page {
				seen = append(seen, row.Card.GetId())
			}
			if next == "" {
				break
			}
			cursor = next
		}
		if len(seen) != len(rows) || len(slices.Compact(slices.Sorted(slices.Values(seen)))) != len(rows) {
			t.Fatalf("limit %d saw %q", limit, seen)
		}
	}
	// The row a cursor names may leave the Inbox before the next page is read.
	_, next, err := Page(rows, "", 3)
	if err != nil {
		t.Fatal(err)
	}
	remaining := slices.Delete(slices.Clone(rows), 2, 3)
	page, _, err := Page(remaining, next, 1)
	if err != nil || page[0].Card.GetId() != rows[3].Card.GetId() {
		t.Fatalf("page after a removed row: %v %v", page, err)
	}
	for _, cursor := range []string{"x", "9.1.c", "0.a.c", "0.1."} {
		if _, _, err := Page(rows, cursor, 1); err == nil {
			t.Fatalf("cursor %q was accepted", cursor)
		}
	}
}
