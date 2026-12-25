package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
	"unicode"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	gatewayv1 "github.com/dbpprt/dieter/internal/gen/dieter/gateway/v1"
	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"github.com/dbpprt/dieter/internal/inbox"
	"github.com/dbpprt/dieter/internal/link"
	"github.com/dbpprt/dieter/internal/transport/dieterclient"
)

const inboxHelp = `Usage: dieter inbox [options]
       dieter inbox show ID

What needs you and which agents run now, across every project and machine of
the account: the same rows, order, pins and rules as the apps' Inbox. Reading it
changes nothing: replies stay unread and no agent is contacted.

By default it lists Needs you (unread replies and failed turns), then Running
(agents with a turn in progress, whatever lane their card is in).

  show ID              Read one conversation's last reply, wherever it runs

Options:
  --status LIST        Comma-separated: needs-you, running, pinned, review, all
                       (default needs-you,running)
  --project ID|NAME    Only one project
  --runs-on ID|NAME    Only conversations that run on one machine
  --query TEXT         Match title, project or board, ignoring case
  --include-hidden     Also list what the account's Inbox rules hide
  --limit N            Rows per page, 1 to 100 (default 50)
  --cursor CURSOR      Continue after a previous page's next cursor
  --format FORMAT      table, json or ids (default table)

STATE is unread, failed, running, review, recent or answer; * marks a pin. AGE
counts from the last agent activity, or from the turn's start while running.

One daemon answers from its replica of the account; other machines' changes
usually arrive within seconds. A machine marked (offline), (not responding),
(needs update), (catching up), (not synced), (sync blocked) or (removed) shows
what it last reported. "May be incomplete" means newer conversations can be missing,
and a warning says which machine they would come from.
`

const (
	// peerQuiet is how long an online machine may go without a completed sync
	// before its rows are marked; peers sync at least every 20 seconds.
	peerQuiet = 2 * time.Minute
	// inboxPageBytes keeps a page of JSON, with its cursor and warnings, well
	// below the 100,000 bytes a connector returns from one command.
	inboxPageBytes = 64 << 10
	// inboxStaleMachines is how many machines a page describes by name.
	inboxStaleMachines = 20
	// displayNameRunes bounds each title and name of a row.
	displayNameRunes = 200
	// localStateBytes is how much workspace state this machine's own daemon may
	// return. Routes to other machines carry at most 16 MiB in one message.
	localStateBytes = 256 << 20
)

type inboxMachine struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Stale      string `json:"stale,omitempty"`
	LastSyncAt string `json:"lastSyncAt,omitempty"`
}

type inboxItem struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	State     string `json:"state"`
	Section   string `json:"section"`
	Pinned    bool   `json:"pinned,omitempty"`
	Chat      bool   `json:"chat,omitempty"`
	ProjectID string `json:"projectId"`
	Project   string `json:"project"`
	BoardID   string `json:"boardId,omitempty"`
	Board     string `json:"board,omitempty"`
	Lane      string `json:"lane,omitempty"`
	MachineID string `json:"machineId"`
	Machine   string `json:"machine"`
	UpdatedAt string `json:"updatedAt,omitempty"`
	StartedAt string `json:"startedAt,omitempty"`
	// ResponseSeq is the receipt "card read" needs, on unread rows.
	ResponseSeq int64 `json:"responseSeq,omitempty"`
	// Stale says why the owner machine's report may be old.
	Stale string `json:"stale,omitempty"`
}

type inboxPage struct {
	Headline string       `json:"headline"`
	Counts   inbox.Counts `json:"counts"`
	Hidden   int          `json:"hidden"`
	Items    []inboxItem  `json:"items"`
	Next     string       `json:"next,omitempty"`
	AsOf     string       `json:"asOf"`
	// AnsweredBy is the daemon whose replica this is.
	AnsweredBy string `json:"answeredBy"`
	// Incomplete: the answering daemon knows it may lack newer conversations;
	// Warnings say why.
	Incomplete bool `json:"incomplete,omitempty"`
	// StaleMachines, at most 20, may have moved on since they last reported,
	// whether or not one of their rows is on this page.
	StaleMachines []inboxMachine `json:"staleMachines,omitempty"`
	Warnings      []string       `json:"warnings,omitempty"`
}

