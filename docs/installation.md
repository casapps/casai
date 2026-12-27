# Installation

## Release binaries

Download the binary for the target operating system and architecture from
[GitHub Releases](https://github.com/casapps/casai/releases). Static binaries
are built for Linux, macOS, Windows, and FreeBSD on amd64 and arm64. Optional
GUI artifacts are built for Linux, macOS, and Windows.

Run `casai --help` for native CLI help. To start the server, run
`casai --server user`. System service mode is selected with
`casai --server system` and requires elevated privileges.

## Docker

The repository contains production and development Dockerfiles and compose
files in `docker/`. For local use, build the image with the repository's
`make docker` target, then run the generated image with a persistent `/config`
and `/data` volume. The server listens on the configured address and port;
publish that port only when remote access is intended.

## Build from source

Builds and Go toolchains run inside `casjaysdev/go:latest` through Make. Docker
and Make are required. See the [development guide](development.md).

## Provider setup

Before a native interactive session or `casai ask`, set `provider.model` in
the user's `cli.yml` and set `CASAI_PROVIDER_API_KEY` in the environment when
the provider requires a key. See [configuration](configuration.md).
