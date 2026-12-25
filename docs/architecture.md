# Architecture

This is the contributor view of how Dieter is built. The user-facing view of
the same system, with transport limits and synchronization semantics, is the
[architecture guide](https://getdieter.com/docs/architecture/)
([source](../site/content/docs/architecture.md)). The rules every change keeps
are in [invariants.md](invariants.md); the attacker's view is in
[threat-model.md](threat-model.md).

## Components

| Component            | Code                                                      | Runs on                                | Owns                                                                                                                                                                                                          |
| -------------------- | --------------------------------------------------------- | -------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `dieter` daemon      | `cmd/dieter` → `internal/daemon`                          | Apple Silicon macOS, Linux amd64/arm64 | Checkouts, conversations, harness workers, files, terminals, processes, schedules, agent mail, synced folder members, the vault replica, this machine's provider logins; a replica of shared account metadata |
| `dieter` CLI         | `cmd/dieter` → `internal/cli`                             | Same binary                            | Nothing: a client of a daemon's API                                                                                                                                                                           |
| `dieter-gateway`     | `cmd/dieter-gateway` → `internal/gateway`                 | Linux (container image)                | Account sessions, enrolled daemon identities, presence, route metadata, the signed device roster, pairing requests, MCP connector grants and tokens                                                           |
| Kotlin core          | `apps/kotlin/core`                                        | Every client                           | Session, device trust, routing, sync, outbox, the phones' synced folder engine, every client rule                                                                                                             |
| Android and iOS apps | `apps/kotlin/ui`, `apps/kotlin/android`, `apps/apple/ios` | Phones and tablets                     | Presentation and platform adapters                                                                                                                                                                            |
| macOS app            | `apps/apple/mac`                                          | macOS 26+                              | Presentation and platform adapters                                                                                                                                                                            |
| Native helpers       | `native/macos`, `native/linux-capture`                    | Daemon hosts                           | Screen capture, input injection, macOS privacy mode                                                                                                                                                           |
| Harness runtime      | `internal/harness/runtime` (Node)                         | Daemon hosts                           | Bridges Codex, Claude Code, Pi, Oh My Pi, DeepSeek Harness and Strix to the daemon                                                                                                                            |

One binary, `dieter`, is both daemon and CLI: `cmd/dieter` sends `serve` and
`daemon start` to `internal/daemon` and every other command to `internal/cli`,
so the CLI never links the daemon's storage or engine.

## Data flow

```text
 native client / CLI                    gateway                       daemon
 ───────────────────                    ───────                       ──────
 Kotlin core (routes) ═ mutual TLS, direct candidate ══════════════▶ DirectServer (internal/link)
                      ═ mutual TLS, WebRTC data channel ═════════════▶ │
                      ═ mutual TLS, relay tunnel ▶ internal/gateway ═▶ │ opaque frames over
                                                                       │ four bounded lanes
                                                                       ▼
                                                                     internal/api (dieter.v1 services)
                                                                       ├─ internal/engine ── harness workers
                                                                       ├─ internal/store (DIETER_HOME)
                                                                       ├─ internal/host (terminals, exec, machine, folders)
                                                                       └─ internal/remotedesktop ── native helpers
 daemon ◀══ peer records (internal/replication), same carriers ══▶ other daemons of the account
```

- **One API.** Every client, including the CLI, speaks the `dieter.v1` daemon API:
  one service per domain in `api/proto/dieter/v1/` (`CardService`,
  `ConversationService`, `ScreenService`, …). Loopback, direct TLS, WebRTC and relay
  carry the same calls. Every remote carrier ends at the daemon's
  `DirectServer` (`internal/link/direct.go`), which authenticates the device and
  forwards the call to the loopback API.
- **Routes.** Clients prefer verified direct TLS to an advertised daemon route,
  then a data-only WebRTC channel (direct ICE or TURN), then a gateway relay
  tunnel. All three carry the same mutual TLS 1.3 connection, pinned on both
  sides to keys in the account's device roster; WebRTC signaling itself runs
  over a relay tunnel. Native clients open that tunnel alongside ICE setup.
  If WebRTC is still connecting after one second, they reuse the verified
  signaling tunnel or race a fresh relay if the first is still opening.
  A request is sent once. The data channel credits 16 KiB frames; each
  side advertises its receive window in `StartControlConnection` (Go peers 512
  frames, 8 MiB), and a peer that advertises none gets the base 16.
- **Relay.** The daemon keeps four authenticated link connections to the
  gateway (control, replication, command, subscription), each proving
  possession of the enrolled key. A client opens a tunnel with
  `RelayService.OpenTunnel`, naming the daemon and a lane; the gateway asks the
  daemon on that lane's link, the daemon dials its own loopback TLS listener,
  and the gateway splices frames of at most 64 KiB with end-to-end credits (8
  frames per direction). A frame carries everything written while it waited
  for a credit, and the gateway's HTTP/2 stream buffer holds a full window. It
  never parses them. Per daemon and lane at most
  `relay.TunnelLimit` tunnels are open (control 4, replication 8, command 32,
  subscription 32), inside per-lane byte budgets; lanes change scheduling,
  never authorization. Apps and the CLI use the command lane, peer sync the
  replication lane.
- **Device trust.** Each daemon pins the account's device roster in
  `DIETER_HOME/daemon/roster.pb` (`internal/link/trust.go`, its only writer),
  follows it with `WatchDeviceRoster`, and asks to join through a pairing
  request while it is new. Apps keep theirs in the Kotlin core. The gateway
  stores roster entries and pairing requests and verifies appends, but every
  entry is signed by a member. After a client opens a connection, and in every
  peer-sync round, both sides compare roster heads through `TrustService`, so
  an entry the gateway withholds still propagates.
- **Watches.** Clients observe each online machine's `WatchChanges` stream and
  resume from the last delivered cursor. For clients advertising gzip, the
  daemon compresses state and transcript replies per gRPC message before
  encryption. The raw loopback hop stays uncompressed. The fallback read for
  a slow transcript watch waits for a connected route before starting its
  timer. Recovery never replays mutations, process starts or stdin.
- **Execution.** `internal/engine` admits turns under a per-conversation
  runtime lease, starts harness workers through the Node runtime, and records
  transcripts and status in the store. The scheduler
  (`internal/engine/scheduler`) creates deterministic cards from authoritative
  occurrence records and runs only inside `dieter serve`.
- **Harness runtime.** The daemon embeds the runtime sources and installs them
  once per content digest under `DIETER_HOME/runtime/harness/<digest>`, with the
  managed Bun under `runtime/tools/bun`. A release daemon pins the SHA-256 of its
  platform's prebuilt archive (`buildinfo.HarnessRuntimeSHA256`), downloads it
  from its own release, checks its manifest against the embedded runtime digest
  and lockfile, and extracts it; a source build runs `npm ci` instead. The
  runtime's `package-lock.json` pins the agent CLIs (the Claude Agent SDK with
  its Claude Code executable, Codex, OMP) and every package their AI SDK bridges
  import. The Claude, Codex and OMP bridge bootstraps (`runtime-packages.mjs`)
  link those packages into the shared bootstrap directory and check each CLI's
  version and platform package instead of running npm; only DSH still installs
  from npm. An active turn keeps its runtime digest across restarts.