func (c *CLI) rpcInbox(args []string) error {
	if len(args) > 0 && args[0] == "show" {
		return c.rpcInboxShow(args[1:])
	}
	set := flags("inbox")
	filter := set.String("status", "needs-you,running", "comma-separated statuses")
	project := set.String("project", "", "project ID or name")
	runsOn := set.String("runs-on", "", "owner machine ID or name")
	query := set.String("query", "", "text in title, project or board")
	includeHidden := set.Bool("include-hidden", false, "ignore Inbox rules")
	limit := set.Int("limit", 50, "rows per page")
	cursor := set.String("cursor", "", "next cursor of a previous page")
	format := set.String("format", "table", "table, json or ids")
	if help, err := parse(set, args, inboxHelp, c.Out); help || err != nil {
		return err
	}
	if set.NArg() != 0 {
		return errors.New("inbox does not accept positional arguments\n\n" + inboxHelp)
	}
	if *limit < 1 || *limit > 100 {
		return errors.New("--limit is 1 to 100")
	}
	if !slices.Contains([]string{"table", "json", "ids"}, *format) {
		return errors.New("--format is table, json or ids")
	}
	statuses, err := inbox.ParseStatuses(*filter)
	if err != nil {
		return err
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	source, err := c.readInbox(ctx)
	if err != nil {
		return err
	}
	if *includeHidden {
		source.settings = source.settings.WithoutRules()
	}
	projectID := ""
	if *project != "" {
		selected, err := resolveProtoProject(source.state, *project)
		if err != nil {
			return err
		}
		projectID = selected.GetId()
	}
	feed := inbox.Build(source.state, source.settings)
	owner := ""
	if *runsOn != "" {
		if owner, err = source.machineID(*runsOn); err != nil {
			return err
		}
	}
	// The counts follow the filters but not the status, as in the apps' menu.
	rows := slices.DeleteFunc(feed.Rows, func(row inbox.Row) bool {
		return projectID != "" && row.Card.GetProjectId() != projectID || owner != "" && row.Card.GetOwnerDaemonId() != owner || !inbox.MatchesQuery(row, *query)
	})
	shown := slices.DeleteFunc(slices.Clone(rows), func(row inbox.Row) bool {
		return !slices.ContainsFunc(statuses, func(status inbox.Status) bool { return status.Matches(row) })
	})
	page, err := source.page(shown, *cursor, *limit)
	if err != nil {
		return err
	}
	page.Counts, page.Hidden = inbox.Count(rows), feed.Hidden
	page.Headline = page.Counts.Headline()
	switch *format {
	case "json":
		return jsonOut(c.Out, page)
	case "ids":
		for _, item := range page.Items {
			fmt.Fprintln(c.Out, item.ID)
		}
		// The list itself cannot say that it is cut or incomplete.
		for _, note := range page.notes(len(shown)) {
			fmt.Fprintln(c.Err, note)
		}
		return nil
	}
	// Say how many wait in review unless the status already covers them.
	review := page.Counts.Review > 0 && !slices.ContainsFunc(shown, func(row inbox.Row) bool { return row.Kind == inbox.Review })
	return c.inboxTable(page, len(shown), review, source.now)
}

// inboxSource is what one daemon and the gateway's machine directory know.
type inboxSource struct {
	state    *dieterv1.State
	settings inbox.Settings
	// self is the answering daemon; its ID is empty before enrollment.
	self inboxMachine
	now  time.Time
	// directory is nil when the gateway did not answer.
	directory []*gatewayv1.Daemon
	// peers is nil when the daemon could not report its last syncs.
	peers map[string]*dieterv1.PeerSyncDiagnostic
	// held counts records the daemon received but could not verify.
	held int
}

// readInbox makes the same few reads whatever the number of projects and
// cards: the daemon's workspace, the pins and rules, its peer syncs, and the
// machine directory. Every call is a read.
func (c *CLI) readInbox(ctx context.Context) (*inboxSource, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	source := &inboxSource{}
	enrolled := c.Machine != "" || c.enrolled()
	found := make(chan []*gatewayv1.Daemon, 1)
	switch {
	case !enrolled:
		found <- []*gatewayv1.Daemon{} // No account: this machine is all there is.
	case c.Machine != "":
		found <- c.machineDirectory(ctx) // Reaching the target needs the same connection.
	default:
		var group sync.WaitGroup
		defer group.Wait()
		defer stop()
		group.Go(func() { found <- c.machineDirectory(ctx) })
	}
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return nil, err
	}
	source.self = c.answeringMachine()
	// Before the workspace: a sync that ends in between must not make the older
	// workspace look complete.
	if !enrolled {
		source.peers = map[string]*dieterv1.PeerSyncDiagnostic{}
	} else if peers, err := client.GetPeerStoreStatus(rpcCtx, &emptypb.Empty{}); err == nil {
		source.observe(peers)
	}
	if source.state, err = readInboxState(rpcCtx, client); err != nil {
		return nil, err
	}
	// Without a conversation no pin or rule applies, and asking for them would
	// create the settings store of a daemon that has none yet.
	if len(source.state.GetCards())+len(source.state.GetChats()) > 0 {
		if source.settings, err = readInboxSettings(rpcCtx, client); err != nil {
			return nil, fmt.Errorf("read Inbox pins and rules: %w", err)
		}
	}
	source.directory = <-found
	source.now = time.Now()
	return source, nil
}

