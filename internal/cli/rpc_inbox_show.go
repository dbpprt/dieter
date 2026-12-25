package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"github.com/dbpprt/dieter/internal/inbox"
)

const inboxShowHelp = `Usage: dieter inbox show [--full] [--format text|json] ID

Read the last reply of one conversation: its final text without the tool calls
before it, why the last turn failed, the changed files and the pull request.
The conversation is read on the machine that owns it, so no --machine is needed;
that machine must be online.

Reading changes nothing. The reply stays unread for you and every app until you
open it there or run the "card read" command shown below the text.

Options:
  --full           The whole final text (default: the first 8,000 bytes)
  --format FORMAT  text or json (default text)
`

const inboxReplyBytes = 8000

type inboxReply struct {
	Text string `json:"text"`
	// Bytes is the length of the whole final text, more than len(Text) when
	// Truncated.
	Bytes     int  `json:"bytes"`
	Truncated bool `json:"truncated,omitempty"`
	// Unfinished: the agent went on in the same message after it had answered.
	Unfinished bool `json:"unfinished,omitempty"`
	Files      int  `json:"files,omitempty"`
}

type inboxChanges struct {
	Files     int32 `json:"files"`
	Additions int32 `json:"additions"`
	Deletions int32 `json:"deletions"`
}

type inboxPullRequest struct {
	Number int32  `json:"number"`
	URL    string `json:"url"`
	State  string `json:"state"`
	Draft  bool   `json:"draft,omitempty"`
	Checks string `json:"checks,omitempty"`
	Review string `json:"review,omitempty"`
}

type inboxDetail struct {
	inboxItem
	// Failure is why the last turn failed, on failed conversations.
	Failure     string            `json:"failure,omitempty"`
	Reply       *inboxReply       `json:"reply,omitempty"`
	Changes     *inboxChanges     `json:"changes,omitempty"`
	PullRequest *inboxPullRequest `json:"pullRequest,omitempty"`
}

func (c *CLI) rpcInboxShow(args []string) error {
	set := flags("inbox show")
	full := set.Bool("full", false, "the whole final text")
	format := set.String("format", "text", "text or json")
	if help, err := parse(set, args, inboxShowHelp, c.Out); help || err != nil {
		return err
	}
	if set.NArg() != 1 {
		return errors.New("exactly one ID is required\n\n" + inboxShowHelp)
	}
	if !slices.Contains([]string{"text", "json"}, *format) {
		return errors.New("--format is text or json")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	// Any daemon knows who owns the conversation; only the owner has its text.
	source, err := c.readInbox(ctx)
	if err != nil {
		return err
	}
	id := set.Arg(0)
	rows := inbox.Build(source.state, source.settings.WithoutRules()).Rows
	index := slices.IndexFunc(rows, func(row inbox.Row) bool { return row.Card.GetId() == id })
	if index < 0 {
		return fmt.Errorf("the Inbox has no conversation %q: use a full ID from `dieter inbox --status all`; archived conversations and ones whose agent never ran are not in it", id)
	}
	owner := source.machine(rows[index].Card.GetOwnerDaemonId())
	var found inboxConversation
	if source.self.ID == "" || owner.ID == source.self.ID {
		found, err = c.readInboxConversation(ctx, id)
	} else {
		err = c.onMachine(owner.ID, func() error {
			// Connecting to a machine far away gets the time any command has.
			ctx, cancel := c.commandContext()
			defer cancel()
			found, err = c.readInboxConversation(ctx, id)
			return err
		})
		if err != nil {
			err = fmt.Errorf("%q is %s on %s, but its reply cannot be read now: %w", displayName(rows[index].Title()), rows[index].Kind, owner.Name, err)
		}
	}
	if err != nil {
		return err
	}
	detail, err := found.detail(source, rows[index].Pinned, *full)
	if err != nil {
		return err
	}
	if *format == "json" {
		return jsonOut(c.Out, detail)
	}
	detail.print(c.Out, source.now, source.self.ID != "")
	return nil
}

// onMachine runs use connected to another machine and then returns to the
// command's own connection.
func (c *CLI) onMachine(id string, use func() error) error {
	machine, transport := c.Machine, c.transport
	c.Machine, c.transport = id, nil
	defer func() {
		if c.transport != nil && c.transport.conn != nil {
			_ = c.transport.conn.Close()
		}
		c.Machine, c.transport = machine, transport
	}()
	return use()
}

// inboxConversation is the end of a conversation as its owner has it.
type inboxConversation struct {
	card *dieterv1.CardDetail
	// reply is the last finished reply, the one responseSeq stands for; last
	// is the newest agent message, which a failed turn ends with its error.
	reply, last *dieterv1.UiMessage
	// newest is the last message of either side. A turn adds to the reply
	// itself when no question came after it.
	newest *dieterv1.UiMessage
}

// readInboxConversation reads back from the end until it has the reply that
// the card names. GetConversation never marks anything read.
func (c *CLI) readInboxConversation(ctx context.Context, id string) (inboxConversation, error) {
	var found inboxConversation
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return found, err
	}
	// The reply is normally the last message, or just before a newer question
	// and its unfinished answer.
	request := &dieterv1.GetConversationRequest{CardId: id, Limit: 3}
	for {
		snapshot, err := client.GetConversation(rpcCtx, request)
		if err != nil {
			return found, err
		}
		if found.card == nil {
			found.card = snapshot.GetDetail()
		}
		// Empty until a first turn finishes.
		want := found.card.GetCard().GetResponseMessageId()
		for _, message := range slices.Backward(snapshot.GetConversation().GetMessages()) {
			if codeReview(message) {
				continue
			}
			if found.newest == nil {
				found.newest = message
			}
			if message.GetRole() != "assistant" {
				continue
			}
			if found.last == nil {
				found.last = message
			}
			if want != "" && message.GetId() == want {
				found.reply = message
			}
		}
		if found.reply != nil || want == "" && found.last != nil || !snapshot.GetPage().GetHasMore() {
			return found, nil
		}
		start := snapshot.GetPage().GetStart()
		request.Before, request.Limit = &start, 30
	}
}