- **Provider accounts.** `internal/engine/accounts` holds the Claude and
  ChatGPT accounts that Claude Code, Codex and Oh My Pi turns run on
  ([ADR 0006](adr/0006-provider-accounts.md),
  [ADR 0007](adr/0007-oh-my-pi-managed-accounts.md)). Accounts, the default per
  provider, and each machine's login state with its usage are KV records
  (`provider-accounts`, `provider-account-defaults`, `provider-logins`) that
  replicate like other peer records; clients read them from their replica.
  Credentials stay on the machine that signed in. A sign-in runs the
  provider's own login on the daemon that serves `StartProviderLogin`:
  `claude auth login` in the account's config directory
  (`DIETER_HOME/provider-accounts/<id>/claude`), or `codex app-server`
  (`internal/harness/codexrpc`) on the account's auth home.
  `WatchProviderLogin` streams the URL, device code or paste prompt to the
  client, and `SubmitProviderLoginInput` hands back a pasted code or the
  loopback address a remote browser could not open. Turn admission resolves
  the conversation's account on its owner daemon and adds the account's
  environment: `CLAUDE_CONFIG_DIR` with an empty adapter `auth`, so Claude
  Code refreshes its own login, or the account's Codex access token from the
  broker. Every Dieter Codex process uses `DIETER_HOME/codex`, whose
  `config.toml` the daemon renders from `~/.codex/config.toml` plus its own
  provider block. An Oh My Pi turn resolves two accounts: the implementation
  model's (its provider follows from the `anthropic/` or `openai-codex/`
  prefix) and, for an advisor on the other provider, the `advisor_account`
  option; a Claude account needs its Oh My Pi access flag. Admission makes
  both access tokens fresh. Every Dieter OMP process uses the managed agent
  directory `DIETER_HOME/omp/agent`, which holds no login; its rendered
  `models.yml` makes OMP run `dieter provider token --turn --provider P`, and
  `GetProviderTurnToken` returns the turn's account token for that provider:
  a Codex token from the broker, or a Claude access token read from Claude
  Code's store after Claude Code refreshed it through the usage probe. OMP
  launches with fixed arguments and a per-conversation settings overlay that
  pins every chat role and sets the advisor; the model arrives through the ACP
  `model` option and the thinking level through Dieter's OMP hook, so a
  conversation can change them, the advisor or the account and still resume.
  Each daemon probes the usage of its own logins through the
  tools (Claude Code's SDK usage call, Codex `account/rateLimits/read`), adds
  the limits reported during turns and its token ledger
  (`DIETER_HOME/provider-accounts/ledger.ndjson`), and writes them into its
  login records. The gateway carries no provider data.
- **MCP connectors.** An AI app such as Claude or ChatGPT adds
  `https://GATEWAY/mcp` as a custom connector
  ([ADR 0009](adr/0009-mcp-connectors.md)). The gateway is the OAuth 2.1
  authorization server: the app identifies itself with a client ID metadata
  document from an allowlisted host, the user signs in with GitHub, and a
  trusted machine approves the request with `dieter connector approve CODE`.
  The approving daemon signs a grant statement with its roster key; the
  gateway keeps it with the hashed access and refresh tokens. Each `/mcp`
  request is checked at the gateway, then forwarded as plain HTTP through a
  connector tunnel (`TUNNEL_TARGET_CONNECTOR` on the command lane) to the
  first online machine in the account's connector order, or the one connected
  longest. The daemon verifies the signed grant against its pinned roster and
  serves a stateless MCP server (`internal/host/connectors`) with one tool,
  `dieter`, which runs its own CLI binary with the given arguments as the
  operator. The CLI's help is the tool description, so the connector follows
  the CLI. Revoking a connector, or removing the machine that approved it,
  deletes the grant and its tokens at the gateway.

## Shared metadata and peer replication

Projects, boards, labels, card placement, portable settings and synced folder
definitions are shared by every daemon of an account. Conversations,
schedules, files and execution stay with their owner machine.

- `internal/replication/crdt` implements bounded, leaderless multi-value
  registers with causal clocks. No wall clock decides an edit; concurrent edits
  become siblings that a domain rule or a person resolves. Hard limits cap
  records, actors, versions and value, state and page sizes.
- `internal/replication/schema` declares which fields each record kind has and
  validates incoming values. Owner-scoped fields carry an owner provenance
  signature that binds the account, field, causal clock and exact value to the
  owner daemon's key in the device roster; third-party peers can relay but not
  forge them.
- `internal/replication/peersync` exchanges records with each peer that is a
  daemon in the pinned roster, over the same mutual TLS carriers as clients (a
  direct candidate, WebRTC, or a relay tunnel on the replication lane), at most
  four exchanges at a time, with independent per-peer backoff. Each round also
  compares roster heads. Checkpoints advance only after durable merges.
- The store keeps peer records in its own write-ahead views
  (`internal/store/replica`); a write acknowledges local durability, not a
  quorum.
- Vault items replicate through the same records as AES-256-GCM ciphertext;
  keys are sealed to each member's hybrid ML-KEM-768/X25519 key
  (`internal/security/vault`, `internal/store/vaults`).
- Synced folders ([ADR 0005](adr/0005-synced-folders.md)) replicate only their
  definitions: the `folder` record kind (name, rules, trash policy, deletion
  guard, linked project) and one single-writer `folder-member` KV record per
  daemon member, neither with a local path. Content moves between members, not
  through replication: each daemon member exchanges index pages with the
  others and pulls files with the `FileService` transfer calls over the same
  carriers (at most 2 of the replication lane's tunnels per peer), and a phone
  does the same with its home daemon on the command lane. Folder heads ride the
  owner-only part of `WatchChanges`, so connected members start a run when a
  head moves instead of polling.

## Go packages

```text
cmd/dieter               daemon.Handles(args) ? daemon.Main : cli.Main
cmd/dieter-gateway       gateway server

internal/
  daemon/                composition root: Config, Run, Services (engine, scheduler,
                         terminals, remote exec, remote desktop, machine, folder sync,
                         API), service log
  api/                   dieter.v1 services: one handler type per service (machine, state,
                         settings, projects, boards, cards, conversations, git, files,
                         terminals, executions, screens, control, schedules, vault, kv,
                         peer, trust, channels, mail, folders, provider accounts,
                         reviews, memory),
                         composed in service.go; errors.go is the one status mapper
  engine/                turn engine: admission, leases, harness turns, queues
  engine/accounts/       provider accounts: KV registry, sign-in sessions, per-account
                         Claude config dirs and DIETER_HOME/codex, Codex token broker,
                         Oh My Pi turn tokens (omp.go), usage probes and token ledger,
                         adoption, status checks, cleanup
  engine/scheduler/      schedules and occurrence history
  harness/               harness adapters, discovery, runner, the managed Oh My Pi agent
                         dir (omp_home.go); catalog/ (embedded harnesses.yaml); runtime/
                         (Node bridge, pinned with package-lock)
  harness/agentexec/     the pinned claude and codex executables inside the harness runtime
  harness/codexrpc/      JSON-lines client for codex app-server (login, account, rate limits)
  store/                 central storage: a composition root (Store, New, Ensure, Recover,
                         Close) over aggregates: home/ (DIETER_HOME, writer lock, schema,
                         change counter), replica/ (peer replica), leases/, kv/, settings/,
                         commands/, channels/, mail/ (agent mail), folders/ (synced folder
                         members: binding, index, checkpoints, trash, status), kanban/
                         (projects, checkouts, boards, cards, chats), workspaces/,
                         conversations/, schedules/; vaults/, daemonstate/; memory/
                         (the machine-local agent memory index, SQLite FTS5, derived)
  replication/           crdt/ (bounded registers, provenance), schema/ (record kinds),
                         peersync/ (daemon-to-daemon exchange)
  link/                  gateway link client, enrollment identity and device trust
                         (sole writer of both), DirectServer and roster-pinned TLS
                         (tls.go, dial.go), relay tunnels (tunnel.go), possession proofs
  gateway/               auth (GitHub OAuth, enrollment, native sessions), hub,
                         relay tunnels, device roster and pairing requests, the MCP
                         connector authorization server and /mcp proxy (oauth*.go,
                         mcp.go, connector*.go), SQLite storage, ingress limits
  transport/             relay/ (lane and tunnel bounds, raw codec), controlrtc/
                         (TLS/gRPC over a WebRTC data channel)
  security/              roster/ (device roster, pairing, recovery key), codes/ (typed
                         Crockford codes), trust/ (signed claims), linkauth/ (daemon
                         key proofs), localauth/ (loopback API token), vault/ (vault
                         cryptography), connectorgrant/ (signed MCP connector grants)
  git/                   exec, status, SCM; changeset/, operations/, workspace/
  filetransfer/          bounded rooted file I/O, checksums and the pure one-way sync planner;
                         the pinned-descriptor walk, directories, trash moves, root identity
                         and 1 MiB block hashes that synced folders use
  folders/               synced folder rules, pure and without I/O: version vectors, entry
                         validation, reconciliation, conflict copy names, the deletion
                         guard, rules, work order (golden vectors in tests/fixtures/folders)
  host/filetransfer/     durable chunked upload sessions, quotas and commit receipts
  host/folders/          synced folder engine, started only by dieter serve: watchers,
                         scanner, peer loops and pulls, client registry, folder-member
                         records, trash sweeper, status and change-stream heads
  inbox/                 the Inbox for `dieter inbox`, pure and without I/O: states,
                         order, pins, rules, filters and page cursors; the Go counterpart
                         of the Kotlin core's activity package (shared golden vectors in
                         tests/fixtures/inbox)
  memory/                agent memory rules without I/O: observations from transcripts,
                         secret scrubbing, query terms, similarity; embed/ (the recall
                         text encoder: all-MiniLM-L6-v2 int8 weights in the binary,
                         Accelerate via purego on macOS, Go SIMD kernels elsewhere)
  host/memory/           agent memory service, background work started only by dieter
                         serve: indexing finished turns, recall across daemons, saved
                         memories, dream scheduling, validation, apply and undo
  host/                  machine/ (telemetry, power, updates), terminal/, remoteexec/,
                         serviceruntime/ (signed executables at stable paths),
                         connectors/ (the MCP server behind the gateway's /mcp: one
                         `dieter` tool that runs the CLI, call audit log)
  remotedesktop/         screen sessions, WebRTC media, native helper IPC
  cli/                   client commands only; commands.go is the command table that
                         drives dispatch, help, the help contract and tools/clidocs
  model/, prompt/        shared domain types, prompt templates
  platform/              config/ (the only reader of the environment), fsx/ (atomic
                         write + lock), fault/ (error kinds), version/ (floors),
                         buildinfo/ (version and generated identity)
  testkit/               test fixtures; topology/ builds in-process gateway + daemons
  gen/                   generated protobuf and Connect code (committed)
```

`.golangci.yml` enforces the main boundaries with depguard: the CLI does not
import the store, API, engine, daemon, harness, git or host packages; the store
does not import the API, engine, daemon or CLI, and its aggregates import only
the layers below them (home; then replica, leases, settings, commands, channels,
mail and folders; then kv and kanban; then workspaces, conversations and schedules,
which never import each other); the gateway imports no daemon-side package. `forbidigo` keeps `os.Getenv` inside
`internal/platform/config`. See [adr/0001](adr/0001-foundation-refactor.md) for
the parts of the target layout that are deferred.

Errors carry a kind from `internal/platform/fault`. `internal/api/errors.go`
maps kinds and well-known errors to RPC codes in one place; an error without a
kind is `Internal`, which the Kotlin core treats as transient.

## Clients

```text
api/proto ─▶ :core:model (Wire) ─▶ :core:runtime (all client logic, OkHttp transport on JVM/Android)
                                        │
             ┌──────────────────────────┼─────────────────────────────┐
             ▼                          ▼                             ▼
   :android (Material shell)    :ui (Compose Multiplatform)    :core:apple (Swift façade)
             └────── uses ──────▶ shared screens ◀── iOS host       │  DieterCore.framework
                                                  (apps/apple/ios)   ▼
                                               DieterKit (DieterAPI, DieterTransport,
                                               DieterPlatform) ─▶ macOS app (SwiftUI)
```

- **Kotlin core** (`apps/kotlin/core`). `:core:model` holds Wire models generated
  from `api/proto`, the core's on-device records and the client contract
  (`dieter/client/v1/client.proto`). `:core:runtime` holds every rule: one
  package per domain, `AccountSync` (one replica per machine, joined like the
  peer store), `MachineChoice` routing, a journaled outbox with deterministic
  IDs, and the `ClientApi` command/slice contract. Its `trust` package verifies
  the device roster (the Go rules, checked against the same golden vectors),
  pairs the device, and keeps it trusted, pending, removed or in conflict;
  `routing` reaches a machine only while the device is trusted, with TLS pinned
  to the machine's roster key. Its `folders` package is the phones' synced
  folder engine: the reconcile rules (checked against the Go golden vectors),
  an index sharded into 256 Wire files in `CoreStorage`, a journaled transfer
  runner, `FolderSyncPolicy` (device settings and current conditions to one
  decision per run) and `CoreRuntime.folderSyncWindow`, a bounded run against
  the home daemon. The apps inject `FolderFileSystem`, `DeviceConditions` and
  `FolderScheduler`. `:core:apple` exports it to Swift as the `DieterCore`
  framework.
- **Shared mobile UI** (`apps/kotlin/ui`). One Compose Multiplatform UI for
  Android and iOS. It sends `client.proto` commands and observes slices; it adds
  no rules.
- **Shells.** Android (`apps/kotlin/android`) and iOS (`apps/apple/ios`) supply
  credentials, the device key (Android Keystore, Secure Enclave), transport
  (pinned TLS and relay tunnels), attachments, terminals (Termux, SwiftTerm),
  screen media (WebRTC, GPU/Metal renderers) and the synced folder adapters:
  folder file systems (Android SAF trees and private app storage, the iOS
  Documents container under `NSFileCoordinator`), network and power conditions,
  and background hosts that open the core's run window (WorkManager and
  user-initiated data transfer jobs on Android, `BGTaskScheduler` on iOS).
- **macOS** (`apps/apple/mac`). SwiftUI presentation over the same core through
  `DieterKit` (`apps/apple/DieterKit`): generated Swift API types, the native
  transport and the platform side of the core. Native rendering (editor,
  transcript scrolling, Markdown, screens) stays in Swift. The Mac has no
  synced folder engine: a Mac keeps a folder copy only through a daemon running
  on it, and the app attaches a directory to that local daemon.

Per-component details: [apps/kotlin](../apps/kotlin/README.md),
[apps/apple](../apps/apple/README.md), [tests/maestro](../tests/maestro/README.md),
[deploy/gateway](../deploy/gateway/README.md).

## Generated and pinned inputs

| Source                     | Generated into                                                                                 | Command                                                        |
| -------------------------- | ---------------------------------------------------------------------------------------------- | -------------------------------------------------------------- |
| `api/proto`                | `internal/gen` (Go + Connect), `apps/apple/DieterKit` (Swift, committed), Kotlin at build time | `just generate`                                                |
| `config/identity.json`     | Go, Kotlin, Swift, Xcode and installer constants                                               | `just generate`                                                |
| `internal/cli/commands.go` | the [CLI reference](https://getdieter.com/docs/cli-reference/)                                 | `go run ./tools/clidocs -o site/content/docs/reference/cli.md` |
| `internal/platform/config` | the [environment reference](reference/environment.md)                                          | maintained by hand                                             |

CI fails when committed generated files drift from their sources.
