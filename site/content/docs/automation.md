---
title: "Terminals & automation"
linkTitle: "Terminals & automation"
description: "Persistent shells, exact-argv processes, and scheduled work on the owning machine."
group: "Workflows"
weight: 22
slug: "automation"
---

Run the daemon on the host that should keep working: an always-on workstation,
Mac, or headless Linux machine. The client can disconnect while that host keeps
running agents, terminals, and scheduled work. Putting the execution host itself
to sleep pauses its work; switching clients does not transfer execution.

## Interactive terminals

Mac, Android, and iOS terminals connect to daemon-owned PTYs. A shell can
start inside a project or in the selected machine user's home. Closing the app
or leaving a terminal removes its observer, not the shell. Only an explicit
Close terminal action or process exit ends the session during normal use.

Install `tmux` on the host to retain terminal processes across daemon restarts.
Without it, persistence covers client disconnects only. Reconnection resumes
bounded sequenced output; it does not recreate unlimited historical scrollback.

On iOS and Android, use **Copy** on a code block to copy its contents. Choose
**Run in Terminal** on a shell block and confirm to run it in a new terminal on
the conversation's machine, in its workspace. The terminal retains the output
and exit status.

```sh
dieter terminal list --format jsonl
dieter terminal create --home --name shell --format id
dieter terminal create --card CARD_ID --script-file script.sh --format id
dieter --machine MACHINE_ID terminal list --format jsonl
```

{{< screenshot src="macos-terminal.png" width="1380" height="870" alt="Native Mac terminal on Office mini in the Atlas API checkout, showing Git history, working-tree status, and passing Go race tests" caption="A host-owned shell in the native terminal workspace. The output is from a demo project." >}}

## Run a command without an interactive shell

`dieter remote` is the agent-oriented execution interface. It runs exact argv,
keeps stdout/stderr distinct, and propagates the process exit code.

```sh
dieter --machine MACHINE_ID remote exec --project PROJECT_ID \
  --idempotency-key build-42 --format jsonl -- go test ./...
dieter --machine MACHINE_ID remote wait EXECUTION_ID
```

Use `--detach` for a registered background execution. `remote shell` provides a
PTY when required. The CLI help lists input, output, timeout, and lifecycle
options. A disconnected watch never stops the execution; stop it explicitly.
Reuse an idempotency key only for the same intended admission, not a different
command. Remote processes do not survive daemon shutdown.

## Schedule recurring work

Create schedules in a project's **Schedules** view. A schedule retains one
execution machine and checkout, a task template with harness selection, and an
occurrence history. Preview the schedule before enabling it. You can inspect
history without loading every retained occurrence:

```sh
dieter schedule list --project PROJECT_ID --page-size 50
dieter schedule runs SCHEDULE_ID --page-size 50
dieter schedule runs SCHEDULE_ID --page-token NEXT_PAGE_TOKEN
```

Occurrence records are authoritative. Dieter gives each occurrence a deterministic
card identity and does not replay a turn that may already have been dispatched.
The scheduler runs with the daemon service, not in the client.

## Write bounded automations

Use exact IDs after discovery, `--format jsonl` for machine-readable lists,
`card context` for a bounded summary, and cursor-based watches for incremental
output. Never edit central Dieter storage to simulate an operation.

Transport recovery resumes observations. It does not automatically replay
mutations, process starts, or stdin writes. After an uncertain mutation result,
inspect its state or use its documented idempotency mechanism before retrying.

The [CLI guide](/docs/cli/) maps the command groups. Agents in this repository
also use the [Dieter CLI skill](https://github.com/dbpprt/dieter/blob/main/.agents/skills/dieter-cli/SKILL.md).
