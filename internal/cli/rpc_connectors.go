package cli

import (
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"

	gatewayv1 "github.com/dbpprt/dieter/internal/gen/dieter/gateway/v1"
	dieterv1 "github.com/dbpprt/dieter/internal/gen/dieter/v1"
	"google.golang.org/protobuf/types/known/emptypb"
)

const connectorHelp = `Usage: dieter connector <action> [options]

Connectors are AI apps, such as Claude and ChatGPT, that you connected to
your Dieter account through the gateway's MCP endpoint (GATEWAY/mcp). A
connected app has one tool, "dieter", which runs this CLI as you on one of
your online machines: every command works, including terminals and agent
turns. Connecting signs you in with GitHub and shows an approval code; type
it here on a trusted machine to approve. Only approve a code you see on a
connection you started yourself.

Actions:
  list       List connected apps
  review     Show the connection that waits with CODE, without approving it
  approve    Approve the connection that shows CODE
  revoke     Disconnect an app; its tokens stop working at once
  machines   Show or set which machines serve connector calls first
  log        List the connector calls this machine ran

Every action accepts --machine ID|NAME. Agent turns cannot manage connectors.
A machine started with DIETER_CONNECTORS=0 never serves connector calls.
`

func (c *CLI) rpcConnector(args []string) error {
	if groupHelp(args) {
		fmt.Fprint(c.Out, connectorHelp)
		return nil
	}
	actions := map[string]func([]string) error{
		"list": c.connectorList, "ls": c.connectorList, "review": c.connectorReview, "approve": c.connectorApprove,
		"revoke": c.connectorRevoke, "machines": c.connectorMachines, "log": c.connectorLog,
	}
	action, ok := actions[args[0]]
	if !ok {
		return fmt.Errorf("unknown connector action %q; run `dieter connector --help`", args[0])
	}
	return action(args[1:])
}

// connectorMutation refuses agent turns before contacting any daemon: a turn
// token is only sent to the local daemon, so --machine would otherwise hide it.
func (c *CLI) connectorMutation() error {
	if c.env.TurnToken != "" {
		return errors.New("agents cannot manage connectors; ask the operator")
	}
	return nil
}

func connectorTable(c *CLI, connectors []*dieterv1.Connector) error {
	if len(connectors) == 0 {
		fmt.Fprintln(c.Out, "No app is connected. Add GATEWAY/mcp as a custom connector in Claude or ChatGPT to connect one.")
		return nil
	}
	writer := tabwriter.NewWriter(c.Out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "ID\tAPP\tCLIENT\tLOGIN\tAPPROVED BY\tCREATED\tLAST USED")
	for _, connector := range connectors {
		lastUsed := connector.GetLastUsedAt()
		if lastUsed == "" {
			lastUsed = "never"
		} else if connector.GetLastDaemonId() != "" {
			lastUsed += " on " + connector.GetLastDaemonId()
		}
		fmt.Fprintf(writer, "%s\t%s\t%s\t@%s\t%s\t%s\t%s\n", connector.GetId(), connector.GetClientName(), connector.GetClientHost(),
			connector.GetLogin(), connector.GetApproverDaemonId(), connector.GetCreatedAt(), lastUsed)
	}
	return writer.Flush()
}

