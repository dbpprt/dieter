# Invariants

These rules are binding for every change, whether a person or an agent makes
it. A change that needs to break one starts with an [ADR](adr/) that replaces
the rule, not with an exception in code. Where a test or lint rule enforces an
invariant, it is named; keep it passing rather than weakening it.

## Product shape

- Dieter is a local Go daemon (`dieter`, also the CLI), a machine-only Go
  gateway (`dieter-gateway`), and native macOS, iOS and Android clients. Every
  card and standalone chat is one durable local harness conversation.
- Dieter has no web UI. The public gateway root is intentionally 404; only
  OAuth completion pages, health and gateway gRPC (including relay tunnels)
  exist, plus, when `DIETER_MCP_ENABLED=1`, the MCP connector endpoint
  (`/mcp`), its OAuth metadata and `/oauth/*` pages
  ([ADR 0009](adr/0009-mcp-connectors.md)).
- All three native clients are presentation-only clients of the shared Kotlin
  core (`apps/kotlin/core`). Rules belong in the core, never in an app or the
  shared Compose UI.

## Releases and compatibility

- Ship one canonical SemVer release across gateway, daemon/CLI and native
  clients. The gateway publishes minimum client and daemon releases and rejects
  callers below those floors (`internal/platform/version`,
  `internal/api/compatibility.go`, `internal/gateway/compatibility.go`).
- Do not add historical API branches or development-store migrations. Keep only
  genuine subsystem revisions, such as remote-desktop framing and persisted
  projection formats. A breaking protocol change raises the floors instead.
- Release checksums are signed only by
  `.github/workflows/release.yml@refs/heads/main`. Installed updaters verify that
  exact identity (`internal/platform/buildinfo`, generated from
  [`config/identity.json`](../config/identity.json)); renaming the workflow is a
  protocol break that needs a floor bump.

## Data and storage

- Store all Dieter data centrally under `DIETER_HOME` (default `~/.dieter`).
  Never write Dieter metadata into project repositories.
- Use atomic writes and the central cross-process lock for every mutation
  (`internal/platform/fsx`: `WriteFile`, `LockHome`). The daemon identity file
  has exactly one writer (`internal/link`), which holds the same lock.
- Dieter owns transcripts, runtime status, harness/model configuration, queues,
  session resume data, board labels, card label assignments, fixed workflow
  positions, schedules, occurrence history and admission settings.
- Normal operation never edits central storage directly; it goes through the
  daemon API.

## Projects, replication and ownership

- Every logical project has a Dieter-generated shared identity and may have
  several checkouts across machines. Each checkout references one existing Git
  working tree by canonical path on its immutable owner daemon.
- Shared project, board, label, placement and portable settings records are
  replicated within the account by the leaderless peer store
  (`internal/replication`). No machine owns a project.
