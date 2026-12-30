# API reference

The server exposes JSON routes under `/api/v1`. REST errors use the shared
JSON error envelope and include an HTTP status. GraphQL responses use the
GraphQL `data` and `errors` format; errors include their REST error code and
HTTP status in `extensions`. `GET` routes also accept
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
| GET, HEAD | `/api/v1/server/swagger` | None | Generated OpenAPI 3.1 document for registered API routes. |
| GET, HEAD | `/api/swagger` | None | Direct alias of the versioned OpenAPI document route. |
| GET | `/api/v1/server/auth/check` | Bearer | Validates the bearer token and returns only its identity kind (`operator`, `owner`, or `user` for per-system-user tokens). |
| POST | `/api/v1/server/reports/{name}` | None | Accepts browser reports for `csp`, `nel`, `default`, `deprecation`, `intervention`, `crash`, and `error`. |
| GET, POST | `/api/v1/server/graphql` | None | Query-only GraphQL endpoint. GET accepts `query`, optional JSON `variables`, and `operationName`; POST accepts a JSON request object. |
| GET, POST | `/api/graphql` | None | Direct alias of the versioned GraphQL endpoint. |

The HTML health page is `/server/healthz`. The optional `/healthz` alias is
mounted directly when `healthz.root.enabled` is true. The JSON API's
`/api/v1/server/healthz.txt` path returns the text representation.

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

When `metrics.enabled` is true, the server exposes monitoring handlers at
`/server/metrics` and `/server/metrics/{prometheus|grafana|loki}`. The
Prometheus handler also serves `/api/v1/server/metrics`, `/api/metrics`, and
`/metrics` when `metrics.root.enabled` is true. Grafana and Loki have matching
`/api/v1/server/metrics/{service}`, `/api/metrics/{service}`, and optional
`/metrics/{service}` aliases. Aliases call the same handler and do not
redirect.

Prometheus requests use the `metrics.prometheus.token`, Grafana requests use
`metrics.grafana.token`, and Loki status requests use
`metrics.loki.token.pull`. Send the relevant bearer token in the
`Authorization` header. `metrics.allow_unauthenticated` disables these token
checks for a firewalled internal network. The Loki endpoint returns local
delivery status only; it never returns log lines, remote URLs, credentials, or
raw error text. Metrics routes are internal and are excluded from the
published OpenAPI and GraphQL schemas.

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
| GET, HEAD | `/api/v1/server/docs/swagger` | Swagger UI page content and operation metadata. |
| GET, HEAD | `/api/v1/server/docs/graphql` | GraphiQL page content and endpoint metadata. |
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
does not use `subject` or `message`. `website` is an optional honeypot and is
not part of the public form definition. A first valid submission returns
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
`/server/security/policy`, `/server/security/thanks`,
`/server/docs/swagger`, and `/server/docs/graphql`. The homepage is `/`; the
health page is `/server/healthz`. The emailed security-report status page
(`/server/security/report/{tracking_id}`) is token-gated and has no API mirror.

## Route availability

The OpenAPI document is generated from registered route contracts and served at
`/api/v1/server/swagger`; `/api/swagger` is a direct alias with the same
response. `/server/docs/swagger` provides the interactive, self-hosted Swagger
UI. `/api/v1/server/graphql` provides public query-only GraphQL reads with
schema introspection; mutations, authenticated reads, and stateful or
personalized reads are excluded. `/api/graphql` is its direct alias, and
`/server/docs/graphql` provides the interactive, self-hosted GraphiQL explorer.

The MCP Streamable HTTP transport is mounted at `/api/v1/server/mcp`,
`/api/mcp`, and `/mcp`. It requires the API bearer token, accepts JSON-RPC
`tools/list` and `tools/call`, and requires protocol version `2026-07-28` in
the request header and `_meta.io.modelcontextprotocol/protocolVersion` body
field. It accepts POST only, has no initialize handshake or session state, and
derives its tool catalog from registered API route contracts. A per-system-user
token scopes work to that OS user's context; never give the operator token to
an MCP client.

The server exposes the template API routes only. Project-specific and admin
network routes are not registered.
