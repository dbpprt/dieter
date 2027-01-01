package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"text/tabwriter"

	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"github.com/dbpprt/dieter/internal/transport/dieterclient"
)

const scheduleHelp = `Usage: dieter schedule <action>

Actions:
  create                 Create a recurring project schedule
  list                   List one bounded page of schedules
  show SCHEDULE          Show a schedule and recent occurrences
  preview                Preview cron occurrence times
  update SCHEDULE        Replace a schedule definition
  run SCHEDULE           Dispatch one manual occurrence
  pause SCHEDULE         Disable automatic occurrences
  resume SCHEDULE        Enable automatic occurrences
  runs SCHEDULE          List one bounded page of occurrence history
  delete SCHEDULE        Delete the definition; cards and history remain
`

func (c *CLI) rpcSchedule(args []string) error {
	if groupHelp(args) {
		fmt.Fprint(c.Out, scheduleHelp)
		return nil
	}
	switch args[0] {
	case "create", "add":
		return c.rpcScheduleEdit(args[1:], nil)
	case "list", "ls":
		return c.rpcScheduleList(args[1:])
	case "show":
		return c.rpcScheduleShow(args[1:])
	case "preview":
		return c.rpcSchedulePreview(args[1:])
	case "update", "edit":
		return c.rpcScheduleUpdate(args[1:])
	case "run":
		return c.rpcScheduleRefAction("run", args[1:])
	case "pause", "resume":
		return c.rpcScheduleRefAction(args[0], args[1:])
	case "runs":
		return c.rpcScheduleRuns(args[1:])
	case "delete", "remove", "rm":
		return c.rpcScheduleRefAction("delete", args[1:])
	default:
		return fmt.Errorf("unknown schedule action %q; run `dieter schedule --help`", args[0])
	}
}

func (c *CLI) resolveSchedule(rpcCtx context.Context, client dieterclient.Client, reference string) (*dieterv1.Schedule, error) {
	pageToken := ""
	var matches []*dieterv1.Schedule
	for {
		value, err := client.ListSchedules(rpcCtx, &dieterv1.ListSchedulesRequest{PageSize: 100, PageToken: pageToken})
		if err != nil {
			return nil, err
		}
		for _, item := range value.GetSchedules() {
			if item.GetId() == reference {
				return client.GetSchedule(rpcCtx, &dieterv1.ScheduleRef{ScheduleId: item.GetId()})
			}
			if strings.EqualFold(item.GetName(), reference) {
				matches = append(matches, item)
			}
		}
		pageToken = value.GetNextPageToken()
		if pageToken == "" {
			break
		}
	}
	if len(matches) == 1 {
		return client.GetSchedule(rpcCtx, &dieterv1.ScheduleRef{ScheduleId: matches[0].GetId()})
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("schedule name %q is ambiguous; use its exact ID", reference)
	}
	return nil, fmt.Errorf("schedule %q was not found on the target daemon", reference)
}

