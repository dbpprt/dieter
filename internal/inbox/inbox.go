// Package inbox decides what the account's Inbox shows and in which order:
// the Go counterpart of the Kotlin core's com.getdieter.core.activity, for
// `dieter inbox`. It is pure: callers pass one daemon's workspace state and
// the account's navigation settings, and nothing here reads or changes
// anything. Both implementations are checked against the golden vectors in
// tests/fixtures/inbox.
package inbox

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"github.com/dbpprt/dieter/internal/platform/fault"
)

// Kind is what a conversation's agent last did (the core's ActivityKind).
type Kind string

const (
	// Answer: the agent waits for the user. The core and the vectors know it,
	// but no daemon reports such a runtime today; agents ask in their reply.
	Answer Kind = "answer"
	// Unread: a reply no client has displayed yet.
	Unread Kind = "unread"
	// Failed: the last turn failed and the card is not done.
	Failed Kind = "failed"
	// Running: a turn is admitted, running, or stopping.
	Running Kind = "running"
	// Review: a read reply on a card in a review lane.
	Review Kind = "review"
	Recent Kind = "recent"
)

// NeedsYou reports whether the kind waits for the user.
func (k Kind) NeedsYou() bool { return k == Answer || k == Unread || k == Failed }

// Section is where a row sits, top to bottom (the core's InboxSection).
type Section int

const (
	NeedsYou Section = iota
	RunningSection
	Pinned
	RecentSection
)

func (s Section) String() string {
	switch s {
	case NeedsYou:
		return "needs-you"
	case RunningSection:
		return "running"
	case Pinned:
		return "pinned"
	}
	return "recent"
}

// Row is one Inbox conversation. It names things and says when they changed;
// it carries no prompt, transcript, path or provider detail.
type Row struct {
	Card    *dieterv1.Card
	Kind    Kind
	Section Section
	Pinned  bool
	Project string
	Board   string
	// At is the latest agent activity; reading, renaming or moving a card
	// never changes it.
	At time.Time
	// SortAt orders a section: the turn start of a running row, so progress
	// never moves it, else At.
	SortAt time.Time
}

// Chat reports a conversation that belongs to no board.
func (r Row) Chat() bool { return isChat(r.Card) }

// Title is the card's title on one line, or what the apps show without one.
func (r Row) Title() string {
	if title := strings.Join(strings.Fields(r.Card.GetTitle()), " "); title != "" {
		return title
	}
	if r.Chat() {
		return "Untitled chat"
	}
	return "Untitled card"
}

// Feed is the Inbox: rows in display order and how many the rules hide.
type Feed struct {
	Rows   []Row
	Hidden int
}

// Build projects state, one daemon's active workspace (GetState with
// all_projects), and the account's pins and rules into the Inbox.
func Build(state *dieterv1.State, settings Settings) Feed {
	projects := map[string]string{}
	for _, project := range state.GetProjects() {
		projects[project.GetId()] = project.GetName()
	}
	boards := map[string]string{}
	for _, board := range state.GetBoards() {
		boards[board.GetId()] = board.GetName()
	}
	var feed Feed
	for _, card := range slices.Concat(state.GetCards(), state.GetChats()) {
		if card.GetId() == "" || card.GetArchived() {
			continue
		}
		kind, ok := classify(card)
		if !ok {
			continue
		}
		if !settings.shows(card) {
			feed.Hidden++
			continue
		}
		updated := parseTime(card.GetRuntimeUpdatedAt())
		row := Row{
			Card: card, Kind: kind, Pinned: settings.Pins[card.GetId()],
			Project: projects[card.GetProjectId()], Board: boards[card.GetBoardId()],
			At: latest(parseTime(card.GetLastActivityAt()), updated),
		}
		row.SortAt = row.At
		if kind == Running {
			row.SortAt = cmp.Or(updated, parseTime(card.GetInitialPromptSentAt()), parseTime(card.GetCreatedAt()))
		}
		switch {
		case kind.NeedsYou():
			row.Section = NeedsYou
		case kind == Running:
			row.Section = RunningSection
		case row.Pinned:
			row.Section = Pinned
		default:
			row.Section = RecentSection
		}
		feed.Rows = append(feed.Rows, row)
	}
	slices.SortFunc(feed.Rows, func(a, b Row) int { return a.position().compare(b.position()) })
	return feed
}

// classify mirrors Activity.classify; false leaves the card out of the Inbox
// (nothing ran in it yet).
func classify(card *dieterv1.Card) (Kind, bool) {
	runtime := strings.ToLower(strings.TrimSpace(card.GetRuntime()))
	lane := strings.ToLower(card.GetLane())
	review := strings.Contains(lane, "review")
	failed := runtime == "failed" || runtime == "error"
	switch {
	case slices.Contains([]string{"waiting", "waiting_for_user", "needs_input"}, runtime):
		return Answer, true
	case slices.Contains([]string{"starting", "running", "working", "streaming", "active", "cancelling"}, runtime):
		return Running, true
	case card.GetResponseSeq() > card.GetSeenResponseSeq():
		return Unread, true
	case !isChat(card) && review:
		return Review, true
	case failed && (isChat(card) || !strings.Contains(lane, "done")):
		return Failed, true
	case failed:
		return Recent, true
	case runtime != "" && runtime != "pending" && card.GetInitialPromptSentAt() != "" && card.GetRuntimeUpdatedAt() != "":
		return Recent, true
	}
	return "", false
}

