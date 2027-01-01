# casai

[![CI](https://github.com/casapps/casai/actions/workflows/ci.yml/badge.svg)](https://github.com/casapps/casai/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/casapps/casai)](https://github.com/casapps/casai/releases)
[![License](https://img.shields.io/badge/license-MIT%20source%20%7C%20GPL--3.0%20binaries-blue.svg)](LICENSE.md)
[![Docs](https://img.shields.io/badge/docs-repository-blue)](https://github.com/casapps/casai/tree/main/docs)

## About

casai is a general-purpose AI coding assistant for developers who want
Claude Code-compatible workflows and the freedom to use local models,
self-hosted services, or other model providers. One Go application provides
CLI, TUI, GUI, and server modes in one application binary.

## Features

- OpenAI-compatible and Anthropic-compatible provider connections.
- Automatic GUI/TUI selection and a non-interactive `ask` command.
- A server with server-rendered pages, REST API discovery, health endpoints, and
  an authenticated MCP transport.
- An authenticated `/server/agent` browser session that works with the
  signed-in user's live TUI instance and requires approval before applying
  proposed workspace changes.
- A bearer-protected MCP Streamable HTTP endpoint at `/api/v1/server/mcp`,
  with `/api/mcp` and `/mcp` aliases.
- Configuration separated between user CLI preferences and server settings.

## Installation

Download the `casai` application for your platform from
[Releases](https://github.com/casapps/casai/releases), or build from source
using the Docker toolchain described below. One static artifact with CLI/TUI and server modes is provided for Linux,
macOS, Windows, and FreeBSD. The GUI is built into the Linux, macOS, and
Windows binaries; FreeBSD automatically falls back to TUI or CLI.

The repository also includes Docker image definitions and compose files under
`docker/`.

This release uses a destructive configuration and data reset at specification
cutoff `202701010229`; existing installations must be configured again after
the reset. No old configuration or database migrations are provided. See the
[installation guide](docs/installation.md) for details.
System service installation creates or verifies the restricted service account
before starting the service manager, including on OpenRC.

## Usage

```text
casai [flags]
casai ask <prompt>
casai token rotate
casai --server {user|system} [server flags]
casai --update [check|yes|branch NAME]
```

Help, version, and the complete embedded open source license inventory are
available through `casai --help`, `casai --version`, `casai --licenses`, and
the `--credits` alias. License views include version, commit, and build date.
The TUI opens licenses with `l`; the GUI's About → Open Source Licenses view
and the server's `/server/about` page provide the same text.
Use `casai --shell completions bash` or
`casai --shell init bash` to configure
shell integration. The legacy `casai completion SHELL` command remains
available.

Set `provider.model` in the user's `cli.yml` and provide credentials through
`CASAI_PROVIDER_API_KEY`. `provider.type` accepts `openai-compatible` or
`anthropic-compatible`. An empty `provider.base_url` selects the protocol's
public endpoint; set it to use a local or hosted endpoint. `provider.timeout`
defaults to `2m` and must be greater than zero and no more than `10m`. The key
is never written to `cli.yml` or a project being worked on.

For browser sessions, configure the server's `provider.model` and other
`provider.*` settings in `server.yml`; keep `provider.api_key` in
`secrets.yml` or supply `CASAI_PROVIDER_API_KEY`. After signing in with the
OS user's `sys_` token, open `/server/agent`, choose a running TUI instance and
workspace directory, then submit prompts. The server keeps conversation state
in memory, sends selected context to the configured provider, and applies a
file change only after explicit approval.

With no command, `casai` selects the built-in GUI when a supported local
display is available, otherwise the TUI when a suitable terminal is available. In a headless environment it
starts server mode; use `--server user` or `--server system` to select the
server scope explicitly. Commands such as `ask` run through the CLI.
`display.mode` in `cli.yml` can select `auto`, `gui`, or `tui`.
Run `casai token rotate` from the OS user's shell to replace that user's
system token. The new value stays in the private `user.token` file and is not
printed.

### GUI

The built-in native GUI supports X11 and Wayland on Linux. For an X11
session, pass the X socket and `DISPLAY` into the container. For Wayland, pass
the Wayland socket, `WAYLAND_DISPLAY`, and `XDG_RUNTIME_DIR`. The GUI can also
run on macOS and Windows using their native display systems.

Run the server with `casai --server user` or `casai --server system`. The
`agent` scope requires an agent component declared in IDEA.md; this project
does not declare one. Server options include `--config`, `--data`, `--cache`,
`--log`, `--backup`, `--pid`, `--address`, `--port`, `--baseurl`, `--mode`,
`--status`, and `--daemon`. See the [CLI reference](docs/cli.md) for their
behavior. The canonical health pages are
`/server/healthz` and `/api/v1/server/healthz`; `/healthz` is an optional direct
alias controlled by `healthz.root_alias`.

Run `casai --update check` to check for a release or `casai --update yes` to
install one. An active systemd user unit or macOS LaunchAgent is restarted and
supervised for readiness for up to 90 seconds; without an active user service,
the verified update stays pending for the next server start. `casai --update
--help` shows the available channels and current version.

Security-report keys use the offline maintenance commands. For example,
`casai --maintenance pgp generate` creates the project keypair, and
`casai --maintenance pgp rotate` rotates it while re-encrypting stored PGP
reports. `casai --maintenance config show` prints effective server settings
and their winning sources while masking credentials. See the
[CLI reference](docs/cli.md) for import, export, publish, and delete commands.

## Configuration

Native preferences live in the user's `cli.yml`. Server settings use
`server.yml`, ordered `server.d/` drop-ins, and `secrets.yml`. See the
[configuration guide](docs/configuration.md) for precedence, permissions,
provider settings, and environment variables. Use `casai config set
server.port 8443` to update the file currently supplying a setting.
The browser's `/server/preferences` page supports consent-gated guest cookies,
portable sync codes, and signed-in persistence through the user's own `cli.yml`.
See the [API reference](docs/api.md) for the cookie-only preferences mirrors.

## Development

Builds and Go toolchains run inside the `casjaysdev/go:latest` Docker image.
Do not run Go commands on the host. Docker and Make are required. Build the
application with:

```bash
make build
```

See the [development guide](docs/development.md) for repository workflow and
the [Docker guide](docker/README.md) for container operations.

## Testing

Run the project quality gate in Docker:

```bash
make test
```

The gate includes Go tests and static checks. Run the operating-system server
integration tier with `./tests/incus.sh`, browser tests with `./tests/e2e.sh`,
and GUI smoke checks against both backends with `./tests/gui_smoke.sh x11` and
`./tests/gui_smoke.sh wayland` when the corresponding display sockets are
available.

## Documentation

- [Configuration](docs/configuration.md)
- [API reference](docs/api.md)
- [Security](docs/security.md)
- [Integrations](docs/integrations.md)
- [Development](docs/development.md)
- [Translation guide](docs/translating.md)

## License

Source code is MIT licensed. Built binaries are GPL-3.0-or-later. See
[LICENSE.md](LICENSE.md) for third-party attributions and license texts.

Go module: `github.com/casapps/casai`. Maintained by the casapps project.
