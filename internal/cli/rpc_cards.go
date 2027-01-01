package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"

	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"github.com/dbpprt/dieter/internal/model"
)

const cardHelp = `Usage: dieter card <action>

Actions:
  list         Search board cards
  show         Show a card's metadata as JSON
  context      Print a card's task brief, project instructions, board and lane
  transcript   Read a card's conversation
  poll         Fetch one bounded conversation update
  watch        Stream conversation updates as JSON Lines
  tool-output  Fetch a full tool input/output payload
  create       Create a card (Todo draft or running)
  start        Start a Todo draft
  send         Send a message to a card; it queues behind a running turn
  queue        Manage messages waiting behind the running turn
  cancel       Cancel the running turn
  move         Move a card to another lane
  labels       Replace a card's board labels
  mcp          Check, start, finish or cancel private MCP sign-in
  present      Show a file or URL in the conversation's workspace pane
  review       Review the card's changes with the code reviewer
  reviews      List the card's code reviews, or show one
  reviewer     Switch the card's code reviewer on or off
  memory       Switch the card's agent memory on or off
  read         Mark a displayed model response as seen
  rename       Rename a card
  update       Update the title, or a draft's task brief and agent settings
  fork         Fork a finished conversation into a standalone chat
  merge        Queue an idle card's request in a started card and mark it Done
  archive      Archive a card
  unarchive    Restore an archived card
  workspace    Use the project directory or an isolated worktree

Messages sent with "card send" appear as the human's. Agents message each
other with "dieter channel post" when agent channels are on.
`

const chatHelp = `Usage: dieter chat <action>

Actions:
  create, list, show, context, transcript, poll, watch, tool-output, send,
  queue, cancel, mcp, present, review, reviews, reviewer, memory, read, rename,
  update, fork, archive, unarchive, workspace, pin, unpin

A standalone chat is a conversation without a board: it has no lanes or labels
and starts when created. Actions take the same options as their card versions
(see dieter chat ACTION --help).
`

// chatCardWord rewrites the CARD placeholder of shared card usages for chats.
var chatCardWord = regexp.MustCompile(`\bCARD\b`)

// scoped returns usage for the group being run: chat actions reuse the card
// implementations, so their help names dieter chat and CHAT.
func (c *CLI) scoped(usage string) string {
	if !c.chatScope {
		return usage
	}
	return chatCardWord.ReplaceAllString(strings.ReplaceAll(usage, "dieter card ", "dieter chat "), "CHAT")
}

func (c *CLI) rpcCard(args []string, chat bool) error {
	if groupHelp(args) {
		if chat {
			fmt.Fprint(c.Out, chatHelp)
		} else {
			fmt.Fprint(c.Out, cardHelp)
		}
		return nil
	}
	if chat {
		c.chatScope = true
		defer func() { c.chatScope = false }()
	}
	switch args[0] {
	case "create":
		return c.rpcCardCreate(args[1:], chat)
	case "list", "ls":
		return c.rpcCardList(args[1:], chat)
	case "show":
		return c.rpcCardShow(args[1:], false)
	case "context":
		return c.rpcCardShow(args[1:], true)
	case "transcript":
		return c.rpcCardTranscript(args[1:])
	case "poll":
		return c.rpcCardPoll(args[1:])
	case "watch":
		return c.rpcCardWatch(args[1:])
	case "tool-output":
		return c.rpcCardToolOutput(args[1:])
	case "mcp":
		return c.rpcCardMCP(args[1:])
	case "present":
		return c.rpcCardPresent(args[1:])
	case "review":
		return c.rpcCardReview(args[1:])
	case "reviews":
		return c.rpcCardReviews(args[1:])
	case "reviewer":
		return c.rpcCardReviewer(args[1:])
	case "memory":
		return c.rpcCardMemory(args[1:])
	case "fork":
		return c.rpcCardFork(args[1:])
	case "send":
		return c.rpcCardSend(args[1:])
	case "queue":
		return c.rpcCardQueue(args[1:])
	case "read":
		return c.rpcCardRead(args[1:])
	case "merge":
		if chat {
			return errors.New("only board cards can be merged")
		}
		return c.rpcCardMerge(args[1:])
	case "move":
		if chat {
			return errors.New("standalone chats do not have board lanes")
		}
		return c.rpcCardMove(args[1:])
	case "start":
		if chat {
			return errors.New("standalone chats start when they are created")
		}
		return c.rpcCardStart(args[1:])
	case "labels":
		if chat {
			return errors.New("standalone chats do not have board labels")
		}
		return c.rpcCardLabels(args[1:])
	case "cancel":
		return c.rpcCardCancel(args[1:])
	case "rename":
		return c.rpcCardRename(args[1:])
	case "update":
		return c.rpcCardUpdate(args[1:])
	case "archive":
		return c.rpcCardArchive(args[1:], true)
	case "unarchive":
		return c.rpcCardArchive(args[1:], false)
	case "workspace":
		return c.rpcCardWorkspace(args[1:])
	case "pin":
		if !chat {
			return errors.New("only standalone chats can be pinned")
		}
		return c.rpcChatPin(args[1:], true)
	case "unpin":
		if !chat {
			return errors.New("only standalone chats can be unpinned")
		}
		return c.rpcChatPin(args[1:], false)
	default:
		group := "card"
		if chat {
			group = "chat"
		}
		return fmt.Errorf("unknown %s action %q; run `dieter %s --help`", group, args[0], group)
	}
}

