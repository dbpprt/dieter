# `dieter inbox` for the CLI and MCP connectors

Status: implemented, 2026-12-25 (card `c_a67694409fc4ea1a82c44c0a`). Scope: the CLI (`internal/cli`), a pure rules package
(`internal/inbox`), and test vectors shared with the Kotlin core. No RPC,
storage or app change; one correction in the daemon's sync diagnostics (§3).

## Decision

`dieter inbox` and `dieter inbox show ID` are **CLI commands over the existing
read RPCs**. One daemon already holds what the Inbox needs for the whole
account, so the overview makes the same four kinds of read whatever the number
of projects, cards or machines. MCP connectors get both for free, because their
one tool runs the CLI ([ADR 0009](../adr/0009-mcp-connectors.md)).

|                                   | Today                              | `dieter inbox` (measured)         |
| --------------------------------- | ---------------------------------- | --------------------------------- |
| Commands for the whole account    | 15 (11 projects)                   | 1                                 |
| Output                            | 265 kB of JSON                     | 1.5 kB table, 5.3 kB JSON         |
| Largest single output             | 188 kB, over the MCP cap of 100 kB | about 48 kB (a full page of JSON) |
| Shows unread replies              | only by comparing two JSON fields  | yes                               |
| Prompts, provider options, tokens | included                           | never                             |
| Time on the machine itself        | 0.7 s                              | 0.2–0.4 s, 0.9 s on the first run |

Measured on the owner's account: 7 enrolled machines, 11 projects, 92 cards.

Reading "what did the agent say?" was the other expensive step:
`card transcript --last 1` returned 11–115 kB for 0.3–3.5 kB of reply text.
`inbox show` returned a 2.0 kB reply in 2.5 kB, from another machine, in 0.5 s.

## 1. What the Inbox is today

The rules live in the Kotlin core (`core/activity/Activity.kt`,
`InboxStatus.kt`, `InboxRules.kt`); every app only draws the result.

**Which conversations.** Every card and chat of the account that is not
archived, in a project that is not archived, and whose agent has run at least
once. Machine, project and board do not matter.

**State.** The first match wins:

| State     | Condition                                                        | Needs you |
| --------- | ---------------------------------------------------------------- | --------- |
| `answer`  | runtime `waiting`, `waiting_for_user` or `needs_input`           | yes       |
| `running` | runtime `starting`, `running`, `cancelling` (and older synonyms) |           |
| `unread`  | `responseSeq > seenResponseSeq`, in any lane, also Done          | yes       |
| `review`  | a card in a review lane                                          |           |
| `failed`  | runtime `failed`, unless the card is in a done lane              | yes       |
| `recent`  | anything else that has run                                       |           |

**Order.** Needs you → Running → Pinned (idle pins only) → Recent. Newest
first inside a section; a running row sorts by its turn start, so progress
never moves it.

**Account settings.** Pins and rules are KV records in the `navigation`
namespace (`inbox-pin.<card>.pinned`, `inbox-rule.<id>.rule`) and are shared by
every client. Rules hide rows in every section, including Needs you.

Four things that are easy to get wrong:

- **A lane is not activity.** On the measured account 68 of 92 cards sat in a
  Running lane while 2 agents were running. `card list --lane running` cannot
  answer "what is running?".
- **`answer` never occurs today.** No daemon code writes those runtimes, and
  Claude's question tool is disabled: agents ask in their reply. In practice
  Needs you means unread replies and failed turns.
- **A failed card in a review lane shows as `review`**, so it does not count as
  needing you.
- **The iOS push badge count differs from Needs you.** The daemon's
  `attentionFingerprint` (`internal/link/attention.go`) leaves failures out.
  This is existing drift, not changed here.

## 2. Cross-machine scope

Each conversation has one owner machine, but its owner-signed summary
(`item/summary`: runtime, activity times, reply and read counters) replicates
to every daemon, as do titles, lanes, labels, pins and rules.
`GetState{all_projects}` on any one daemon therefore covers the account.

What does **not** replicate: transcripts, the live step ("Editing file…"), the
reply preview, and delegated agents. Those need the owner machine.

Verified on the live account, read-only:

- Three daemons asked at the same time returned the same 91 rows with the same
  states and order.
