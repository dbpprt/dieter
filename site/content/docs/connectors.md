---
title: "Connectors (use Dieter from Claude & ChatGPT)"
linkTitle: "Connectors (Claude & ChatGPT)"
description: "Add Dieter to Claude or ChatGPT as a custom MCP connector. The app gets one tool that runs the dieter CLI as you on one of your online machines."
group: "Workflows"
weight: 30
slug: "connectors"
---

A connector lets an AI app such as Claude or ChatGPT work with your Dieter
account. You add your gateway's MCP endpoint to the app as a custom connector,
sign in with GitHub and approve the connection on one of your machines. The
app then has one tool, `dieter`, which runs the [Dieter CLI](/docs/cli/) as you on
one of your online machines: list projects and cards, start agent turns, read
transcripts, run terminals, move files, anything the CLI can do.

There are no separate connector permissions. The tool takes the same
arguments as the CLI and its description is the CLI's own help, so every new
command works in the app as soon as your machines run a release that has it.

## Add the connector

The gateway must have connectors turned on (`DIETER_MCP_ENABLED=1`, see
[Run a gateway](/docs/gateway/#mcp-connectors)). The connector URL is your
gateway address followed by `/mcp`, for example `https://gateway.example.com/mcp`.

- **Claude.** In Claude's settings, open **Connectors**, choose **Add custom
  connector**, enter a name such as "Dieter" and the connector URL, then
  **Connect**.
- **ChatGPT.** Add the same URL as a custom MCP connector. Whether ChatGPT
  offers custom connectors, and with which tools, depends on your plan and
  workspace settings.

Connecting opens your gateway in the browser:

1. Sign in with the GitHub account of your Dieter account.
2. The page shows a 16-character approval code, for example
   `ABCD-EFGH-JKMN-PQRS`.
3. On one of your machines, check and approve it:

   ```sh
   dieter connector review ABCD-EFGH-JKMN-PQRS   # optional: which app, which GitHub account
   dieter connector approve ABCD-EFGH-JKMN-PQRS
   ```

4. The page notices the approval within a few seconds and returns you to the
   app.

Only approve a code you see on a connection you started yourself. An approved
app can run any `dieter` command as you until you revoke it. Agent turns can
never review, approve or manage connectors, so an agent cannot connect an app
on your behalf.

The machine that approves signs the grant with its device key. Every machine
checks that signature against your device roster before it runs a call, so the
gateway alone cannot create a working connector.

## Which machine runs a call

Each call runs on one online machine. By default that is the machine that has
been online longest. To prefer machines, set an order:

```sh
dieter connector machines                    # show the order and who is online
dieter connector machines set studio laptop  # first online machine of this order wins
dieter connector machines clear              # back to the default
```

If no machine is online, the tool returns an error that says so and the app
can try again later. A command can still reach another machine with
`--machine`, exactly as in your terminal, for example
`dieter --machine laptop terminal list`.

A machine started with `DIETER_CONNECTORS=0` in its environment never serves
connector calls; the gateway then uses the next online machine.

## What the tool does

The `dieter` tool takes:

| Argument          | Meaning                                                                              |
| ----------------- | ------------------------------------------------------------------------------------ |
| `args`            | The CLI arguments, one per entry, for example `["card", "list", "--project", "web"]` |
| `stdin`           | Optional text passed to the command's standard input                                 |
| `timeout_seconds` | Optional limit, 1–120 seconds (default 50)                                           |

The machine runs its own `dieter` binary with those arguments, the machine's
`DIETER_HOME` and `TERM=dumb`, and returns standard output and error together.
The result starts with `[ran on MACHINE]` and ends with the exit status when it
is not zero. Output beyond 100,000 bytes is cut off with a note; a command that
runs past its limit, such as a `watch`, is stopped and returns what it printed
so far. Commands that need an interactive terminal, such as `terminal attach`,
are not useful here; use `terminal create`, `terminal write` and a bounded
`terminal watch` instead.

## Ask what needs you

Ask the app "what needs me?" or "what is running?". It can answer with two
commands, whatever the number of projects and machines:

- `["inbox"]` lists unread replies, failed turns and running agents, like the
  Inbox in the Dieter apps.
- `["inbox", "show", "CARD_ID"]` reads the last reply of one of them from the
  machine that owns it.

Both only read. A reply that the app summarized for you stays unread in your
own Inbox until you open it there. The app may still ask you to confirm each
call, because its one tool can also run commands that change things.

Machines on a release without `dieter inbox` answer `unknown command "inbox"`.
Update the machines that serve your connector first.

## See and revoke connected apps

```sh
dieter connector list                # connected apps, approving machine, last use
dieter connector log                 # the calls this machine ran, newest first
dieter connector log --machine laptop
dieter connector revoke conn_…       # its tokens stop working at once
```

Each machine keeps its own call log in `DIETER_HOME/connectors/audit.ndjson`:
time, app, arguments (shortened), exit status, duration and output size. The
output itself and stdin are not logged.

Removing or unenrolling the machine that approved a connector ends that
connector too; connect again to approve it from another machine.

## Security

- The gateway is the OAuth authorization server. Apps identify themselves with
  a client metadata document hosted on an allowed host (by default `claude.ai`
  and `chatgpt.com`); there is no open client registration.
- Every authorization needs GitHub sign-in **and** an approval on a trusted
  machine. Access tokens last one hour; refresh tokens rotate on every use and
  expire after 30 days without use. Reusing an authorization code, or a
  refresh token more than a minute after it was used, revokes the whole
  connection.
- Unlike your apps' connections, connector calls are not end-to-end encrypted:
  the app's TLS connection ends at the gateway, which forwards each call over
  the machine's authenticated link. The gateway stores only token digests, and
  the machine checks the signed grant before running anything. The AI app and
  its provider see the commands and their output too.
- A connected app is as powerful as your terminal. The app's model decides which
  commands to run, so treat a connector like giving that app a shell on your
  machines, and revoke apps you no longer use.

See the [security model](/docs/security/#mcp-connectors) for the full design.
