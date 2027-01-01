# API reference

The server exposes JSON routes under `/api/v1`. REST errors use the shared
JSON error envelope and include an HTTP status. `GET` routes also accept
`HEAD`; `HEAD` sends the same status and representation headers without a
body. Use `Accept: application/json` for JSON or `Accept: text/plain` for the
plain-text representation where supported.

## Discovery and health

| Method | Route | Authentication | Description |
| --- | --- | --- | --- |
| GET, HEAD | `/api/autodiscover` | None | Returns the project name, version, versioned API root, and resolved public URLs. |
| GET, HEAD | `/api/v1` | None | Returns the versioned API discovery document. |
| GET, HEAD | `/api/v1/server/healthz` | None | Server health response. |
| GET, HEAD | `/api/healthz` | None | Direct health alias. |
| GET | `/api/v1/server/auth/check` | Bearer | Validates the bearer token and returns only its identity kind (`operator`, `owner`, or `user` for per-system-user tokens). |
| POST | `/api/v1/server/reports/{name}` | None | Accepts browser reports for `csp`, `nel`, `default`, `deprecation`, `intervention`, `crash`, and `error`. |

The HTML health page is `/server/healthz`. The optional `/healthz` alias is
mounted directly when `healthz.root_alias` is true. The JSON API's
`/api/v1/server/healthz.txt` path returns the text representation.
Frontend requests with `Accept: text/plain` receive translated, human-readable
health output; API text uses dotted machine-readable fields and RFC 3339 times.

The token check returns `401` for a missing or invalid bearer token and never
returns credential material. Browser reports accept `application/csp-report`
or `application/reports+json` for `csp`, `application/json` for `error`, and
`application/reports+json` for the other report names. Accepted reports return
an empty `204`; report traffic shares a per-IP token bucket configured by
`web.reports.rate_limit_per_minute` and `web.reports.rate_limit_per_ip_burst`.
Unsupported report names return `404`, unsupported media types return `415`,
and an exhausted bucket returns `429` with `Retry-After`.
Server responses advertise the `default` and `nel` endpoints with both
`Reporting-Endpoints` and `Report-To`. The `NEL` header follows the
`web.headers.nel_*` settings and is omitted when `nel_enabled` is false.

## Monitoring

When `metric.enabled` is true, the server exposes monitoring handlers at
`/server/metrics` and `/server/metrics/{prometheus|grafana|loki}`. The
Prometheus handler also serves `/api/v1/server/metrics`, `/api/metrics`, and
`/metrics` when `metric.root_alias` is true. Grafana and Loki have matching
`/api/v1/server/metrics/{service}`, `/api/metrics/{service}`, and optional
`/metrics/{service}` aliases. Aliases call the same handler and do not
redirect.

Prometheus requests use the `metric.prometheus.token`, Grafana requests use
`metric.grafana.token`, and Loki status requests use
`metric.loki.status_token`. Send the relevant bearer token in the
`Authorization` header. `metric.allow_unauthenticated` disables these token
checks for a firewalled internal network. The Loki endpoint returns local
delivery status only; it never returns log lines, remote URLs, credentials, or
raw error text. Metrics routes are internal and are excluded from the
published API schemas.
The `casai_auth_sessions_active` gauge counts unexpired sessions whose user
record still matches the active token generation; database read failures keep
the last known gauge value until the next successful scrape refresh. The
business gauges report system-user records, distinct system users with a
current session active in the previous 24 hours, and non-revoked API tokens
that have not expired. They use no per-user labels; failed database reads
preserve the last known values, and a gauge remains `NaN` until its first
successful database read.

## Public information pages

The server also exposes JSON representations and `.txt` plain-text
representations for these public pages under `/api/v1/server/`:

| Method | Route | Description |
| --- | --- | --- |
| GET, HEAD | `/api/v1/server/about` | About content and project information. |
| GET, HEAD | `/api/v1/server/help` | Help page information. |
| GET, HEAD | `/api/v1/server/help/mcp` | MCP connection help content. |
| GET, HEAD | `/api/v1/server/privacy` | Privacy page information. |
| GET, HEAD | `/api/v1/server/terms` | Terms page information. |
| GET, HEAD | `/api/v1/server/dpo` | Data protection contact information. |
| GET, HEAD | `/api/v1/server/security` | Security overview, current contact channels, PGP key metadata, and page URLs. |
| GET, HEAD | `/api/v1/server/security/policy` | Configured coordinated-disclosure policy. |
| GET, HEAD | `/api/v1/server/security/thanks` | Public acknowledgments for disclosed security reports. |
| GET, HEAD | `/api/v1/server/contact` | Contact form definition, available report types, a one-use form token, and a CAPTCHA challenge. |
| POST | `/api/v1/server/contact` | Submits a contact report for review and confirmation. |

The contact routes are registered only when contact is enabled. `GET` returns
the available field definitions, required flags and length limits, CAPTCHA
descriptor, one-use `form_token`, offered `types`, `security_url`, and public
`abuse_email`. The offered types are `abuse`, `dmca`, and `privacy`; a valid
`security_id` query parameter adds the `security` type and its security
report fields. The `.txt` GET variant returns the plain-text contact page.

`POST` accepts one JSON object whose fields match the selected report type.
For `abuse`, `dmca`, and `privacy`, it requires `type`, `name`, `email`,
`subject`, `message`, and `form_token`, plus that type's fields and CAPTCHA
response on the first submission. A security report uses `type: "security"`,
a valid `security_id`, `name`, `email`, the security report fields,
`form_token`, and CAPTCHA on the first submission; it
does not use `subject` or `message`. The API request omits the browser-only
`website` honeypot; a request that includes it fails validation. A first valid submission returns
`200` with a review summary, single-use `review_token`, and
`confirm_after_seconds`; the client then resubmits with `step: "confirm"`,
the same report fields, the review token, and `confirmed: "true"`; it omits
the CAPTCHA proof. The simple challenge accepts `captcha_id` and
`captcha_answer`; provider challenges accept `captcha_response`,
`g-recaptcha-response`, or `h-captcha-response` as appropriate. Successful
confirmation returns `200`. Invalid JSON
returns `400`; invalid fields or failed form, CAPTCHA, or
review checks return `422`; rate limits return `429` with `Retry-After`; and
unavailable contact delivery or security report storage returns `503`. The
endpoint uses the shared JSON error envelope and does not require a bearer
token.

Browser pages are available at the matching `/server/...` paths, including
`/server/about`, `/server/help`, `/server/help/mcp`, `/server/privacy`,
`/server/terms`, `/server/dpo`, `/server/security`,
`/server/security/policy`, `/server/security/thanks`, and the authenticated
`/server/instances` page. The homepage is `/`; the
health page is `/server/healthz`. The emailed security-report status page
(`/server/security/report/{tracking_id}`) is token-gated and has no API mirror.
Text browsers such as Lynx and w3m receive the same server-rendered pages with
JavaScript omitted. Their forms use ordinary GET or POST requests.

The canonical browser login page is `GET /server/auth/login`; its session
logout action is `POST /server/auth/logout` only. Site-wide announcements from
`announcements.messages` render after the skip links on HTML pages. A
dismissible banner posts its ID and CSRF token to
`POST /server/announcements/dismiss`; success sets the HttpOnly
`dismissed_announcements` cookie and returns `303` to a safe local page. A
missing or invalid CSRF token returns `403`; malformed form data returns
`400`; an invalid, unknown, expired, or non-dismissible announcement returns
`404`. The dismissal route is POST-only (`GET` and `HEAD` return `405` with
`Allow: POST`).

The authenticated browser coding session is `/server/agent`. Its form actions
are `POST /server/agent/message`, `/server/agent/approve`, and
`/server/agent/reject`; each requires the signed-in system-user session and a
valid CSRF token. These are browser page actions, not API or MCP routes.

## Public discovery files

The server also serves these public files. They accept `GET` and `HEAD` only.
Conditional requests use ETags and `Last-Modified`; a matching validator
returns `304 Not Modified`.

