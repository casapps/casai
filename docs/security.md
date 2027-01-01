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

When a remote database is configured, its local SQLite mirror is protected
with directory mode `0700` and file mode `0600`. Mirrored `app_secrets` values
are encrypted with the configured `security.encryption_key`; mirror reads fail
closed if authentication fails. During a remote outage, writes are journaled
in the same local transaction. On reconnect, remote rows win conflicts, and
conflict audit details omit secret values.

The signed-in browser coding session at `/server/agent` can send user prompts
and selected workspace file content to the server-configured provider. It
uses only the signed-in system user's selected TUI instance and applies
proposed file changes after an explicit approval.

## Server authentication

The server generates an operator token on first start and displays it once.
Each OS user receives a separate `sys_` token on first run; the token is kept
in that user's private `user.token` file and is not printed automatically.
Use it to sign in at `/server/auth/login`; the session and API access remain
scoped to that OS user's context. Bearer authentication uses the
`Authorization: Bearer ...` header. Tokens in query parameters are not
credentials. Public health, discovery, and public information pages do not
require authentication.

Run `casai token rotate` from the OS user's own shell to replace that user's
token. The CLI registers only its SHA-256 digest with the peer-credentialed
local broker, atomically replaces the private `user.token` file, and never
prints the replacement value.

The primary database stores generated application secrets. The
`cookie_signing_key` rotates through the daily scheduler once it is 90 days
old; the previous key is retained for seven days, and each rotation is
recorded in the security audit log.

Offline scheduler maintenance requires root or the server operator token.
Manual task runs take the shared scheduler lock and record their result in
`scheduler_history`. Manual runs and task enable or disable actions are also
recorded in the scheduler audit log with the local operator identity. Missed
scheduled occurrences within the fixed one-hour catch-up window run
sequentially by original due time, with task ID breaking ties; older
occurrences are skipped. Stale lock takeover and interruption history are
committed together so a failed or repeated takeover cannot duplicate history.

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

Guest theme, language, and app preferences are stored only in HttpOnly cookies
after the visitor accepts the Preferences category. Export/import codes carry
only those UI values; they never contain consent choices, build stamps,
sessions, CSRF values, or tokens. Reset expires every non-credential cookie
issued by the app and sends `Clear-Site-Data: "storage"`, while preserving
session and CSRF credentials. After browser token login, the signed-in user's
theme and language are stored in that user's `cli.yml` through the existing
user-scoped relay. Relay requests accept only preference keys and bounded
values, and config writes retain unrelated settings. Reset restores those two
CLI preference defaults while preserving sign-in, CSRF, and other credentials.

Announcement dismissals are stored separately in the HttpOnly
`dismissed_announcements` cookie. Only a CSRF-protected POST for a currently
active, dismissible configured announcement can add its validated ID. The
cookie is visitor-clearable and is expired when the visitor withdraws the
Preferences category or resets browser preferences; server-rendered banners
remain available without JavaScript.

Declining optional cookie consent or removing a previously granted category
expires the affected preference cookies. The response also sends
`Clear-Site-Data: "cache", "storage"` by default; setting
`web.headers.clear_site_data_on_consent_withdrawal` to `false` suppresses only
that header. Consent responses never clear cookies through this header, so the
new consent choice and owner credentials remain intact.

Successful browser session logout expires its own session cookie and sends
`Clear-Site-Data: "cache", "storage"` by default. The operator can disable
that response header with `web.headers.clear_site_data_on_token_revocation`;
`web.headers.clear_site_data_execution_contexts` optionally adds
`"executionContexts"` to logout responses.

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
Closed report records and their encrypted body/contact fields are removed after
the live `security.reports.retention` period; reports that remain open are kept.
See the [CLI reference](cli.md) for command syntax.

## Public routes

Public routes include `/server/healthz`, the public information and security
pages, `/.well-known/security.txt`, `/api/autodiscover`, and the public page
mirrors below `/api/v1/server/`. Health output must contain public-safe status
information only; it must not reveal credentials, host paths, connection
strings, or raw configuration values.

Security-page expiry and acknowledgment dates are localized using the request
language and server timezone. Their `<time datetime>` values, API fields, and
RFC 9116 `Expires` value retain their machine-readable source values.

Security report intake, PGP key publication, and report status require their
configured backend handlers. Without usable security contact configuration,
`/.well-known/security.txt` returns `503`; unavailable key and report-status
handlers return `404`.