// readInboxState returns every active card and chat the daemon knows. A
// workspace too large for one message of a remote route is read project by
// project.
func readInboxState(ctx context.Context, client dieterclient.Client) (*dieterv1.State, error) {
	limit := grpc.MaxCallRecvMsgSize(localStateBytes)
	state, err := client.GetState(ctx, &dieterv1.GetStateRequest{AllProjects: true}, limit)
	if status.Code(err) != codes.ResourceExhausted {
		return state, err
	}
	// Without a project the daemon answers for the first one and lists all.
	if state, err = client.GetState(ctx, &dieterv1.GetStateRequest{}, limit); err != nil {
		return nil, err
	}
	for _, project := range state.GetProjects() {
		if project.GetId() == state.GetProject().GetId() {
			continue
		}
		part, err := client.GetState(ctx, &dieterv1.GetStateRequest{ProjectId: project.GetId()}, limit)
		if err != nil {
			return nil, err
		}
		state.Boards = append(state.Boards, part.GetBoards()...)
		state.Cards = append(state.Cards, part.GetCards()...)
		state.Chats = append(state.Chats, part.GetChats()...)
	}
	return state, nil
}

// readInboxSettings pages through the pins and rules. It does not pin the
// pages to one snapshot: any change on the account would then refuse the next
// page, while each setting is a record of its own and is read once either way.
func readInboxSettings(ctx context.Context, client dieterclient.Client) (inbox.Settings, error) {
	var entries []*dieterv1.KVEntry
	request := &dieterv1.KVListRequest{Namespace: inbox.SettingsNamespace, Prefix: inbox.SettingsPrefix}
	for {
		page, err := client.ListKV(ctx, request)
		if err != nil {
			return inbox.Settings{}, err
		}
		entries = append(entries, page.GetEntries()...)
		if request.AfterKey = page.GetNextKey(); request.AfterKey == "" {
			return inbox.ReadSettings(entries), nil
		}
	}
}

func (c *CLI) enrolled() bool {
	identity, err := link.LoadIdentity(c.Root)
	return err == nil && identity.Enrolled()
}

// answeringMachine is the daemon behind the open connection.
func (c *CLI) answeringMachine() inboxMachine {
	if c.transport != nil && c.transport.daemonID != "" {
		return inboxMachine{ID: c.transport.daemonID, Name: c.transport.daemonID}
	}
	if identity, err := link.LoadIdentity(c.Root); err == nil && identity.Enrolled() {
		return inboxMachine{ID: identity.ID, Name: displayName(identity.Name)}
	}
	return inboxMachine{Name: "this machine"}
}

// machineDirectory lists the account's machines, or nil when the gateway does
// not answer in time.
func (c *CLI) machineDirectory(ctx context.Context) []*gatewayv1.Daemon {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	gateway, err := c.dialGateway(ctx)
	if err != nil {
		return nil
	}
	response, err := gateway.client.ListDaemons(ctx, &emptypb.Empty{})
	if err != nil {
		return nil
	}
	return append([]*gatewayv1.Daemon{}, response.GetDaemons()...)
}

func (s *inboxSource) observe(syncs *dieterv1.PeerStoreStatus) {
	s.peers = map[string]*dieterv1.PeerSyncDiagnostic{}
	for _, peer := range syncs.GetPeers() {
		s.peers[peer.GetPeerId()] = peer
	}
	// A conversation shows only with its project, checkout and board.
	for _, record := range syncs.GetHeld() {
		if slices.Contains([]string{"item", "project", "checkout", "board", "kv." + inbox.SettingsNamespace}, record.GetKind()) {
			s.held++
		}
	}
}

