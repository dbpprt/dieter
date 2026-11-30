package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"github.com/dbpprt/dieter/internal/transport/dieterclient"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

const harnessListUsage = `Usage: dieter harness list [--account ID|LABEL] [--format table|json|jsonl|ids]

List the target machine's harnesses (this one, or global --machine ID|NAME):
each harness's ID, default model and name, then, for Claude Code, Codex and
Oh My Pi, the models of each provider account signed in there, as the
provider lists them for that login. "default" marks the model the provider
recommends, "older" an earlier version of a model the account also offers
newer, and "stale" a list whose last refresh failed (the last list read).
Accounts without a list on that machine yet use the harness's own models.
--account shows only that account's models. json and jsonl print the
catalog; each harness's accountModels hold the lists.
`

func (c *CLI) harnessCommand(args []string) error {
	if groupHelp(args) {
		fmt.Fprint(c.Out, harnessListUsage)
		return nil
	}
	if args[0] != "list" && args[0] != "ls" {
		return fmt.Errorf("unknown harness action %q", args[0])
	}
	set := flags("harness list")
	format := set.String("format", "table", "table, json, jsonl, or ids")
	account := set.String("account", "", "show only this provider account's models (ID or label)")
	help, err := parse(set, args[1:], harnessListUsage, c.Out)
	if help || err != nil {
		return err
	}
	if set.NArg() != 0 {
		return errors.New(harnessListUsage)
	}
	if err := checkFormat(*format, "table", "json", "jsonl", "ids"); err != nil {
		return err
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	catalog, err := client.GetHarnesses(rpcCtx, &emptypb.Empty{})
	if err != nil {
		return err
	}
	labels := map[string]string{}
	if strings.TrimSpace(*account) != "" {
		selected, err := resolveProviderAccount(rpcCtx, client, *account)
		if err != nil {
			return err
		}
		labels[selected.GetId()] = selected.GetLabel()
		catalog = proto.Clone(catalog).(*dieterv1.HarnessCatalog)
		for _, item := range catalog.GetHarnesses() {
			item.AccountModels = accountModelsOf(item, selected.GetId())
		}
	} else if *format == "table" && catalogHasAccountModels(catalog) {
		labels = providerLabels(rpcCtx, client)
	}
	switch *format {
	case "json":
		return protoJSONOut(c.Out, catalog)
	case "jsonl":
		for _, item := range catalog.GetHarnesses() {
			if err := protoJSONLine(c.Out, item); err != nil {
				return err
			}
		}
		return nil
	case "ids":
		for _, item := range catalog.GetHarnesses() {
			fmt.Fprintln(c.Out, item.GetId())
		}
		return nil
	}
	for _, item := range catalog.GetHarnesses() {
		fmt.Fprintf(c.Out, "%s\t%s\t%s\n", item.GetId(), item.GetDefaultModel(), item.GetName())
		for _, list := range item.GetAccountModels() {
			fmt.Fprintf(c.Out, "  %s\n", accountModelsHeading(list, labels[list.GetAccountId()]))
			if err := accountModelsTable(c.Out, "    ", list); err != nil {
				return err
			}
		}
	}
	return nil
}

func catalogHasAccountModels(catalog *dieterv1.HarnessCatalog) bool {
	for _, item := range catalog.GetHarnesses() {
		if len(item.GetAccountModels()) > 0 {
			return true
		}
	}
	return false
}

func accountModelsOf(item *dieterv1.Harness, accountID string) []*dieterv1.HarnessAccountModels {
	var lists []*dieterv1.HarnessAccountModels
	for _, list := range item.GetAccountModels() {
		if list.GetAccountId() == accountID {
			lists = append(lists, list)
		}
	}
	return lists
}

// providerLabels names the accounts of the account model lists; without
// them the lists show account IDs only.
func providerLabels(ctx context.Context, client dieterclient.Client) map[string]string {
	labels := map[string]string{}
	response, err := client.ListProviderAccounts(ctx, &dieterv1.ListProviderAccountsRequest{})
	if err != nil {
		return labels
	}
	for _, account := range response.GetAccounts() {
		labels[account.GetId()] = account.GetLabel()
	}
	return labels
}

// accountModelsHeading is "Work (pa_…) · read 2026-11-29T10:00:00Z · stale".
func accountModelsHeading(list *dieterv1.HarnessAccountModels, label string) string {
	parts := []string{list.GetAccountId()}
	if label != "" {
		parts = []string{label + " (" + list.GetAccountId() + ")"}
	}
	if list.GetFetchedAt() != "" {
		parts = append(parts, "read "+list.GetFetchedAt())
	}
	if list.GetStale() {
		parts = append(parts, "stale")
	}
	return strings.Join(parts, " · ")
}

// accountModelsTable prints one account's models: ID, name, efforts ("-"
// for a model without an effort setting) and the default and older marks.
func accountModelsTable(out io.Writer, indent string, list *dieterv1.HarnessAccountModels) error {
	writer := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	for _, model := range list.GetModels() {
		fmt.Fprintf(writer, "%s%s\t%s\t%s\t%s\n", indent, model.GetId(), model.GetName(), orDash(strings.Join(model.GetEfforts(), ",")), accountModelNote(list, model))
	}
	return writer.Flush()
}

func accountModelNote(list *dieterv1.HarnessAccountModels, model *dieterv1.HarnessModel) string {
	var notes []string
	if model.GetId() == list.GetDefaultModel() {
		notes = append(notes, "default")
	}
	if model.GetOlder() {
		notes = append(notes, "older")
	}
	return strings.Join(notes, ",")
}

func (c *CLI) providerModels(args []string) error {
	const usage = `Usage: dieter provider models ACCOUNT [--refresh] [--format text|json]

Show the models ACCOUNT offers on the target machine (this one, or global
--machine ID|NAME), per harness: the list Claude Code or Codex gives for the
login signed in there, and those of its models Oh My Pi can run, under Oh My
Pi's names. Each machine reads an account's list with its plan usage, at
most hourly, and right after a sign-in. --refresh reads usage and models now.
"default" marks the model the provider recommends, "older" an earlier
version; EFFORTS "-" is a model that takes no effort setting. A stale list
is the last one read: its refresh failed. json prints the catalog of the
harnesses with a list for ACCOUNT, each with only that account's list.
`
	set := flags("provider models")
	refresh := set.Bool("refresh", false, "read usage and models now on the target machine")
	format := set.String("format", "text", "text or json")
	if help, err := parse(set, args, usage, c.Out); help || err != nil {
		return err
	}
	if set.NArg() != 1 {
		return errors.New(usage)
	}
	if err := checkFormat(*format, "text", "json"); err != nil {
		return err
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	account, err := resolveProviderAccount(rpcCtx, client, set.Arg(0))
	if err != nil {
		return err
	}
	if *refresh {
		refreshCtx, cancelRefresh := context.WithTimeout(context.Background(), c.connectionTimeout())
		refreshed, err := client.RefreshProviderUsage(refreshCtx, &dieterv1.RefreshProviderUsageRequest{AccountId: account.GetId()})
		cancelRefresh()
		if err != nil {
			return err
		}
		account = refreshed
	}
	catalog, err := client.GetHarnesses(rpcCtx, &emptypb.Empty{})
	if err != nil {
		return err
	}
	filtered := &dieterv1.HarnessCatalog{}
	for _, item := range catalog.GetHarnesses() {
		if lists := accountModelsOf(item, account.GetId()); len(lists) > 0 {
			filtered.Harnesses = append(filtered.Harnesses, &dieterv1.Harness{Id: item.GetId(), Name: item.GetName(), AccountModels: lists})
		}
	}
	if len(filtered.GetHarnesses()) == 0 {
		switch account.GetMethod() {
		case dieterv1.ProviderLoginMethod_PROVIDER_LOGIN_METHOD_SIWC, dieterv1.ProviderLoginMethod_PROVIDER_LOGIN_METHOD_ENVIRONMENT:
			return fmt.Errorf("%q (%s) has no model list of its own; its turns use the harness's models (dieter harness list)", account.GetLabel(), providerMethodName(account.GetMethod()))
		}
		if login := providerTargetLogin(account, c.targetDaemonID()); c.targetDaemonID() != "" && login.GetState() != dieterv1.ProviderLoginState_PROVIDER_LOGIN_STATE_SIGNED_IN {
			return fmt.Errorf("%q is not signed in on %s, which keeps model lists only for its own logins", account.GetLabel(), c.targetMachine())
		}
		return fmt.Errorf("%q has no model list on %s yet; Dieter reads it with the account's usage (try --refresh)", account.GetLabel(), c.targetMachine())
	}
	if *format == "json" {
		return protoJSONOut(c.Out, filtered)
	}
	first := filtered.GetHarnesses()[0].GetAccountModels()[0]
	heading := fmt.Sprintf("Models of %q (%s) on %s", account.GetLabel(), providerKindName(account.GetProvider()), c.targetMachine())
	if first.GetFetchedAt() != "" {
		heading += ", read " + first.GetFetchedAt()
	}
	if first.GetStale() {
		heading += " (stale: the last refresh failed)"
	}
	fmt.Fprintln(c.Out, heading+".")
	writer := tabwriter.NewWriter(c.Out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "\nHARNESS\tMODEL\tNAME\tEFFORTS\tNOTE")
	for _, item := range filtered.GetHarnesses() {
		for _, list := range item.GetAccountModels() {
			for _, model := range list.GetModels() {
				fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n", item.GetId(), model.GetId(), model.GetName(), orDash(strings.Join(model.GetEfforts(), ",")), accountModelNote(list, model))
			}
		}
	}
	return writer.Flush()
}
