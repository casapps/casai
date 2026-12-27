# API reference

The server exposes JSON routes under `/api/v1`. API errors use the shared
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

The HTML health page is `/server/healthz`. The optional `/healthz` alias is
mounted directly when `healthz.root.enabled` is true. The JSON API's
`/api/v1/server/healthz.txt` path returns the text representation.

## Public information pages

The current server also exposes JSON representations for these read-only
pages under `/api/v1/server/`:

| Method | Route | Description |
| --- | --- | --- |
| GET, HEAD | `/api/v1/server/about` | About content and project information. |
| GET, HEAD | `/api/v1/server/help` | Help page information. |
| GET, HEAD | `/api/v1/server/help/mcp` | MCP connection help content. |
| GET, HEAD | `/api/v1/server/privacy` | Privacy page information. |
| GET, HEAD | `/api/v1/server/terms` | Terms page information. |

Each page route also supports a `.txt` suffix. Browser pages are available at
the matching `/server/...` paths.

## Route availability

Swagger/OpenAPI, GraphQL, and MCP API transports are not currently mounted.
The `/server/docs/swagger` footer link is not an API document endpoint. These
routes must be added before an OpenAPI or GraphQL contract can be published.