func isChat(card *dieterv1.Card) bool {
	return card.GetScope() == "chat" && card.GetBoardId() == ""
}

func parseTime(value string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return at.UTC()
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// Counts are the Inbox filter menu's numbers over rows.
type Counts struct {
	NeedsYou int `json:"needsYou"`
	Running  int `json:"running"`
	Pinned   int `json:"pinned"`
	Review   int `json:"review"`
	Total    int `json:"total"`
}

func Count(rows []Row) Counts {
	counts := Counts{Total: len(rows)}
	for _, row := range rows {
		if row.Kind.NeedsYou() {
			counts.NeedsYou++
		}
		if row.Kind == Running {
			counts.Running++
		}
		if row.Kind == Review {
			counts.Review++
		}
		if row.Pinned {
			counts.Pinned++
		}
	}
	return counts
}

// Headline is the Inbox subtitle: "3 need you · 4 running", "All caught up".
func (c Counts) Headline() string {
	var parts []string
	if c.NeedsYou == 1 {
		parts = append(parts, "1 needs you")
	} else if c.NeedsYou > 1 {
		parts = append(parts, fmt.Sprintf("%d need you", c.NeedsYou))
	}
	if c.Running > 0 {
		parts = append(parts, fmt.Sprintf("%d running", c.Running))
	}
	if len(parts) == 0 {
		return "All caught up"
	}
	return strings.Join(parts, " · ")
}

// Status is one Inbox status filter (the core's InboxStatus).
type Status string

const (
	StatusAll      Status = "all"
	StatusNeedsYou Status = "needs-you"
	StatusRunning  Status = "running"
	StatusPinned   Status = "pinned"
	StatusReview   Status = "review"
)

// Matches reports whether row passes; Pinned takes every pinned row.
func (s Status) Matches(row Row) bool {
	switch s {
	case StatusNeedsYou:
		return row.Kind.NeedsYou()
	case StatusRunning:
		return row.Kind == Running
	case StatusPinned:
		return row.Pinned
	case StatusReview:
		return row.Kind == Review
	}
	return s == StatusAll
}

// ParseStatuses reads a comma-separated status list.
func ParseStatuses(value string) ([]Status, error) {
	var statuses []Status
	for name := range strings.SplitSeq(value, ",") {
		status := Status(strings.ToLower(strings.TrimSpace(name)))
		switch status {
		case StatusAll, StatusNeedsYou, StatusRunning, StatusPinned, StatusReview:
			statuses = append(statuses, status)
		default:
			return nil, fault.Invalidf("unknown Inbox status %q; use needs-you, running, pinned, review or all", name)
		}
	}
	return statuses, nil
}

// MatchesQuery reports whether the trimmed query occurs in the row's title,
// project or board, ignoring case, as the apps' Inbox search does.
func MatchesQuery(row Row, query string) bool {
	query = strings.ToLower(strings.TrimSpace(query))
	return query == "" || slices.ContainsFunc([]string{row.Card.GetTitle(), row.Project, row.Board}, func(text string) bool {
		return strings.Contains(strings.ToLower(text), query)
	})
}

// position is a row's place in display order. As a page cursor it stays valid
// when the row it names moves, is read or is archived between two pages.
type position struct {
	section Section
	at      int64
	id      string
}

func (r Row) position() position {
	at := int64(0)
	if !r.SortAt.IsZero() {
		at = r.SortAt.UnixNano()
	}
	return position{r.Section, at, r.Card.GetId()}
}

func (p position) compare(other position) int {
	return cmp.Or(cmp.Compare(p.section, other.section), cmp.Compare(other.at, p.at), cmp.Compare(p.id, other.id))
}

// Cursor names the row's place; a page that ends with the row continues there.
func (r Row) Cursor() string {
	place := r.position()
	return fmt.Sprintf("%d.%d.%s", place.section, place.at, place.id)
}

// Page returns at most limit rows after cursor and the cursor of the next
// page, empty on the last one.
func Page(rows []Row, cursor string, limit int) ([]Row, string, error) {
	if cursor != "" {
		after, err := parseCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		start := slices.IndexFunc(rows, func(row Row) bool { return row.position().compare(after) > 0 })
		if start < 0 {
			return nil, "", nil
		}
		rows = rows[start:]
	}
	if limit <= 0 || len(rows) <= limit {
		return rows, "", nil
	}
	return rows[:limit], rows[limit-1].Cursor(), nil
}

func parseCursor(cursor string) (position, error) {
	parts := strings.SplitN(cursor, ".", 3)
	if len(parts) == 3 && parts[2] != "" {
		section, sectionErr := strconv.Atoi(parts[0])
		at, atErr := strconv.ParseInt(parts[1], 10, 64)
		if sectionErr == nil && atErr == nil && section >= int(NeedsYou) && section <= int(RecentSection) {
			return position{Section(section), at, parts[2]}, nil
		}
	}
	return position{}, fault.Invalidf("invalid Inbox cursor %q; pass the value a previous page returned as next", cursor)
}
