# Installation

## Docker (Recommended)

### Existing installations

This release enables a destructive reset at specification cutoff
`202701010229`. If an installation's recorded specification version is older,
the server resets its application database and application-owned config, data,
cache, log, and backup contents before starting. Database connection settings,
TLS files, Tor and I2P directories, and the audit log are retained. The server
then starts as a fresh installation; the operator must configure it again.
There are no migrations or automatic backups for this reset. Review
[configuration](configuration.md) and make any needed independent backups
before upgrading.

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
repository's Compose definition. It binds to `172.17.0.1:64580` by default;
set `CASAI_PORT` to change the host port. See
[Docker](https://github.com/casapps/casai/blob/main/docker/README.md) for
build and health-check commands.

## Binary

Download the `casai` application for the target operating system and
architecture from
[GitHub Releases](https://github.com/casapps/casai/releases). Each target has one static artifact with server and native CLI/TUI modes for
Linux, macOS, Windows, and FreeBSD on amd64 and arm64. Linux, macOS, and
Windows binaries include the GUI; FreeBSD automatically falls back to TUI or
CLI.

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
System service installation creates or verifies the restricted service account
before starting the manager, so OpenRC can prepare its owned runtime and log
directories on the first install.
The same `--service` commands detect and manage OpenRC, SysVinit, runit, and
s6 on Linux; rc.d on BSD; launchd on macOS; and the Windows Service Control
Manager. For unprivileged installs, systemd user units, macOS LaunchAgents,
and Windows Task Scheduler are used where available. Run
`casai --service --help` to see the operations supported by the detected
manager.

## Configuration

See [Configuration](configuration.md) for all options and paths.

## Build from source

Builds and Go toolchains run inside `casjaysdev/go:latest` through Make. Docker
and Make are required. See the [development guide](development.md).

## Provider setup

Before a native interactive session or `casai ask`, set `provider.model` in
the user's `cli.yml` and set `CASAI_PROVIDER_API_KEY` in the environment when
the provider requires a key. See [configuration](configuration.md).
