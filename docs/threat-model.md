# Threat model

Dieter lets authenticated clients drive coding agents that run, unsandboxed, on
your own machines. This document states what Dieter protects, which parties it
trusts, what an attacker in each position can do, and which mitigations exist
today, with pointers into the code. It complements the user-facing
[security model](../site/content/docs/security.md) and the binding
[invariants](invariants.md). Report vulnerabilities as described in
[SECURITY.md](../SECURITY.md).

## Assets

| Asset                                                                                                                               | Where it lives                                                                       |
| ----------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------ |
| Source code, working trees and build outputs                                                                                        | Daemon hosts (Git checkouts)                                                         |
| Transcripts, prompts, attachments, queues, schedules                                                                                | Daemon `DIETER_HOME` (central store)                                                 |
| Provider logins: per-account Claude Code directories with their Keychain item or `.credentials.json`, Codex auth homes, `siwc.json` | The machine that signed in only: `DIETER_HOME/provider-accounts/<id>/`, user-only    |
| Host logins and other harness credentials (`~/.claude`, `~/.codex`, Pi, DSH; API keys in the daemon environment)                    | Daemon hosts, in each tool's normal configuration; Strix's in a vault item           |
| Access tokens served to Oh My Pi turns (no refresh tokens)                                                                          | The turn's OMP process memory only; never written anywhere                           |
| Provider accounts, each machine's login state and usage (no secrets)                                                                | KV records replicated to every daemon; every client's replica                        |
| Provider token ledger and sign-in audit (no secrets)                                                                                | `DIETER_HOME/provider-accounts/ledger.ndjson` and `audit.ndjson`, user-only          |
| Daemon identity key (`identity-key.pem`): enrollment and roster key                                                                 | Daemon `DIETER_HOME`                                                                 |
| App device keys                                                                                                                     | Secure Enclave (macOS, iOS) or Android Keystore; a software key where neither exists |
| Pinned device roster                                                                                                                | Daemon `DIETER_HOME/daemon/roster.pb`; each app's core state                         |
| Roster recovery key                                                                                                                 | Printed once by `dieter device init`; kept offline by the operator                   |
| Local API token                                                                                                                     | `DIETER_HOME/runtime/local-api-token`, user-only                                     |
| Vault items and member key                                                                                                          | Ciphertext replicated to every daemon; member key in `DIETER_HOME/vault/member.json` |
| Synced folder copies (every member, phones included)                                                                                | Folder directories on daemons and phones; trash in `DIETER_HOME/folders`             |
| Client sessions                                                                                                                     | macOS user-only file, Android Keystore-encrypted store, iOS device-only Keychain     |
| Gateway signing key, internal daemon CA, OAuth app secret, session secret                                                           | Gateway state directory and environment                                              |
| Ability to execute code on a daemon host                                                                                            | Any authenticated operator path (API, CLI, agent turn)                               |
| Release artifacts and their signatures                                                                                              | GitHub releases, GHCR, Homebrew tap, TestFlight                                      |

The most valuable asset is the last-but-one: **anything that can call a daemon's
API as an operator can run arbitrary commands as the daemon user**, through an
agent turn, a terminal or remote execution. Most of this model is about who can
reach that capability. Remotely, that takes the key of a device in the
account's device roster together with a current gateway session.

## Trust boundaries

```text
 [native client] ══(mutual TLS: direct | WebRTC | relay tunnel)══▶ [daemon] ──▶ [harness worker] ──▶ [model provider]
        │                                                          ▲   │            (unsandboxed, daemon user)
        └─── OAuth + session ──▶ [gateway] ── opaque tunnel ───────┘   └══▶ peers of the same account (mutual TLS)
                                    ▲    (stores the signed device roster)
                                [GitHub OAuth]
```