- Conversations and schedules retain one execution owner and checkout.
  Replication never moves a running agent or copies a working tree, and
  [synced folders](#synced-folders) never attach a registered checkout.
- Every card has a Dieter-generated ID and exactly one durable conversation.
- Peer records keep their hard limits (`internal/replication/crdt`: records,
  actors, versions, value, state and page sizes) and their owner provenance
  signatures.

## Execution

- Harness workers run locally on the daemon host, as the daemon user, without a
  sandbox.
- Human chat messages resume the same harness session. Agent channel messages
  ([ADR 0003](adr/0003-agent-channels.md)) join an active turn as steered peer
  input or reach an idle card in its next prompt; they start a turn only
  through a budgeted wake and never approve, trust or speak for the user. They
  replicate between the account's daemons as single-writer peer records, and
  only a card's owner daemon delivers to it.
- Agent mail ([ADR 0004](adr/0004-agent-mail.md)) is one-way: a turn of a
  conversation created with mail access may send the user a message, and no
  mail ever reaches a prompt, starts a turn, or is readable by an agent. Mail
  stays on the daemon that received it and is never replicated.
- A provider login belongs to one account on one machine and has exactly one
  refresher: the provider's own tool, or the daemon under that account's lock.
  The daemon never refreshes a Claude login itself; Claude Code does. Never
  copy a login to another machine. A Claude Code, Codex or Oh My Pi turn runs
  on the accounts its selection names (for Oh My Pi, the implementation
  model's account and, for an advisor on the other provider, the advisor's
  account), resolved on the conversation's owner daemon, and is refused when
  one of them is not signed in there (`internal/engine/accounts`).
- A code review is a bare harness turn on the conversation's owner daemon, run
  on a disposable snapshot worktree under `DIETER_HOME/runtime/reviews`, never
  in the conversation's workspace. The reviewer gets no host tools, steering,
  vault or mail; its findings reach the user and the agent and never approve,
  merge or move anything. The reviewer setting is one replicated KV record that
  only daemons write (`internal/engine/reviewer`, `ReviewService`).
- Agent memory is off until a person turns it on for a project. Each daemon
  indexes only the memory-enabled conversations it owns into
  `DIETER_HOME/memory/memory.db`, a derived index that is never replicated and
  that a reindex rebuilds; secrets and `<private>` blocks are scrubbed before
  indexing. Recall's embeddings are computed in the daemon by the model built
  into the binary, never downloaded or sent anywhere. Recall asks other daemons only over the roster-pinned peer
  carriers, bounded (8 peers, 3 s), and names the ones that did not answer.
  Saved memories are KV records in the namespace `memory` that only daemons
  write (`internal/host/memory`, `MemoryService`). Agent turns recall and save
  only in their own conversation's project; forgetting, reindexing, switches,
  the memory setting and dreams belong to people. A dream is a visible
  conversation with the fixed role `dreamer`, set only by Dieter at creation;
  only its turns get `memory_apply`, whose batch is validated all or nothing
  and can be undone. The board label Memory grants nothing.
- Permit concurrent agent turns in the same registered checkout. There are no
  global, harness or board parallel-session caps. Runtime leases enforce at most
  one active turn per conversation across API, CLI and scheduled starts.
  Transport, process and storage resource bounds still apply.
- Treat schedule occurrence records as authoritative. Use deterministic card
  identity and never replay a turn that may already have been dispatched.
- Start the scheduler only with `dieter serve` (`internal/daemon`). Constructing
  an HTTP handler in a test must not start background work.

## Network and identity

- Keep the raw Dieter data plane loopback-only, guarded by the user-only local
  API token (`internal/security/localauth`). An enrolled daemon automatically
  advertises a separate authenticated loopback TLS route; remote access goes
  through the gateway tunnel or an explicitly enabled additional direct TLS
  route.
- Every remote call is mutually authenticated TLS 1.3 between two devices of
  the account's device roster, on every carrier: direct TCP, WebRTC data
  channel and relay tunnel. The client accepts only the target daemon's roster
  key; the daemon accepts only the key of an active member together with a
  daemon token bound to that device (`internal/link/tls.go`,
  `internal/link/direct.go`). Never derive trust from a CA, a host name or
  anything the gateway supplies ([ADR 0002](adr/0002-end-to-end-encryption.md)).
- The relay is an opaque byte tunnel. The gateway must never decode, sign or
  terminate the calls inside it (`internal/gateway/relay.go`,
  `internal/transport/relay`). The only exception is a connector tunnel
  ([ADR 0009](adr/0009-mcp-connectors.md)): the gateway forwards an AI app's
  MCP request as HTTP to a daemon's in-process connector server, and the
  daemon runs it only with a grant that an active roster daemon signed
  (`internal/security/connectorgrant`, `Trust.VerifyConnectorGrant`). Never
  serve connector calls without verifying that grant, and never route
  anything else to a connector tunnel.
- Every roster entry after the genesis is signed by an active member, and every
  device verifies the chain itself (`internal/security/roster`, the Kotlin
  core's `trust` package). Devices pin the root and adopt only extensions; a
  member-signed fork is a conflict that refuses connections. A device pins a
  roster only after the approver's pairing confirmation verifies. Never let the
  gateway add a device or decide membership.
- The gateway stores only account sessions, daemon identities, presence, route
  metadata, the signed device roster, short-lived pairing requests and, for
  MCP connectors, signed grants, token digests and the machine order. Never
  put Dieter projects, transcripts, provider credentials, provider accounts or
  usage, raw provider responses or harness credentials on the gateway.
- Dieter never reads, stores, refreshes, replicates or injects Claude.ai
  credentials: Claude Code keeps each login in its own store, inside a
  per-account config directory
  ([ADR 0006](adr/0006-provider-accounts.md)). There is exactly one exception
  ([ADR 0007](adr/0007-oh-my-pi-managed-accounts.md)): an Oh My Pi turn on a
  Claude account whose Oh My Pi access a person turned on (per account, off by
  default). For that turn the conversation's owner daemon reads only the
  login's access token from Claude Code's store, and serves it only to that
  turn, on the local route, through `GetProviderTurnToken` with the turn's own
  token. It never reads or uses the refresh token and never writes Claude
  Code's store; when the token is due, it asks Claude Code to refresh
  (`internal/engine/accounts/omp.go`). The access token never enters a file,
  an environment variable, a log or a replicated record. Provider credentials
  never leave the machine that signed in; they never enter KV records, the
  vault, a client or the gateway. Provider accounts, each machine's login
  state and usage replicate between the account's daemons as validated KV
  records without secrets (`internal/replication/schema`), which only
  `ProviderAccountService` writes; a machine writes only its own login
  records.
- A daemon proves possession of its enrolled Ed25519 key on every gateway link
  connection (`internal/link/possession.go`, `internal/security/linkauth`).
  Never accept a daemon ID without cryptographic proof.
- Agent turns never change device trust: `TrustService` mutations refuse a turn
  token (`internal/api/trust.go`), and starting a roster or recovering with the
  recovery key runs only on the local route.
- Agent turns never manage connectors: every `ConnectorService` call refuses
  a turn token (`internal/api/connectors.go`), and a connector call runs the
  CLI without one (`internal/host/connectors`). A connection is approved only
  by typing its code on a trusted machine.
- Agent turns never manage provider accounts: every `ProviderAccountService`
  mutation, sign-in, sign-out and Oh My Pi access included, refuses a turn
  token (`internal/api/provider_accounts.go`). Agents may list accounts and
  choose one for the work they create.
- Client sessions and roster devices have binary full access or no access. Do
  not add scopes.
- Keep relay tunnels, queues and messages bounded (`internal/transport/relay`:
  `TunnelLimit` per daemon and lane, a `TunnelWindow` of `ChunkBytes` frames per
  direction, byte budgets per lane, daemon, account and gateway). A canceled RPC
  inside a tunnel cancels only that RPC and must not implicitly stop an agent.

## Automation surface (CLI)

- The `dieter` binary is the supported automation client as well as the daemon
  executable. Operational commands go through the running daemon API; there are
  no direct-store reads or writes for normal CLI operation. The CLI package
  must not import daemon, store, API or engine packages (enforced by depguard
  in `.golangci.yml`).
- Every RPC declared in `api/proto/dieter/v1` is implemented explicitly by the
  handler of its service in `internal/api`
  (`TestGRPCAPIImplementsEveryDeclaredRPC`) and has a CLI command
  (`TestEveryDaemonRPCMapsToCLICommand`) with offline help
  (`TestEveryDaemonCLICommandHasOfflineHelp`, `TestEveryRPCCommandIsDocumented`).
- Every operation behaves the same over the local loopback route, verified
  direct TLS and the gateway relay. Global `--machine ID|NAME` prefers verified
  direct TLS, then WebRTC, and falls back to the authenticated bounded relay.

## Remote execution

Remote execution is a separate, agent-oriented interface from screen
terminals.

- Keep it exact-argv and shell-free by default, retain stdout/stderr
  boundaries, propagate explicit exit state, and make admission idempotent when
  a key is provided.
- A watch disconnect never stops an execution.
- Keep process count, input frames, output frames and bytes, retained sessions,
  timeouts and relay streams bounded.

## Synced folders

Synced folders ([ADR 0005](adr/0005-synced-folders.md)) keep a named directory
the same on several of the account's daemons and phones.

- A folder's definition replicates as the shared `folder` record kind
  (`internal/replication/schema/domain.go`) and never carries a local path.
  Each daemon describes its own membership, and the phones homed on it, in the
  `folder-member` KV namespace, which only that daemon writes and the public KV
  API refuses (`internal/replication/schema/folder.go`). The directory a daemon
  binds stays in its own store.
- Every folder has at least one daemon member. Daemons sync with each other;
  a phone syncs only with a daemon member, its home daemon; a Mac takes part
  only through a daemon running on it. Clients never accept connections.
- Content moves only between folder members, with the `FileService` transfer
  calls inside the roster-authenticated mutual TLS carriers (direct, WebRTC,
  relay tunnel), and never through gateway storage.
- A daemon keeps a folder's member binding, index, checkpoints, client
  registry, trash and status under `DIETER_HOME/folders`
  (`internal/store/folders`), written atomically under the central lock. It
  writes nothing into the synced directory but synced files and
  `.dieter-transfer-` partials; a recorded root identity replaces marker files.
- A folder never attaches `/`, the home directory itself, system directories,
  `DIETER_HOME` or a path that contains it or lies inside it, a path that
  overlaps another member on the same daemon, or a registered checkout or any
  path inside one. `.git` is never synced.
- No wall clock decides which edit wins: entries carry version vectors,
  concurrent edits keep both versions, and an edit beats a concurrent delete.
  Every download is a compare-and-swap against the observed local revision. A
  missing or replaced root pauses the member and never becomes deletions; the
  deletion guard holds mass deletions for a person; daemon members keep deleted
  and overwritten files in the trash. These rules live once in Go
  (`internal/folders`) and once in the Kotlin core's `folders` package, and
  both pass `tests/fixtures/folders/vectors.json`.
- Agent turns never change folders, membership, held deletions or the trash.
  `CreateFolder`, `UpdateFolder`, `ArchiveFolder`, `AttachFolder`,
  `UpdateFolderMember`, `DetachFolder`, `Register/UnregisterFolderClient`,
  `ResolveFolderDeletions` and `PurgeFolderTrash` refuse a turn token
  (`internal/api/folders.go`), and the CLI refuses them inside a turn before it
  contacts any daemon, also with `--machine`. Turns may read, rescan, restore
  from the trash and transfer files.
- Start the folder engine (watchers, scanners, peer loops, the trash sweeper)
  only with `dieter serve` (`internal/host/folders`, composed in
  `internal/daemon`); constructing a handler in a test starts nothing. Phones
  sync only inside bounded run windows their platform background host grants.
- The bounds are binding: 64 folders per account; 16 members per folder; 16
  phones homed on one daemon per folder; 64 counters per version; 100,000
  entries per folder on a daemon and 25,000 on a phone; 64 GiB per file; 64
  rules; index pages of 512 entries and 2 MiB; 4 transfers per folder and 8 per
  daemon, 2 per phone; 2 folder tunnels per peer; 5 conflict copies per file;
  100 retained errors per member; trash of at most 10% of the volume or 20 GiB
  per folder; one `folder-member` write per minute per daemon and folder; a
  turn-instruction block of 8 folders and 1 KiB.

## Tests and operators

- Never stop, restart, replace or install over an operator's running daemon or
  app during tests. Use temporary `DIETER_HOME` roots, random loopback
  listeners, isolated in-process gateways and daemons (`internal/testkit`,
  `tools/fixtures/gateway`), and disposable credentials.
- Device tests use the separate E2E app identities
  (`com.getdieter.android.e2e`, `com.getdieter.ios.e2e`), disposable iOS
  simulators, and Android phones only when a profile names their exact serial.
  Missing, skipped or unavailable required assertions and cleanup failures
  fail the gate.