- A change on the owner machine reached the local replica in 0.2 s at the
  median and 0.9 s at most (26 changes in 45 s, polled about once a second).
- If a machine is offline, its rows stay and say so. A row's state is then what
  the machine last reported, exactly as in the apps.

## 3. The command

```console
$ dieter inbox
2 need you · 2 running (as seen by laptop)

STATE     AGE  MACHINE            PROJECT       ID                          TITLE
unread    12m  desktop            website/Main  c_31c6ab74653a5f0e9d1b7a22  Fix the checkout redirect
failed    3h   server (offline)   notes/Main    c_18e50663641a4c7f8b2d9e10  Nightly import
running   4m   desktop            website/Main  c_f3decb4f11425a6b7c8d9e0f  Migrate the image pipeline
running*  21m  laptop             notes/Main    c_afa9125ae6154b3c2d1e0f9a  Write the release notes

37 more not shown, 6 of them in review (--status review or all)
3 hidden by Inbox rules (--include-hidden)
```

`*` marks a pin. IDs are complete, so they work in the next command.

```sh
dieter inbox --status needs-you              # only what waits for you
dieter inbox --status review                 # read, waiting in a review lane
dieter inbox --status all --limit 20         # the whole Inbox, one page
dieter inbox --project website --query image
dieter inbox --runs-on desktop               # conversations that run there
dieter inbox --include-hidden                # ignore the Inbox rules
dieter inbox --format json                   # or ids
dieter --machine desktop inbox               # ask that daemon instead
```

- **Default:** `--status needs-you,running`. The other values are the apps' own
  filters (`pinned`, `review`, `all`). Counts and headline cover every row that
  passes the project, machine and text filters, as in the apps' menu.
- **`--runs-on` or `--machine`:** the global `--machine` picks which daemon
  answers. `--runs-on` filters by the owner of the conversation.
- **Pages:** 50 rows by default, at most 100. The cursor holds a position
  (section, time, ID), not a row, so it still works if that row is archived. A
  row that changes section between two pages can appear twice or be missed.
- **Size:** a page also ends at 64 KiB of JSON, so it always fits the 100,000
  bytes a connector returns. Titles and names are one line of at most 200
  characters, without terminal controls.
- **Without the gateway** the command still answers, with machine IDs instead
  of names. `--runs-on` then takes an ID only; a name is an error, not an empty
  list.
- **Large workspaces:** the local daemon may return up to 256 MiB. A route to
  another machine carries 16 MiB in one message, so a larger workspace is then
  read project by project. One project over 16 MiB (hundreds of active cards
  with very long briefs) still fails there; lifting that needs option B.

One JSON row (empty fields are left out):

```json
{
  "id": "c_31c6ab74653a5f0e9d1b7a22",
  "title": "Fix the checkout redirect",
  "state": "unread",
  "section": "needs-you",
  "projectId": "p_4f1d2c3b4a59",
  "project": "website",
  "boardId": "b_9a8b7c6d5e4f",
  "board": "Main",
  "lane": "review",
  "machineId": "d_Q2x5bGVzS2V5",
  "machine": "desktop",
  "updatedAt": "2026-12-25T09:37:58Z",
  "responseSeq": 7297
}
```

The page also has `headline`, `counts`, `hidden`, `next`, `asOf`, `answeredBy`,
`incomplete`, `staleMachines` (with `lastSyncAt`) and `warnings`. Running rows
add `startedAt`. `responseSeq` is there because `card read` needs it.

**When the replica has gaps.** "All caught up" is only as good as the answering
daemon's copy, so the command checks it, whether or not a row is affected:

| Mark             | The owner machine                                       | Page may be incomplete |
| ---------------- | ------------------------------------------------------- | ---------------------- |
| `offline`        | is not connected                                        | no                     |
| `removed`        | is no longer in the account                             | no                     |
| `needs update`   | is below the minimum release, so nobody syncs with it   | if it is online        |
| `not synced`     | has never synced with the answering daemon              | yes                    |
| `catching up`    | and the answering daemon still have changes to exchange | yes                    |
| `sync blocked`   | sent a record the answering daemon cannot accept        | yes                    |
| `not responding` | is online, but two minutes passed without a sync        | yes                    |

