# Proposal: native model lists and accounts in the agent picker

Status: implemented on branch `native-model-picker` (2026-11-30) with the
recommendations D1, D2, D4 and D5; D3 (Claude fast mode) is a follow-up ·
scope: accounts engine, harness catalog, turn admission, API and CLI, Kotlin
core, Mac and Compose pickers

## TL;DR

The owner asked: can the picker show each provider's own model list, and let
you choose the account there too?

**Yes. Both providers already hand Dieter an account-specific model list, and
Dieter throws most of it away today.**

| Harness     | Dieter shows today                                                                                                   | The account actually offers (measured 2026-11-29)                                                                                                                        |
| ----------- | -------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Claude Code | 3 aliases parsed from `claude --help`: Fable, Opus, Sonnet. No Haiku, no versions, the same efforts for every model. | 14 models from the SDK's `supportedModels()` on the host login (plan "Claude Ultra"). Each has a name, description, its own efforts and fast-mode support (table in §2). |
| Codex       | 10 models from the newest Codex `models_cache.json` of any home on the machine. Not per account.                     | The same 10 for both Pro accounts, from `model/list` or each account home's own cache. Plus/Team plans may differ.                                                       |
| Oh My Pi    | 7 models written into `harnesses.yaml`. Already stale: no GPT-6.1/6.2, no Opus 4.8/5, no Sonnet 5, no Fable 5.1.     | Everything above. OMP's own offline catalog knows 21 Claude and 11 Codex ids, including every model the accounts list.                                                   |

- **Model and account are separate pickers on every client today.** Nothing
  ties a model to an account.
- **OMP can run models outside its fixed list.** Offline, OMP ran
  `openai-codex/gpt-6.2-sol` (chosen through the ACP model option) with a
  `claude-opus-4-8` advisor, against the loopback stand-in upstream.

**Recommendation:**

- **Daemon:** each machine collects the native model list of every account
  signed in there. This rides on the usage probes it already runs every 2–5
  minutes. It publishes the lists per account in that machine's harness
  catalog (`GetHarnesses`).
- **Apps:** one model picker, grouped by account:

  ```
  Work · Claude Ultra    Opus 5.5 ✓  Fable 5.2  Sonnet 5.5  Haiku 5.5  ▸ Older models
  Personal · ChatGPT Pro GPT-6.2 Sol  GPT-6.2 Astra  …
  ```

  Choosing a model chooses its account, so the separate Account chip goes
  away. For OMP, both providers' usable accounts appear in one list, and the
  advisor uses the same picker.

- **Cost:** about 13 agent-days in five milestones. The contract changes are
  additive, so there's no release-line bump.

## 1. How it works today

- **Catalog.** Each daemon discovers models per harness on its machine
  (`internal/harness/discovery.go`, 5-minute cache) and serves them through
  `SettingsService.GetHarnesses`.
  - Claude Code: `parseClaudeHelp` regex-matches the example aliases in
    `claude --help`. That's why Haiku is missing.
  - Codex: `discoverCodexModels` reads the newest `models_cache.json` among
    Dieter's Codex home and the accounts' auth homes (`codexModelsCache`), so
    one account's cache stands in for all of them.
  - Oh My Pi: not discoverable since ADR 0007. Its 7 models are written into
    `harnesses.yaml`.
- **Proto.** `HarnessModel` has `id`, `name`, `context_window`,
  `default_effort` and `efforts`. There is no account, group or description
  field (`api/proto/dieter/v1/settings.proto:25-71`).
- **Core.** The catalog is per machine: `MachineMetadataStore` calls
  `GetHarnesses` for each daemon, and the result reaches `MetadataSlice`.
  - `AgentControlsState.models` copies the harness models in catalog order
    (`CreationCommands.kt:285-334`).
  - Accounts are a separate list: `AgentAccountOption` has label,
    "email · plan", readiness, reason and default.
  - Picking a model and picking an account are separate `AgentChoice`s.
- **Mac.** The composer shows separate flat menu chips: Provider, Account,
  Model, Reasoning, Fast (`ComposerControls.swift:266-351`). Forms use one
  `Picker` per field (`HarnessFields.swift`).
