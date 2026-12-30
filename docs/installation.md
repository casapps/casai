# Installation

## Docker (Recommended)

The published image listens on container port `80`. This command publishes it
on loopback only and keeps configuration and data in named volumes:

```bash
docker run -d \
  --name casai \
  -p 127.0.0.1:64580:80 \
  -v casai-config:/config \
  -v casai-data:/data \
  ghcr.io/casapps/casai:latest
```

Use `docker compose -f docker/docker-compose.yml up -d casai` to run the
repository's Compose definition. Set `CASAI_BIND_ADDRESS` and `CASAI_PORT` to
change its published host endpoint. See [Docker](https://github.com/casapps/casai/blob/main/docker/README.md) for
build and health-check commands.

## Binary

Download the `casai` application for the target operating system and
architecture from
[GitHub Releases](https://github.com/casapps/casai/releases). Static server
and native CLI/TUI modes are included in artifacts for Linux, macOS, Windows,
and FreeBSD on amd64 and arm64. Optional `casai-gui` artifacts are built for
Linux, macOS, and Windows and include the server.

Run `casai --help` for application help. To start the server explicitly, run
`casai --server user`. System service mode is selected with
`casai --server system` and requires elevated privileges.

## Systemd Service

Install the system service from the downloaded server binary, then start and
enable it:

```bash
sudo ./casai --server system --service --install
sudo systemctl start casai
sudo systemctl enable casai
```

These commands install and control the service on the target Linux machine.

## Configuration

See [Configuration](configuration.md) for all options and paths.

## Build from source

Builds and Go toolchains run inside `casjaysdev/go:latest` through Make. Docker
and Make are required. See the [development guide](development.md).

## Provider setup

Before a native interactive session or `casai ask`, set `provider.model` in
the user's `cli.yml` and set `CASAI_PROVIDER_API_KEY` in the environment when
the provider requires a key. See [configuration](configuration.md).