// codeReview reports a message that carries only a code review the user asked
// for: the agent did not write it.
func codeReview(message *dieterv1.UiMessage) bool {
	return len(message.GetParts()) > 0 && !slices.ContainsFunc(message.GetParts(), func(part *dieterv1.MessagePart) bool {
		return !strings.HasPrefix(part.GetType(), "data-")
	})
}

// detail describes the conversation with the owner's own state, which may be
// newer than the replica that led to it.
func (f inboxConversation) detail(source *inboxSource, pinned, full bool) (inboxDetail, error) {
	card := f.card.GetCard()
	feed := inbox.Build(&dieterv1.State{
		Projects: []*dieterv1.Project{f.card.GetProject()}, Boards: []*dieterv1.Board{f.card.GetBoard()}, Cards: []*dieterv1.Card{card},
	}, inbox.Settings{Pins: map[string]bool{card.GetId(): pinned}})
	if len(feed.Rows) == 0 {
		return inboxDetail{}, fmt.Errorf("%s was archived just now", card.GetId())
	}
	detail := inboxDetail{inboxItem: source.item(feed.Rows[0])}
	if feed.Rows[0].Kind == inbox.Failed || strings.EqualFold(card.GetRuntime(), "failed") {
		detail.Failure = clipBytes(failureText(f.last), inboxReplyBytes)
	}
	if f.reply != nil {
		text := finalText(f.reply)
		reply := &inboxReply{Text: text, Bytes: len(text)}
		reply.Unfinished = f.newest == f.reply && (feed.Rows[0].Kind == inbox.Running || strings.EqualFold(card.GetRuntime(), "failed"))
		if !full {
			reply.Text = clipBytes(text, inboxReplyBytes)
			reply.Truncated = len(reply.Text) < len(text)
		}
		for _, part := range f.reply.GetParts() {
			if part.GetType() == "file" {
				reply.Files++
			}
		}
		detail.Reply, detail.ResponseSeq = reply, card.GetResponseSeq()
	}
	if workspace := card.GetWorkspace(); workspace.GetChangedFiles() > 0 {
		detail.Changes = &inboxChanges{Files: workspace.GetChangedFiles(), Additions: workspace.GetAdditions(), Deletions: workspace.GetDeletions()}
	}
	if pull := card.GetPullRequest(); pull.GetUrl() != "" {
		detail.PullRequest = &inboxPullRequest{Number: pull.GetNumber(), URL: pull.GetUrl(), State: pull.GetState(), Draft: pull.GetDraft(), Checks: pull.GetChecksState(), Review: pull.GetReviewDecision()}
	}
	return detail, nil
}

