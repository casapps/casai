# casai documentation

casai is a general-purpose AI coding assistant. The `casai` application
provides CLI, TUI, GUI, and server modes in one application binary.

Existing installations below specification cutoff `202701010229` are reset
when this release starts: application configuration and data must be set up
again. No migrations are provided. See [installation](installation.md) before
upgrading.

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
- Work from the CLI, TUI, built-in native GUI, or remote server web pages.
- Use the versioned REST API and authenticated MCP transport.
- Connect MCP clients through the authenticated Streamable HTTP transport.
- Keep native preferences, server settings, and credentials in their distinct
  configuration locations.

## Server pages

The server's public help page at `/server/help` covers native sessions,
provider configuration, remote access, authentication, and common provider and
server failures. It links to the MCP connection guide at `/server/help/mcp`.
The live server health page is available at `/server/healthz`.

After signing in as an OS user, `/server/instances` lists and manages that
user's running instances. `/server/agent` opens a browser coding session for
that user's live TUI instance. The operator configures the provider in server
settings. Workspace changes are shown for review and require explicit approval
before they are applied.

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
