# Docker

casai provides one application binary with native CLI/TUI/GUI and server modes.
The production image runs the server mode. Docker is used to
build, test, and run the server. The production compose service binds to host
gateway `172.17.0.1` on port `64580` by default and forwards it to container
port `80`; set `CASAI_PORT` to change the host port. The development compose
service publishes port `64580` on all host interfaces and uses the same fixed
project, network, and container names, so Docker rejects a development launch
while the production service is present. Configuration and data use relative
bind mounts under `./volumes/` beside the compose file.

## Build

    make build       # debug binaries for all platforms
    make release     # release binaries, source archive, SBOM and checksums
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
| `Dockerfile.dev` | `:devel` | development build, `MODE=development` |

Toolchain image for all builds: `casjaysdev/go:latest` (AI.md PART 6 →
"Toolchain Image").