Records that were received but could not be verified, an unreachable gateway and
unknown sync times also make a page incomplete. A peer that refuses one of
_our_ records does not: by then everything it has was read (the sync diagnostics
now say `catchup` instead of `push` when that is not so; a daemon before 0.7.480
asked with `--machine` can still hide this during a first sync).

**Differences from the apps**, all from reading one replica: no live step,
preview or delegated-agent count; no changes still queued on a phone; and an
online machine counts as "not responding" after two minutes without a peer
sync, where the apps watch their own stream.

## 4. MCP use

An AI app calls the existing tool with `{"args": ["inbox"]}`. The tool
description embeds `dieter --help`, so the command is discoverable without a
change. The server instructions point "what needs me?" at it and
at `inbox show`.

- **Prefer the table.** It is about a third of the JSON.
- **The answering machine can change** between calls. `inbox show` finds the
  owner itself; the `card` commands it prints name the owner with `--machine`.
- **Confirmation prompts.** `readOnlyHint` is a property of a tool, not of a
  command. The single `dieter` tool can do anything, so it cannot claim to be
  read-only, and an app may ask before each Inbox read. A second, read-only
  `inbox` tool would avoid that. The owner decided against it (2026-12-25): one
  tool stays the rule of ADR 0009.
- **Older machines** answer `unknown command "inbox"`. Update the machines in
  the connector order first (`dieter connector machines`).

## 5. Options

| Option                                          | For                                                                     | Against                                                                                                   |
| ----------------------------------------------- | ----------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------- |
| **A. CLI over existing RPCs** (built)           | No protocol change; works against today's daemons; smallest diff        | The rules exist in Go and Kotlin; `--machine X inbox` moves the whole workspace state                     |
| B. New `GetInbox` RPC, daemon applies the rules | Small reply on slow routes; server paging; could add owner-only details | New proto with Swift and Kotlin code, handler and parity tests; unavailable on older daemons              |
| C. Ask every online machine, like the apps      | Live step and preview                                                   | One connection per machine, slowest machine decides, offline machines vanish; no fresher in practice (§2) |
| D. Skill or prompt recipe over `card list`      | No code                                                                 | 15 calls, 265 kB, one output over the MCP cap                                                             |

A now. Move to B only if remote reads matter: `--machine` took 0.7 s over
direct TLS and 3.5 s to the slowest machine. `internal/inbox` has no I/O, so a
daemon handler could call it unchanged.

**Two implementations of the rules** is the real cost of A.
`tests/fixtures/inbox/vectors.json` holds it in check: the same cases run in Go
(`internal/inbox`) and in the Kotlin core (`InboxVectorsTest`), as already done
for the device roster and synced folders. A rule changed on one side only
fails a test once a vector covers it.

## 6. Reading and acting on one conversation

```console
$ dieter inbox show c_31c6ab74653a5f0e9d1b7a22
Fix the checkout redirect
unread · 12m · desktop · website/Main · lane review
4 files changed (+61 -12)
pull request 12 open, checks passing: https://github.com/example/website/pull/12

The redirect lost the query string. It is kept now, and a test covers it.

Reply:      dieter --machine d_Q2x5bGVzS2V5 card send c_31c6ab74653a5f0e9d1b7a22 --message TEXT
Mark read:  dieter --machine d_Q2x5bGVzS2V5 card read --response-seq 7297 c_31c6ab74653a5f0e9d1b7a22
```

- **Which reply:** the finished one that `responseMessageId` names and
  `responseSeq` stands for, however far back it is. A newer unfinished or failed
  turn does not replace it; a failed turn's error is shown first. If the agent
  went on in the same message, as after a delegation, the text is marked
  unfinished. Without a
  finished turn there is no reply, only "No finished reply yet".
- **Which text:** what follows the last tool call, or the last text before it
  if the turn ended with a tool. Cut at 8,000 bytes; `--full` prints all.
- **Where:** the overview's read names the owner, then the command connects to
  it. `GetCard` cannot name it, because a daemon refuses other machines'
  conversations. If the owner is offline, the error gives the last known state.
- **It never marks the reply read**, so your own Inbox stays correct after an
  AI app summarized it.

| To do             | Command                                       | Side effect                | Runs on |
| ----------------- | --------------------------------------------- | -------------------------- | ------- |
| Reply             | `card send ID --message …`                    | starts a turn              | owner   |
| Mark as read      | `card read --response-seq N ID`               | clears it for every client | owner   |
| Stop an agent     | `card cancel ID`                              | ends the turn              | owner   |
| Finish or archive | `card move ID --lane done`, `card archive ID` | shared card state          | any     |