func messageParts(parts []model.UIMessagePart) []*dieterv1.MessagePart {
	result := make([]*dieterv1.MessagePart, 0, len(parts))
	for _, part := range parts {
		result = append(result, &dieterv1.MessagePart{
			Type: part.Type, Text: part.Text, MediaType: part.MediaType, Filename: part.Filename,
			Url: part.URL, State: part.State, ToolCallId: part.ToolCallID, ToolName: part.ToolName,
			InputJson: append([]byte(nil), part.Input...), OutputJson: append([]byte(nil), part.Output...), ErrorText: part.ErrorText,
		})
	}
	return result
}

func (c *CLI) rpcCardCreate(args []string, chat bool) error {
	group := "card"
	usage := `Usage: dieter card create --project PROJECT --board BOARD (--title TITLE | --auto-title) --workspace project|worktree [options]

Options:
  --checkout CHECKOUT       Checkout on the target machine; required if it has several
  --lane todo|running       Todo creates a draft; Running starts immediately
  --auto-title              Save immediately; GPT Spark improves the title in the background
  --prompt TEXT             Initial task brief
  --prompt-file FILE        Read the task brief from FILE or -
  --attach FILE             Attach a file; repeat up to four times
  --provider HARNESS        Harness provider
  --model MODEL             Model for the first turn
  --effort EFFORT           Reasoning or thinking effort
  --provider-option K=V     Provider option; repeat as needed
  --account ID|LABEL        Provider account (default: the provider's default;
                            see dieter provider list)
  --labels LABELS           Comma-separated label IDs
  --workspace MODE          project or worktree
  --branch BRANCH           Optional worktree branch
  --base-branch BRANCH      Optional worktree base branch
  --base-remote REMOTE      Optional board/project remote override
  --remote-publish MODE     manual, pull_request, or push_base
  --vault                   Let this conversation's agent turns use the account
                            vault (fixed at creation; see dieter vault --help)
  --mail                    Let this conversation's agent turns send you mail
                            (fixed at creation; see dieter mail --help)
  --code-review[=false]     Override the account's code review default for
                            this conversation. Change it later with
                            dieter card reviewer (see dieter reviewer --help).
  --memory on|off           Agent memory for this conversation (default: the
                            project's setting; see dieter memory --help)
  --format json|id          Output format

Destination defaults to the running local daemon. Pass global --machine ID|NAME
before the command to create on another enrolled machine.
`
	if chat {
		group = "chat"
		usage = strings.Replace(usage, "card create --project PROJECT --board BOARD", "chat create --project PROJECT", 1)
		usage = strings.Replace(usage, "  --lane todo|running       Todo creates a draft; Running starts immediately\n", "", 1)
		usage = strings.Replace(usage, "  --labels LABELS           Comma-separated label IDs\n", "", 1)
	}
	set := flags(group + " create")
	checkout := set.String("checkout", "", "local checkout ID; required when the project has multiple checkouts here")
	projectRef := set.String("project", "", "project ID or name")
	boardRef := set.String("board", "", "board ID or name")
	title := set.String("title", "", "conversation title")
	autoTitle := set.Bool("auto-title", false, "save immediately; generate a title with GPT Spark in the background")
	lane := set.String("lane", "todo", "todo or running")
	prompt := set.String("prompt", "", "initial task brief")
	promptFile := set.String("prompt-file", "", "initial task brief file")
	var attachmentFiles repeatedStrings
	set.Var(&attachmentFiles, "attach", "attachment file")
	provider := set.String("provider", "", "harness provider")
	modelName := set.String("model", "", "model")
	effort := set.String("effort", "", "reasoning effort")
	providerOptions := parameterFlags{}
	set.Var(&providerOptions, "provider-option", "provider option KEY=VALUE")
	account := set.String("account", "", "provider account ID or label")
	labels := set.String("labels", "", "comma-separated label IDs")
	workspaceMode := set.String("workspace", "", "project or worktree")
	branch := set.String("branch", "", "worktree branch")
	baseBranch := set.String("base-branch", "", "worktree base branch")
	baseRemote := set.String("base-remote", "", "base remote override")
	remotePublish := set.String("remote-publish", "", "manual, pull_request, or push_base")
	vaultAccess := set.Bool("vault", false, "grant agent turns access to the account vault")
	mailAccess := set.Bool("mail", false, "let agent turns send the user mail")
	codeReview := set.Bool("code-review", false, "give agent turns the code reviewer (default: the reviewer setting)")
	memorySwitch := set.String("memory", "", "on or off (default: the project's setting)")
	format := set.String("format", "json", "json or id")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 0 || strings.TrimSpace(*projectRef) == "" || strings.TrimSpace(*workspaceMode) == "" {
		return errors.New("--project and --workspace are required")
	}
	if strings.TrimSpace(*title) == "" && !*autoTitle {
		return errors.New("--title is required unless --auto-title is set")
	}
	if !chat && strings.TrimSpace(*boardRef) == "" {
		return errors.New("--board is required")
	}
	promptValue, err := textValue(*prompt, *promptFile, c.In)
	if err != nil {
		return err
	}
	if *autoTitle && strings.TrimSpace(promptValue) == "" {
		return errors.New("--prompt or --prompt-file is required with --auto-title")
	}
	attachments, err := attachmentParts(attachmentFiles)
	if err != nil {
		return err
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	project, state, err := c.projectState(ctx, *projectRef)
	if err != nil {
		return err
	}
	checkoutID, err := creationCheckoutID(project, *checkout)
	if err != nil {
		return err
	}
	boardID := ""
	if !chat {
		board, err := resolveProtoBoard(state, project.GetId(), *boardRef)
		if err != nil {
			return err
		}
		boardID = board.GetId()
	}
	commandID, err := newCLICardCommandID()
	if err != nil {
		return err
	}
	request := &dieterv1.CreateConversationRequest{CheckoutId: checkoutID,
		ProjectId: project.GetId(), BoardId: boardID, Lane: *lane, Title: *title, Prompt: promptValue,
		Provider: *provider, Model: *modelName, Effort: *effort, ProviderOptions: providerOptions,
		LabelIds: splitCSV(*labels), DeferStart: !chat && *lane != "running", Attachments: messageParts(attachments),
		ClientId: "dieter-cli", CommandId: commandID, WorkspaceMode: *workspaceMode,
		WorkspaceBranch: *branch, WorkspaceBaseBranch: *baseBranch, AutoGenerateTitle: *autoTitle,
		WorkspaceBaseRemote: *baseRemote, RemotePublishMode: *remotePublish, VaultAccess: *vaultAccess, MailAccess: *mailAccess,
	}
	// Left out, the daemon applies the reviewer setting's on-by-default.
	set.Visit(func(f *flag.Flag) {
		if f.Name == "code-review" {
			request.CodeReview = codeReview
		}
	})
	switch strings.TrimSpace(*memorySwitch) {
	case "":
	case "on":
		request.Memory = &[]bool{true}[0]
	case "off":
		request.Memory = &[]bool{false}[0]
	default:
		return errors.New("--memory must be on or off")
	}
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	if request.AccountId, err = providerAccountID(rpcCtx, client, *account); err != nil {
		return err
	}
	var value *dieterv1.Card
	if chat {
		value, err = client.CreateChat(rpcCtx, request)
	} else {
		value, err = client.CreateCard(rpcCtx, request)
	}
	if err != nil {
		return err
	}
	if *format == "id" {
		fmt.Fprintln(c.Out, value.GetId())
		return nil
	}
	return protoJSONOut(c.Out, value)
}

func creationCheckoutID(project *dieterv1.Project, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	targetCheckouts := make([]*dieterv1.Checkout, 0, len(project.GetCheckouts()))
	for _, checkout := range project.GetCheckouts() {
		if checkout.GetDetached() || strings.TrimSpace(checkout.GetPath()) == "" {
			continue
		}
		targetCheckouts = append(targetCheckouts, checkout)
		if requested != "" && checkout.GetId() == requested {
			return checkout.GetId(), nil
		}
	}
	if requested != "" {
		return "", fmt.Errorf(
			"checkout %q is not registered on the target machine; use global --machine to target its owner",
			requested,
		)
	}
	switch len(targetCheckouts) {
	case 0:
		return "", fmt.Errorf(
			"project %q has no checkout on the target machine; use global --machine to target a machine that has one",
			project.GetName(),
		)
	case 1:
		return targetCheckouts[0].GetId(), nil
	default:
		return "", fmt.Errorf(
			"project %q has multiple checkouts on the target machine; pass --checkout CHECKOUT",
			project.GetName(),
		)
	}
}

func (c *CLI) rpcCardList(args []string, chat bool) error {
	group := "card"
	usage := "Usage: dieter card list [--project PROJECT] [--board BOARD] [--lane LANE] [--label LABEL] [--status STATUS] [--query TEXT] [--archived] [--limit N] [--format table|json|jsonl|ids]\n"
	if chat {
		group = "chat"
		usage = "Usage: dieter chat list [--project PROJECT] [--archived] [--format table|json|jsonl|ids]\n"
	}
	set := flags(group + " list")
	project := set.String("project", "", "project ID")
	board := set.String("board", "", "board ID")
	lane := set.String("lane", "", "workflow lane")
	label := set.String("label", "", "label ID")
	runtimeStatus := set.String("status", "", "runtime status")
	query := set.String("query", "", "search query")
	archived := set.Bool("archived", false, "include archived conversations")
	limit := set.Int("limit", 0, "maximum results")
	format := set.String("format", "table", "table, json, jsonl, or ids")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	var items []*dieterv1.Card
	if chat {
		var cardOnly []string
		set.Visit(func(item *flag.Flag) {
			if item.Name == "board" || item.Name == "lane" || item.Name == "label" || item.Name == "status" || item.Name == "query" || item.Name == "limit" {
				cardOnly = append(cardOnly, "--"+item.Name)
			}
		})
		if len(cardOnly) > 0 {
			return fmt.Errorf("chat list does not filter by %s", strings.Join(cardOnly, ", "))
		}
		value, err := client.ListChats(rpcCtx, &dieterv1.ListChatsRequest{IncludeArchived: *archived})
		if err != nil {
			return err
		}
		items = value.GetChats()
		if *project != "" {
			projectValue, _, err := c.projectState(ctx, *project)
			if err != nil {
				return err
			}
			items = slices.DeleteFunc(items, func(item *dieterv1.Card) bool { return item.GetProjectId() != projectValue.GetId() })
		}
	} else {
		if *project == "" && *board != "" {
			selected, _, err := c.boardState(ctx, *board)
			if err != nil {
				return err
			}
			*project, *board = selected.GetProjectId(), selected.GetId()
		}
		value, err := client.GetState(rpcCtx, &dieterv1.GetStateRequest{
			ProjectId: *project, BoardId: *board, Lane: *lane, Runtime: *runtimeStatus,
			Query: *query, LabelId: *label, Limit: int32(*limit),
		})
		if err != nil {
			return err
		}
		items = value.GetCards()
		if *archived {
			items = nil
			projectID := ""
			if *project != "" {
				projectValue, resolveErr := resolveProtoProject(value, *project)
				if resolveErr != nil {
					return resolveErr
				}
				projectID = projectValue.GetId()
			}
			boards := value.GetBoards()
			if *board != "" {
				boardValue, resolveErr := resolveProtoBoard(value, projectID, *board)
				if resolveErr != nil {
					return resolveErr
				}
				boards = []*dieterv1.Board{boardValue}
			}
			for _, boardValue := range boards {
				if projectID != "" && boardValue.GetProjectId() != projectID {
					continue
				}
				archivedCards, err := client.ListArchivedCards(rpcCtx, &dieterv1.BoardRef{BoardId: boardValue.GetId()})
				if err != nil {
					return err
				}
				items = append(items, archivedCards.GetCards()...)
			}
			filtered := items[:0]
			for _, item := range items {
				if *lane != "" && item.GetLane() != *lane || *runtimeStatus != "" && item.GetRuntime() != *runtimeStatus || *label != "" && !slices.Contains(item.GetLabelIds(), *label) {
					continue
				}
				if *query != "" && !strings.Contains(strings.ToLower(item.GetTitle()+"\n"+item.GetInitialPrompt()), strings.ToLower(*query)) {
					continue
				}
				filtered = append(filtered, item)
				if *limit > 0 && len(filtered) >= *limit {
					break
				}
			}
			items = filtered
		}
	}
	if *format == "json" {
		return jsonOut(c.Out, items)
	}
	writer := tabwriter.NewWriter(c.Out, 0, 3, 2, ' ', 0)
	for _, item := range items {
		switch *format {
		case "jsonl":
			if err := protoJSONLine(c.Out, item); err != nil {
				return err
			}
		case "ids":
			fmt.Fprintln(c.Out, item.GetId())
		default:
			fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n", item.GetId(), item.GetLane(), item.GetRuntime(), item.GetProvider(), item.GetTitle())
		}
	}
	return writer.Flush()
}

func (c *CLI) getCard(ctx context.Context, reference string) (*dieterv1.CardDetail, error) {
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return nil, err
	}
	return client.GetCard(rpcCtx, &dieterv1.GetCardRequest{CardId: reference})
}

