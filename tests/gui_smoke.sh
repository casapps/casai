#!/usr/bin/env bash
# @@License : MIT
# shellcheck source=tests/lib.sh
set -eo pipefail

source "$(dirname -- "${BASH_SOURCE[0]}")/lib.sh"
__test_require_docker
backend=${1:-auto}
if [[ ${backend} == auto ]]; then
  if [[ -n ${WAYLAND_DISPLAY:-} && -n ${XDG_RUNTIME_DIR:-} ]]; then
    backend=wayland
  elif [[ -n ${DISPLAY:-} && -n ${XAUTHORITY:-} ]]; then
    backend=x11
  else
    __test_fail 'no usable X11 or Wayland session is exposed'
    exit 69
  fi
fi
if [[ ${backend} != x11 && ${backend} != wayland ]]; then
  __test_fail 'usage: gui_smoke.sh [x11|wayland|auto]'
  exit 2
fi

__test_init
trap __test_cleanup EXIT INT TERM
gui_binary="${__project_tmp_dir}/go/bin/${__project_name}-gui-linux-amd64"
name=$(__test_name)
__owned_containers+=("${name}")
timeout "${DOCKER_TIMEOUT:-3600}" docker run --rm --no-healthcheck --name "${name}" \
  --memory="${DOCKER_MEM:-8g}" --cpus="${DOCKER_CPUS:-2}" \
  -v "${__project_dir}:/work:ro" -v "${__project_tmp_dir}/go/bin:/go/bin" \
  -v "${__project_tmp_dir}/go/mod:/go/pkg/mod" \
  -v "${__project_tmp_dir}/go/build:/go/cache" -w /work \
  -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false -e GOMODCACHE=/go/pkg/mod -e GOCACHE=/go/cache \
  -e BUILD_OUTPUT="/go/bin/${__project_name}-gui-linux-amd64" casjaysdev/go:latest \
  sh -c "go build -buildvcs=false -tags gui -o \"\$BUILD_OUTPUT\" ./src"

runtime_name=$(__test_name)
__owned_containers+=("${runtime_name}")
if [[ ${backend} == x11 ]]; then
  command -v xhost >/dev/null 2>&1 || {
    __test_fail 'xhost is required for scoped X11 access'
    exit 69
  }
  [[ -r ${XAUTHORITY} ]] || {
    __test_fail 'XAUTHORITY must identify a readable X11 cookie file'
    exit 69
  }
  [[ -S /tmp/.X11-unix/X0 || -d /tmp/.X11-unix ]] || {
    __test_fail 'X11 socket directory is unavailable'
    exit 69
  }
  __revoke_x11() { xhost "-SI:localuser:$(id -un)" >/dev/null 2>&1 || true; }
  trap '__revoke_x11; __test_cleanup' EXIT INT TERM
  xhost "+SI:localuser:$(id -un)" >/dev/null
  # shellcheck disable=SC2016 # The container command uses container environment variables.
  timeout "${GUI_SMOKE_TIMEOUT:-300}" docker run --rm --no-healthcheck --name "${runtime_name}" \
    --memory="${DOCKER_MEM:-8g}" --cpus="${DOCKER_CPUS:-2}" \
    -e HOST_UID="$(id -u)" -e HOST_GID="$(id -g)" \
    -e DISPLAY="${DISPLAY}" -e XAUTHORITY=/run/xauth -v /tmp/.X11-unix:/tmp/.X11-unix:ro \
    -v "${XAUTHORITY}:/run/xauth:ro" -v "${gui_binary}:/usr/local/bin/casai:ro" \
    alpine:latest sh -ec 'apk add --no-cache libstdc++ mesa-gl su-exec >/dev/null; if su-exec "$HOST_UID:$HOST_GID" timeout 15s /usr/local/bin/casai; then echo "GUI exited before the smoke interval" >&2; exit 1; else result=$?; [ "$result" -eq 124 ]; fi'
else
  [[ -n ${WAYLAND_DISPLAY:-} && -n ${XDG_RUNTIME_DIR:-} ]] || {
    __test_fail 'WAYLAND_DISPLAY and XDG_RUNTIME_DIR are required'
    exit 69
  }
  wayland_socket="${XDG_RUNTIME_DIR}/${WAYLAND_DISPLAY}"
  [[ -S ${wayland_socket} ]] || {
    __test_fail 'Wayland socket is unavailable'
    exit 69
  }
  # shellcheck disable=SC2016 # The container command uses container environment variables.
  timeout "${GUI_SMOKE_TIMEOUT:-300}" docker run --rm --no-healthcheck --name "${runtime_name}" \
    --memory="${DOCKER_MEM:-8g}" --cpus="${DOCKER_CPUS:-2}" \
    -e HOST_UID="$(id -u)" -e HOST_GID="$(id -g)" \
    --tmpfs /tmp:rw,mode=1777 \
    -e WAYLAND_DISPLAY="${WAYLAND_DISPLAY}" -e XDG_RUNTIME_DIR=/tmp \
    -e GDK_BACKEND=wayland -e QT_QPA_PLATFORM=wayland \
    -v "${wayland_socket}:/tmp/${WAYLAND_DISPLAY}:rw" \
    -v "${gui_binary}:/usr/local/bin/casai:ro" alpine:latest \
    sh -ec 'apk add --no-cache libstdc++ mesa-gl wayland-libs-client su-exec >/dev/null; if su-exec "$HOST_UID:$HOST_GID" timeout 15s /usr/local/bin/casai; then echo "GUI exited before the smoke interval" >&2; exit 1; else result=$?; [ "$result" -eq 124 ]; fi'
fi