**No `inbox reply`, `inbox done` or bulk "mark all read".** The `card` commands
exist and name their effect, and `inbox` stays free of actions. Following the
owner automatically is limited to this read; anything that changes state still
needs an explicit `--machine`.

## 7. Authorization and privacy

- Existing reads only: `GetState`, `ListKV`, `GetPeerStoreStatus` and, for
  `show`, `GetConversation` on daemons, and `ListDaemons` on the gateway. Callers
  get nothing they could not read before; no new grant, scope or exemption.
- Over MCP the usual grant applies. A grant is already full access, so this
  neither widens nor narrows it.
- A row carries names, IDs, state and times. It leaves out prompts, replies,
  paths, branches, provider accounts and token counts. Titles do reach the AI
  provider, and may quote the first words of a prompt. Warnings are fixed
  sentences without the underlying error, which could quote a local path.
- `show` adds the reply's text, which can contain anything the agent wrote.
- Titles and replies can contain text an agent or website wrote. AI apps should
  treat them as data. Terminal controls and text-direction overrides are removed
  before printing.

## 8. Compatibility

- No release floor, storage or protocol change. The new CLI reads any daemon
  the gateway accepts; it was checked against 0.7.476 and 0.7.478. An older
  daemon that cannot accept a newer record stops syncing at it, and its answer
  is then marked incomplete.
- The name is free. `dieter mail` has an Inbox folder and `dieter channel inbox`
  lists agent messages; the help says which Inbox this is.
- JSON fields should only be added, never renamed, once released.

## 9. Acceptance checks

| Check                                                                             | Covered by                                 |
| --------------------------------------------------------------------------------- | ------------------------------------------ |
| Go and Kotlin give the same rows, order, counts and headline                      | shared vectors, 4 cases                    |
| Through the gateway's `/mcp` with OAuth and an approved grant, two machines       | end-to-end test                            |
| Same rows and replies over the local, direct TLS and relay routes                 | end-to-end test                            |
| Reading changes neither machine's metadata revision and leaves replies unread     | end-to-end test                            |
| No prompt, path or provider in the output, no reply in the overview               | end-to-end test                            |
| Before the first sync the page says that it may be incomplete                     | end-to-end test                            |
| Offline owner: rows stay and are marked; `show` says why it cannot read           | end-to-end test                            |
| Every staleness mark, held records, no gateway, unknown sync times                | unit test                                  |
| Pages cover every row once and fit a connector's reply with hostile, 30 kB titles | unit test                                  |
| A workspace over 16 MiB; settings that change between two pages                   | unit test                                  |
| An empty, never enrolled daemon stays untouched                                   | unit test                                  |
| `show`: text after the last tool, cut and `--full`, failed turn, no reply yet     | unit test                                  |
| Live account, read-only, three machines agree                                     | checked by hand                            |
| Real Claude or ChatGPT session on the production gateway                          | **not verified**: needs a release          |
| Side by side with a running app's Inbox                                           | **not verified**: only through the vectors |

Left for later: option B, if remote reads become slow (§5).

## 10. Code map

| Path                                                         | What                                                     |
| ------------------------------------------------------------ | -------------------------------------------------------- |
| `internal/inbox/`                                            | Rules, order, counts, filters, paging; no I/O            |
| `internal/cli/rpc_inbox.go`                                  | The overview: reads, staleness, pages, table, JSON       |
| `internal/cli/rpc_inbox_show.go`                             | One conversation's last reply from its owner             |
| `internal/cli/rpc_inbox_test.go`                             | Unit tests of both                                       |
| `internal/cli/inbox_cli_e2e_test.go`                         | Two machines through MCP, direct TLS and relay           |
| `tests/fixtures/inbox/vectors.json`                          | Cases shared with the Kotlin core                        |
| `apps/kotlin/core/runtime/src/jvmTest/…/InboxVectorsTest.kt` | The core's side of the vectors                           |
| `internal/host/connectors/server.go`                         | One sentence in the MCP instructions                     |
| `internal/replication/peersync/peer.go`                      | A failed push after an unfinished pull reports `catchup` |