func (c *CLI) rpcScheduleList(args []string) error {
	const usage = "Usage: dieter schedule list [--project PROJECT] [--page-size N] [--page-token TOKEN] [--format table|json|jsonl|ids]\n"
	set := flags("schedule list")
	projectRef := set.String("project", "", "project ID or unique name")
	pageSize := set.Int("page-size", 50, "schedules per page (maximum 100)")
	pageToken := set.String("page-token", "", "opaque token returned by the preceding page")
	format := set.String("format", "table", "table, json, jsonl, or ids")
	help, err := parse(set, args, usage, c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 0 {
		return errors.New("schedule list does not accept positional arguments")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	projectID := ""
	if strings.TrimSpace(*projectRef) != "" {
		state, readErr := client.GetState(rpcCtx, &dieterv1.GetStateRequest{})
		if readErr != nil {
			return readErr
		}
		project, resolveErr := resolveProtoProject(state, *projectRef)
		if resolveErr != nil {
			return resolveErr
		}
		projectID = project.GetId()
	}
	value, err := client.ListSchedules(rpcCtx, &dieterv1.ListSchedulesRequest{ProjectId: projectID, PageSize: int32(*pageSize), PageToken: *pageToken})
	if err != nil {
		return err
	}
	if *format == "json" {
		return protoJSONOut(c.Out, value)
	}
	writer := tabwriter.NewWriter(c.Out, 0, 3, 2, ' ', 0)
	if *format == "table" {
		fmt.Fprintln(writer, "ID\tSTATE\tNEXT RUN\tNAME")
	}
	for _, item := range value.GetSchedules() {
		switch *format {
		case "jsonl":
			if err := protoJSONLine(c.Out, item); err != nil {
				return err
			}
		case "ids":
			fmt.Fprintln(c.Out, item.GetId())
		default:
			state := "paused"
			if item.GetEnabled() {
				state = "enabled"
			}
			fmt.Fprintf(writer, "%s\t%s\t%s\t%s\n", item.GetId(), state, item.GetNextRunAt(), item.GetName())
		}
	}
	if *format == "table" && value.GetNextPageToken() != "" {
		fmt.Fprintf(writer, "\nNEXT PAGE\t%s\t\t\n", value.GetNextPageToken())
	}
	return writer.Flush()
}

func (c *CLI) rpcScheduleShow(args []string) error {
	const usage = "Usage: dieter schedule show [--runs N] SCHEDULE\n"
	set := flags("schedule show")
	runLimit := set.Int("runs", 10, "recent occurrence count")
	help, err := parse(set, args, usage, c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 {
		return errors.New("exactly one SCHEDULE is required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	item, err := c.resolveSchedule(rpcCtx, client, set.Arg(0))
	if err != nil {
		return err
	}
	runs, err := client.ListScheduleRuns(rpcCtx, &dieterv1.ListScheduleRunsRequest{ScheduleId: item.GetId(), PageSize: int32(*runLimit)})
	if err != nil {
		return err
	}
	return jsonOut(c.Out, map[string]any{"schedule": item, "runs": runs.GetRuns()})
}

func (c *CLI) rpcSchedulePreview(args []string) error {
	const usage = "Usage: dieter schedule preview --cron EXPRESSION [--timezone AREA/LOCATION] [--count N]\n"
	set := flags("schedule preview")
	expression := set.String("cron", "", "five-field cron expression")
	timezone := set.String("timezone", "UTC", "IANA timezone")
	count := set.Int("count", 5, "number of future times")
	help, err := parse(set, args, usage, c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 0 || strings.TrimSpace(*expression) == "" {
		return errors.New("--cron is required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.PreviewSchedule(rpcCtx, &dieterv1.PreviewScheduleRequest{Cron: *expression, Timezone: *timezone, Count: int32(*count)})
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcScheduleUpdate(args []string) error {
	if wantsHelp(args) {
		return c.rpcScheduleEdit(args, &dieterv1.Schedule{})
	}
	if len(args) == 0 {
		return errors.New("SCHEDULE is required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	current, err := c.resolveSchedule(rpcCtx, client, args[len(args)-1])
	if err != nil {
		return err
	}
	return c.rpcScheduleEdit(args, current)
}

func (c *CLI) rpcScheduleEdit(args []string, current *dieterv1.Schedule) error {
	updating := current != nil
	actionName := "create"
	if updating {
		actionName = "update"
	}
	usage := fmt.Sprintf(`Usage: dieter schedule %s --project PROJECT --board BOARD --name NAME --cron EXPRESSION --title TITLE --prompt TEXT [options]%s

Options:
  --timezone AREA/LOCATION           IANA timezone (default UTC)
  --action draft|run                 Create a draft or immediately run it
  --workspace project|worktree       Conversation workspace selection
  --labels ID,ID                     Board-label IDs
  --provider HARNESS --model MODEL --effort EFFORT
  --provider-option KEY=VALUE        Repeatable harness option
  --account ID|LABEL                 Provider account (dieter provider list);
                                     empty uses the provider's default
  --enabled=true|false
  --open-card skip_if_open|always
  --vault=true|false                 Cards it creates may use the account vault
  --mail=true|false                  Cards it creates may send you mail (dieter mail --help)
  --code-review=true|false           Give scheduled cards the reviewer. New schedules use the
                                     account default. Updates keep the existing choice.
`, actionName, map[bool]string{true: " SCHEDULE"}[updating])
	defaults := &dieterv1.Schedule{Enabled: true, Cron: "0 9 * * 1-5", Timezone: "UTC", Action: "draft", OpenCardPolicy: "skip_if_open", MisfirePolicy: "latest", WorkspaceMode: "worktree"}
	if current != nil && current.GetId() != "" {
		defaults = current
	}
	set := flags("schedule " + actionName)
	project := set.String("project", defaults.GetProjectId(), "project ID or unique name")
	checkout := set.String("checkout", defaults.GetCheckoutId(), "execution checkout ID on the target machine")
	board := set.String("board", defaults.GetBoardId(), "board ID or unique name")
	name := set.String("name", defaults.GetName(), "schedule name")
	description := set.String("description", defaults.GetDescription(), "schedule description")
	expression := set.String("cron", defaults.GetCron(), "five-field cron")
	timezone := set.String("timezone", defaults.GetTimezone(), "IANA timezone")
	action := set.String("action", defaults.GetAction(), "draft or run")
	workspaceMode := set.String("workspace", defaults.GetWorkspaceMode(), "project or worktree")
	title := set.String("title", defaults.GetTitleTemplate(), "card title template")
	prompt := set.String("prompt", defaults.GetPromptTemplate(), "card prompt template")
	promptFile := set.String("prompt-file", "", "prompt template file or -")
	provider := set.String("provider", defaults.GetProvider(), "harness provider")
	modelName := set.String("model", defaults.GetModel(), "model")
	effort := set.String("effort", defaults.GetEffort(), "reasoning effort")
	labels := set.String("labels", strings.Join(defaults.GetLabelIds(), ","), "label IDs")
	enabled := set.Bool("enabled", defaults.GetEnabled(), "enabled")
	openCard := set.String("open-card", defaults.GetOpenCardPolicy(), "open-card policy")
	vaultAccess := set.Bool("vault", defaults.GetVaultAccess(), "cards created by this schedule may use the account vault")
	mailAccess := set.Bool("mail", defaults.GetMailAccess(), "cards created by this schedule may send the user mail")
	codeReview := set.Bool("code-review", defaults.GetCodeReview(), "cards created by this schedule get the code reviewer")
	account := set.String("account", defaults.GetAccountId(), "provider account ID or label")

	providerOptions := parameterFlags{}
	for key, value := range defaults.GetProviderOptions() {
		providerOptions[key] = value
	}
	set.Var(&providerOptions, "provider-option", "provider option KEY=VALUE; repeatable")
	help, err := parse(set, args, usage, c.Out)
	if help || err != nil {
		return err
	}
	if updating && defaults.GetId() == "" {
		return nil
	}
	if (!updating && set.NArg() != 0) || (updating && (set.NArg() != 1 || set.Arg(0) != defaults.GetId())) {
		return errors.New("unexpected positional arguments")
	}
	promptInline := *prompt
	if *promptFile != "" {
		explicit := false
		set.Visit(func(item *flag.Flag) { explicit = explicit || item.Name == "prompt" })
		if !explicit {
			promptInline = ""
		}
	}
	promptValue, err := textValue(promptInline, *promptFile, c.In)
	if err != nil {
		return err
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	projectValue, state, err := c.projectState(ctx, *project)
	if err != nil {
		return err
	}
	boardValue, err := resolveProtoBoard(state, projectValue.GetId(), *board)
	if err != nil {
		return err
	}
	// Only new schedules can inherit the account default.
	var reviewChoice *bool
	if updating {
		reviewChoice = codeReview
	}
	// Only a given --account is resolved; an unchanged one stays as saved.
	accountID, accountGiven := *account, false
	set.Visit(func(item *flag.Flag) {
		accountGiven = accountGiven || item.Name == "account"
		if item.Name == "code-review" {
			reviewChoice = codeReview
		}
	})
	if accountGiven {
		if accountID, err = providerAccountID(rpcCtx, client, *account); err != nil {
			return err
		}
	}
	draft := &dieterv1.ScheduleDraft{CheckoutId: *checkout, ProjectId: projectValue.GetId(), BoardId: boardValue.GetId(), Name: *name, Description: *description, Cron: *expression, Timezone: *timezone, Enabled: *enabled, Action: *action, TitleTemplate: *title, PromptTemplate: promptValue, Provider: *provider, Model: *modelName, Effort: *effort, LabelIds: splitCSV(*labels), OpenCardPolicy: *openCard, MisfirePolicy: "latest", ProviderOptions: map[string]string(providerOptions), WorkspaceMode: *workspaceMode, VaultAccess: *vaultAccess, MailAccess: *mailAccess, CodeReview: reviewChoice, AccountId: accountID}
	request := &dieterv1.SaveScheduleRequest{Schedule: draft}
	var value *dieterv1.Schedule
	if updating {
		request.ScheduleId = defaults.GetId()
		value, err = client.UpdateSchedule(rpcCtx, request)
	} else {
		value, err = client.CreateSchedule(rpcCtx, request)
	}
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}

func (c *CLI) rpcScheduleRefAction(action string, args []string) error {
	usage := fmt.Sprintf("Usage: dieter schedule %s SCHEDULE\n", action)
	if wantsHelp(args) {
		fmt.Fprint(c.Out, usage)
		return nil
	}
	if len(args) != 1 {
		return errors.New("exactly one SCHEDULE is required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	item, err := c.resolveSchedule(rpcCtx, client, args[0])
	if err != nil {
		return err
	}
	switch action {
	case "run":
		value, err := client.RunSchedule(rpcCtx, &dieterv1.ScheduleRef{ScheduleId: item.GetId()})
		if err != nil {
			return err
		}
		return protoJSONOut(c.Out, value)
	case "pause", "resume":
		value, err := client.SetScheduleEnabled(rpcCtx, &dieterv1.SetScheduleEnabledRequest{ScheduleId: item.GetId(), Enabled: action == "resume"})
		if err != nil {
			return err
		}
		return protoJSONOut(c.Out, value)
	case "delete":
		_, err := client.DeleteSchedule(rpcCtx, &dieterv1.ScheduleRef{ScheduleId: item.GetId()})
		return err
	default:
		return fmt.Errorf("unsupported schedule action %q", action)
	}
}

func (c *CLI) rpcScheduleRuns(args []string) error {
	const usage = "Usage: dieter schedule runs [--page-size N] [--page-token TOKEN] SCHEDULE\n"
	set := flags("schedule runs")
	pageSize := set.Int("page-size", 50, "occurrences per page (maximum 100)")
	pageToken := set.String("page-token", "", "opaque token returned by the preceding page")
	help, err := parse(set, args, usage, c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 1 {
		return errors.New("exactly one SCHEDULE is required")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	scheduleID := set.Arg(0)
	if !strings.HasPrefix(scheduleID, "sch_") {
		item, resolveErr := c.resolveSchedule(rpcCtx, client, scheduleID)
		if resolveErr != nil {
			return resolveErr
		}
		scheduleID = item.GetId()
	}
	value, err := client.ListScheduleRuns(rpcCtx, &dieterv1.ListScheduleRunsRequest{ScheduleId: scheduleID, PageSize: int32(*pageSize), PageToken: *pageToken})
	if err != nil {
		return err
	}
	return protoJSONOut(c.Out, value)
}
