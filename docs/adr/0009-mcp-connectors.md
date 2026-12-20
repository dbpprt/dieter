# ADR 0009: MCP connectors for AI apps

- Status: accepted, implemented 2026-12
- Amends: [ADR 0002](0002-end-to-end-encryption.md) (one opt-in exception to
  "the gateway never terminates calls")
- Proposal: [docs/proposals/mcp-connectors.md](../proposals/mcp-connectors.md)

## Context

People want to drive Dieter from the AI apps they already use. Claude and
ChatGPT add remote MCP servers as "custom connectors": the app discovers an
OAuth 2.1 authorization server, signs the person in, and then calls the
server's tools over Streamable HTTP. Claude and ChatGPT identify themselves
with client metadata documents (CIMD) and call from their own servers, so the
endpoint has to be public: the gateway is the only public Dieter component.

The `dieter` CLI already covers every operation, documents itself at every
level (`--help`), and follows every release. A tool set curated for MCP would
lag behind it and need its own permission model.

ADR 0002 keeps the gateway out of every call: clients speak mutually
authenticated TLS to daemons, and the gateway relays opaque bytes. An AI app
cannot be a roster device. It holds a bearer token, and TLS from the app ends
at the gateway.

## Decision

- **The gateway is the OAuth authorization server and MCP front door**, only
  when `DIETER_MCP_ENABLED=1`. It serves protected resource metadata
  (RFC 9728) for `PUBLIC_URL/mcp`, authorization server metadata (RFC 8414),
  `/oauth/authorize`, `/oauth/token` (authorization code with PKCE S256 and
  rotating refresh tokens) and `/oauth/revoke` (RFC 7009). Clients are
  identified only by client metadata documents on configured hosts
  (`DIETER_MCP_CLIENT_HOSTS`, default `claude.ai,chatgpt.com`); there is no
  dynamic client registration. Responses carry `iss` (RFC 9207). Tokens are
  bound to the `/mcp` resource (RFC 8707), stored as HMAC digests, access
  tokens live an hour, refresh tokens rotate and slide
  (`DIETER_MCP_REFRESH_TTL`, default 30 days), and a replayed code revokes
  its whole token family. A refresh token presented again within a minute of
  its first use yields a sibling pair in the same family, because AI apps
  refresh from several workers at once and retry lost responses; after that
  minute a replay revokes the family. A grant lives only while one of its
  tokens does: an approval whose browser flow never finished, a failed code
  exchange, or a revoked or idle-expired family leaves a grant without tokens,
  which the gateway deletes once its request has expired.
- **A trusted machine approves every connection.** The person signs in with
  GitHub; the gateway then shows a 16-character code. `dieter connector
approve CODE` on a trusted machine signs a grant statement (grant ID,
  gateway, client ID, approving daemon, time) with that daemon's roster key
  (`internal/security/connectorgrant`). Every authorization is a new grant,
  because one client ID is shared by every user of an app. Agent turns cannot
  approve, revoke or reorder connections.
- **One tool, the CLI.** Each daemon serves a stateless MCP server with one
  tool, `dieter`: `args`, optional `stdin`, `timeout_seconds` (default 50, at
  most 120). It runs the daemon's own binary as the operator with the
  daemon's `DIETER_HOME`, without a terminal, without a turn token, and
  returns stdout and stderr (at most 100 000 bytes) after a `[ran on NAME]`
  line. A timeout kills the process group and returns the output so far. The
  tool description includes `dieter --help`. There are no scopes, profiles
  or deny lists: a connection is full access, like a client session.
- **Daemons verify every call.** The gateway forwards each `/mcp` request as
  HTTP through a connector tunnel (`TUNNEL_TARGET_CONNECTOR` on the command
  lane) with the grant statement and signature. The daemon serves the tunnel
  in process (no listener) and accepts the call only if an active daemon of
  its pinned roster signed the grant for its gateway
  (`Trust.VerifyConnectorGrant`). Each daemon appends the calls it ran to
  `DIETER_HOME/connectors/audit.ndjson` (`dieter connector log`).
- **Routing.** A call goes to the first online machine of the account's
  order (`dieter connector machines set`), else to the machine whose command
  lane has been connected longest, and to the next one if a machine refuses
  the tunnel or the grant (a lagging or conflicting roster answers 403 with
  `X-Dieter-Connector-Refused` before anything runs). With no machine online,
  or none that accepts the grant, a tool call returns a tool error.
  `DIETER_CONNECTORS=0` keeps a machine out of connector calls.
- **Revocation is at the gateway.** `dieter connector revoke` deletes the
  grant and its tokens. Removing or unenrolling the approving machine
  deletes its grants; daemons refuse them anyway, because its key leaves the
  roster.

## Consequences

- ADR 0002 no longer holds for connector calls: the gateway sees each
  connector request and response in plaintext and authorizes it by bearer
  token. A compromised gateway can use any grant it holds until the grant is
  revoked or its approver leaves the roster. It cannot create a grant
  without a trusted machine's signature, and it learns nothing about
  accounts that never approved a connection. Connections are off unless the
  gateway operator enables them and a person approves one.
- Revocation does not replicate between daemons; it relies on the gateway
  deleting the grant. A replicated revocation list would only matter against
  a compromised gateway, which could equally keep using unrevoked grants.
- Per-grant limits (120 calls a minute, 4 concurrent, 16 per account) and a
  1 MiB request bound keep one app from exhausting the gateway. Limits are
  not per IP: Claude and ChatGPT call from shared egress ranges.
- The tool follows the CLI with no MCP-specific changes; a new command is
  available to AI apps as soon as a machine runs the release that adds it.
  Machines on older releases serve the commands they know.
- Interactive commands (terminal attach, prompts) fail without a TTY; the
  CLI's non-interactive forms work.
