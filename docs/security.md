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
Bearer authentication uses the `Authorization: Bearer ...` header. Tokens in
query parameters are not credentials. Public health, discovery, and public
information pages do not require authentication.

Browser preference and consent forms use CSRF tokens. The server applies
security headers and path validation middleware to requests.

## Public routes

Public routes include `/server/healthz`, the public information pages,
`/api/autodiscover`, and `/api/v1/server/healthz`. Health output must contain
public-safe status information only; it must not reveal credentials, host
paths, connection strings, or raw configuration values.

Security reporting and `/.well-known/security.txt` are not currently
configured as public endpoints.