// machine names a row's owner and says why its report may be old.
func (s *inboxSource) machine(id string) inboxMachine {
	machine := inboxMachine{ID: id, Name: id}
	self := id == s.self.ID || s.self.ID == ""
	if self {
		machine.Name = s.self.Name
	}
	index := slices.IndexFunc(s.directory, func(daemon *gatewayv1.Daemon) bool { return daemon.GetId() == id })
	if index < 0 {
		if s.directory != nil && !self {
			machine.Stale = "removed"
		}
		return machine
	}
	daemon := s.directory[index]
	if name := displayName(daemon.GetName()); name != "" {
		machine.Name = name
	}
	if self {
		return machine
	}
	peer := s.peers[id]
	switch {
	case daemon.GetCompatibility() == gatewayv1.CompatibilityStatus_COMPATIBILITY_STATUS_UPDATE_REQUIRED:
		machine.Stale = "needs update"
	case !daemon.GetOnline():
		machine.Stale = "offline"
	case s.peers == nil:
	case peer == nil:
		machine.Stale = "not synced"
	case peer.GetDirection() == "catchup":
		machine.Stale = "catching up"
	case peer.GetDirection() == "push" && s.now.Sub(peerTime(peer.GetLastAttemptAt())) <= peerQuiet:
		// It refused something of ours, after we had read everything it has.
	case peer.GetRecordId() != "" && peer.GetDirection() != "push":
		machine.Stale = "sync blocked"
	case s.now.Sub(peerTime(peer.GetLastSuccessAt())) > peerQuiet:
		machine.Stale = "not responding"
	}
	if synced := peerTime(peer.GetLastSuccessAt()); machine.Stale != "" && !synced.IsZero() {
		machine.LastSyncAt = synced.UTC().Format(time.RFC3339)
	}
	return machine
}

func peerTime(value string) time.Time {
	at, _ := time.Parse(time.RFC3339Nano, value)
	return at
}

// machineID resolves an owner filter. Names need the gateway's directory; an
// ID that owns a conversation does not.
func (s *inboxSource) machineID(reference string) (string, error) {
	reference = strings.TrimSpace(reference)
	owns := func(card *dieterv1.Card) bool { return card.GetOwnerDaemonId() == reference }
	if slices.ContainsFunc(s.state.GetCards(), owns) || slices.ContainsFunc(s.state.GetChats(), owns) {
		return reference, nil
	}
	if s.directory == nil {
		return "", fmt.Errorf("cannot look up machine %q while the gateway does not answer; use a machine ID from --format json", reference)
	}
	machine, err := resolveDaemon(s.directory, reference)
	return machine.GetId(), err
}

// page renders the rows after cursor, fewer than limit when they would not
// fit a connector's reply, and says what the answering daemon may lack.
func (s *inboxSource) page(rows []inbox.Row, cursor string, limit int) (inboxPage, error) {
	rows, next, err := inbox.Page(rows, cursor, limit)
	if err != nil {
		return inboxPage{}, err
	}
	page := inboxPage{Items: []inboxItem{}, Next: next, AsOf: s.now.UTC().Format(time.RFC3339), AnsweredBy: s.machine(s.self.ID).Name}
	page.StaleMachines, page.Warnings = s.gaps()
	page.Incomplete = len(page.Warnings) > 0
	encoded, err := json.MarshalIndent(page, "", "  ")
	if err != nil {
		return inboxPage{}, err
	}
	size := len(encoded) + 1024 // The headline, the counts and a longer cursor.
	for index, row := range rows {
		item := s.item(row)
		encoded, err := json.MarshalIndent(item, "    ", "  ")
		if err != nil {
			return inboxPage{}, err
		}
		if size += len(encoded) + len(",\n    "); size > inboxPageBytes && index > 0 {
			page.Next = rows[index-1].Cursor()
			break
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}

// gaps lists the machines that may have moved on since they last reported,
// and warns about each reason why newer conversations can be missing.
func (s *inboxSource) gaps() ([]inboxMachine, []string) {
	var stale []inboxMachine
	var warnings []string
	more := 0
	for _, daemon := range s.directory {
		machine := s.machine(daemon.GetId())
		if machine.Stale == "" {
			continue
		}
		if len(stale) == inboxStaleMachines {
			if daemon.GetOnline() {
				more++
			}
			continue
		}
		stale = append(stale, machine)
		// Machines are offline all the time. Their rows and StaleMachines say
		// so without calling every page incomplete.
		if daemon.GetOnline() {
			warnings = append(warnings, fmt.Sprintf("%s (%s): its newest changes may be missing", machine.Name, machine.Stale))
		}
	}
	if more > 0 {
		warnings = append(warnings, fmt.Sprintf("%d more machines are behind; their newest changes may be missing (dieter peer status)", more))
	}
	if s.held > 0 {
		warnings = append(warnings, fmt.Sprintf("%d shared records could not be verified; their conversations may be missing (dieter peer status)", s.held))
	}
	switch {
	case s.directory == nil:
		warnings = append(warnings, "the gateway does not answer: machine names and presence are unknown, and other machines' newest changes may be missing (dieter doctor)")
	case s.peers == nil:
		warnings = append(warnings, "the daemon did not report its last syncs; other machines' newest changes may be missing (dieter peer status)")
	}
	return stale, warnings
}

func (s *inboxSource) item(row inbox.Row) inboxItem {
	card := row.Card
	machine := s.machine(card.GetOwnerDaemonId())
	item := inboxItem{
		ID: card.GetId(), Title: displayName(row.Title()), State: string(row.Kind), Section: row.Section.String(), Pinned: row.Pinned, Chat: row.Chat(),
		ProjectID: card.GetProjectId(), Project: displayName(row.Project), BoardID: card.GetBoardId(), Board: displayName(row.Board), Lane: displayName(card.GetLane()),
		MachineID: machine.ID, Machine: machine.Name, Stale: machine.Stale, UpdatedAt: inboxTime(row.At),
	}
	switch row.Kind {
	case inbox.Running:
		item.StartedAt = inboxTime(row.SortAt)
	case inbox.Unread:
		item.ResponseSeq = card.GetResponseSeq()
	}
	return item
}

// displayName makes a title or name one bounded line. Agents, websites and
// imports write them, so nothing in it may steer a terminal or forge a row.
func displayName(value string) string {
	fields := strings.FieldsFunc(printable(value), unicode.IsSpace)
	return clipRunes(strings.Join(fields, " "), displayNameRunes)
}

func clipRunes(value string, limit int) string {
	if runes := []rune(value); len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return value
}

// printable removes terminal controls and text-direction overrides, and keeps
// line breaks and tabs.
func printable(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, value)
}

func inboxTime(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339)
}