func (c *CLI) connectorList(args []string) error {
	const usage = `Usage: dieter connector list [--format text|json]

List the apps connected to this account, with the machine that approved each
and when it was last used.
`
	set := flags("connector list")
	format := set.String("format", "text", "text or json")
	if help, err := parse(set, args, usage, c.Out); help || err != nil {
		return err
	}
	if set.NArg() != 0 {
		return errors.New("connector list does not accept arguments")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.ListConnectors(rpcCtx, &dieterv1.ListConnectorsRequest{})
	if err != nil {
		return err
	}
	if *format == "json" {
		return protoJSONOut(c.Out, value)
	}
	return connectorTable(c, value.GetConnectors())
}

func (c *CLI) connectorReview(args []string) error {
	const usage = `Usage: dieter connector review [--format text|json] CODE

Show which app waits for approval with CODE and which GitHub account started
it, without approving it.
`
	set := flags("connector review")
	format := set.String("format", "text", "text or json")
	if help, err := parse(set, args, usage, c.Out); help || err != nil {
		return err
	}
	if set.NArg() != 1 {
		return errors.New("connector review requires exactly one CODE")
	}
	if err := c.connectorMutation(); err != nil {
		return err
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.ReviewConnectorRequest(rpcCtx, &dieterv1.ReviewConnectorRequestRequest{Code: set.Arg(0)})
	if err != nil {
		return err
	}
	if *format == "json" {
		return protoJSONOut(c.Out, value)
	}
	writer := tabwriter.NewWriter(c.Out, 0, 4, 2, ' ', 0)
	fmt.Fprintf(writer, "App:\t%s (%s)\n", value.GetClientName(), value.GetClientHost())
	fmt.Fprintf(writer, "Client ID:\t%s\n", value.GetClientId())
	fmt.Fprintf(writer, "Returns to:\t%s\n", value.GetRedirectUri())
	fmt.Fprintf(writer, "GitHub account:\t@%s\n", value.GetLogin())
	fmt.Fprintf(writer, "Expires:\t%s\n", value.GetExpiresAt())
	if err := writer.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(c.Out, "\nApprove with: dieter connector approve %s\n", set.Arg(0))
	return nil
}

func (c *CLI) connectorApprove(args []string) error {
	const usage = `Usage: dieter connector approve [--format text|json] CODE

Approve the app connection whose page shows CODE (16 characters, e.g.
ABCD-EFGH-JKMN-PQRS; case, spaces and hyphens do not matter). This machine
signs the grant with its device key; every machine checks that signature on
each call. The app can then run any dieter command as you on your online
machines until you revoke it. Only approve a connection you started yourself.
`
	set := flags("connector approve")
	format := set.String("format", "text", "text or json")
	if help, err := parse(set, args, usage, c.Out); help || err != nil {
		return err
	}
	if set.NArg() != 1 {
		return errors.New("connector approve requires exactly one CODE")
	}
	if err := c.connectorMutation(); err != nil {
		return err
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.ApproveConnectorRequest(rpcCtx, &dieterv1.ApproveConnectorRequestRequest{Code: set.Arg(0)})
	if err != nil {
		return err
	}
	if *format == "json" {
		return protoJSONOut(c.Out, value)
	}
	fmt.Fprintf(c.Out, "Approved %s (%s) as %s. The browser continues by itself.\nRevoke it any time with: dieter connector revoke %s\n",
		value.GetClientName(), value.GetClientHost(), value.GetId(), value.GetId())
	return nil
}

func (c *CLI) connectorRevoke(args []string) error {
	const usage = `Usage: dieter connector revoke ID

Disconnect the app with ID (conn_…, see dieter connector list). Its tokens
stop working at once; connecting again needs a new approval.
`
	set := flags("connector revoke")
	if help, err := parse(set, args, usage, c.Out); help || err != nil {
		return err
	}
	if set.NArg() != 1 {
		return errors.New("connector revoke requires exactly one ID")
	}
	if err := c.connectorMutation(); err != nil {
		return err
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.RevokeConnector(rpcCtx, &dieterv1.RevokeConnectorRequest{Id: set.Arg(0)})
	if err != nil {
		return err
	}
	fmt.Fprintf(c.Out, "Revoked %s.\n", value.GetId())
	return nil
}

func (c *CLI) connectorMachines(args []string) error {
	const usage = `Usage: dieter connector machines [--format text|json]
       dieter connector machines set MACHINE...
       dieter connector machines clear

Each connector call runs on one online machine: the first online machine of
this order, else the machine that has been online longest. "set" replaces the
order with MACHINE IDs or names; "clear" restores the default.
`
	if len(args) > 0 && (args[0] == "set" || args[0] == "clear") {
		return c.connectorMachinesSet(args[0], args[1:], usage)
	}
	set := flags("connector machines")
	format := set.String("format", "text", "text or json")
	if help, err := parse(set, args, usage, c.Out); help || err != nil {
		return err
	}
	if set.NArg() != 0 {
		return errors.New("use `dieter connector machines set MACHINE...` to change the order")
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.GetConnectorRouting(rpcCtx, &dieterv1.GetConnectorRoutingRequest{})
	if err != nil {
		return err
	}
	if *format == "json" {
		return protoJSONOut(c.Out, value)
	}
	if len(value.GetDaemonIds()) == 0 {
		fmt.Fprintln(c.Out, "No order is set: the machine that has been online longest serves connector calls.")
		return nil
	}
	names := map[string]*gatewayv1.Daemon{}
	if gateway, err := c.dialGateway(ctx); err == nil {
		if directory, err := gateway.client.ListDaemons(ctx, &emptypb.Empty{}); err == nil {
			for _, daemon := range directory.GetDaemons() {
				names[daemon.GetId()] = daemon
			}
		}
	}
	writer := tabwriter.NewWriter(c.Out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "ORDER\tID\tNAME\tSTATUS")
	for index, id := range value.GetDaemonIds() {
		name, state := "", "unknown"
		if daemon := names[id]; daemon != nil {
			name, state = daemon.GetName(), "offline"
			if daemon.GetOnline() {
				state = "online"
			}
		}
		fmt.Fprintf(writer, "%d\t%s\t%s\t%s\n", index+1, id, name, state)
	}
	if err := writer.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(c.Out, "\nMachines not listed serve calls after these, the longest online first.")
	return nil
}

func (c *CLI) connectorMachinesSet(action string, args []string, usage string) error {
	set := flags("connector machines " + action)
	if help, err := parse(set, args, usage, c.Out); help || err != nil {
		return err
	}
	if action == "set" && set.NArg() == 0 {
		return errors.New("connector machines set requires at least one MACHINE; use clear to restore the default")
	}
	if action == "clear" && set.NArg() != 0 {
		return errors.New("connector machines clear does not accept arguments")
	}
	if err := c.connectorMutation(); err != nil {
		return err
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	var ids []string
	if set.NArg() > 0 {
		gateway, err := c.dialGateway(ctx)
		if err != nil {
			return err
		}
		directory, err := gateway.client.ListDaemons(ctx, &emptypb.Empty{})
		if err != nil {
			return err
		}
		for _, reference := range set.Args() {
			daemon, err := resolveDaemon(directory.GetDaemons(), reference)
			if err != nil {
				return err
			}
			ids = append(ids, daemon.GetId())
		}
	}
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.SetConnectorRouting(rpcCtx, &dieterv1.SetConnectorRoutingRequest{DaemonIds: ids})
	if err != nil {
		return err
	}
	if len(value.GetDaemonIds()) == 0 {
		fmt.Fprintln(c.Out, "Cleared: the machine that has been online longest serves connector calls.")
		return nil
	}
	fmt.Fprintf(c.Out, "Connector calls go to the first online machine of: %s\n", strings.Join(value.GetDaemonIds(), ", "))
	return nil
}

func (c *CLI) connectorLog(args []string) error {
	const usage = `Usage: dieter connector log [--connector ID] [--limit N] [--format text|json]

List the connector calls this machine ran, newest first (default 50, at most
500). Each machine keeps its own log; use --machine to read another's.
`
	set := flags("connector log")
	connector := set.String("connector", "", "only this connector's calls")
	limit := set.Int("limit", 50, "at most this many calls")
	format := set.String("format", "text", "text or json")
	if help, err := parse(set, args, usage, c.Out); help || err != nil {
		return err
	}
	if set.NArg() != 0 {
		return errors.New("connector log does not accept arguments")
	}
	if *limit < 1 || *limit > 500 {
		return errors.New("--limit must be between 1 and 500")
	}
	if err := c.connectorMutation(); err != nil {
		return err
	}
	ctx, cancel := c.commandContext()
	defer cancel()
	client, rpcCtx, err := c.rpc(ctx)
	if err != nil {
		return err
	}
	value, err := client.ListConnectorCalls(rpcCtx, &dieterv1.ListConnectorCallsRequest{ConnectorId: *connector, Limit: int32(*limit)})
	if err != nil {
		return err
	}
	if *format == "json" {
		return protoJSONOut(c.Out, value)
	}
	if len(value.GetCalls()) == 0 {
		fmt.Fprintln(c.Out, "This machine has not run any connector call.")
		return nil
	}
	writer := tabwriter.NewWriter(c.Out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "TIME\tCONNECTOR\tAPP\tEXIT\tDURATION\tCOMMAND")
	for _, call := range value.GetCalls() {
		exit := fmt.Sprint(call.GetExitCode())
		if call.GetTimedOut() {
			exit = "timeout"
		}
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%.1fs\tdieter %s\n", call.GetAt(), call.GetConnectorId(), call.GetClientHost(), exit,
			float64(call.GetDurationMillis())/1000, strings.Join(call.GetArgs(), " "))
	}
	return writer.Flush()
}
