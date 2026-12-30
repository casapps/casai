# Docker

casai provides one application binary with native CLI/TUI and server modes.
The production image runs the server mode. Docker is used to
build, test, and run the server. The compose service binds to loopback on host
port `64580` by default and forwards it to container port `80`; set
`CASAI_BIND_ADDRESS` and `CASAI_PORT` to change the published host endpoint.
Configuration and data use named Docker volumes.

## Build

    make build      # debug build, host-arch, via casjaysdev/go:latest
    make release     # all platforms in PART 5's binary matrix
    make docker      # multi-arch runtime image via docker buildx

## Test

    make test        # go test ./... with coverage gate, inside Docker

## Run

    docker compose -f docker/docker-compose.yml up -d casai
    curl -q -LSsf http://127.0.0.1:64580/api/v1/server/healthz

## GUI smoke test (X11 / Wayland)

    ./tests/gui_smoke.sh x11
    ./tests/gui_smoke.sh wayland

Both backends must be exercised per AI.md PART 0 → "X11 AND Wayland Are
Both Required".

## Images

| File | Tag | Purpose |
|------|-----|---------|
| `Dockerfile` | `:latest`, `:VERSION` | production release binary |
| `Dockerfile.dev` | `:devel` | debug build, `MODE=devel` |

Toolchain image for all builds: `casjaysdev/go:latest` (AI.md PART 5 →
"Toolchain Image").