// inboxAge is the apps' compact age: "now", "5m", "3h", "2d".
func inboxAge(value string, now time.Time) string {
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return "-"
	}
	switch age := now.Sub(at); {
	case age < time.Minute:
		return "now"
	case age < time.Hour:
		return fmt.Sprintf("%dm", age/time.Minute)
	case age < 24*time.Hour:
		return fmt.Sprintf("%dh", age/time.Hour)
	default:
		return fmt.Sprintf("%dd", age/(24*time.Hour))
	}
}

// place is where the conversation belongs: "project/board", or the project of
// a chat.
func (i inboxItem) place() string {
	if i.Board == "" {
		return i.Project
	}
	return i.Project + "/" + i.Board
}

// notes say what a list of rows leaves out: a further page, or what the
// answering daemon may lack.
func (p inboxPage) notes(matching int) []string {
	var notes []string
	if p.Next != "" {
		notes = append(notes, fmt.Sprintf("%d of %d rows; more with --cursor %s", len(p.Items), matching, p.Next))
	}
	for _, warning := range p.Warnings {
		notes = append(notes, "warning: "+warning)
	}
	return notes
}

func (c *CLI) inboxTable(page inboxPage, matching int, review bool, now time.Time) error {
	incomplete := ""
	if page.Incomplete {
		incomplete = ", may be incomplete"
	}
	fmt.Fprintf(c.Out, "%s (as seen by %s%s)\n", page.Headline, page.AnsweredBy, incomplete)
	if len(page.Items) > 0 {
		fmt.Fprintln(c.Out)
	}
	writer := tabwriter.NewWriter(c.Out, 0, 4, 2, ' ', 0)
	for index, item := range page.Items {
		if index == 0 {
			fmt.Fprintln(writer, "STATE\tAGE\tMACHINE\tPROJECT\tID\tTITLE")
		}
		state, since, machine := item.State, item.UpdatedAt, clipRunes(item.Machine, 40)
		if item.Pinned {
			state += "*"
		}
		if item.StartedAt != "" {
			since = item.StartedAt
		}
		if item.Stale != "" {
			machine += " (" + item.Stale + ")"
		}
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\t%s\n", state, inboxAge(since, now), machine, clipRunes(item.place(), 60), item.ID, clipRunes(item.Title, 80))
	}
	if err := writer.Flush(); err != nil {
		return err
	}
	var notes []string
	if rest := page.Counts.Total - matching; rest > 0 {
		note := fmt.Sprintf("%d more not shown (--status all)", rest)
		if review {
			note = fmt.Sprintf("%d more not shown, %d of them in review (--status review or all)", rest, page.Counts.Review)
		}
		notes = append(notes, note)
	}
	if page.Hidden > 0 {
		notes = append(notes, fmt.Sprintf("%d hidden by Inbox rules (--include-hidden)", page.Hidden))
	}
	if notes = append(notes, page.notes(matching)...); len(notes) > 0 {
		fmt.Fprintf(c.Out, "\n%s\n", strings.Join(notes, "\n"))
	}
	return nil
}
