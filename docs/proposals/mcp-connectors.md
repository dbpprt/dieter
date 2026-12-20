# Proposal: Dieter as a remote MCP connector for ChatGPT and Claude

Status: proposal, 2026-12-20 (card c_9a1cae8f9415277c8679ac1e). Revised the
same day: one tool that is the CLI as it is, no permission layer, routing to
any online machine · scope: gateway (OAuth authorization server, MCP endpoint,
connector routing), daemon (connector host, MCP server, CLI executor), API
and CLI (`ConnectorService`, `dieter connector`), replicated grant records,
Kotlin core and apps (phase 2), ADR 0009, invariants, threat model, user docs

**Implemented** (phase 1) as [ADR 0009](../adr/0009-mcp-connectors.md). Where
this proposal and the ADR differ, the ADR is authoritative. The implementation
changed three things:

- **No replicated grant records.** The approving daemon signs a grant
  statement (`internal/security/connectorgrant`) that the gateway stores with
  the grant and forwards with every request; the serving daemon verifies it
  against its pinned roster. There is no `connector-grants` or
  `connector-revocations` KV namespace and no on-demand peer exchange.
- **Revocation lives at the gateway.** `dieter connector revoke` deletes the
  grant and its tokens there. Removing or unenrolling the approving machine
  deletes its grants too, and daemons refuse grants whose approver left the
  roster.
- **Calls run the CLI binary directly** (`internal/host/connectors`), not
  through remote exec, and the audit log is an NDJSON file under
  `DIETER_HOME/connectors`, not a store table.

## TL;DR

The request: the gateway exposes an MCP server, signed in with GitHub, so a
person can add Dieter to ChatGPT or Claude as a connector (OpenAI now calls
these "plugins"). It exposes the `dieter` CLI as it is, so MCP is never behind
the CLI.

What a person sees:

1. In Claude ("Add custom connector") or ChatGPT, they enter
   `https://gateway.getdieter.com/mcp`.
2. They sign in with GitHub. A consent page names the AI app and shows a
   one-time code.
3. On a trusted device they run `dieter connector approve CODE` (later also
   in the apps).
4. ChatGPT or Claude now has one tool, `dieter`. It runs `dieter <args>` on
   one of their machines, exactly as they would in a terminal there:
   terminals, remote execution, `--machine`, everything.

How it is built:

```text
 ChatGPT / Claude ──HTTPS──▶ gateway ─────────────────────────────────▶ any online daemon of the account
   (MCP client)               ├─ OAuth 2.1 server (GitHub login,         ├─ checks the grant (a replicated
                              │   consent, device approval, tokens)       │   record a trusted device signed)
                              └─ /mcp: checks the token, picks the       ├─ MCP server (go-sdk, stateless)
                                 machine (section 5.6), forwards the  ──▶ └─ tool `dieter` = `dieter <args>`
                                 HTTP request unparsed over its link          subprocess, as the operator
```

Key decisions:

- **The gateway is the front door, not the executor.** It serves the OAuth
  endpoints and `/mcp`, checks tokens, picks a machine and forwards each
  request to it. It never becomes a roster device and never runs the CLI. An
  executor on the gateway would need a full-access device key and plaintext
  access to every call, which undoes
  [ADR 0002](../adr/0002-end-to-end-encryption.md). It would also lack the
  machine the CLI runs on.
- **GitHub sign-in identifies the account; a trusted device approves the
  connection.** Today a stolen GitHub session reaches no machine without a
  paired device key, and connectors must not change that. Every authorization
  ends with a person typing the browser's code on a trusted device, the same
  pattern as device pairing. This decides who may connect, not what a
  connection may do.
- **One tool, the CLI as it is, no permission layer.** `dieter` takes `args`,
  optional `stdin` and a timeout. There are no refusals, scopes, deny lists or
  MCP-specific schemas. A connected app runs the serving machine's CLI as the
  operator, like a person at that machine. Help is the CLI's own `--help`, and
  every new command reaches MCP in the same release.
- **Any online machine can serve.** The gateway sends each request to the
  first online machine in the account's connector order, or, when none is set,
  to the machine that has been online longest. Every machine verifies the
  grant itself from a replicated record, and `--machine` reaches any other
  machine, as on the command line.