- **Compose.** `AgentSettings` has one row each for Agent, Model, Effort and
  Account. The composer chip reads "Provider · Account · Model".
- **Turn admission.** `resolveTurnSelection` checks the model against the
  machine catalog, including hidden compatibility models. The account resolves
  separately (`internal/engine/accounts`); it never checks whether the account
  can use the model.

## 2. What the providers offer

**Claude Code** (`query().supportedModels()`, Agent SDK 0.3.332). It needs no
prompt; it runs in the same kind of session as Dieter's usage probe
(`usage-claude.mjs`), on the account's own `CLAUDE_CONFIG_DIR`. This is the
host login's list:

| value                       | resolves to         | name                  | efforts | fast |
| --------------------------- | ------------------- | --------------------- | ------- | ---- |
| `default`                   | `claude-opus-5-5`   | Default (recommended) | 5       | yes  |
| `opus`                      | `claude-opus-5-5`   | Opus 5.5              | 5       | yes  |
| `fable`                     | `claude-fable-5-2`  | Fable 5.2             | 5       | yes  |
| `sonnet`                    | `claude-sonnet-5-5` | Sonnet 5.5            | 5       |      |
| `haiku`                     | `claude-haiku-5-5`  | Haiku 5.5             | 5       |      |
| `claude-fable-5-1`          | same                | Fable 5.1             | 5       |      |
| `claude-haiku-4-5-20251001` | same                | Haiku 4.5             | 0       |      |
| `claude-sonnet-5`           | same                | Sonnet 5              | 5       |      |
| `claude-opus-5`             | same                | Opus 5                | 5       | yes  |
| `claude-fable-5`            | same                | Fable 5               | 5       |      |
| `claude-opus-4-8`           | same                | Opus 4.8              | 5       | yes  |
| `claude-opus-4-7`           | same                | Opus 4.7              | 5       |      |
| `claude-opus-4-6`           | same                | Opus 4.6              | 4       |      |
| `claude-sonnet-4-6`         | same                | Sonnet 4.6            | 4       |      |

Each row also carries a description ("For your toughest challenges", …) and
the adaptive-thinking and auto-mode flags. The list is the one Claude Code's
own `/model` menu shows, so it follows the account's plan.

**Codex** (`model/list` on `codex app-server`, Codex 0.172):

- Returns `id`, `model`, `displayName`, `description`, `hidden`, `isDefault`,
  `defaultReasoningEffort`, `supportedReasoningEfforts[]`, `serviceTiers[]`
  (fast) and upgrade notes. It is paginated and has `includeHidden`.
- Codex fetches it with the home's own login. Each account home also keeps
  that answer in its `models_cache.json`.
- Dieter already starts an app-server on each account home for the usage probe
  (`ProbeCodexUsage`), so asking for the list adds one request to an exchange
  that already happens.

**Oh My Pi** (19.2.1, the pinned version):

- Asked offline (`omp models --json` with placeholder tokens and an
  unreachable base URL), OMP knows 21 `anthropic/…` and 11 `openai-codex/…`
  models. That covers every value the accounts list, plus models the accounts
  don't offer (Mythos, Opus 4.5, `gpt-daybreak-blue-latest`).
- So the OMP list for an account is the account's native list, mapped to OMP
  selectors (`anthropic/<resolvedModel>`, `openai-codex/<id>`) and limited to
  models OMP knows.
- No credential reaches OMP outside a turn, so ADR 0007 is unchanged.
  Verified: a turn on `openai-codex/gpt-6.2-sol` with an
  `anthropic/claude-opus-4-8:low` advisor completed (`end_turn`) against the
  fake upstream.

## 3. Design

### 3.1 Daemon: one model list per account and machine

- **Fetch alongside the usage probes** (`internal/engine/accounts/usage.go`).
  - `usage-claude.mjs` also returns `supportedModels()`.
  - The Codex probe also calls `model/list` (`includeHidden: false`, all
    pages).
  - Refresh a list at most hourly, plus on a completed sign-in and on
    `RefreshProviderUsage` (the Providers refresh button).
  - A failed fetch keeps the last list and marks it stale.
