---
title: "Agents & models"
linkTitle: "Agents & models"
description: "Use your existing local agent configuration and the capabilities of the selected host."
group: "Reference"
weight: 42
slug: "harnesses"
---

Dieter integrates six harnesses through a pinned JavaScript runtime. The coding
agents use their normal local configuration on the **execution machine**.

| Harness                | Sign-in and configuration                                                                                                             |
| ---------------------- | ------------------------------------------------------------------------------------------------------------------------------------- |
| Codex                  | a [ChatGPT account](/docs/providers/); Dieter's own `DIETER_HOME/codex`, set up from `~/.codex/config.toml`                           |
| Claude Code            | a [Claude account](/docs/providers/); settings, skills and agents shared from `~/.claude`                                             |
| Pi                     | `~/.pi/agent` or `PI_AGENT_DIR`                                                                                                       |
| Oh My Pi               | a [Claude or ChatGPT account](/docs/providers/), following the model; Dieter's own `DIETER_HOME/omp/agent`; see [Oh My Pi](#oh-my-pi) |
| DeepSeek Harness (DSH) | `~/.dsh` or `DSH_HOME`                                                                                                                |
| Strix                  | a vault item and Docker; see [Strix](#strix)                                                                                          |

Claude Code, Codex and Oh My Pi run on the [provider account](/docs/providers/)
chosen for each conversation. Sign machines in from any app or with
`dieter provider login`; a login a machine already has is adopted
automatically. For the other harnesses, authenticate or configure the provider
on the execution machine first. Dieter never transfers provider credentials
between hosts or stores them on the gateway.

## Inspect the actual catalog

```sh
dieter harness list --format jsonl
dieter --machine MACHINE_ID harness list --format jsonl
```

The catalog is loaded from the selected execution owner and is
machine-specific. Claude Code, Codex and Oh My Pi also list the models of each
[provider account](/docs/providers/#models) signed in on that machine, as the
provider lists them for that login (`dieter harness list --account LABEL`,
`dieter provider models LABEL`); a turn on an account runs only those. Codex
models otherwise follow the installed CLI's live catalog; when discovery is
unavailable, a bundled fallback list applies.
DSH models are discovered from its standard ACP session options. A successful
prior catalog is retained through transient refresh failures.

The embedded registry is
[`internal/harness/catalog/harnesses.yaml`](https://github.com/dbpprt/dieter/blob/main/internal/harness/catalog/harnesses.yaml).
It declares models, reasoning levels, capabilities, and typed provider options.
Override it with `$DIETER_HOME/harnesses.yaml`, `DIETER_HARNESS_CONFIG`, or the
`--harness-config` flag. The registry and discovered catalog are the authoritative
model list; this page does not freeze a second copy of it.

## Choose model and reasoning

A new conversation uses the selected model's `defaultEffort` when defined.
`--effort default` explicitly selects the provider's native default.

Codex, Claude Code, Pi, Oh My Pi and DSH support model and effort changes
between turns, and Codex, Claude Code and Oh My Pi also account changes.
Provider options appear only where the catalog advertises them.
Supported Codex models expose mutable **Fast mode** with
`--provider-option fast_mode=true`; it uses the provider's faster service tier
at a higher usage rate.

A queued follow-up retains its own model, effort, attachments, and options.
Changing that selection does not reconfigure the already-running turn.

## Delegated work

The **Subagents** tab shows agents that a harness delegates to during a
conversation. Codex reports their lifecycle automatically when it delegates;
there is no Dieter setting to enable. To try it, explicitly ask Codex to
delegate two independent pieces of work to subagents. Claude Code's Agent calls
appear there too, and so does each later resumption of one of those agents.
DSH's subagents appear with their task and state; DSH does not report a
subagent's own output.

## Runtime lifecycle

The first catalog refresh or turn installs Dieter's harness runtime under
`DIETER_HOME`. It contains the Claude Agent SDK with its Claude Code executable,
Codex and OMP at the versions locked in Dieter's `package-lock.json`, which are
their latest releases when Dieter is built. Each agent's bridge links its
packages from that runtime on first use and checks that the CLI reports the
locked version, so Claude Code, Codex and OMP never install anything from npm and
hosts need no global installation of them. Pi runs inside the runtime itself.
Dieter also installs the pinned Bun executable required by OMP once per daemon
home and shares it across content-addressed harness releases. Published daemons
take the runtime and Bun from a prebuilt archive of their own release, verified
against the SHA-256 built into the binary; daemons built from source install them
with npm. Updating a separately installed global agent CLI does not change the
version Dieter runs.
Managed daemon updates prepare the new content-addressed runtime first; a turn
already in flight remains pinned to its digest across recovery, and the next turn
uses the current runtime.

DSH is installed lazily from npm through the ACP bootstrap at its tested version,
so DSH hosts need npm; a global `dsh` installation is not required. Its bootstrap
revalidates npm package metadata, so a cached package list cannot hide a newly
published pinned dependency. The daemon installs it in the background the first
time an app or `dieter harness list` asks for DSH's models after an update; until
that install finishes, which can take a few minutes, DSH lists only its
configured `default` model. Use `dieter harness list` for the current provider
configuration and `dieter doctor` for host diagnostics.

## DeepSeek Harness

DSH reads its providers, keys and default model from the DSH home of the
execution machine: `DSH_HOME`, or `~/.dsh` of the daemon's user. DSH 0.3 needs
Node.js 24.22.3 or newer (or 26.13.1 or newer). The model picker lists the models
DSH offers there, and the thinking picker the reasoning levels of the selected
model.

To use a self-hosted or company endpoint that speaks OpenAI Chat Completions,
put its key in `~/.dsh/.env` and add a provider for every DSH profile in
`~/.dsh/cordis.patch.yml`. The `acp` entry makes it the default for Dieter's
conversations:

```yaml
- insert:
    - id: llm-pi-ai-gateway
      name: "@deepseek-ai/dsh-llm-pi-ai/provider"
      config:
        provider: gateway
        displayName: My gateway
        apiKeyEnv: GATEWAY_API_KEY
        api: openai-completions
        baseURL: https://gateway.example/v1
        reasoning: high
        compat:
          supportsUsageInStreaming: true
          thinkingFormat: deepseek
          supportsReasoningEffort: true
        models:
          - id: deepseek-v4-flash
            name: DeepSeek V4 Flash
            contextWindow: 1048576
            maxTokens: 32768
            reasoningEfforts:
              off:
              high: high
              max: max
- id: acp
  config:
    provider: gateway
    model: deepseek-v4-flash
```

`thinkingFormat: deepseek` switches thinking on and off for DeepSeek V4 models
behind an OpenAI-compatible server. A model's `reasoningEfforts` are the levels
the thinking picker offers (`off:` adds Off), and the provider's `reasoning`
setting is the level a conversation starts with. DSH's own
[provider guide](https://www.npmjs.com/package/@deepseek-ai/dsh) documents every
field. Commands DSH runs see your home directory, with your `~/.gitconfig`,
`~/.ssh` and CLI logins. Like Codex and Claude Code, DSH runs without its own
sandbox and approvals; set `DSH_PERMISSION_MODE=workspace-write` in the
daemon's environment to limit its writes to the worktree again. The context meter shows how full DSH reports the
context. A conversation started on an
earlier DSH version continues in a new DSH session after an update, without the
earlier context. Its history stays visible in Dieter.

## Oh My Pi

Oh My Pi (OMP) runs on your [provider accounts](/docs/providers/), like Claude
Code and Codex, and Dieter manages its setup: Dieter chooses the models and
accounts, and OMP keeps its sessions in `DIETER_HOME/omp/agent` on the
execution machine.

**Models.** Claude models run on Claude accounts, GPT models on ChatGPT
accounts. Each account offers the models on [its list](/docs/providers/#models)
that Oh My Pi knows (Dieter asks the pinned Oh My Pi once per release, offline).
Until a machine has read an account's list, Claude Opus 5.5, Claude Sonnet 5.5
(the default), Claude Haiku 5.5, Claude Fable 5.2, GPT-6 Sol, GPT-6 Astra and
GPT-6 Luna apply. Thinking goes from Low to Max. Model, thinking and account can
change between messages, also from a Claude model to a GPT model and back.

**Account.** The **Model** menu groups the models by account, Claude accounts
first, then ChatGPT accounts, so choosing a model also chooses its account and
provider (see [Choose the account for a chat](/docs/providers/#choose-the-account-for-a-chat)).
It shows only accounts OMP may use:

- **Claude:** accounts with **Allow Oh My Pi to use this login** turned on.
  Read [Oh My Pi access](/docs/providers/#oh-my-pi-access) first: Anthropic
  does not permit this, and the account is at risk.
- **ChatGPT:** accounts that use **Codex sign-in**, or the machine's own Codex
  login. **Continue with ChatGPT** accounts and API keys don't work with OMP.

Without such an account the menu says what to do, for example **Allow Oh My
Pi to use a Claude login in Settings › Providers.**

**Advisor.** OMP's advisor is a second model that reviews the agent's work
when it finishes and gives it notes, which the agent waits for and can act on.
The agent settings in every app offer:

| Setting              | Values                                                       | CLI option                         |
| -------------------- | ------------------------------------------------------------ | ---------------------------------- |
| **Advisor**          | Off (default), or a model, grouped by account like **Model** | `advisor_model`, `advisor_account` |
| **Advisor thinking** | Low, Medium (default), High, Extra high, Max; while on       | `advisor_effort`                   |

Choosing an advisor model chooses its account. For a model of the
conversation's own provider, only the conversation's account is offered,
because OMP holds one login per provider. In the CLI, `advisor_account` matters
only for an advisor from the other provider; without it, that provider's
default account is used. All of these can change between messages. The advisor uses its own model's plan usage, so it
adds to that account's windows.

**What Dieter no longer uses.** Dieter's OMP turns ignore Oh My Pi's own setup
on the machine: `~/.omp`, `OMP_PROFILE`, logins made with `omp login`, and the
models, providers and settings in OMP's `config.yml` and `models.yml`. Only the
models described above are offered. An `omp` you run yourself keeps using `~/.omp`. An OMP
conversation started before this change continues in a new OMP session: its
history stays visible in Dieter, but the agent doesn't receive the earlier
context and asks for details it needs.

```sh
dieter provider omp-access Work on                     # a person allows OMP on a Claude account
dieter card create --project PROJECT --board BOARD --workspace worktree \
  --provider omp --model anthropic/claude-opus-5-5 --effort high --account Work \
  --provider-option advisor_model=openai-codex/gpt-6-sol \
  --provider-option advisor_effort=low --provider-option advisor_account=pa_123 \
  --title "Refactor the parser" --prompt "Split the tokenizer out" --lane running
dieter card send CARD --model openai-codex/gpt-6-astra --account Personal \
  --message "Continue on GPT-6 Astra"
dieter card send CARD --provider-option advisor_model=off --message "Finish without the advisor"
```

`--provider-option` on `card send` replaces the conversation's options, so
repeat every advisor option you want to keep. `advisor_account` takes an
account ID (`pa_…`) from `dieter provider list`; `--account` takes an ID or a
label and must belong to the model's provider.

Inside a turn, OMP fetches each account's current access token from the daemon
with `dieter provider token --turn --provider claude|chatgpt`. That command is
for OMP itself; it works only inside the turn and only on its own machine.

## Strix

[Strix](https://github.com/usestrix/strix) is an open-source autonomous
pentesting agent. A team of agents uses offensive tooling in a Docker sandbox
and validates each finding with a proof of concept. Only test systems you own
or are authorized to test.

**Starting a scan.** Pick **Strix** as the agent in the new task form. The form
asks what to test, and the message is optional:

- **What to test**: **Code** reads the card's worktree (white box). **Running
  app** attacks an app from the outside only, without the code (black box).
  **Code and running app** reads the code and confirms findings against the
  running app.
- **App address** (for the running app): one or more URLs, domains or IP
  addresses, for example `http://localhost:3000` or
  `https://staging.example.com`. Strix may change the app's data or crash it,
  so use a test copy.
- **Code to check** (for code): the whole project, or only the commits on the
  worktree branch since it left its base branch.
- **Depth**: Quick takes about 10 to 50 minutes, depending on the app and the
  model. Standard and Deep take longer, Deep up to several hours.
- **More options**: the vault item with the credentials and the budget.

The message, if you write one, tells Strix what to focus on, for example "the
checkout flow" or "log in as alice / secret first". Without one, the card is
named after the choices, e.g. "Strix: Code and running app ·
http://localhost:3000". A Strix card always gets its own worktree, because
Strix's agents may edit the files they test.

**Requirements on the execution machine**

- A running Docker engine (Docker Desktop, OrbStack or Colima on macOS). Dieter
  uses `DOCKER_HOST`, otherwise the current Docker context. The form warns when
  Docker isn't reachable. The first scan pulls the sandbox image (several GB).
- Docker must be able to mount the worktree. Docker Desktop shares `/Users` and
  Colima shares your home folder by default; for a project elsewhere, for
  example on an external disk, share that folder (Docker Desktop: Settings ›
  Resources › File sharing; Colima: `mounts` in `colima.yaml`). A scan that
  cannot mount it fails with this hint.
- A vault item with the model credentials, named `strix` unless you set the
  **Credentials** option. Its password is the model API key, its first URL is an
  optional OpenAI-compatible API base, and `KEY=VALUE` lines in its notes may set
  `STRIX_LLM` (the model, as a [LiteLLM](https://docs.litellm.ai/docs/providers)
  id), `STRIX_API_TYPE`, `LLM_EXTRA_HEADERS`, `LLM_EXTRA_BODY`, the
  `STRIX_LLM_*_COST_PER_MTOK` prices, and keys for Strix's web search
  (`PERPLEXITY_API_KEY` or `EXA_API_KEY`, with `STRIX_WEB_SEARCH_PROVIDER`) and
  Postman targets (`POSTMAN_API_KEY`). The keys reach only the Strix process.

The **Set in credentials** model uses the item's `STRIX_LLM`, which suits a
self-hosted OpenAI-compatible endpoint (`STRIX_LLM=openai/MODEL` with the
endpoint as the item's URL and `STRIX_API_TYPE=chat_completions`).

A scan runs several agents at once, and a self-hosted model may need minutes to
read their long histories. When the item has a URL, Dieter therefore gives the
model more time than Strix does by default. The item's notes can set other
limits, in seconds:

| Setting                          | Limits                                           | Dieter's default |
| -------------------------------- | ------------------------------------------------ | ---------------- |
| `LLM_STREAM_FIRST_EVENT_TIMEOUT` | the wait until an answer starts (0 for no limit) | 1800             |
| `LLM_TIMEOUT`                    | each wait for data; keep it at least as long     | 1800             |
| `LLM_STREAM_IDLE_TIMEOUT`        | a pause within an answer (0 for no limit)        | 600              |
| `LLM_STREAM_TOTAL_TIMEOUT`       | a whole answer (0 for no limit)                  | 3600             |
| `LLM_PREFLIGHT_TIMEOUT`          | the connection check, which may load the model   | 300              |

**Apps on the execution machine.** An address on `localhost` means the
execution machine. Strix reaches it from its sandbox through
`host.docker.internal`; on Linux, where that address is the Docker bridge,
Dieter forwards the named localhost ports from the bridge for the scan.

**From the CLI** (`--provider-option` sets the same options):

```sh
printf '%s' "$API_KEY" | dieter vault add --name strix --password-file -
dieter card create --project PROJECT --board BOARD --workspace worktree \
  --provider strix --provider-option test=both \
  --provider-option targets=http://localhost:3000 \
  --title "Security review" --prompt "Focus on access control" --lane running
```

| Option           | Values                                                                      | Changes after the first message |
| ---------------- | --------------------------------------------------------------------------- | ------------------------------- |
| `test`           | `code` (default), `app` or `both`                                           | no                              |
| `targets`        | app addresses, separated by spaces or commas; required for `app` and `both` | no                              |
| `scope`          | `full` (default) or `changes`; for `code` and `both`                        | no                              |
| `scan_mode`      | `quick` (default), `standard`, `deep`                                       | no                              |
| `max_budget_usd` | model spend at which Strix stops (default 10)                               | yes                             |
| `credentials`    | vault item name (default `strix`)                                           | yes                             |

A follow-up continues the same Strix run, which keeps what it tests, its
address, scope and depth; start a new card for a different scan. Model and
reasoning can change between messages. Strix counts spend from LiteLLM prices;
for a free or unknown model, set prices in the item's notes so the budget still
bounds the scan.

Files attached to a message are placed in Strix's sandbox workspace and named
in that turn's instruction, for example an OpenAPI file or a wordlist. MCP
servers in the execution machine's `~/.strix/mcp-servers.json` are available to
the agents, as with the Strix CLI.

**How a scan appears.** The root agent's messages and tool calls form the
transcript, its helper agents appear as subagents, and its todo list is the
task plan. Each finding is a card with the full write-up. A completed scan ends
with Strix's penetration test report; all artifacts (report, SARIF, findings)
stay in the run directory named at the end, under `DIETER_HOME/runtime`.

**Follow-ups and stopping.** A new message continues the same Strix run with
that message as its instruction, for example to dig into a finding. Stopping
the turn interrupts Strix, which removes its sandbox; the next message resumes
the run. Retrying a scan that failed before it started (Docker, credentials)
starts it over. A budget stop is not a failure: send a message to continue past it.

**Unfinished scans.** A scan is finished once Strix has written its report. Some
models, mostly smaller self-hosted ones, end a scan early by writing a tool call
as text. Dieter then continues the same run by itself, up to twice per turn and
within the same budget. If there is still no report, or the model provider's
rate limit or a refusal stopped the scan, the turn fails with **The scan is
unfinished** and the reason. The card stays in Running instead of moving to
Review, and the next message continues the scan.

**Automation.** Coding agents can create a running Strix card or chat, start a
draft, move it to Running, and send follow-ups through the same CLI operations.
A direct `dieter channel post --to CARD --wake "Review the changes"` may start
an idle scan within the usual wake budget. A failed admission leaves the
messages pending. Headless Strix has no live steering: messages arriving during
a scan remain pending until another explicit wake or inbox read. Scheduled
scans use the same worktree and credential requirements. Model credentials do
not require general vault access on the coding or scan conversation.

To scan committed work from another card, add `--base-branch CODING_BRANCH` to
creation and use full scope. A new worktree does not inherit another card's
dirty files, and its recorded diff base may already be the coding branch tip.

**Safety rules.** Strix runs only in worktrees, with telemetry and update checks off. Its sandbox can reach services on the
execution machine through `host.docker.internal`, including ones bound to
localhost, so run it on a machine where that is acceptable. Dieter installs the
pinned Strix executable on first use, verified against the SHA-256 built into
Dieter.

## Background commands

Agents start long-running builds, tests and servers with Dieter's registered
process tools, which appear in the conversation's **Processes** tab. A process
finishing does not wake an idle conversation: an agent must collect required
build or test results before ending its turn, or verify that a persistent
server is ready. OMP's and Claude Code's own background execution is disabled,
including Claude Code's Monitor, scheduled wake-ups and workflows, because
promised follow-ups would be lost when their provider session closes.

## Questions from agents

Dieter shows no interactive question prompts, so Claude Code's question tool is
turned off: an agent that needs your input asks in its reply and ends its turn,
and you answer with your next message.

## Provider reconnects

A provider stream that drops mid-turn is retried by the harness, not failed.
While it retries, the Mac, iOS and Android working indicators show
**Reconnecting to provider (2/5)…** (or **(waiting for network)…**), and
`card poll`/`card watch` output carries a transient `providerStatus`. The daemon
clears it when the stream recovers or the turn ends. A turn fails only on the
provider's final error, which leads the failure text; worker diagnostics follow
it in the log.

## Provider accounts and usage

Choose the Claude or ChatGPT account of a conversation in the **Account**
picker next to the provider, or with `--account`; like the model, it can change
between turns. Each account shows its plan usage (the 5-hour and weekly
windows), and the Inbox and the Mac sidebar summarize the tightest window per
provider. Accounts, sign-in on every machine, defaults, usage and reset credits
are described in [Provider accounts](/docs/providers/).

Card token totals are a different measure: provider-reported usage, potentially
partial, and not a cost estimate.

## Execution permissions

Harness workers run unsandboxed as the daemon user. Independent conversations
can run concurrently; there is no global, harness, or board parallel-session cap.
Each conversation has one active turn, and machine/storage/process resource
bounds still apply. Read the [security model](/docs/security/).

## Remote MCP reconnect

On a Codex card, open **MCP connections** from the conversation actions menu
on mobile or the link button beside the Mac composer. **Reconnect required**
means Dieter has paused that profile’s connection after an authentication
failure. Choose **Reconnect**, open the approval page, then paste the full
localhost redirect into **Finish sign-in**, even if the browser reports that
it cannot connect. Never send it in chat. You can close the sheet or interrupt
the turn and return to the same card. The owning daemon holds the login for
ten minutes. Cancel, expiry or daemon restart requires a new sign-in.

This flow uses HTTP MCP servers in the agent's shared Dieter Codex home configuration,
dynamic client registration, S256 PKCE and Codex’s own credential store.
**Connected** indicates a successful OAuth-authenticated `whoami` call within
five minutes. Servers without that tool cannot be verified by this flow.

Use `dieter [--machine NAME] card mcp CARD` to check status. See
`dieter card mcp --help` for starting, finishing and cancelling. An agent can
attach an undispatched tool operation to a blocked connection using a stable
operation ID. Review the arguments before approving it. The daemon claims that
ID before calling the tool and never retries an uncertain outcome. Check the
server before taking further action. Existing turns and previously dispatched
tool calls are never automatically replayed.