This breaks current invariants. The gateway gains a web surface, sees
connector traffic in plaintext and can act with full access within active
grants. It needs **ADR 0009** ([section 7](#7-adr-0009-and-invariant-changes))
before any code. Accounts without a grant lose nothing.

Effort: about **2 days** for the spike, **6 days** for phase 1 (connectors
through the CLI), **4 days** for phase 2 (app screens). Decisions for the
owner are in [section 11](#11-decisions-for-the-owner).

## 1. Goal

- Add Dieter to Claude (web, desktop, mobile; Claude Code in phase 3) and to
  ChatGPT as a remote MCP server, with nothing installed on the client.
- Sign in with the gateway's existing GitHub OAuth app and allowlist.
- Expose the CLI as it is. MCP adds no per-command code, schema or policy, so
  it is up to date with every release.
- Keep the ADR 0002 guarantees for every account that never connects an AI
  app, and give the ones that do an explicit, revocable, audited grant.

Non-goals: listing in the Anthropic or OpenAI directories (section 12), a web
UI, changing how native clients or agents reach daemons.

## 2. What the clients require (December 2026)

A research pass on 2026-12-20 checked these against primary sources. Phase 0
re-checks them live, because both vendors change their connector platforms
often.

| Area                    | Requirement                                                                                                                                                                                                                                                                                                                                                                                                                                  | Source                                                                             |
| ----------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------- |
| MCP spec                | Latest revision **2026-07-28**                                                                                                                                                                                                                                                                                                                                                                                                               | modelcontextprotocol.io/specification/2026-07-28/changelog                         |
| Transport               | Streamable HTTP is **stateless** now: no `initialize`, no `Mcp-Session-Id`, no GET stream (GET and DELETE return 405), `server/discover`. Each POST answers with JSON or a per-request SSE stream. Required headers: `MCP-Protocol-Version`, `Mcp-Method`, `Mcp-Name`. Servers MUST validate `Origin`. Claude still sends 2025-11-25 `initialize` on some connections, so serve both revisions.                                              | …/2026-07-28/basic/transports/streamable-http                                      |
| Authorization           | OAuth 2.1 with PKCE S256. RFC 9728 protected resource metadata, plus `WWW-Authenticate: Bearer resource_metadata=…` on 401. RFC 8414 server metadata. RFC 8707 `resource` on authorize and token requests, with audience checks. No token passthrough. RFC 9207 `iss` is SHOULD, and clients check it.                                                                                                                                       | …/2026-07-28/basic/authorization                                                   |
| Client registration     | Client ID Metadata Documents (CIMD) are SHOULD. Dynamic client registration (DCR) is MAY and deprecated since 2026-07-28.                                                                                                                                                                                                                                                                                                                    | …/authorization/client-registration                                                |
| Claude                  | Plans: Free (one custom connector), Pro, Max, Team, Enterprise. One OAuth setup for web, desktop, mobile and Claude Code. Callback `https://claude.ai/api/mcp/auth_callback`. CIMD client `https://claude.ai/oauth/mcp-oauth-client-metadata`, used only if metadata advertises CIMD and `none` auth. Refresh on 401 or 5 min before expiry. About 150k characters and 240 s per tool call. Egress from 160.79.104.0/21 and 153.61.208.0/20. | claude.com/docs/connectors/building/authentication, …/building/index               |
| ChatGPT                 | Called "plugins" now. Order: static client, then CIMD (`https://chatgpt.com/oauth/…/client.json`), then DCR. Redirect `https://chatgpt.com/connector_platform_oauth_redirect` when the server returns `iss`. Needs `offline_access` for refresh. Tools without `readOnlyHint` ask for confirmation. Custom MCP is confirmed on **Business, Enterprise and Edu (web)**; Plus and Pro could not be verified.                                   | developers.openai.com/plugins/build/auth, help.openai.com/en/articles/12584461     |
| GitHub                  | Identify by numeric `id`. No scope is needed for `GET /user`.                                                                                                                                                                                                                                                                                                                                                                                | docs.github.com/en/apps/oauth-apps/building-oauth-apps/authorizing-oauth-apps      |
| Proxied-OAuth hardening | The server federates to GitHub with one static client. It MUST show its own consent page per client (client, scopes, redirect) with CSRF and framing protection, use single-use state, and match redirects exactly.                                                                                                                                                                                                                          | modelcontextprotocol.io/docs/2026-07-28/tutorials/security/security_best_practices |
| Go SDK                  | `github.com/modelcontextprotocol/go-sdk` v1.9.1 (2026-12-07) supports 2026-07-28 and older revisions. It has `StreamableHTTPHandler{Stateless}`, `CrossOriginProtection`, an `auth` package and `oauthex`. It has **no authorization server**; we write that.                                                                                                                                                                                | github.com/modelcontextprotocol/go-sdk                                             |

## 3. Where Dieter is today

What the design reuses, and what constrains it:

- **Gateway web surface.** `internal/gateway/auth.go` registers `/healthz`,
  `/auth/github/start|callback` (GitHub OAuth app with PKCE, allowlisted
  numeric IDs) and native sign-in (`/auth/native/*`). Native sign-in shows a
  confirmation page before it issues a session, with sealed `__Host-` cookies,
  strict CSP and `frame-ancestors 'none'` (`auth_native.go`). Everything else
  returns 404 (invariant). Caddy proxies every path to the gateway
  (`deploy/gateway/scripts/render.py`, `reverse_proxy h2c://127.0.0.1:4243`)
  behind HAProxy with 1 h timeouts. New HTTP routes need no proxy change.
- **Gateway storage.** Sessions, codes, approvals and sign-ins live in one
  JSON `AuthState` blob in `gateway_state`, capped at `maxAuthRecords = 1000`
  per list and rewritten on every change (`storage.go`). Connector tokens get
  their own SQLite tables instead.
- **Rate limits.** `Auth.allow` permits 30 attempts per 10 minutes per client
  network (an exact IPv4 address or an IPv6 /64). Every Claude user arrives
  from Anthropic's egress ranges, so per-IP limits on OAuth endpoints would
  throttle all users of one gateway together. Connector limits must be per
  grant and per account.
- **Presence.** The gateway knows, for each daemon, whether it is online, when
  it was last seen and which release it runs (`gateway.v1.Daemon`). That is
  enough to route connector requests.
- **Daemon links and tunnels.** Each daemon keeps four authenticated link
  connections (control, replication, command, subscription). A tunnel is a
  `DAEMON_LINK_FRAME_KIND_TUNNEL_OPEN` on a lane. The daemon dials its own
  loopback TLS listener, and `DirectServer` (`internal/link/direct.go`)
  requires roster mutual TLS. Limits per daemon and lane are 4/8/32/32.
- **Gateway principals.** `Principal{GitHubID, Login, SessionHash}`. Daemon
  peer proofs resolve to the account but don't keep the daemon ID. Connector
  approval needs the daemon ID taken from the proof, never from request input.
- **The CLI on a daemon host is the operator.** Without a turn token it calls
  the local daemon with the user-only local API token. For `--machine` it uses
  that daemon's identity key and pinned roster
  (`internal/cli/client_transport.go`). A CLI process any daemon starts can
  therefore do everything a person at that machine can, on every machine of
  the account.
- **Agents already drive the CLI without a terminal.** Harness shell tools
  have no TTY, and `.agents/skills/dieter-cli/SKILL.md` is written for that
  (terminals through `terminal create|write|watch`, commands through
  `remote exec`). A connector uses the CLI the same way.
- **Replicated single-writer records.** KV namespaces such as `folder-member`
  are written by one daemon, carry owner provenance signatures bound to that
  daemon's roster key, and are refused by the public KV API
  (`internal/replication/schema`). Every daemon can verify a grant this way
  without trusting the gateway.
- **Bounded exact-argv execution** already exists: `internal/host/remoteexec`
  (manager, admission, output bounds).

## 4. Options considered

| Option                                                                                                   | Verdict                                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| -------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **A. MCP server and executor on the gateway**, as a roster device with a gateway-held key                | Rejected. The gateway would hold a full-access device key and decode calls, so a gateway compromise becomes account-wide code execution: exactly what ADR 0002 removed. The gateway would also embed CLI logic, couple to daemon versions and have no machine for host paths.                                                                                                                                                                                           |
| **B. Gateway as OAuth server, front door and router; a daemon runs the MCP server and the CLI** (chosen) | The gateway authenticates, picks an online daemon and forwards the HTTP request unparsed over that daemon's existing link. Daemons decide whether the grant is valid. The CLI runs where it normally runs, at the version that daemon ships. Accounts without grants are unaffected. Cost: the gateway terminates the AI client's TLS, so it sees connector traffic and the bearer tokens. That is unavoidable while ChatGPT and Claude speak HTTPS to a public origin. |
| **C. TLS terminated on the daemon** (SNI passthrough, ACME certificate per daemon)                       | Rejected for now. It needs ACME on every daemon, an L4 router in front of Caddy and per-account URLs. It doesn't stop a malicious operator either, who controls DNS and can issue a certificate.                                                                                                                                                                                                                                                                        |
| **D. GitHub login alone authorizes** (no device approval)                                                | Rejected. Taking over a GitHub account (or the gateway) would silently grant full access to every machine, which is worse than today.                                                                                                                                                                                                                                                                                                                                   |
| **E. Many tools** (per command, per group, or split by risk)                                             | Rejected by the owner (2026-12-20). One tool keeps the surface identical to the CLI and costs the least context.                                                                                                                                                                                                                                                                                                                                                        |
| **F. A permission layer** (agent-class refusals, read-only profile, deny list of interactive commands)   | Rejected by the owner (2026-12-20). It is just the CLI: any policy would be MCP-specific code that falls behind the CLI.                                                                                                                                                                                                                                                                                                                                                |
| **G. A fixed home machine per grant**                                                                    | Rejected. A sleeping MacBook would take the connector down. Any online machine can serve, because the CLI reaches every machine through `--machine` anyway.                                                                                                                                                                                                                                                                                                             |

## 5. Design

### 5.1 Concepts

- **Connector**: an AI app connected to a Dieter account, identified by its
  OAuth `client_id` (a CIMD URL such as
  `https://claude.ai/oauth/mcp-oauth-client-metadata`). The `client_id` names
  the **product**, not the person's Claude or ChatGPT account: every Claude
  user has the same one.
- **Connector request**: a pending authorization on the gateway. It holds the
  account, client, redirect, code hash and expiry (10 min), and at most 8 are
  pending per account. It is like a pairing request.
- **Grant**: what a trusted device approved. It is a replicated record that
  the approving daemon signs, holding the client, the approving device, the
  creation time and the GitHub login. Any daemon of the account can verify it.
  Revocable. Tokens are bound to exactly one grant. A grant means full access,
  like a paired device.
- **Serving machine**: the daemon that receives one request, runs the MCP
  server and starts the CLI process. The gateway picks it per request
  (section 5.6).

### 5.2 End-to-end flow

```text
AI client                          gateway                                trusted device / daemons
─────────                          ───────                                ────────────────────────
POST /mcp (no token) ───────────▶ 401 WWW-Authenticate: Bearer
                                   resource_metadata=".../.well-known/oauth-protected-resource/mcp"
GET PRM, GET AS metadata ───────▶ PRM {resource, authorization_servers:[origin]}
                                   AS {CIMD, none, S256, iss, refresh}
GET /oauth/authorize ───────────▶ validate client_id (CIMD fetch, allowlist), redirect_uri,
  (client_id, redirect_uri,        PKCE, resource == origin/mcp, scope; seal into __Host- cookie
   state, S256, resource, scope)   ──▶ GitHub OAuth (existing app, /auth/github/callback)
                                   GitHub id → allowlist → create connector request
                                   consent page: client host, redirect, @login, what it means,
                                   CODE ABCD-EFGH-JKMN-PQRS; page refreshes every 3 s
                                                                          person: dieter connector approve ABCD-…
                                                                          daemon ─ ReviewConnectorRequest(code) ─▶ gateway
                                                                          shows client, redirect, login, age; confirm
                                                                          daemon writes grant record g_… (replicates)
                                   ◀── ApproveConnectorRequest(code, grant) (daemon proof → approver)
consent page sees approval ──────▶ 302 redirect_uri?code=…&state=…&iss=origin
POST /oauth/token (code, verifier, resource) ─▶ access token (1 h) + rotating refresh token
POST /mcp (Bearer) ─────────────▶ token → grant, account; per-grant limits; pick serving machine
                                   open connector tunnel ───────────────▶ grant valid here? (sync from approver
                                                                          if not yet seen) → MCP server →
                                                                          `dieter <args>`
◀──────────────── JSON or SSE response streamed back unparsed ◀──────────
```

### 5.3 Gateway: OAuth authorization server

All of this is new code in `internal/gateway/oauth.go`, `oauth_cimd.go`,
`connectors.go` and `mcp.go`. It is off unless `DIETER_MCP_ENABLED=1`.

| Endpoint                                                                                                                | Behavior                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           |
| ----------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `GET /.well-known/oauth-protected-resource/mcp` (and without suffix)                                                    | `{"resource":"<origin>/mcp","authorization_servers":["<origin>"],"scopes_supported":["dieter"],"bearer_methods_supported":["header"],"resource_name":"Dieter"}`                                                                                                                                                                                                                                                                                                                                                                                                                    |
| `GET /.well-known/oauth-authorization-server` (also served at `/.well-known/openid-configuration`, without OIDC claims) | `issuer` = `DIETER_PUBLIC_URL` (not `DIETER_GATEWAY_ISSUER`, which is the identity namespace and never dialed). `authorization_endpoint`, `token_endpoint`, `revocation_endpoint`, `response_types_supported:["code"]`, `grant_types_supported:["authorization_code","refresh_token"]`, `code_challenge_methods_supported:["S256"]`, `token_endpoint_auth_methods_supported:["none"]`, `client_id_metadata_document_supported:true`, `scopes_supported:["dieter","offline_access"]`, `authorization_response_iss_parameter_supported:true`. No `registration_endpoint` in phase 1. |
| `GET /oauth/authorize`                                                                                                  | Validates: `response_type=code`; the client (below); `redirect_uri` exactly in the CIMD document's `redirect_uris`; `code_challenge` S256 (43 chars); `resource` equal to `<origin>/mcp`; scope a subset of `dieter offline_access`; `state` present. On a bad client or redirect it shows an error page and never redirects; other errors redirect with `error=`. Seals the request into the `__Host-dieter_gateway_oauth` attempt (extend `oauthPending` with a `Connector` field), then runs the existing GitHub start.                                                         |
| `GET /auth/github/callback`                                                                                             | Existing handler. A connector attempt goes to `confirmConnector` after the allowlist check.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| `GET /oauth/connect`                                                                                                    | Consent and approval page (section 5.4), bound to a `__Host-dieter_gateway_connect` cookie (SameSite=Strict), CSP without scripts, `frame-ancestors 'none'`.                                                                                                                                                                                                                                                                                                                                                                                                                       |
| `POST /oauth/token`                                                                                                     | Form-urlencoded. `authorization_code`: single use, 60 s, PKCE verified, `redirect_uri`, `client_id` and `resource` must match. `refresh_token`: rotated every use; reusing an old one revokes the whole family (OAuth 2.1 BCP). Returns `{access_token, token_type:"Bearer", expires_in:3600, refresh_token, scope}`. `invalid_grant` for dead refresh tokens (Claude relies on it).                                                                                                                                                                                               |
| `POST /oauth/revoke`                                                                                                    | RFC 7009. Deletes the token family.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                |
| `POST /mcp`                                                                                                             | Sections 5.5 and 5.6. GET and DELETE return 405.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |

**Clients (CIMD).** The `client_id` must be an HTTPS URL on an allowlisted
host. The default allowlist is `claude.ai` and `chatgpt.com`;
`DIETER_MCP_CLIENT_HOSTS` changes it. The gateway fetches the document with an
SSRF guard: HTTPS only, resolve once and refuse private, loopback, link-local
and CGNAT addresses, connect to the pinned address, 5 s timeout, 16 KiB body,
no redirects. It requires `client_id` to equal the URL and caches at most 64
documents for 24 h. The consent page shows the **host of the client_id**, not
the self-declared `client_name`. Loopback redirect URIs (Claude Code) are
refused until phase 3, for the same reason native sign-in refuses loopback
callbacks: any local process could start a flow.

**Tokens.** Tokens are opaque, 32 random bytes, prefixed `dmcp_at_` or
`dmcp_rt_` so secret scanners recognize them. They are stored as HMAC digests
under `DIETER_AUTH_SECRET`, like sessions. New tables:

```sql
connector_requests (id, github_id, code_hash, client_id, client_host, redirect_uri,
                    status, grant_id, approver_daemon_id, expires_at)
connector_grants   (grant_id, github_id, approver_daemon_id, client_id, created_at,
                    last_used_at, last_daemon_id, revoked_at)   -- metadata only, no calls
connector_tokens   (token_hash, kind, family_id, grant_id, github_id, expires_at, rotated_at)
connector_codes    (code_hash, request_id, challenge, redirect_uri, resource, expires_at)
connector_routing  (github_id, daemon_ids)                      -- section 5.6
```

Limits: 16 grants per account, 4 refresh families per grant, 8 pending
requests per account. Access tokens last 1 h; refresh tokens 30 days, sliding
on use and settable with `DIETER_MCP_REFRESH_TTL`. Pruning reuses the session
sweep.

**Invalidation.** A token is accepted only if it hasn't expired, its family
isn't revoked, its grant isn't revoked at the gateway, and the account is
still allowlisted.

**Rate limits.** Per IP only for unauthenticated GETs (metadata, authorize).
For `/oauth/token` the key is the refresh family or the authorization code,
with a high global ceiling, because all Claude traffic shares Anthropic's
egress ranges. For `/mcp`: 120 requests per minute and 4 concurrent per grant,
16 concurrent per account. These protect the gateway; they don't restrict
what the CLI may do.

### 5.4 Consent and device approval

The consent page (`/oauth/connect`) shows:

- the client host (`claude.ai`), the redirect URI and `@login`;
- what is being granted: _"This AI app can run any `dieter` command on your
  machines, as you can from a terminal on them: start agents, read and change
  files, open terminals, run commands, approve devices. What it reads is sent
  to its provider (Anthropic or OpenAI)."_;
- the approval code in typed-code format (`internal/security/codes`,
  16 Crockford characters, 80 bits): _"On a trusted device run
  `dieter connector approve ABCD-EFGH-JKMN-PQRS` or open Settings → Connected
  apps in a Dieter app. Only approve a code shown on this page that you opened
  yourself."_

The page reloads with `<meta http-equiv="refresh" content="3">`, so no
JavaScript and no CSP change are needed. Once the request is approved, the
next load issues the authorization code and redirects with `code`, `state` and
`iss`. A cancel button marks the request denied and redirects with
`error=access_denied`.

Approval runs on a daemon, because a daemon signs the grant:

1. `dieter connector approve CODE` calls
   `ConnectorService.ReviewConnectorRequest`. The daemon calls the new gateway
   RPC `GatewayService.ReviewConnectorRequest(code)` with its key-possession
   proof. The gateway matches the code's HMAC among the account's pending
   requests (5 failures per request lock it) and returns the client host,
   redirect, login and age.
2. The CLI prints the details and asks for confirmation (`--yes` for
   scripts), then calls `ApproveConnectorRequest`. The daemon writes the grant
   record (section 5.7) and calls `GatewayService.ApproveConnectorRequest(code,
grant_id)`. The gateway takes the approver's daemon ID from the
   **authenticated proof** (extend `Principal` with `DaemonID` for peer
   proofs), never from the request.
3. Like `TrustService` mutations, both RPCs refuse an agent turn token. That
   is the existing agent rule, not a connector rule.

Why the typed code: the gateway can be made to show anyone's request to the
account's devices, but only the code on the page the person opened binds the
approval to _their_ flow. Without it, an attacker who started a flow with the
same `client_id` (every Claude user shares it) could have their request
approved by mistake.

**Every authorization needs a new approval and a new grant.** The gateway
never reuses an existing grant for the same account and `client_id`. If it
did, someone holding the person's GitHub session could connect _their own_
Claude account to the victim's machines.

### 5.5 Gateway to daemon: the connector tunnel

- `POST /mcp` requires exactly one `Authorization: Bearer` header. If the
  request has an `Origin` header (a browser), it must be allowlisted, and the
  default allowlist is empty, so browsers get 403. The body may be at most
  256 KiB.
- The gateway resolves the token to its grant and account, picks the serving
  machine (section 5.6), and opens a **connector tunnel**: a `TUNNEL_OPEN` on
  that daemon's command-lane link with a new `target = CONNECTOR`, the
  `grant_id` and the approver's daemon ID. It has its own per-daemon limit (8)
  and byte budget, outside the 32 relay tunnels.
- The gateway writes a rebuilt HTTP/1.1 request into the tunnel: `POST /mcp`
  with an allowlist of headers (`Content-Type`, `Accept`,
  `MCP-Protocol-Version`, `Mcp-Method`, `Mcp-Name`, `Mcp-Session-Id`,
  `Last-Event-ID`) and `X-Dieter-Connector-Grant`. It streams the response
  back with flushes, so SSE passes through Caddy unbuffered. The gateway never
  parses or logs bodies.
- On the daemon, `internal/link` hands `CONNECTOR` tunnels to the connector
  host's in-process HTTP handler, **not** to `DirectServer`. Roster mutual TLS
  doesn't apply here: the caller is the daemon's own gateway link, and the
  signed grant record is the authority.
- Each call is bounded: one HTTP exchange per tunnel, 1 MiB response, 150 s
  maximum duration, and a cancelled HTTP request cancels the CLI process.

### 5.6 Which machine runs a request

The CLI reaches every machine through `--machine`, so any online daemon can
serve any request. Only commands **without** `--machine` depend on the
choice: they act on the serving machine, as `dieter` without `--machine` acts
on the local daemon.

**Rule, per request:**

1. If the account has a **connector order** (`dieter connector machines set
mini,workbench`, later also in the apps), the first machine in that list
   that is online and can serve.
2. Otherwise, the online machine that has been connected longest. Always-on
   machines such as a Mac mini or a Linux box win on their own; a MacBook
   that just woke doesn't take over from them.
3. If none is online, the gateway answers with a tool error the model can
   relay: _"No Dieter machine is online."_

"Can serve" means: online with a live command link, at a release that
supports connector tunnels (the gateway knows each daemon's release), and not
revoked. A machine that refuses a grant it can't verify (below) is skipped for
that request, and the next one is tried once.

**Other machines.** `--machine M` in `args` works as on the command line: the
serving machine's CLI dials M over verified direct TLS, WebRTC or the relay.
The gateway never routes by arguments, because it would have to read the
request body.

**Making it visible.** Every result starts with one line, `[ran on mini]`.
The server instructions tell the model to use `--machine` whenever the target
matters, and to list machines with `dieter machine list`.

**Where the order lives.** The connector order is route metadata, which the
gateway already stores. A daemon sets it with the new
`GatewayService.SetConnectorRouting(daemon_ids)` RPC, authenticated by its
key-possession proof. The gateway accepts only daemons of the same account.
The order only changes where requests go, and every machine still verifies
the grant.

### 5.7 Daemon: grants, `ConnectorService`, revocation

- **Grant record**: KV namespace `connector-grants`, one record per grant,
  written only by the approving daemon with its owner provenance signature,
  refused by the public KV API (the `folder-member` pattern, validated in
  `internal/replication/schema`). It holds no secrets. Every daemon verifies
  the signature against the approver's roster key, so the gateway can't
  invent a grant.
- **Revocation record**: KV namespace `connector-revocations`. Any daemon may
  write one for any grant, and a revocation never goes away, so revoking works
  while the approving machine is offline. A machine serves a grant only if its
  grant record verifies and no revocation exists.
- **First request after approval**: the grant may not have replicated yet to
  the serving machine. A serving machine that doesn't know the grant runs one
  immediate peer exchange with the approver (named in the tunnel open), bounded
  to 3 s, before refusing. The record still has to verify, so naming the
  approver gives the gateway nothing.
- **`api/proto/dieter/v1/connectors.proto`, `ConnectorService`**:
  `ListConnectors`, `ReviewConnectorRequest`, `ApproveConnectorRequest`,
  `RevokeConnector`, `GetConnectorRouting`, `SetConnectorRouting`,
  `ListConnectorCalls`.
- **CLI group** `dieter connector` (alias `connectors`): `list`, `approve`,
  `revoke`, `machines` (`show`, `set`), `log`. It follows the AGENTS.md
  checklist: command table, offline help, `rpcCommand` mapping, clidocs,
  end-to-end tests over the local, direct-TLS and relay routes, and the
  SKILL.md update. Connectors reach these commands like every other.
- **Revoking**: `dieter connector revoke GRANT` writes the revocation record
  (it replicates to every machine) and calls
  `GatewayService.RevokeConnectorGrant`, so tokens die at once. If the gateway
  ignored that, machines would still refuse the grant once the revocation
  reached them. Revoking or unenrolling the approving machine doesn't revoke
  its grants; `dieter connector list` shows the approver so a person can
  revoke them.

### 5.8 Daemon: the MCP server and the `dieter` tool

The MCP server lives in the new package `internal/host/connectors`. It uses
`modelcontextprotocol/go-sdk` `mcp.Server` behind `StreamableHTTPHandler`
with `Stateless: true` and both protocol revisions (2026-07-28, 2025-11-25).
It starts only in `dieter serve`; building the handler in a test starts
nothing. The go-sdk dependency goes into `go.mod` and
`THIRD_PARTY_NOTICES.md`.

**Instructions come from the CLI.** The server's `instructions` are one fixed
paragraph and the binary's own root `dieter --help`. The paragraph says: the
tool runs the dieter CLI on the user's machines; `["<command>","--help"]`
shows usage; `--format json` gives structured output; `--machine` targets a
machine; there is no terminal, so use the non-interactive commands, as agents
do. Nothing else is written for MCP, so a new release explains itself.

**One tool:**

```json
{
  "name": "dieter",
  "title": "Dieter CLI",
  "description": "Run the dieter CLI on the user's Dieter machines: dieter <args>. Example args: [\"card\",\"list\",\"--format\",\"json\"]. Use [\"<command>\",\"--help\"] for usage and --machine to target a machine.",
  "inputSchema": {
    "type": "object",
    "properties": {
      "args": { "type": "array", "items": { "type": "string" }, "minItems": 1, "maxItems": 256 },
      "stdin": { "type": "string" },
      "timeout_seconds": { "type": "integer", "minimum": 1, "maximum": 120 }
    },
    "required": ["args"]
  },
  "annotations": { "readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": true }
}
```

The annotations are only hints to the AI app, not Dieter permissions. They are
honest, because the CLI can change and delete things, so ChatGPT asks before
each call and Claude asks until the person chooses "Allow always" for the
tool.

**Execution** goes through `internal/host/remoteexec` (exact argv, no shell,
bounded):

- **argv**: `[service dieter] <args…>`, unchanged, with the daemon's own
  service executable (`internal/host/serviceruntime`), so the tool is exactly
  the CLI that machine ships. Every command and global option is accepted.
- **As the operator**: the daemon user's usual CLI environment (`HOME`,
  `PATH`, `DIETER_HOME`), no turn token. It is what a person typing `dieter …`
  in a terminal on that machine gets.
- **No TTY**, like an agent's shell tool. `stdin`, when given, is written to
  the process and then closed; otherwise stdin is empty. Commands that need a
  terminal print the CLI's own error. Terminals work through `terminal
create`, `terminal write` and `terminal watch`, commands through `remote
exec`, as agents use them.
- **Time limit**: default 50 s (ChatGPT's undocumented limit is about 60 s),
  maximum 120 s (Claude allows 240 s). When it runs out, the process is
  stopped and the output so far is returned with a final line
  `[stopped after 50 s]`. Streaming commands such as `terminal watch` or
  `card watch` thus show what happened during the window. 4 concurrent calls
  per grant, 8 per daemon.
- **Result**: the `[ran on …]` line and stdout as text content, and a second
  text block with stderr if it isn't empty. `isError` is true when the exit
  code isn't 0. Output is capped at 100,000 characters (head and tail kept,
  plus a marker). When the command used `--format json`, the JSON is also
  returned as `structuredContent`.

### 5.9 No permission layer

A connected app is the operator of the serving machine's CLI. There are no
connector refusals, scopes or deny lists, and no API handler changes for
connectors. The existing CLI and daemon rules apply exactly as they do for a
person in a terminal on that machine. For example, `dieter device init` runs
only on the local route, and `dieter provider token` works only inside an
agent turn. Agent turns keep their existing rules.

That matches the invariant "Client sessions and roster devices have binary
full access or no access": a grant is full access, like a paired device. The
consequences are in [section 6](#6-security-and-threat-model): whatever can
use a grant (the connected model, a prompt injection reaching it, or a
compromised gateway) can do everything the person can, including reading
vault items, approving devices and approving further connectors.

### 5.10 Audit and visibility

- The serving machine appends one line per call to
  `DIETER_HOME/connectors/audit.ndjson`: time, grant, args (values of flags
  named like `--password` or `--token` redacted), exit code, duration, bytes.
  It is rotated at 8 MiB × 4. `dieter connector log GRANT [--machine M]`
  shows it.
- The gateway keeps `last_used_at` and `last_daemon_id` per grant for
  `dieter connector list`.
- Apps show the grants under Settings → Connected apps (phase 2) with client,
  approver, last use, last machine and Revoke, plus the connector order.

### 5.11 Configuration and deployment

| Variable                     | Default                 | Meaning                                     |
| ---------------------------- | ----------------------- | ------------------------------------------- |
| `DIETER_MCP_ENABLED`         | off                     | serve the OAuth server, metadata and `/mcp` |
| `DIETER_MCP_CLIENT_HOSTS`    | `claude.ai,chatgpt.com` | CIMD hosts allowed as clients               |
| `DIETER_MCP_REFRESH_TTL`     | `720h`                  | sliding refresh lifetime (1h–2160h)         |
| `DIETER_MCP_ALLOWED_ORIGINS` | empty                   | browser origins allowed on `/mcp`           |

Deployment changes: the `deploy/gateway` settings schema and `render.py` get
an `mcp` block; `gateway.env.example` and the README document it. Caddy and
HAProxy need no change. Phase 0 must confirm that SSE responses aren't
buffered. The GitHub OAuth app keeps its single callback.

## 6. Security and threat model

New section in `docs/threat-model.md`: **"Remote MCP connectors"**.

| Attacker                                               | Can                                                                                                                                                                                                                                                                 | Cannot / mitigation                                                                                                                                                                                                                                                                        |
| ------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Compromised or malicious gateway                       | Read connector requests and results in transit. Steal and replay tokens. With any **active** grant: do everything the person can on every machine, including `dieter device approve` for a device it creates. That device stays trusted after the grant is revoked. | Create a grant (a person approves on a trusted device, and every machine verifies the signed record). Undo a revocation once it has replicated. Reach accounts with no grants: they keep the ADR 0002 guarantee unchanged. Added devices show in `dieter device roster` and the audit log. |
| Holder of a stolen GitHub session                      | Start a connector flow.                                                                                                                                                                                                                                             | Finish it without a trusted device that types the code. Rebind an existing grant: every authorization needs a new approval.                                                                                                                                                                |
| Phisher who asks the person to approve a code          | Gain a grant if the person types an attacker's code.                                                                                                                                                                                                                | The code stays with the page that showed it. The CLI and apps show client host, login and age before confirming. It is the same residual risk as device pairing, already in the threat model.                                                                                              |
| Stolen access or refresh token                         | Act with the grant for up to 1 h (access) or until revoked (refresh).                                                                                                                                                                                               | Refresh rotation with reuse detection. Revocation at the gateway and on every machine. Tokens are bound to `resource` and refused for anything else.                                                                                                                                       |
| Prompt injection into the connected model              | Run any CLI command on the person's behalf, as above.                                                                                                                                                                                                               | Only the AI app's own confirmations, the person's attention, and the audit log. This is the price of no permission layer, and the same class of risk as an agent with a shell.                                                                                                             |
| AI provider (OpenAI, Anthropic)                        | See every result the tool returns, including vault items if a command reveals them.                                                                                                                                                                                 | That is what the person chose: the consent page says so.                                                                                                                                                                                                                                   |
| Web attacker (CSRF, clickjacking, open redirect, SSRF) | —                                                                                                                                                                                                                                                                   | `__Host-` cookies (SameSite Lax, Strict for approval), CSP `frame-ancestors 'none'`, no scripts, exact redirect matching, errors before any redirect for bad clients, CIMD host allowlist with a private-address guard, Origin checks on `/mcp`.                                           |

## 7. ADR 0009 and invariant changes

Write `docs/adr/0009-mcp-connectors.md` (accepted before implementation) and
update `docs/invariants.md`:

1. **Product shape.** "The public gateway root is intentionally 404; only
   OAuth completion pages, health and gateway gRPC exist" also allows, when
   `DIETER_MCP_ENABLED`: OAuth metadata, `/oauth/*` and `/mcp`.
2. **Network and identity.** "Every remote call is mutual TLS between two
   roster devices" gets one named exception: connector calls. The gateway
   authenticates them with a connector token and forwards them over a
   daemon's authenticated link to its connector handler. The daemon serves
   them only under a grant record that a trusted device's daemon signed and
   that no revocation record cancels, and runs them as the operator's CLI.
   The relay-tunnel rule (an opaque byte tunnel, never decoded) is unchanged;
   connector traffic isn't a relay tunnel.
3. **Gateway storage** adds connector requests, grant metadata, token digests,
   the connector order and the CIMD cache. Never tool arguments or results.
4. **Scopes.** Unchanged: a connector grant is full access or none, like a
   session with a paired device.
5. **Only a person approves a connector**, on a trusted device; agent turns
   are refused, as for device trust.
6. **Bounds**: 16 grants per account, 8 pending requests, 8 connector tunnels
   per daemon, 4 concurrent calls per grant, 256 KiB requests, 1 MiB
   responses, 150 s per call.

Update `docs/architecture.md` (components, data flow, packages), the
user-facing `site/content/docs/architecture.md` and
`site/content/docs/gateway.md`, and add a new user guide,
`site/content/docs/connectors.md`. It covers Claude and ChatGPT setup, which
machine runs commands, revocation and what a connection can do.

## 8. Plan

### Phase 0: spike (about 2 days)

- Run a throwaway go-sdk stateless server on two isolated daemons, forwarded by
  the fixture gateway (`go run ./tools/fixtures/gateway`, temporary
  `DIETER_HOME`, free loopback ports) through a stub connector tunnel, with a
  stub grant. Exercise routing and `--machine`.
- Run MCP Inspector and go-sdk's client (with its OAuth handler) against it
  for both protocol revisions.
- **Live check**: a disposable dev gateway on a public HTTPS host, never
  production. Add it to claude.ai as a custom connector and confirm: CIMD is
  used (not DCR), the `iss` handling, the refresh at 1 h, `initialize`
  compatibility, SSE through Caddy, the 240 s limit, and how "Allow always"
  behaves for a destructive tool. Repeat in ChatGPT if the owner's plan allows
  custom connectors.
- Ask Claude and ChatGPT to do real work through the CLI alone (read a card,
  start one, follow a terminal, run `remote exec`) and note where root help
  and `--help` weren't enough.
- Measure the subprocess cost of `dieter card list` on the serving machine
  (target under 150 ms on top of the RPC) and the first-call delay after
  approval.
- Write the results into this proposal, then ADR 0009.

### Phase 1: connectors through the CLI (about 6 days)

| Area          | Work                                                                                                                                                                                                                                                                                                                                                                    |
| ------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Gateway       | `oauth.go` (metadata, authorize, token, revoke, `iss`), `oauth_cimd.go` (fetch, SSRF guard, cache, allowlist), `connectors.go` (requests, grants, tokens, routing tables, consent page, review, approve, routing and revoke RPCs), `mcp.go` (bearer check, 401 discovery, limits, machine selection, connector tunnel, streaming), config and env, `Principal.DaemonID` |
| Gateway proto | `GatewayService.ReviewConnectorRequest`, `ApproveConnectorRequest`, `RevokeConnectorGrant`, `SetConnectorRouting`; link frame `target`, `grant_id`, `approver_id`; regenerate                                                                                                                                                                                           |
| Link          | Route `CONNECTOR` tunnels to the connector handler; per-daemon limit and budget                                                                                                                                                                                                                                                                                         |
| Replication   | `connector-grants` (single-writer) and `connector-revocations` (any daemon, permanent) schemas; on-demand exchange with the approver                                                                                                                                                                                                                                    |
| Daemon        | `internal/store/connectors` (audit), `internal/host/connectors` (MCP server, instructions from root help, executor through remoteexec, grant verification), started only in `dieter serve`                                                                                                                                                                              |
| API and CLI   | `connectors.proto`, `ConnectorService`, `dieter connector list/approve/revoke/machines/log`, clidocs. Nothing else in the API or CLI changes.                                                                                                                                                                                                                           |
| Docs          | ADR 0009, invariants, threat model, architecture (both), gateway README and env example, user guide, SKILL.md                                                                                                                                                                                                                                                           |

### Phase 2: apps (about 4 days)

- Kotlin core `connectors` package: grants from the replica, approve by code,
  revoke, connector order (a `ClientApi` command and slice). Compose and Mac
  screens under Settings → Connected apps. Maestro flows for list and revoke
  with a fixture grant.
- `dieter connector log` in apps (read-only list).
- An optional deep link from the consent page
  (`dieter-ios://connector/approve?code=…`) that fills the code in. The app
  still shows the details and asks to confirm.

### Phase 3: later, as needed

- Claude Code as a client (loopback redirects, RFC 8252 port matching), once
  the approval step has proven itself against local-process flows.
- DCR fallback, only if a wanted client lacks CIMD.
- MCP resources for files and transcripts, progress notifications for long
  commands.
- Daemon-terminated TLS (option C) if connector traffic must be hidden from
  the gateway.

## 9. Tests

- **Gateway unit**: metadata documents, CIMD validation (host allowlist,
  private addresses, redirects, size, `client_id` mismatch), PKCE, single-use
  codes, `resource` and audience checks, `iss`, refresh rotation and reuse
  revocation, allowlist removal, consent CSRF and cookie binding, code
  brute-force lock, per-grant and per-account limits, Origin checks, header
  allowlist, body and response bounds. Machine selection: order, longest
  connected, too-old releases, revoked daemons, none online, one retry after a
  refusal.
- **Daemon unit**: grant verification (signature, approver key, revocation,
  unknown grant with the on-demand exchange), args passed unchanged, `stdin`,
  time limit with partial output and `[stopped after …]`, output caps,
  concurrency, the `[ran on …]` line, audit redaction.
- **Contract**: the existing CLI parity tests for `ConnectorService`.
- **End to end** (`-tags e2e`, `internal/testkit/topology`, fake GitHub, two
  daemons): the full OAuth flow with the go-sdk client, then approval through
  the CLI on daemon A, a request served by daemon B before replication
  finishes, `card list`, `--machine A …`, `terminal create` and `terminal
write` then `terminal watch` until the time limit, `remote exec`, take A
  offline and keep serving from B, revoke, then 401. Run `ConnectorService`
  over local, direct-TLS and relay routes.
- **Live** (manual, phase 0 and before each release that changes the
  connector): claude.ai and ChatGPT against a dev gateway.

## 10. Risks

- **Vendor drift.** Both connector platforms changed several times in 2026
  (DCR deprecated, ChatGPT "plugins", the stateless transport). Mitigation:
  standard OAuth, CIMD with `none`, both protocol revisions, and a live check
  in the release checklist.
- **ChatGPT availability.** Custom MCP is confirmed only for Business,
  Enterprise and Edu (web). If the owner's plan lacks it, the ChatGPT part
  waits.
- **Full access for a cloud model.** A grant can approve devices and read the
  vault. A prompt injection or a compromised gateway with an active grant can
  add a lasting trusted device. Mitigation: the person's own judgment, the
  AI app's confirmations, revocation, the audit log and the device roster.
- **Confirmation fatigue.** One tool marked destructive means ChatGPT confirms
  every call.
- **"Local" changes meaning.** Without `--machine`, commands act on whichever
  machine served the request. Mitigations: a stable choice (order, then
  longest connected), the `[ran on …]` line and the instructions.
- **Subprocess cost.** One `dieter` process per call. Phase 0 measures it; if
  it is slow, run the CLI in-process later behind the same tool.

## 11. Decisions for the owner

1. **Accept the trust change** (ADR 0009): on accounts with active grants the
   gateway sees connector traffic and can act with full access within those
   grants. _Recommended_: yes, opt-in per account through device approval.
2. **Device approval on every authorization** (recommended) or GitHub-only
   (simpler, but full access for anyone holding the person's GitHub session).
3. **Machine choice**: connector order, then longest connected (recommended),
   or always the approving machine.
4. **Hosted gateway**: turn on `DIETER_MCP_ENABLED` on
   `gateway.getdieter.com` after phase 1, with `claude.ai` and `chatgpt.com`
   allowed.
5. **Which ChatGPT plan** you will test with (it determines whether ChatGPT is
   in phase 0).

## 12. Later

- **Directory listings** (Anthropic connector directory, OpenAI app review)
  need narrow typed tools instead of one catch-all tool, a privacy policy, a
  demo account without MFA and a fixed origin. Self-hosted gateways can't be
  listed. It isn't planned.
- An approval prompt in the apps through push notifications (APNs), in
  addition to the typed code.