- **Keep the lists machine-local:**
  - in memory, plus `DIETER_HOME/provider-accounts/<id>/models.json` (0600,
    no secrets) so a restart has a list at once;
  - never replicated. A list belongs to the login on that machine, like its
    sign-in state.
- **Normalize to the catalog model shape** (id, name, description, efforts,
  default effort, context window, fast support).
  - Claude: keep the provider's rows and order, including the alias rows, so
    `opus` keeps following the latest Opus and existing conversations still
    match. Drop the `default` row and use it to mark the account's default
    model.
  - Codex: `id`, `displayName`, efforts, `isDefault`.
  - Oh My Pi: derived from the two lists above. Limit them to OMP's offline
    catalog, computed once per runtime digest with the placeholder-token run
    from §2.
- **Accounts without a list** (not signed in here, no fetch yet) fall back to
  today's machine list.

### 3.2 Contract (additive)

- **`dieter.v1.Harness`:** add `repeated HarnessAccountModels account_models`.
  - `HarnessAccountModels` holds `account_id`, the `models`, `default_model`,
    `fetched_at` and `unavailable` (`stale`, `signed_out`, `pending`).
  - `HarnessModel` gains `description` and `fast`.
  - The harness-level `models` stays: it is the fallback and what older
    clients read.
- **`GetHarnesses`** keeps working on every route (local, direct TLS, relay).
- **CLI parity:**
  - `dieter harness list` prints each account's models (`--account ID|LABEL`
    filters).
  - New `dieter provider models ACCOUNT [--refresh]` (refresh runs on the
    target machine; `--machine` works as for `provider usage`).
  - Both go into the command table, the help contract and the CLI reference,
    with e2e tests over local, direct-TLS and relay routes.

### 3.3 Engine

- **Turn admission** checks the model against the resolved account's list on
  the owner daemon when that list is known.
  - The refusal names the account and model: "Opus 4.8 isn't available to
    Work; choose another model".
  - Efforts come from the account's model, so a Haiku 4.5 turn gets no effort.
  - Hidden compatibility models still let old conversations resume. An
    unknown list falls back to the machine catalog, as today.
- **Oh My Pi:**
  - `advisor_model` becomes a string option, checked against the advisor
    account's list instead of the enum of seven.
  - The fixed models in `harnesses.yaml` shrink to the fallback for machines
    with no account list.

### 3.4 Clients (rules in the Kotlin core)

- **New state.** `AgentControlsState` gains `model_groups`: one
  `AgentModelGroup` per usable account, with `account_id`, label,
  "email · plan", ready, reason, default and its `models` (name plus
  description).
  - The selection is the pair of model and account.
  - `AgentChoice.model` gains an `account_id`, so one pick sets both.
- **One picker per harness with accounts** (Claude Code, Codex, Oh My Pi):
  - Sections per account; current models first, with older explicit versions
    under "Older models" (decision D2).
  - Accounts not signed in on the target machine stay visible, dimmed with
    their reason.
  - With a single account, the list is flat under its label.
  - The Account chip and row go away. The composer chip reads
    "Work · Opus 5.5".
- **Oh My Pi:** the groups are its usable accounts of both providers (Claude
  only with Oh My Pi access, ChatGPT only with Codex or host logins), so
  choosing a model also chooses the provider and account. The advisor picker
  is the same list plus "Off". This replaces today's advisor-account option.
- **Rendering:**
  - Mac: a `Menu` with a `Section` per account; forms use a `Picker` with
    sections.
  - Compose: `PickerRow`'s dialog gets section headers. On iOS that becomes
    the native menu with sections.
- **Remembering:** the last choice per harness is remembered as today, as the
  pair of model and account.

### 3.5 Edge cases