func (c *CLI) rpcCardShow(args []string, compact bool) error {
	usage := "Usage: dieter card show CARD\n\nShow the conversation with its project and board as JSON, including cumulative\nprovider-reported tokenUsage.\n"
	if compact {
		usage = "Usage: dieter card context CARD\n\nPrint the title, task brief, lane, project instructions, board and workflow, and\ncumulative provider-reported tokenUsage as compact JSON.\n"
	}
	if wantsHelp(args) {
		fmt.Fprint(c.Out, c.scoped(usage))
		return nil
	}
	if len(args) != 1 {
		return errors.New("exactly one CARD is required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	detail, err := c.getCard(ctx, args[0])
	if err != nil {
		return err
	}
	if compact {
		var tokenUsage any
		if u := detail.GetCard().GetTokenUsage(); u != nil {
			tokenUsage = map[string]any{"inputTokens": u.InputTokens, "outputTokens": u.OutputTokens,
				"totalTokens": u.TotalTokens, "reportedMessages": u.ReportedMessages,
				"missingMessages": u.MissingMessages, "partial": u.Partial}
		}
		return jsonOut(c.Out, map[string]any{
			"cardId": detail.GetCard().GetId(), "title": detail.GetCard().GetTitle(), "project": detail.GetProject().GetName(),
			"projectPrompt": detail.GetProject().GetPrompt(), "board": detail.GetBoard().GetName(),
			"workflow": detail.GetBoard().GetWorkflow(), "lane": detail.GetCard().GetLane(),
			"task":       detail.GetCard().GetInitialPrompt(),
			"tokenUsage": tokenUsage,
		})
	}
	return protoJSONOut(c.Out, detail)
}

func (c *CLI) rpcCardTranscript(args []string) error {
	const usage = "Usage: dieter card transcript [--last N] [--before INDEX] CARD\n"
	set := flags("card transcript")
	last := set.Int("last", 30, "message count")
	before := set.Int("before", -1, "exclusive message index")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 {
		return errors.New("exactly one CARD is required")
	}
	request := &dieterv1.GetConversationRequest{CardId: set.Arg(0), Limit: int32(*last)}
	if *before >= 0 {
		value := int32(*before)
		request.Before = &value
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.GetConversation(rpcCtx, request)
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcCardWatch(args []string) error {
	const usage = "Usage: dieter card watch [--last N] [--after-seq N] [--count N] CARD\n\nAn up-to-date --after-seq receives a current metadata acknowledgment without\nresending unchanged messages; this initial frame counts toward --count.\n" + readRecoveryHelp
	set := flags("card watch")
	last := set.Int("last", 30, "message count")
	after := set.Int64("after-seq", 0, "resume sequence")
	count := set.Int("count", 0, "stop after N frames")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 {
		return errors.New("exactly one CARD is required")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	stream, err := client.WatchConversation(rpcCtx, &dieterv1.WatchConversationRequest{CardId: set.Arg(0), Limit: int32(*last), AfterSeq: *after})
	if err != nil {
		return err
	}
	for emitted := 0; ; emitted++ {
		value, err := stream.Recv()
		if err != nil {
			return streamEnd(err, ctx)
		}
		if err := protoJSONLine(c.Out, value); err != nil {
			return err
		}
		if *count > 0 && emitted+1 >= *count {
			return nil
		}
	}
}

func (c *CLI) rpcCardPoll(args []string) error {
	const usage = "Usage: dieter card poll [--last N] [--after-seq N] CARD\n"
	set := flags("card poll")
	last := set.Int("last", 30, "message count")
	after := set.Int64("after-seq", 0, "wait for changes after this sequence")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 {
		return errors.New("exactly one CARD is required")
	}
	request := &dieterv1.PollConversationRequest{CardId: set.Arg(0), Limit: int32(*last)}
	set.Visit(func(item *flag.Flag) {
		if item.Name == "after-seq" {
			request.AfterSeq = after
		}
	})
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.PollConversation(rpcCtx, request)
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcCardToolOutput(args []string) error {
	const usage = "Usage: dieter card tool-output --message MESSAGE --tool-call TOOL [--revision REVISION] CARD\n"
	set := flags("card tool-output")
	messageID := set.String("message", "", "message ID")
	toolCallID := set.String("tool-call", "", "tool-call ID")
	revision := set.String("revision", "", "payload revision")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 || *messageID == "" || *toolCallID == "" {
		return errors.New("CARD, --message, and --tool-call are required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.GetToolOutput(rpcCtx, &dieterv1.GetToolOutputRequest{CardId: set.Arg(0), MessageId: *messageID, ToolCallId: *toolCallID, Revision: *revision})
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcCardPresent(args []string) error {
	const usage = `Usage: dieter card present (--path PATH [--line N] | --url URL) [--title TITLE] CARD

Request presentation in the exact conversation's native workspace pane.
Paths belong to its owning daemon/worktree (relative paths are recommended).
URLs must be HTTP(S). File size is limited to 5 MiB. This does not resume the
agent or guarantee that a connected client has displayed the request.
Returns the durable presentation ID and normalized target as JSON.
Global --machine selects the owning daemon through authenticated direct/relay routes.
`
	set := flags("card present")
	path := set.String("path", "", "file in the conversation's owning workspace")
	url := set.String("url", "", "absolute HTTP(S) URL")
	line := set.Int("line", 0, "one-based file line")
	title := set.String("title", "", "optional pane title (256 characters maximum)")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 || (*path == "") == (*url == "") {
		return errors.New("exact CARD and exactly one --path or --url are required")
	}
	if *line < 0 || *line > 10_000_000 || (*url != "" && *line != 0) {
		return errors.New("--line must be 1–10000000 for a file, or omitted")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.PresentConversationContent(rpcCtx, &dieterv1.PresentConversationContentRequest{CardId: set.Arg(0), Path: *path, Url: *url, Line: int32(*line), Title: *title})
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcCardFork(args []string) error {
	const usage = "Usage: dieter card fork [--at MESSAGE_ID] [--title TITLE] [--format json|id] CARD\n"
	set := flags("card fork")
	messageID := set.String("at", "", "message boundary")
	title := set.String("title", "", "fork title")
	format := set.String("format", "json", "json or id")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 {
		return errors.New("exactly one CARD is required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.ForkChat(rpcCtx, &dieterv1.ForkChatRequest{SourceCardId: set.Arg(0), MessageId: *messageID, Title: *title})
	if err != nil {
		return err
	}
	if *format == "id" {
		fmt.Fprintln(c.Out, value.GetId())
		return nil
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcCardSend(args []string) error {
	const usage = "Usage: dieter card send [--message TEXT|--file FILE] [--attach FILE ...] [--provider P] [--model M] [--effort E] [--provider-option K=V] [--account ID|LABEL] CARD\n\nSend a message as the human. It starts a turn, or queues behind the running turn\nwith its model selection. Model, effort and mutable provider options apply to this\nmessage where supported; the provider stays fixed after the first message. Use\n--effort default to reset reasoning. --account switches the provider account\n(ID or label, see dieter provider list) from this turn on.\n"
	set := flags("card send")
	message := set.String("message", "", "message text")
	file := set.String("file", "", "message file or -")
	var attachmentFiles repeatedStrings
	set.Var(&attachmentFiles, "attach", "attachment file")
	provider := set.String("provider", "", "harness provider")
	modelName := set.String("model", "", "model")
	effort := set.String("effort", "", "reasoning effort")
	providerOptions := parameterFlags{}
	set.Var(&providerOptions, "provider-option", "provider option KEY=VALUE")
	account := set.String("account", "", "provider account ID or label")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 {
		return errors.New("exactly one CARD is required")
	}
	value, err := textValue(*message, *file, c.In)
	if err != nil {
		return err
	}
	parts := []model.UIMessagePart{}
	if value != "" {
		parts = append(parts, model.UIMessagePart{Type: "text", Text: value})
	}
	attachments, err := attachmentParts(attachmentFiles)
	if err != nil {
		return err
	}
	parts = append(parts, attachments...)
	if len(parts) == 0 {
		return errors.New("a message or attachment is required")
	}
	commandID, err := newCLICardCommandID()
	if err != nil {
		return err
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	accountID, err := providerAccountID(rpcCtx, client, *account)
	if err != nil {
		return err
	}
	response, err := client.SendMessage(rpcCtx, &dieterv1.SendMessageRequest{
		CardId: set.Arg(0), Parts: messageParts(parts), Provider: *provider, Model: *modelName,
		Effort: *effort, ProviderOptions: providerOptions, ClientId: "dieter-cli", CommandId: commandID, AccountId: accountID,
	})
	if err != nil {
		return err
	}
	if response.GetQueued() {
		fmt.Fprintln(c.Out, "queued")
	} else {
		fmt.Fprintln(c.Out, "sent")
	}
	return nil
}

func (c *CLI) rpcCardQueue(args []string) error {
	const usage = "Usage: dieter card queue <action>\n\nActions:\n  remove   Remove a message that has not started yet\n"
	if groupHelp(args) {
		fmt.Fprint(c.Out, c.scoped(usage))
		return nil
	}
	if args[0] != "remove" {
		return fmt.Errorf("unknown queue action %q; run `dieter card queue --help`", args[0])
	}
	return c.rpcCardQueueRemove(args[1:])
}

func (c *CLI) rpcCardQueueRemove(args []string) error {
	const usage = "Usage: dieter card queue remove --message MESSAGE_ID CARD\n\nRemoves a queued message and prints its complete content as JSON.\n"
	set := flags("card queue remove")
	messageID := set.String("message", "", "queued message ID")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 || strings.TrimSpace(*messageID) == "" {
		return errors.New("CARD and --message are required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	removed, err := client.RemoveQueuedMessage(rpcCtx, &dieterv1.RemoveQueuedMessageRequest{
		CardId: set.Arg(0), MessageId: *messageID,
	})
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, removed)
}

func (c *CLI) rpcCardMerge(args []string) error {
	const usage = "Usage: dieter card merge --into TARGET CARD\n\nQueue CARD's initial request and attachments in a started target on the same board. The source must be idle with an empty queue. Move it to Done and link it to TARGET. Retries are idempotent; conversations and workspaces are preserved.\n"
	set := flags("card merge")
	target := set.String("into", "", "target card ID")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 || *target == "" {
		return errors.New("CARD and --into TARGET are required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.MergeCard(rpcCtx, &dieterv1.MergeCardRequest{CardId: set.Arg(0), TargetCardId: *target})
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcCardMove(args []string) error {
	const usage = "Usage: dieter card move --lane todo|running|review|done [--after CARD] [--before CARD] [--revision REV] CARD\n"
	set := flags("card move")
	lane := set.String("lane", "", "workflow lane")
	after := set.String("after", "", "place after this card ID (empty means lane start)")
	before := set.String("before", "", "place before this card ID (empty means lane end)")
	revision := set.String("revision", "", "observed placement revision; reject a stale move")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 || *lane == "" {
		return errors.New("CARD and --lane are required")
	}
	request := &dieterv1.MoveCardRequest{CardId: set.Arg(0), Lane: *lane, AfterCardId: *after, BeforeCardId: *before, ExpectedRevision: *revision}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.MoveCard(rpcCtx, request)
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcCardStart(args []string) error {
	const usage = "Usage: dieter card start CARD\n"
	if wantsHelp(args) {
		fmt.Fprint(c.Out, c.scoped(usage))
		return nil
	}
	if len(args) != 1 {
		return errors.New("exactly one CARD is required")
	}
	commandID, err := newCLICardCommandID()
	if err != nil {
		return err
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.StartCard(rpcCtx, &dieterv1.StartCardRequest{CardId: args[0], ClientId: "dieter-cli", CommandId: commandID})
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcCardLabels(args []string) error {
	const usage = "Usage: dieter card labels --set LABELS CARD\n\nLABELS is a comma-separated list of board label IDs; empty clears labels.\n"
	set := flags("card labels")
	labels := set.String("set", "", "comma-separated label IDs")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 {
		return errors.New("exactly one CARD is required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.SetCardLabels(rpcCtx, &dieterv1.SetCardLabelsRequest{CardId: set.Arg(0), LabelIds: splitCSV(*labels)})
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcCardCancel(args []string) error {
	const usage = "Usage: dieter card cancel CARD\n\nRequests cancellation and returns once the active turn has been signaled.\nQueued messages start after that turn finishes cleanup.\n"
	if wantsHelp(args) {
		fmt.Fprint(c.Out, c.scoped(usage))
		return nil
	}
	if len(args) != 1 {
		return errors.New("exactly one CARD is required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	_, err = client.CancelCard(rpcCtx, &dieterv1.GetCardRequest{CardId: args[0]})
	return err
}

func (c *CLI) rpcCardRename(args []string) error {
	const usage = "Usage: dieter card rename --title TITLE CARD\n"
	set := flags("card rename")
	title := set.String("title", "", "new title")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 || strings.TrimSpace(*title) == "" {
		return errors.New("CARD and --title are required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.RenameCard(rpcCtx, &dieterv1.RenameCardRequest{CardId: set.Arg(0), Title: *title})
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcCardUpdate(args []string) error {
	const usage = "Usage: dieter card update [--title TITLE] [--prompt TEXT|--prompt-file FILE] [--provider P] [--model M] [--effort E] [--provider-option K=V] [--account ID|LABEL] CARD\n\nThe task brief and agent settings are editable only before the first turn.\n--account picks the provider account (ID or label, see dieter provider list);\n--account \"\" uses the provider's default. Changing --provider resets it.\n"
	set := flags("card update")
	provider, modelName, effort := &optional{}, &optional{}, &optional{}
	set.Var(provider, "provider", "draft agent")
	set.Var(modelName, "model", "draft model")
	set.Var(effort, "effort", "draft reasoning effort; default for provider default")
	options := parameterFlags{}
	set.Var(&options, "provider-option", "draft provider option KEY=VALUE; repeat to replace options")
	account := &optional{}
	set.Var(account, "account", "draft provider account ID or label; empty for the provider default")
	title, prompt := &optional{}, &optional{}
	set.Var(title, "title", "title")
	set.Var(prompt, "prompt", "initial prompt")
	promptFile := set.String("prompt-file", "", "initial prompt file")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 {
		return errors.New("exactly one CARD is required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	detail, err := c.getCard(ctx, set.Arg(0))
	if err != nil {
		return err
	}
	titleValue := detail.GetCard().GetTitle()
	if title.set {
		titleValue = title.value
	}
	promptValue := detail.GetCard().GetInitialPrompt()
	if *promptFile != "" {
		promptValue, err = textValue("", *promptFile, c.In)
		if err != nil {
			return err
		}
	} else if prompt.set {
		promptValue = prompt.value
	}
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	request := &dieterv1.UpdateCardRequest{CardId: detail.GetCard().GetId(), Title: titleValue, InitialPrompt: promptValue}
	if provider.set || modelName.set || effort.set || len(options) > 0 || account.set {
		card := detail.GetCard()
		config := &dieterv1.DraftAgentSettings{Provider: card.Provider, Model: card.Model, Effort: card.Effort, ProviderOptions: card.ProviderOptions, AccountId: card.ProviderAccountId}
		if config.Effort == "" {
			config.Effort = "default"
		}
		if provider.set {
			config.Provider = provider.value
			config.Model = ""
			config.Effort = ""
			config.ProviderOptions = nil
			// Accounts belong to one provider.
			config.AccountId = ""
		}
		if modelName.set {
			config.Model = modelName.value
			config.Effort = ""
			config.ProviderOptions = nil
		}
		if effort.set {
			config.Effort = effort.value
		}
		if len(options) > 0 {
			config.ProviderOptions = options
		}
		if account.set {
			if config.AccountId, err = providerAccountID(rpcCtx, client, account.value); err != nil {
				return err
			}
		}
		request.AgentSettings = config
	}
	value, err := client.UpdateCard(rpcCtx, request)
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcCardArchive(args []string, archived bool) error {
	action := "archive"
	if !archived {
		action = "unarchive"
	}
	usage := fmt.Sprintf("Usage: dieter card %s CARD\n\n", action)
	if archived {
		usage += "Worktrees are kept by default. Enable project cleanup with project update\n--delete-worktrees-on-archive=true to reclaim idle, clean managed worktrees.\nIgnored files and build output are permanently removed; branches and history remain.\nDirty, busy, locked, or detached worktrees are retained and retried.\nUnarchive before resuming; Restore recreates committed files only after deletion.\n"
	} else {
		usage += "The worktree is recreated from its retained branch on the next workspace access.\n"
	}
	if wantsHelp(args) {
		fmt.Fprint(c.Out, c.scoped(usage))
		return nil
	}
	if len(args) != 1 {
		return errors.New("exactly one CARD is required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.ArchiveCard(rpcCtx, &dieterv1.ArchiveCardRequest{CardId: args[0], Archived: archived})
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcCardWorkspace(args []string) error {
	const usage = "Usage: dieter card workspace --mode project|worktree [--branch BRANCH] [--base-branch BRANCH] [--base-remote REMOTE] [--remote-publish manual|pull_request|push_base] CARD\n"
	set := flags("card workspace")
	mode := set.String("mode", "", "project or worktree")
	branch := set.String("branch", "", "worktree branch")
	baseBranch := set.String("base-branch", "", "worktree base branch")
	baseRemote := set.String("base-remote", "", "base remote override")
	remotePublish := set.String("remote-publish", "", "manual, pull_request, or push_base")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 || *mode == "" {
		return errors.New("CARD and --mode are required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.UpdateConversationWorkspace(rpcCtx, &dieterv1.UpdateConversationWorkspaceRequest{
		CardId: set.Arg(0), Mode: *mode, Branch: *branch, BaseBranch: *baseBranch,
		BaseRemote: *baseRemote, RemotePublishMode: *remotePublish,
	})
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcChatPin(args []string, pinned bool) error {
	action := "pin"
	if !pinned {
		action = "unpin"
	}
	usage := fmt.Sprintf("Usage: dieter chat %s CHAT\n", action)
	if wantsHelp(args) {
		fmt.Fprint(c.Out, c.scoped(usage))
		return nil
	}
	if len(args) != 1 {
		return errors.New("exactly one CHAT is required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.PinChat(rpcCtx, &dieterv1.PinChatRequest{CardId: args[0], Pinned: pinned})
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcCardRead(args []string) error {
	const usage = "Usage: dieter card read --response-seq SEQ CARD\n\nMark the displayed model response as seen. Use responseSeq from show; a stale\nreceipt cannot clear a newer reply.\n"
	set := flags("card read")
	seq := set.Int64("response-seq", 0, "sequence of the displayed completed response")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 || *seq <= 0 {
		return errors.New("CARD and a positive --response-seq are required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	card, err := client.MarkConversationRead(rpcCtx, &dieterv1.MarkConversationReadRequest{CardId: set.Arg(0), ResponseSeq: *seq})
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, card)
}

func (c *CLI) rpcCardMCP(args []string) error {
	const usage = `Usage: dieter card mcp [--action status|start|finish|cancel] [--server NAME] [--login ID] CARD

Use --machine to target the owning daemon. Start returns a browser approval link
only on a terminal. The card UI can reopen it. Finish reads the callback URL from private stdin only. Never
paste it in chat or pass it as an argument. Finish and cancel require --login.
A successful connection requires a verified whoami call. No turn is replayed.
For a blocked connection, start with --tool NAME --operation UNIQUE_ID to hold
one undispatched operation. Provide its JSON object on private stdin. Finish
with --approve UNIQUE_ID only after reviewing the operation in the card UI.
`
	set := flags("card mcp")
	action := set.String("action", "status", "operation")
	server := set.String("server", "", "configured server")
	login := set.String("login", "", "login ID")
	tool := set.String("tool", "", "pending tool name")
	operation := set.String("operation", "", "stable idempotency key")
	approve := set.String("approve", "", "approve one pending operation")
	help, err := parse(set, args, c.scoped(usage), c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 || !slices.Contains([]string{"status", "start", "finish", "cancel"}, *action) || *action != "status" && *server == "" || (*action == "finish" || *action == "cancel") && *login == "" {
		return errors.New(usage)
	}
	req := &dieterv1.MCPReconnectRequest{CardId: set.Arg(0), Action: *action, Server: *server, LoginId: *login}
	if (*tool == "") != (*operation == "") || *tool != "" && *action != "start" || *approve != "" && *action != "finish" {
		return errors.New(usage)
	}
	if *action == "finish" || *tool != "" {
		if c.In == nil {
			return errors.New("private stdin required")
		}
		if file, ok := c.In.(*os.File); ok {
			if info, e := file.Stat(); e != nil || info.Mode()&os.ModeCharDevice != 0 {
				return errors.New("use a private pipe for the callback")
			}
		}
		data, e := io.ReadAll(io.LimitReader(c.In, 16385))
		if e != nil || len(data) > 16384 || len(data) == 0 {
			return errors.New("invalid callback input")
		}
		if *action == "finish" {
			req.Callback = strings.TrimSpace(string(data))
			req.ApproveOperation = *approve
		} else {
			req.Pending = &dieterv1.MCPPendingCall{Tool: *tool, OperationId: *operation, ArgumentsJson: string(data)}
		}
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.MCPReconnect(rpcCtx, req)
	if err != nil {
		return err
	}
	interactive := false
	if file, ok := c.Out.(*os.File); ok {
		if info, e := file.Stat(); e == nil {
			interactive = info.Mode()&os.ModeCharDevice != 0
		}
	}
	for _, row := range value.Connections {
		if row.Pending != nil {
			row.Pending.ArgumentsJson = ""
		}
		if !interactive || *action != "start" || row.Server != *server {
			row.AuthorizationUrl = ""
		}
	}
	return protoJSONOut(c.Out, value)
}
