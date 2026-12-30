# casai documentation

casai is a general-purpose AI coding assistant. The `casai` application
provides CLI, TUI, and server modes. Its optional GUI build adds a native
desktop surface and includes the server.

## Quick start

Configure `provider.model` in the user's `cli.yml`, then set
`CASAI_PROVIDER_API_KEY` when the selected provider requires a key. Start an
interactive session with `casai`, or send a one-shot prompt with:

```sh
casai ask "Write a concise greeting"
```

Run the remote server as `casai --server user`. See the [installation
guide](installation.md) for release binaries and containers.

## Features

- Use OpenAI-compatible or Anthropic-compatible model APIs, including a local
  or self-hosted endpoint.
- Work from the CLI, TUI, optional native GUI, or remote server web pages.
- Discover public API operations through OpenAPI and query-only GraphQL.
- Connect MCP clients through the authenticated Streamable HTTP transport.
- Keep native preferences, server settings, and credentials in their distinct
  configuration locations.

## Start here

- [Installation](installation.md): binaries, containers, and server startup.
- [Configuration](configuration.md): native provider and server settings.
- [API reference](api.md): currently served routes and response formats.
- [Security](security.md): credentials, authentication, and public endpoints.
- [Integrations](integrations.md): model providers and API discovery.
- [Development](development.md): Docker build and verification workflow.
- [Translating](translating.md): locale catalog structure and contribution flow.

## Project links

- [Repository](https://github.com/casapps/casai)
- [Releases](https://github.com/casapps/casai/releases)
- [Source license and attributions](https://github.com/casapps/casai/blob/main/LICENSE.md)