| Situation                                            | Picker                                                    | Turn                                     |
| ---------------------------------------------------- | --------------------------------------------------------- | ---------------------------------------- |
| List not fetched yet on this machine                 | The account's section shows the machine list, "updating…" | Checked against the machine list         |
| List stale (fetch failed)                            | Last list, marked stale in the detail line                | Last list                                |
| Account not signed in on the target machine          | Section dimmed with the reason                            | Refused as today ("not signed in there") |
| Conversation's model no longer offered               | Shown as the current choice, marked unavailable           | Refused with a clear message             |
| Target machine offline                               | Last catalog the client holds                             | n/a                                      |
| Older client against a new daemon (or the other way) | Flat list and separate account picker, as today           | Unchanged                                |

## 4. Policy and invariants

- **Claude.** The list comes from the unmodified Claude Code binary, on the
  account's own config directory, in the same prompt-less session the usage
  probe already runs. No credential is read.
- **Codex.** The list comes from Codex's own app-server on the account home.
- **Oh My Pi.** It only receives selectors; credentials still reach it only
  through the turn's token helper (ADR 0007).
- **Storage.** Lists are machine-local and never replicated, and they hold no
  secrets. No invariant changes.

## 5. Phase 0 (half a day)

| #   | Check                                                                           | Pass                                                          |
| --- | ------------------------------------------------------------------------------- | ------------------------------------------------------------- |
| P1  | `supportedModels()` on a per-account config dir, timed, with the token mid-life | ≤ 2 s; no token refresh; same list as the host login          |
| P2  | `model/list` on a managed Codex home during a usage probe                       | Same models as the home's `models_cache.json`; ≤ 2 s          |
| P3  | A Claude Pro or Team login and a ChatGPT Plus login, if one is available        | Lists differ from Ultra/Pro, which confirms per-account value |
| P4  | Real Oh My Pi turn on a model outside today's fixed list (e.g. GPT-6.2 Sol)     | `end_turn` (passed offline today)                             |

## 6. Plan

| #   | Milestone                                                                                                                                                     | Days |
| --- | ------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---- |
| M1  | Daemon lists: probe additions, normalization, machine-local cache, Oh My Pi mapping and offline catalog, refresh triggers                                     | 3    |
| M2  | Proto, catalog merge, `GetHarnesses`, engine checks per account, `advisor_model` as a string, CLI `harness list` and `provider models`, e2e over three routes | 3    |
| M3  | Core: `model_groups`, choosing model and account together, Oh My Pi groups and advisor, remembered choices, tests                                             | 3    |
| M4  | Mac menus and forms with sections, Compose grouped dialog, the Account chip removed, Mac and Compose tests, the Maestro `models` flow updated                 | 2–3  |
| M5  | Docs (user guide, dieter-cli skill), runtime and fixture-backend lists, fixture gateway seeds                                                                 | 1–2  |

Ship it as one PR behind no flag. Hand over a Mac build and an APK before the
stable release, given the owner's earlier feedback on broad UI changes.

## 7. Decisions needed

| #   | Question                                                                                    | Recommendation                                                                           |
| --- | ------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------- |
| D1  | One grouped picker (model under account) or keep the Account picker and filter models by it | Grouped: one choice, and Oh My Pi's provider follows by itself                           |
| D2  | Show all 14 Claude rows, or current models first with older versions under "Older models"   | Current first, older collapsed                                                           |
| D3  | Claude fast mode (`supportsFastMode`) as a Fast toggle like Codex's                         | Separate follow-up                                                                       |
| D4  | Claude ids: keep alias rows (`opus` follows the latest) or only explicit versions           | Keep aliases, as Claude Code does; Oh My Pi uses the resolved ids                        |
| D5  | Show usage per account in the section header ("62% left")                                   | Yes, from the existing usage records; it helps pick an account that isn't near its limit |

## Appendix: probes

- `tools/spikes/native-model-lists/claude-models.mjs`: prompt-less
  `supportedModels()` for the login in `CLAUDE_CONFIG_DIR`, or the host login.
  Output is model metadata only.
- Codex `model/list` schema: `codex app-server generate-json-schema --out DIR`
  (`ModelListParams`, `ModelListResponse`).
- Oh My Pi offline catalog: `omp models --json --no-extensions` with
  placeholder `ANTHROPIC_OAUTH_TOKEN`/`OPENAI_CODEX_OAUTH_TOKEN` and a
  `models.yml` whose base URLs point at an unreachable port.
