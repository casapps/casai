# Development guide

## Prerequisites

- Git
- Make
- Docker

The Go toolchain, package manager, tests, and dependency-aware linters run
inside the `casjaysdev/go:latest` Docker image. Do not run Go commands on the
host.

The current stable Go version is declared in `go.mod`. Build and CI use the
floating `casjaysdev/go:latest` image, with no separate toolchain version pin.

## Build

```bash
make build
```

Build products and Go caches are written below the project-scoped temporary
directory outside the checkout. `make build` writes the local `casai` binary and the eight platform binaries
under `$PROJECT_TMP_DIR/go/bin/`. Each artifact contains the supported native
surfaces and server; Linux, macOS, and Windows include the GUI, while FreeBSD
falls back to TUI or CLI. Windows artifacts end in `.exe`. `make release`
writes the stripped platform binaries, a source archive, an SBOM, `version.txt`,
and aggregate SHA-256 and SHA-512 manifests under
`$PROJECT_TMP_DIR/go/release/`. It does not publish them.

## Verification

```bash
make test
./tests/incus.sh
./tests/e2e.sh
```

`make test` runs the project test and quality gates in Docker. The Incus tier
tests server behavior under a full operating system. The browser tier runs the
web test suite in Chromium. GUI smoke checks require the matching host display
socket and are run with `./tests/gui_smoke.sh x11` and
`./tests/gui_smoke.sh wayland`.

Run `./tests/database_compatibility.sh` after database driver, schema, or
timestamp mapping changes and during the quarterly compatibility schedule. It
starts disposable local SQLite and libSQL test databases and is intentionally
separate from `make test`.

## Frontend asset cache

Templates use the shared `asset()` helper to add the build stamp to local
static URLs. The server gives matching stamped assets an immutable one-year
cache policy and serves bare or stale URLs with `no-cache` and a build-stamp
ETag. Successful top-level HTML navigations set the `casai_build` cookie; a
stale value triggers `Clear-Site-Data: "cache", "storage"` once while the
response refreshes the cookie. Fetches, frames, prefetches, redirects, errors,
and `HEAD` requests do not trigger the purge.

## Project layout

Shared application behavior lives under `src/app`, configuration under
`src/config`, the server frontend and API under `src/server`, and native
surfaces under `src/ui`. Tests for integration behavior live in `tests/`.