// finalText is what the agent said after its last tool call or, when it ended
// with one, its last text before.
func finalText(message *dieterv1.UiMessage) string {
	var texts []string
	closed := false
	for _, part := range message.GetParts() {
		switch {
		case part.GetType() == "dynamic-tool" || strings.HasPrefix(part.GetType(), "tool-"):
			closed = true
		case part.GetType() == "text" && part.GetState() != "error" && strings.TrimSpace(part.GetText()) != "":
			if closed {
				texts, closed = nil, false
			}
			texts = append(texts, strings.TrimSpace(part.GetText()))
		}
	}
	return strings.Join(texts, "\n\n")
}

// failureText is the error a failed turn left in its message.
func failureText(message *dieterv1.UiMessage) string {
	for _, part := range slices.Backward(message.GetParts()) {
		if part.GetType() == "text" && part.GetState() == "error" {
			return strings.TrimSpace(part.GetText())
		}
	}
	return ""
}

// clipBytes cuts text to at most limit bytes between two characters.
func clipBytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

func (d inboxDetail) print(out io.Writer, now time.Time, addressed bool) {
	since := d.UpdatedAt
	if d.StartedAt != "" {
		since = d.StartedAt
	}
	facts := []string{d.State, inboxAge(since, now), d.Machine, d.place()}
	if d.Lane != "" {
		facts = append(facts, "lane "+d.Lane)
	}
	fmt.Fprintf(out, "%s\n%s\n", d.Title, strings.Join(facts, " · "))
	if changes := d.Changes; changes != nil {
		fmt.Fprintf(out, "%d files changed (+%d -%d)\n", changes.Files, changes.Additions, changes.Deletions)
	}
	if pull := d.PullRequest; pull != nil {
		state := pull.State
		if pull.Draft {
			state += " draft"
		}
		if pull.Checks != "" {
			state += ", checks " + pull.Checks
		}
		if pull.Review != "" {
			state += ", review " + pull.Review
		}
		fmt.Fprintf(out, "pull request %d %s: %s\n", pull.Number, displayName(state), displayName(pull.URL))
	}
	failed := d.Failure != "" || d.State == string(inbox.Failed)
	if d.Failure != "" {
		fmt.Fprintf(out, "\nThe last turn failed: %s\n", printable(d.Failure))
	} else if failed {
		fmt.Fprintln(out, "\nThe last turn failed without saying why.")
	}
	switch reply := d.Reply; {
	case reply == nil:
		fmt.Fprintln(out, "\nNo finished reply yet.")
	case reply.Text == "":
		fmt.Fprintf(out, "\nThe reply has no text; attached files: %d.\n", reply.Files)
	default:
		if reply.Unfinished {
			fmt.Fprintln(out, "\nThe reply, which the agent did not finish or still adds to:")
		} else if d.State == string(inbox.Running) || failed {
			fmt.Fprintln(out, "\nThe reply before that turn:")
		}
		fmt.Fprintf(out, "\n%s\n", printable(reply.Text))
		if reply.Truncated {
			fmt.Fprintf(out, "\nCut after %d of %d bytes; --full prints all.\n", len(reply.Text), reply.Bytes)
		}
	}
	// A machine that never enrolled has no address and needs none.
	target := ""
	if addressed {
		target = "--machine " + d.MachineID + " "
	}
	fmt.Fprintf(out, "\nReply:      dieter %scard send %s --message TEXT\n", target, d.ID)
	if d.State == string(inbox.Unread) && d.Reply != nil {
		fmt.Fprintf(out, "Mark read:  dieter %scard read --response-seq %d %s\n", target, d.ResponseSeq, d.ID)
	}
}
