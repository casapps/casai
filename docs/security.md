# Security

## Credentials

Native provider credentials are read from `CASAI_PROVIDER_API_KEY`; they are
not written to `cli.yml` or to a project being worked on. Server configuration
uses `secrets.yml` for server credentials, including `provider.api_key`.
Configuration files are restricted to owner-only permissions where the
platform supports them.

Provider requests include conversation prompts. Configure only a provider
whose data handling is acceptable for the material submitted. The application
does not log provider request or response content, and provider error bodies
are not returned to callers.

## Server authentication

The server generates an operator token on first start and displays it once.
Each OS user receives a separate `sys_` token on first run; the token is kept
in that user's private `user.token` file and is not printed automatically.
Use it to sign in at `/server/auth/login`; the session and API access remain
scoped to that OS user's context. Bearer authentication uses the
`Authorization: Bearer ...` header. Tokens in query parameters are not
credentials. Public health, discovery, and public information pages do not
require authentication.

The primary database stores generated application secrets. The
`cookie_signing_key` rotates through the daily scheduler once it is 90 days
old; the previous key is retained for seven days, and each rotation is
recorded in the security audit log.

Offline scheduler maintenance requires root or the server operator token.
Manual task runs take the shared scheduler lock and record their result in
`scheduler_history`. Manual runs and task enable or disable actions are also
recorded in the scheduler audit log with the local operator identity.

The hash-chained `audit.log` is the authoritative audit record. The database's
`audit_log` table is a queryable mirror; each mirrored row carries the file
entry's ULID in `details.audit_id`, while the table's integer ID is local to
that database. Remote log sinks receive the same redacted audit record after
each database-backed local audit append succeeds.

Browser preference and consent forms use CSRF tokens. Every server response
includes request IDs and baseline security headers, including `nosniff`,
same-origin framing, cross-origin isolation settings, Permissions Policy, and
the configured enforcing or report-only CSP. Responses also advertise the
browser report endpoints with `Reporting-Endpoints` and `Report-To`; NEL is
controlled by `web.headers.nel_*`. Report submissions are size-bounded,
rate-limited per client IP, and never echo the submitted payload. CSP logs
contain only sampled, sanitized blocked-URI and directive metadata.

Request controls run in this order after client IP resolution: allowlist,
blocklist, rate limit, GeoIP country policy, and authentication. An allowlisted
IP bypasses the first four controls but still requires authentication. GeoIP
only denies when an operator configured a country policy; missing, stale, or
failed databases fail open for GeoIP while the other controls continue.
Private and loopback addresses are not looked up or country-blocked.

The rate limiter counts requests from each non-allowlisted IP across a fixed
60-second abuse window. A request flood above ten times the normalized
endpoint-class limit or the global burst limit creates a temporary IP block in
`server.db`; the request receives `403`, and the block remains active after a
restart until its configured duration expires. Adding the address to the live
allowlist releases the stored block. The `ip_block_cleanup` scheduler removes
expired blocks, and startup removes expired rows before serving requests.

Authenticated API traffic also has a per-token abuse threshold. More than ten
times a token's normalized endpoint-class limit within 60 seconds throttles
that token for 15 minutes; other tokens and the shared client IP are unaffected.
Throttle state is stored with a SHA-256 token key, and `abuse.api_abuse` audit
events are limited to one per token per hour. No raw token is stored or logged.

GeoIP and blocklist policy are configured through the server configuration.
Blocklist feeds are fetched only over HTTPS, with public-address checks on DNS
results and every connection. Feed data is size-limited and atomically
replaced after parsing; a failed feed keeps the last usable copy. The built-in
FireHOL source cannot be removed or disabled individually.

The MCP endpoint requires the same bearer token as the API on every request.
It does not accept cookies or create a separate MCP token. Use the system-user
token for that OS user's context; never give an MCP client the operator token.
The endpoint checks request origins against configured public origins.

## Security-report PGP keys

The project keypair encrypts security reports at rest. Its public key is
served at `/.well-known/pgp-key.asc`; private key material stays under the
server configuration directory and is encrypted with the installation secret.
Use `casai --maintenance pgp generate`, `rotate`, `publish`, `export`,
`import`, or `delete` to manage it. Rotation re-encrypts stored PGP reports
and updates the key fingerprint in one database transaction. Startup recovery
uses that fingerprint to finish or discard staged key files after a crash.

Private-key export, import, and deletion require a fresh operator-token check
or root authorization, typed confirmation, a reason, and persisted rate
limiting. Deleting a key makes retained PGP-encrypted report bodies unreadable.
See the [CLI reference](cli.md) for command syntax.

## Public routes

Public routes include `/server/healthz`, the public information and security
pages, `/.well-known/security.txt`, `/api/autodiscover`, and the public page
mirrors below `/api/v1/server/`. Health output must contain public-safe status
information only; it must not reveal credentials, host paths, connection
strings, or raw configuration values.

Security report intake, PGP key publication, and report status require their
configured backend handlers. Without usable security contact configuration,
`/.well-known/security.txt` returns `503`; unavailable key and report-status
handlers return `404`.