| Path | Format and behavior |
| --- | --- |
| `/robots.txt` | Generated from `web.robots.allow` and `web.robots.deny`; includes the absolute sitemap URL. |
| `/sitemap.xml` | XML sitemap for public pages allowed by the robots policy. If the configured URL limit is exceeded, this is a sitemap index. |
| `/sitemap-{n}.xml` | A split sitemap child, present only while `/sitemap.xml` is an index and the child number exists. |
| `/feed.xml` | Atom 1.0 feed. This project has no public per-item resource, so the feed has no entries. |
| `/rss.xml` | RSS 2.0 feed with the same entries as the Atom feed. |
| `/favicon.ico` | Embedded default favicon. |
| `/llms.txt` and `/.well-known/llms.txt` | Generated API and capability discovery text; the root path is an alias. |
| `/.well-known/security.txt` | RFC 9116 security contact file. |
| `/.well-known/pgp-key.asc` | Public key file when the security-report keypair exists. |

Sitemap, feed, robots, and discovery URLs are resolved per request through the
trusted origin resolver. The sitemap excludes authenticated pages, contact
forms, API endpoints, feeds, and files.

Signed-in instance controls use `/server/instances` and the `/create`,
`/attach`, `/close`, `/detach`, `/input`, and `/resize` POST actions, each with
the system-user session and CSRF token. `/server/instances/stream` is the
authenticated SSE stream. Its `HEAD` response checks the user's instance list
and returns the GET representation headers without creating a terminal
attachment or sending an event body.

## Route availability

The API uses REST routes with the common JSON response envelope. The MCP
Streamable HTTP transport is mounted at `/api/v1/server/mcp`,
`/api/mcp`, and `/mcp`. It requires the API bearer token, accepts JSON-RPC
`tools/list` and `tools/call`, and requires protocol version `2026-07-28` in
the request header and `_meta.io.modelcontextprotocol/protocolVersion` body
field. It accepts POST only, has no initialize handshake or session state, and
derives its tool catalog from registered API route contracts. A per-system-user
token scopes work to that OS user's context; never give the operator token to
an MCP client.

The server exposes the template API routes only. Project-specific and admin
network routes are not registered.

Browser CORS uses the same `web.cors` policy for HTML and API routes. Its
default `*` permits all origins without credentials; list mode enables
credentials only for matched origins and derives preflight methods from the
registered route. Unknown paths return 404, unsupported preflight methods
return 405, and unlisted or malformed preflight origins return 403. See the
configuration reference for the additive `DOMAIN`, `fqdn`, and trusted-proxy
origin rules.

## Browser preferences

The public preferences API mirrors the browser cookie workflow and requires no
bearer token or CSRF token. It accepts only UI preference values; it does not
read a browser system-user session or access a user's `cli.yml`.

| Method | Route | Description |
| --- | --- | --- |
| GET, HEAD | `/api/v1/server/preferences` | Read effective guest theme, language, and app preference cookies. |
| POST | `/api/v1/server/preferences` | Apply valid `theme`, `lang`, and documented `casai_pref_*` fields as cookies. Accepts JSON or form encoding. Returns `422` only if no supplied value is valid. |
| GET, HEAD | `/api/v1/server/preferences/sync` | Return the current export URL and unpadded base64url code. |
| GET, HEAD | `/api/v1/server/preferences/sync/import` | Apply valid query or `code` values additively and report applied/ignored names. Invalid imports still return `200`. |

Preference responses use `{ "ok": true, "data": ... }`. The read response
contains `theme`, `lang`, and `prefs`; export adds `url` and `code`; writes add
`applied`, `ignored`, and `consent_required` when the per-device Preferences
cookie category blocks every write. Import and write operations return
`Cache-Control: no-store`. Consent, CCPA, build-stamp, session, CSRF, and
credential cookies are never included in exports.

The HTML routes are `/server/preferences`, `/server/preferences/sync`, and
`/server/preferences/sync/import`. HTML saves use CSRF-protected POST forms.
After token login, HTML preferences are persisted by the authenticated user's
relay into that user's `cli.yml`; the public API remains cookie-only.
