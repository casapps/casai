# Development guide

## Prerequisites

- Git
- Make
- Docker

The Go toolchain, package manager, tests, and dependency-aware linters run
inside the `casjaysdev/go:latest` Docker image. Do not run Go commands on the
host.

## Build

```bash
make build
```

Build products and Go caches are written below the project-scoped temporary
directory outside the checkout. `make release` creates production artifacts;
it does not publish them.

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

## Project layout

Shared application behavior lives under `src/app`, configuration under
`src/config`, the server frontend and API under `src/server`, and native
surfaces under `src/ui`. Tests for integration behavior live in `tests/`.
