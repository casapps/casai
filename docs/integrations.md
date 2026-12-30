# Integrations

## Model providers

Native sessions support OpenAI-compatible and Anthropic-compatible HTTP APIs.
Select the protocol with `provider.type`, the model with `provider.model`,
and an optional local or hosted endpoint with `provider.base_url`. Provider
credentials come from `CASAI_PROVIDER_API_KEY`. The server configuration
accepts `provider.api_key` in `secrets.yml`.

Prompts and conversation context are sent to the selected provider. The
provider's network, authentication, or response failure fails the current
request without applying repository changes.

## API discovery

`GET /api/autodiscover` returns the project name, application version,
versioned API root, and public URLs resolved for the current request. The
versioned API root is `/api/v1`.

## Protocol status

The server includes an MCP help page at `/server/help/mcp`, an interactive
Swagger UI at `/server/docs/swagger`, and an interactive GraphiQL explorer at
`/server/docs/graphql`. The OpenAPI document is served at
`/api/v1/server/swagger`, with `/api/swagger` as its direct alias. Query-only
GraphQL is served at `/api/v1/server/graphql` and its `/api/graphql` alias; it
exposes public reads and supports GET and POST requests. MCP Streamable HTTP is
available at `/api/v1/server/mcp`, `/api/mcp`, and `/mcp` and uses the same
bearer authentication as the API. MCP accepts POST only, requires protocol
version `2026-07-28`, and has no initialize handshake or session state. Use a
system-user token for that OS user's context; do not give an MCP client the
operator token. No federation, inbound webhooks, or external identity provider
is enabled by this project.
