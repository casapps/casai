# casai

[![CI](https://github.com/casapps/casai/actions/workflows/ci.yml/badge.svg)](https://github.com/casapps/casai/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/casapps/casai)](https://github.com/casapps/casai/releases)
[![License](https://img.shields.io/badge/license-MIT%20source%20%7C%20GPL--3.0%20binaries-blue.svg)](LICENSE.md)
[![Docs](https://readthedocs.org/projects/casapps-casai/badge/?version=latest)](https://casapps-casai.readthedocs.io)

## About

casai is a general-purpose AI coding assistant for developers who want
Claude Code-compatible workflows and the freedom to use local models,
self-hosted services, or other model providers. One Go application provides
CLI, TUI, and server modes. An optional GUI build adds a native desktop
surface while retaining the full server.

## Features

- OpenAI-compatible and Anthropic-compatible provider connections.
- Automatic GUI/TUI selection and a non-interactive `ask` command.
- A server with server-rendered pages, API discovery, health endpoints, and a
  generated OpenAPI document at `/api/v1/server/swagger`.
- A bearer-protected MCP Streamable HTTP endpoint at `/api/v1/server/mcp`,
  with `/api/mcp` and `/mcp` aliases.
- Configuration separated between user CLI preferences and server settings.

## Installation

Download the `casai` application for your platform from
[Releases](https://github.com/casapps/casai/releases), or build from source
using the Docker toolchain described below. Static artifacts with CLI/TUI and
server modes are provided for Linux, macOS, Windows, and FreeBSD. The optional
`casai-gui` artifact is available for Linux, macOS, and Windows.

The repository also includes Docker image definitions and compose files under
`docker/`.

## Usage

```text
casai [flags]
casai ask <prompt>
casai --server {user|system} [server flags]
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

With no command, `casai` selects the GUI in the optional GUI build, otherwise
the TUI when a suitable terminal is available. In a headless environment it
starts server mode; use `--server user` or `--server system` to select the
server scope explicitly. Commands such as `ask` run through the CLI.
`display.mode` in `cli.yml` can select `auto`, `gui`, or `tui`.

### GUI

The optional native GUI build supports X11 and Wayland on Linux. For an X11
session, pass the X socket and `DISPLAY` into the container. For Wayland, pass
the Wayland socket, `WAYLAND_DISPLAY`, and `XDG_RUNTIME_DIR`. The GUI can also
run on macOS and Windows using their native display systems.

Run the server with `casai --server user` or `casai --server system`. The
`agent` scope requires an agent component declared in IDEA.md; this project
does not declare one. Server options include `--config`, `--data`, `--cache`,
`--log`, `--backup`, `--address`, and `--port`. The canonical health pages are
`/server/healthz` and `/api/v1/server/healthz`; `/healthz` is an optional direct
alias controlled by `healthz.root.enabled`.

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

## Development

Builds and Go toolchains run inside the `casjaysdev/go:latest` Docker image.
Do not run Go commands on the host. Docker and Make are required. The docs
site is built with the dependencies in `docs/requirements.txt` by Read the
Docs and the documentation workflow:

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