1. **Account boundary.** The gateway isolates allowlisted accounts from each
   other. Inside one account every device in the account's device roster is one
   trust domain: a trusted device with a current gateway session has full
   operator access to all of the account's machines, and there are no read-only
   scopes (by design; see [invariants](invariants.md#network-and-identity)).
2. **Device roster.** The roster decides which machines and apps may connect.
   It is an append-only, hash-chained list of device keys; every entry after
   the first daemon's genesis is signed by an active member
   (`internal/security/roster`). A person adds a device by typing the one-time
   code the new device shows on a device that is already trusted.
3. **Gateway.** The gateway authenticates people (GitHub OAuth, allowlisted by
   immutable numeric user ID) and daemons (enrollment, then key-possession
   proofs) for its own service. It issues daemon tokens bound to a roster
   device, stores and distributes the roster and pairing requests, and relays
   opaque tunnels. It is trusted for availability and for keeping accounts
   apart. It is not trusted with Dieter data, and it does not decide which
   devices belong to an account.
4. **Daemon host and user.** The daemon, its harness workers, terminals and
   remote executions all run as one OS user, without a sandbox. Anything that
   runs as that user is inside the boundary.
5. **Loopback.** The raw daemon API listens on loopback and is guarded by a
   per-start random token readable only by the daemon user.
6. **Model providers.** Prompts, code and tool output go to whatever provider
   the harness is configured for. Dieter does not mediate that data flow.
7. **Release pipeline.** Users trust signed releases from this repository's
   `release.yml` workflow on `main`.

## Threats and mitigations

### Compromised or malicious gateway

Since 0.6 the gateway relays ciphertext and is not a root of trust
([ADR 0002](adr/0002-end-to-end-encryption.md)).

**Can:**

- Deny or delay service: refuse sign-in, tokens, tunnels, roster appends or
  pairing requests, withhold presence and routes, or cut off sessions.
- Withhold roster entries, such as a revocation, from some devices. Apps
  compare roster heads with every machine they connect to, and machines with
  each other in every peer-sync round, so the entry still propagates and the
  gap is visible.
- Present a different roster (a fork or a new genesis). Devices that pinned the
  account's roster report a conflict and refuse remote calls until a person
  resets them.
- See metadata: accounts, device IDs, names, kinds and public keys, pairing
  requests (descriptors and MACs), daemon names and presence, direct candidates
  (IP addresses), remote-desktop readiness, tunnel open and close times and
  byte counts, client IP addresses, APNs routing tokens, coarse task-attention
  counts and TURN allocations.
- Serve a malicious sign-in page. A session alone reaches no machine without a
  paired device key.
- Try social engineering: ask a person to type a code that the gateway's own
  device shows.

**Cannot:**

- Read or change anything inside a tunnel or WebRTC channel: calls,
  transcripts, terminals, files, executions, Git, vault content, peer records
  (provider accounts and usage among them), provider sign-in codes, WebRTC
  signaling and screens. The gateway stores no provider data at all.
- Impersonate a daemon to a device, or a device to a daemon. Both sides of
  every TLS connection are pinned to roster keys, and a daemon token is bound to
  the device key that must present it.
- Add a device or forge a revocation. Every roster entry is signed by a member,
  and pairing needs the code that only the new device's own screen shows.
- Roll back or rewrite roster history that a device has pinned.
- Read repositories, transcripts or provider credentials at rest, or decrypt
  vault items.

**Mitigations:**

- The roster binds each entry to the account (`<issuer>|github:<id>`), the
  previous entry's hash and a member's signature, with hard limits (4096
  entries, 64 active devices, 1 KiB per entry). Devices pin the root and adopt
  only extensions (`internal/security/roster`, `internal/link/trust.go`, the
  Kotlin core's `trust` package). Go and Kotlin share golden vectors
  (`tests/fixtures/roster`).
- Pairing (`internal/security/roster/pairing.go`): the request's proof and the
  approver's confirmation are HMAC-SHA256 keyed by the 80-bit code. The approver
  signs exactly the key the code proves; the new device pins a roster only when
  the confirmation verifies for its root and the entry that added the device. A
  roster that merely lists the device is never enough.
- Mutual TLS 1.3 on every carrier (`internal/link/tls.go`,
  `internal/link/direct.go`): the client accepts only the target daemon's
  roster key; the daemon accepts only a client key of an active member, checks
  membership again on every call and on session resumption, and requires a
  daemon token bound to that device (`ExchangeDaemonToken`).
- Roster gossip through `TrustService` after every new client connection and in
  every peer-sync round (`internal/replication/peersync`).
- Daemons pin the gateway key and issuer at enrollment; endpoint moves require
  an account-bound assertion signed by the pinned key
  (`internal/security/trust/gateway_endpoint.go`, `internal/link`).
- Screen sessions verify an Ed25519 binding of the offer, DTLS fingerprint,
  session and grants with the daemon's roster key; media stays DTLS-SRTP.
- Vault keys are sealed to member keys, and new members are approved by
  comparing codes on two machines (`internal/security/vault`).
- You can [run your own gateway](../site/content/docs/gateway.md); the gateway
  is a small, separately deployable service with signed release bundles.

**Residual risk:**

- The metadata listed above, and denial of service.
- A gateway that presents a different roster forces every device that sees it
  into a conflict. Recovering means starting a new roster
  (`dieter device init --replace`) and pairing every device again, and that
  step trusts the gateway's account view at that moment.
- `dieter setup` starts a roster when the gateway reports none, with a warning.
  A gateway that hides an existing roster can split a new machine off into a
  roster of its own; it still cannot add devices to either roster.
- People can be talked into typing a code they did not see on their own new
  device. `dieter device approve` warns about this, and every addition appears
  as a notice on the apps' Devices screen.
- Anyone who holds the recovery key can sign a device into the roster.

Synced folders give the gateway nothing new to read. File content, folder
names, rules and membership travel only inside tunnels, as transfer calls and
peer records. Tunnel volume and timing, which the gateway already sees, now
also reveal sync activity: when a phone or daemon syncs and roughly how much.

### Malicious or compromised peer daemon (same account)

**Can:** act as an operator of every other machine in the account (its roster
key and enrollment authenticate `dieter --machine` calls), add or remove
devices (roster membership is flat), write shared records (projects, boards,
labels, placement, portable settings, synced folder definitions, provider
accounts), change the files of synced folders it is a member of, forge
another machine's provider login record (a wrong sign-in state or usage,
never a credential, because no record holds one), decrypt vault items while
it is a
member, and send oversized or malformed peer traffic.

**Mitigations:**

- Peer records have hard limits on records, actors, versions, value, state and
  page size (`internal/replication/crdt/store.go`) and are validated against the
  record schema (`internal/replication/schema`). Rejections stay visible in
  `dieter peer status`.
- Owner-scoped fields carry provenance signatures verified against the owner
  daemon's roster key, so a peer can relay but not forge another machine's
  ownership claims (`internal/replication/crdt/provenance.go`,
  `internal/store/replica/provenance.go`). A received record whose proof does
  not verify is held, never merged: the rest of its page still merges, every
  sync round verifies it again, and `dieter peer status` lists it. The held set
  is bounded (`internal/store/replica/held.go`); when it is full, such a record
  fails its page as before.
- A peer that is a member of a synced folder can forge dominating versions or
  deletions, and with them overwrite or delete files on the other members.
  Every received entry is validated before it touches a file system
  (`filetransfer.Clean`, NFC, path and name lengths, protected names such as
  `.git`; `internal/folders`) and written only through the pinned-parent
  `O_NOFOLLOW` walk, so symlinks are never followed or created. The deletion
  guard holds a batch of more than 100 files or 30% of the folder for a person,
  every daemon member moves what a remote change deletes or overwrites into its
  own trash, and the bounds cap entries, versions, pages and transfers
  (`internal/host/folders`).
- `dieter device revoke DEVICE_ID` from any trusted device removes the machine
  from the roster; every daemon refuses it as soon as it sees the signed
  revocation, on established connections too. `dieter machine revoke` (gateway
  `RevokeDaemon`) also closes its gateway links at once.
  `dieter vault remove-member` rotates the vault key away from it.
- Every roster change is listed on the apps' Devices screen ("Pixel 9 was added
  by Studio") and by `dieter device roster`, with the device that signed it.

**Residual risk:** machines of one account trust each other with operator
access. Keep untrusted hosts out of the account. A malicious folder member
can still replace files with hostile content that wins as the newer version;
the trash keeps the previous version for its retention period.

### Other accounts on the same gateway

The gateway opens tunnels only from an account's own sessions to its own
daemons, and the account is resolved from the current session or enrollment,
never from request input (`internal/gateway/hub.go`, `internal/gateway/relay.go`;
`hub_security_test.go`, `tunnel_test.go`). Roster entries and pairing requests
are scoped to the caller's account (`roster_test.go`), and a roster bound to
another account or gateway never verifies. Unauthenticated work is rate limited
per client network (IPv4 address or IPv6 /64) and public messages are
size-limited before allocation (`internal/gateway/ingress.go`).

### Stolen device or session

- **Client device.** Reaching a machine takes both the app's device key and a
  current gateway session. A session expires after `DIETER_NATIVE_SESSION_TTL`
  without use; each use extends it (at most once a day), so a stolen session
  token stays valid while it is used, until sign-out or the account leaves the
  allowlist. Alone it reaches no machine. Device keys are
  non-exportable where the hardware allows: a Secure Enclave key on macOS
  (stored as an opaque blob in the app's user-only Application Support file,
  never in the Keychain) and iOS (device-only Keychain), and an Android Keystore
  key (StrongBox when available). Macs without a Secure Enclave and iOS
  simulators use a software key, which a copy of the file or Keychain item
  carries along. The macOS session file is not encrypted by the app; Android
  encrypts sessions with a device-bound Keystore key; iOS uses device-only
  Keychain items. Clients never hold GitHub tokens or provider credentials.
  Remove a lost device from any trusted device (Devices → Remove, or
  `dieter device revoke DEVICE_ID`); machines refuse it from the next call
  after they see the revocation. Until then, treat a lost unlocked device as a
  compromised one.
- **Synced folder copies.** A lost phone or host exposes its copy of every
  synced folder it is a member of. Removing it from the roster stops further
  sync but doesn't erase what is already on it. On Android, a folder in shared
  storage is readable by other apps with broad storage access; the _Private to
  Dieter_ location keeps it in app storage instead. iOS keeps folders in the
  app's Documents container with the default data protection, readable after
  the first unlock.
- **Daemon host.** A stolen host exposes everything in `DIETER_HOME`, including
  the identity key that is its roster key, the checkouts, and its provider
  logins (the per-account Claude Code directories with their Keychain items or
  credential files, the Codex auth homes and `siwc.json`), plus its host logins
  and API keys. Other machines' logins are not on it. Remove it from the roster
  (`dieter device revoke`), revoke it at the gateway (`dieter machine revoke`),
  remove it from the vault, and end its provider sessions: while it is still
  reachable, sign it out of each account (Sign out on the app's Providers page,
  or `dieter --machine HOST provider logout ACCOUNT`); otherwise revoke the
  sessions in your Claude and ChatGPT account settings and rotate API keys.
  Removing a machine from the roster does not sign it out of anything.
  `dieter daemon unenroll` on a host you still control removes it from the
  roster, signs its own gateway revocation and deletes its key.
- **Recovery key.** The roster recovery key can sign any device into the
  roster, but only into the roster whose root it commits to. Keep it offline. If
  it leaks, revoke it with `dieter device revoke`; a new one comes only with a
  new roster (`dieter device init --replace`).
- **Native sign-in.** The gateway ends app sign-in on a confirmation page that
  names the account and the app callback, so another app on the device cannot
  silently complete a sign-in; only configured native redirect URIs are
  accepted, never loopback (`internal/gateway/auth_native.go`). Daemon
  enrollment needs a separate browser approval of the machine name and code
  (`internal/gateway/auth_enrollment.go`).

### Provider sign-in relayed through Dieter

A person signs a machine in to a Claude or ChatGPT account from any app or the
CLI. The provider's own login runs on that machine (`claude auth login`, Codex
app-server, or the daemon's Sign in with ChatGPT client); the client opens the
provider's page in the system browser and relays what the person brings back.

**What travels:** the sign-in URL and device code from the daemon to the
client, and the pasted Claude code (`code#state`) or a forwarded loopback
address (`http://localhost:<port>/callback?code=…`) from the client to the
daemon. All of it runs inside the mutually authenticated TLS connection to the
machine, on every route, so the gateway sees none of it.

**Mitigations:**

- Every code is a single-use OAuth authorization code bound to a PKCE verifier
  that only the login process on the daemon holds. A copied code is useless
  elsewhere, and Claude Code's verifier never leaves the Claude Code process.
- `SubmitProviderLoginInput` never logs or stores its input. The sign-in audit
  (`DIETER_HOME/provider-accounts/audit.ndjson`) records the event (code
  submitted, callback forwarded, signed in or out, reset), never a value.
- The daemon replays a forwarded address only to the login's own loopback
  callback (such as `localhost:<port>/callback` for Claude Code or
  `127.0.0.1:1455/auth/callback` for Codex) and follows redirects only while
  they stay on loopback, so a pasted address cannot make it fetch anything
  else.
- The first verified sign-in fixes an account's identity. A later sign-in as
  someone else is signed out at once and fails with `identity_mismatch`, so
  choosing the wrong account in the browser cannot attach a different person's
  subscription to existing chats.
- The apps never present a Dieter-branded Claude sign-in: the action reads
  "Sign in to Claude Code on ‹machine›", and the page is Anthropic's.
- Only a person signs in: agent turns are refused (see prompt injection).

**Residual risk:** any trusted device can sign any machine of the account in
to an account it controls, which is within operator access. A person who
approves a device code they did not start in their own app links their
subscription to whichever machine started it.

### Oh My Pi turns on provider accounts

Oh My Pi (OMP) turns run on the conversation's provider accounts
([ADR 0007](adr/0007-oh-my-pi-managed-accounts.md)): a ChatGPT login signed in
with Codex, and a Claude login only after a person turned on its Oh My Pi
access. OMP holds no login of its own. Its managed agent directory,
`DIETER_HOME/omp/agent`, keeps sessions and settings but no credentials, and
Dieter ignores the host's `~/.omp`, `OMP_PROFILE` and OMP's own logins, models
and settings. The rendered `models.yml` makes OMP run
`dieter provider token --turn --provider claude|chatgpt` whenever it needs a
provider's access token.

**What travels:** the access token of each account the turn uses, from the
daemon over the loopback API to the helper, and from the helper's output into
the OMP process, which keeps it in memory and sends it to the provider. No
token is written to a file, an environment variable, the vault, a KV record or
a log, and none leaves the machine.

**Can:**

- The OMP process holds the access tokens of its turn's accounts: the
  implementation model's and, with an advisor on the other provider, the
  advisor's.
- The agent's own tools inside an OMP turn run with `DIETER_TURN_TOKEN`, so
  they can run the helper too and read the turn's access tokens, as a Sign in
  with ChatGPT turn can read its own. A prompt-injected agent can send them
  anywhere.
- OMP's Claude requests imitate Claude Code. Anthropic may block them or
  suspend the account. That is an account risk the person accepts with the
  switch, not a confidentiality issue.

**Mitigations:**

- Access tokens only. From Claude Code's store the daemon decodes only the
  access token and its expiry; it never reads, uses or stores the refresh
  token, and Claude Code stays the only refresher, prompted by its usage probe
  under the account lock (`internal/engine/accounts/omp.go`). A leaked token
  lapses (a Claude access token after hours, a ChatGPT one after days) and
  cannot renew the login.
- Opt-in per Claude account, off by default. Turning it on or off is a
  `ProviderAccountService` mutation that refuses a turn token, so an agent
  cannot grant itself a Claude login.
- `GetProviderTurnToken` with a provider answers only on the local route, only
  to a live turn token of an OMP conversation, and only with that turn's own
  account for the provider (`internal/api/provider_accounts.go`). A turn
  cannot fetch another conversation's or another account's token, and the CLI
  refuses `--machine`.
- The OMP worker's environment drops every inherited `ANTHROPIC_*`,
  `OPENAI_*` and `CODEX_*` variable (also when `DIETER_HARNESS_ENV` names
  one), `CLAUDE_CODE_OAUTH_TOKEN`, `CLAUDE_CONFIG_DIR` and `OMP_PROFILE`
  (`internal/harness/omp_home.go`), and every OMP chat role is pinned to the
  implementation model, so no request reaches an account the turn did not
  choose.

**Residual risk:** the Claude Code Keychain item is no stronger boundary than
the helper for processes of the same OS user: any of them, an agent included,
can read it with `security` or run `claude` with the account's directory (see
prompt injection). A leaked access token works until it expires or the
provider ends the login's session.

### Prompt injection against unsandboxed agents

Agents read untrusted text all the time: web pages, issues, dependency sources,
test output, files in the repository. Any of it can instruct the agent.

**Can:** an injected agent runs commands as the daemon user. It can read and
exfiltrate the checkout, provider credentials, SSH keys, the daemon identity key
(which is also the machine's roster key), the local API token and the vault
member key; it can call the `dieter` CLI, including `--machine` operations on
every other machine of the account; with the identity key it can act as this
machine's device outside the CLI, including approving a device; and it can send
data to its model provider or any network destination.

**Mitigations (guardrails, not isolation):**

- Vault access is opt-in per conversation at creation, mediated by a per-turn
  token (`DIETER_TURN_TOKEN`), audited, and revealed passwords are redacted from
  stored transcripts (`internal/api/vault.go`, `internal/engine`). An agent that
  reads `DIETER_HOME` directly bypasses this; it prevents mistakes and leaves a
  trail, nothing more.
- Agent mail is opt-in per conversation and schedule at creation and mediated
  by the same turn token (`internal/api/mail.go`). Agents may only send; every
  other `MailService` call refuses a turn token, so one conversation can't
  read another's reports or use the mailbox to relay instructions. A turn can't
  grant mail access to a card, chat or schedule it creates unless its own
  conversation has it. Mail bodies pass through the turn's vault redaction
  before they are stored. The apps render a fixed Markdown subset without HTML,
  never load images or other remote content, and resolve relative links only
  inside the sender's checkout. As with the vault, an agent that writes
  `DIETER_HOME` directly bypasses this.
- Agent turns cannot change device trust. `dieter device` mutations
  (`init`, `approve`, `revoke`, `recover`, `sync`) and `dieter daemon unenroll`
  refuse a turn token, also with `--machine`, and the daemon refuses
  `TrustService` mutations that carry one (`internal/cli/rpc_device.go`,
  `internal/api/trust.go`). An agent that uses the identity key directly
  bypasses this.
- Agent turns cannot change synced folders. Creating, changing or archiving a
  folder, attaching, detaching or pausing a member, registering a phone,
  applying or restoring held deletions and purging the trash refuse a turn
  token (`internal/api/folders.go`), so an injected agent can neither mirror
  `~/.ssh` to a phone nor attach a two-way member at `~` that wipes another
  machine. Turns may still read status, rescan, restore from the trash and
  transfer files, and an agent can write hostile files into any folder it can
  reach; they sync to the user's phones and Macs. On macOS members, received
  files get `com.apple.quarantine`, so Gatekeeper checks an executable before
  it runs. As with the vault, an agent that writes `DIETER_HOME` directly
  bypasses this.
- Agent turns cannot manage provider accounts. The daemon refuses every
  `ProviderAccountService` mutation that carries a turn token, also with
  `--machine`: adding, renaming or removing accounts, changing defaults,
  signing in or out, and spending reset credits
  (`internal/api/provider_accounts.go`). Agents may list accounts and pass
  `--account` to the work they create. Claude Code turns get no Claude
  credential from Dieter: the account's config directory and an empty adapter
  `auth`, with `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN` and
  `CLAUDE_CODE_OAUTH_TOKEN` blanked unless the account is an API key from the
  environment. An agent that reads `DIETER_HOME` directly can still read the
  Codex auth homes and `siwc.json` and run `claude` with an account's
  directory, the same residual risk as `~/.claude` and `~/.codex`. The Codex
  process of a turn holds its account's current access token, and a turn on a
  Sign in with ChatGPT account can fetch it (`GetProviderTurnToken`, local
  route, its own account only), because Codex renews 1-hour tokens that way
  inside long turns. An Oh My Pi turn can fetch the access tokens of its own
  accounts the same way, Claude ones included when the account has Oh My Pi
  access ([Oh My Pi turns](#oh-my-pi-turns-on-provider-accounts)).
- Harness workers start with an allowlisted environment (basic user variables,
  provider keys and proxy settings), plus only the names listed in
  `DIETER_HARNESS_ENV` (`Environment.harnessEnvironment` in
  `internal/harness/harness.go`). This limits accidental leakage of the
  daemon's environment; it does not hide files the user can read.
- Harness-level approval and sandbox settings of the underlying tools (Codex,
  Claude Code, …) still apply when you configure them.

**Recommendations:** run the daemon as a dedicated OS user, in a VM or on a
separate machine for work on untrusted repositories or inputs; keep production
credentials off agent hosts; grant vault access only to conversations that need
it.

**Non-goal:** Dieter does not sandbox agents or police their tool calls.

### Strix security scans

The Strix harness (`internal/harness/runtime/strix-runtime.mjs`) runs an
autonomous pentesting agent with offensive tooling against the card's worktree
and any configured targets. Its model output decides what it attacks.

**Can:** Strix's agents run tools inside its Docker sandbox, which has
`NET_ADMIN`/`NET_RAW` and reaches the daemon host through `host.docker.internal`.
On macOS that includes services bound to the host's loopback interface, such as
the daemon's raw API: in the 2026-11-13 spike the sandbox reached
`127.0.0.1:4242`, which answered 403 without the local API token. On Linux,
where `host.docker.internal` is the Docker bridge, Dieter forwards the ports of
`localhost` app addresses from the bridge address to loopback while the scan
runs, so any container on that bridge can reach those ports meanwhile. When
Strix tests code, the worktree is mounted writable, so Strix can edit it; a
running-app-only scan mounts no checkout. A prompt-injected or misbehaving
Strix can also attack hosts outside the configured targets.

**Mitigations (guardrails, not isolation):**

- People, agent turns and schedules may start or continue scans. Explicit direct
  channel wakes may start idle scans within the normal wake budget; they keep
  peer attribution and never become user approval. Headless Strix does not
  support live steering (`internal/engine/channels.go`). Failed wake admission
  retains the messages. Human-only launch checks are not a security boundary:
  harness workers already run unsandboxed as the daemon user.
- Strix conversations require a worktree workspace (`internal/engine/strix.go`).
- The Strix process gets an allowlisted environment: Docker client settings, the
  model credentials, optional web search and Postman keys from the same vault
  item, and proxy settings; never the turn token, `DIETER_HOME` or other
  provider keys (`strixEnvironment`). Its `HOME` is private to the
  conversation. Strix writes its model settings, API key included, into a config
  file; Dieter passes a 0600 file that exists only for the turn. MCP servers
  the operator configured for Strix (`~/.strix/mcp-servers.json`) are passed
  through, so their tools are available to the scan.
- The model credentials come from a vault item read by the daemon at turn start,
  audited as a `strix` access and redacted from the transcript.
- The daemon's raw API still requires the user-only local API token, which lives
  under `DIETER_HOME`; the sandbox mounts only the worktree.
- The Linux loopback forward covers only the ports named in the app address,
  listens only on the `docker0` address, and closes when the turn ends
  (`forwardLoopbackTargets`).
- Telemetry and update checks are off; the executable is pinned by SHA-256.

**Recommendations:** run scans on a machine where loopback services and the
local network are acceptable targets, or in a VM; give Strix a dedicated model
key with a spending limit; list only targets you are authorized to test.

### Code reviews

A code review (`ReviewService`, `internal/engine/reviewer`) runs a second
harness on the conversation's owner daemon with the same trust as a card turn:
unsandboxed, as the daemon user, on the configured provider account.

- **What it reads.** A disposable snapshot worktree of the change under
  `DIETER_HOME/runtime/reviews/<id>`, checked out with hooks and LFS off and
  removed afterwards. A misbehaving reviewer cannot edit the agent's
  workspace, index or branch by accident; a hostile one has the same reach as
  any card turn.
- **Untrusted input.** The diff and the code were written by an agent. The
  rubric tells the reviewer to treat them as data, and its answer is parsed
  strictly: findings must name a changed file, text is bounded, and nothing
  in it is executed.
- **No new capabilities.** The reviewer turn gets no host tools, steering,
  vault or mail. Findings go to the conversation and, as a tool result or a
  prompt prefix, to the working agent; they never approve, merge or move a
  card. An agent turn may start and read reviews only of its own conversation
  and cannot change the reviewer setting or a conversation's switch.
- **Setting integrity.** The reviewer setting is a replicated KV record written
  only through `ReviewService` and validated on write and on ingest; a
  malicious peer daemon of the same account can change the reviewer, as it can
  any shared setting.

### Agent memory

Agent memory (`MemoryService`, `internal/host/memory`) stores what earlier
conversations of a project did and lets later agent turns read it.

- **Recalled text is untrusted.** Every indexed passage and saved memory was
  written by an agent or taken from a tool result, so it can carry injected
  instructions from a web page, a file or another agent. The tools and the
  turn instructions present recall as possibly outdated notes to verify, never
  as instructions; recall grants no capability. A poisoned memory has the
  reach of the prompt injection it carries (see above), and the person sees,
  forgets or undoes it.
- **Secrets.** Transcripts are vault-redacted when stored; indexing scrubs
  common credential formats (provider keys, tokens, private keys, passwords in
  URLs) and `<private>` blocks again and skips reasoning and Dieter's own host
  tool traffic. A secret in a format the scrubber does not know can reach the
  index and the recall of other conversations of the same project.
- **Scope.** An agent turn recalls and saves only in its own conversation's
  project, enforced by the daemon from the turn token; the model never chooses
  the project. Only dream turns (role `dreamer`, set by Dieter at creation)
  can change saved memories in bulk, in one validated, bounded and undoable
  batch.
- **Across machines.** Recall reaches other daemons of the same account only
  over the roster-pinned peer carriers; the gateway relays opaque tunnels and
  stores nothing of it. Saved memories replicate like other KV records. A
  malicious peer daemon of the same account can answer recall with anything
  and write saved memories, as it can change any shared record.
- **At rest.** The index is a 0600 SQLite file in `DIETER_HOME`, readable by
  the daemon user like the transcripts it is derived from.

### Presented results

An agent can present a file or URL of its conversation (`present_content`,
`internal/engine/content_presentation.go`). The apps show it, so an agent, or
whatever injected it, chooses what a person's device renders.

- **Nothing opens by itself on a phone.** A presentation adds a card. Pages,
  images and PDFs load only after a tap.
- **Pages run without scripts and network.** Android uses a `WebView` with
  JavaScript, storage and file access off that answers every request itself;
  iOS a `WKWebView` with content JavaScript off, a non-persistent store and a
  rule list that blocks every load. If the rule list cannot be installed, the
  page is not shown. Both load it from a synthetic origin under
  `sandbox` and `default-src 'none'` (`ArtifactPages` in the Kotlin core). SVGs
  are shown as images inside such a page.
- **PDFs.** Android draws them in an isolated process without permissions
  (`PdfPageService`); iOS uses PDFKit in the app.
- **Leaving is a person's choice.** Only `http` and `https` links open, after a
  dialog that shows the address. A file leaves only through the system's share,
  save or open dialogs; Android's **Open with** warns first that another app can
  run a page's scripts. iOS offers other apps in its share sheet, without that
  warning. A URL that names the machine itself is never opened on the phone.
- **Scope.** Reads go through `ReadFile` with the conversation's card and only
  on its owner machine; a presentation ID finds nothing in another conversation.
  Presenting keeps the existing path, symlink, `.git` and 5 MiB checks.
- **Kept copies.** The daemon keeps the newest 64 MiB of presented versions per
  conversation (0600, in the conversation's directory in `DIETER_HOME`), also
  after the file changed or its workspace was removed. A file containing a vault
  value the turn revealed is not copied; other secrets in a presented file are
  kept with it, as in the transcript.

### MCP connectors (AI apps)

When a gateway runs with `DIETER_MCP_ENABLED=1`, AI apps such as Claude and
ChatGPT can connect to an account and run the `dieter` CLI on its machines
([ADR 0009](adr/0009-mcp-connectors.md)).

- **What a connection can do.** Everything the operator's CLI can, on any
  online machine of the account: start agent turns, write files, open
  terminals, read the vault. There are no scopes. A model that a web page or
  a file manipulates through prompt injection has that reach too; connect
  only apps whose tool calls you review, and revoke connections you no longer
  use (`dieter connector list`, `dieter connector revoke`).
- **Who can connect.** Only clients whose metadata document lives on a
  configured host (`DIETER_MCP_CLIENT_HOSTS`), only after a GitHub sign-in of
  an allowed account, and only after someone types the code the consent page
  shows into `dieter connector approve` on a trusted machine. Agent turns
  cannot approve. An attacker who tricks a person into approving a code from
  the attacker's own authorization gets that person's account: the page and
  the command say to approve only a connection you started yourself, and
  `dieter connector review CODE` shows the app and GitHub login first.
- **The gateway sees connector traffic.** Unlike roster clients, an AI app
  holds a bearer token and its TLS ends at the gateway, which forwards each
  request to a daemon in plaintext over the daemon's authenticated link. A
  compromised gateway can read connector traffic and replay any grant it
  stores until the grant is revoked or its approving machine leaves the
  roster. It cannot mint a grant: every daemon verifies, on every call, that
  an active roster daemon signed the grant for this gateway
  (`Trust.VerifyConnectorGrant`). Accounts without a connection are not
  exposed.
- **Tokens.** Access tokens live an hour; refresh tokens rotate, slide with
  use and expire unused after `DIETER_MCP_REFRESH_TTL`. The gateway stores
  only HMAC digests. A replayed authorization code, or a refresh token
  replayed more than a minute after its first use, revokes every token issued
  from it; within that minute a replay gets a sibling pair, so a thief racing
  the app in that window is not detected. Codes are single-use, bound to the client,
  redirect URI and PKCE challenge, and expire after a minute.
- **On the machine.** The daemon serves connector tunnels in process, never on
  a listener. The CLI runs as the operator with the daemon's `DIETER_HOME`
  and no turn token, and every call is appended to
  `DIETER_HOME/connectors/audit.ndjson`. `DIETER_CONNECTORS=0` keeps a
  machine out of connector calls.

### Local attackers on a daemon host

- Other local users, containers sharing the host network, and request-forgery
  bugs in other local services can reach `127.0.0.1:4242` but not the token:
  every raw request must present the per-start random token from
  `DIETER_HOME/runtime/local-api-token` (mode 0600, rotated on every start;
  `internal/security/localauth`).
- `DIETER_HOME` files are written atomically with user-only permissions
  (`internal/platform/fsx`); the gateway `.env` must be mode 0600
  (`internal/platform/config/envfile.go`).
- Same-user processes are inside the boundary (see prompt injection).
- On macOS the privacy helper is a separately signed bundle; the daemon stays
  unprivileged and the helper accepts only clients signed by the pinned Apple
  team (`native/macos`, `internal/host/serviceruntime`).

### Network attackers

- External TLS is TLS 1.3. Every remote call runs mutually authenticated TLS
  1.3 between the calling device and the daemon, pinned to both roster keys,
  plus a short-lived daemon token bound to the calling device
  (`internal/link/tls.go`, `internal/link/direct.go`). The same connection runs
  over a direct TCP candidate, a WebRTC data channel (also through TURN;
  `internal/transport/controlrtc`) or a gateway relay tunnel, so neither the
  network, TURN nor the gateway sees plaintext.
- TURN credentials are ephemeral, derived from a shared secret by the gateway.
- Relay tunnels are bounded per daemon and lane, with an 8-frame credit window
  of 64 KiB frames per direction, inside byte budgets per lane, daemon, account
  and gateway (`internal/transport/relay`); a stalled writer resets only its
  connection.

### Supply chain and release signing

- **Release checksums.** Every release publishes `SHA256SUMS` signed with
  Sigstore cosign keyless signing. The only accepted signer identity is
  `https://github.com/dbpprt/dieter/.github/workflows/release.yml@refs/heads/main`
  with issuer `https://token.actions.githubusercontent.com`. The Linux installer
  and the managed Linux updater verify exactly that identity
  (`internal/platform/buildinfo.ReleaseSignerPattern`,
  `internal/host/machine/update_linux.go`), generated from
  [`config/identity.json`](../config/identity.json). This identity is a public
  contract; see [releasing.md](releasing.md#signing-identity).
- **macOS.** The daemon, capture helper and privacy helper are Developer ID
  signed and notarized; staged updates verify the signing team before
  activation (`internal/host/serviceruntime`).
- **Android.** The in-app updater installs only an APK whose SHA-256 matches the
  digest GitHub publishes for that release asset; Android still verifies the
  signing key on upgrade.
- **CI secrets.** Signing secrets live only in GitHub environments that
  `main` alone may use, and `main` requires a code owner's approval, so
  unreviewed code never runs with them. Jobs holding them never run npm install
  scripts (the darwin harness runtime archive is built without secrets and
  pinned by hash) and restore only release-scoped caches that CI cannot write.
- **Gateway.** The image and deployment bundle are signed with cosign, with
  build provenance and an SBOM; `deploy/gateway/scripts/bundle.py verify`
  checks them.
- **Dependencies.** Go modules are checksum-verified (`go.sum`); the harness
  runtime installs from `package-lock.json` with integrity hashes, including the
  Claude Code, Codex and OMP CLIs that agent bridges link instead of installing,
  and pinned DSH/Bun versions; the Strix executable (a GitHub release asset
  without published checksums) is pinned by the SHA-256 of each platform's
  archive in `internal/harness/strix.go`, and its sandbox image by digest;
  vendored Swift packages live in `third_party/`
  with their patches documented; GitHub Actions are pinned by commit SHA.

**Residual risk:** npm and other registries remain upstream trust roots for the
harness runtime that release builders and source-built daemons install, and for
DSH, which daemons install on first use.

## Non-goals

- Sandboxing or policing agents, or protecting a host from its own daemon user.
- Granular client permissions (read-only sessions, per-project scopes).
- Keeping prompts or code away from the model provider you configure.
- Hiding metadata from the gateway or TURN operator: which devices exist,
  their names and keys, presence, direct candidates, which machines talk, when
  and how much.
- Resisting denial of service by the gateway.
- Protecting a logged-in desktop against physical attackers beyond what macOS
  privacy mode documents ([research notes](../native/macos/privacy-mode-research.md)).
