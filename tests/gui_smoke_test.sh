#!/usr/bin/env bash
# @@License : MIT
# shellcheck source=tests/lib.sh
set -eo pipefail

source "$(dirname -- "${BASH_SOURCE[0]}")/lib.sh"
__test_require_docker
__test_init

gui_binary="${__project_tmp_dir}/go/bin/${__project_name}-gui-linux-amd64"
__test_build_binary "${gui_binary}" ./src gui release
image="${__project_name}-gui-smoke-$(__test_name | cut -d- -f2)"
image_built=0
__cleanup_gui_image() {
  if [[ ${image_built} == 1 ]]; then
    if ! timeout 30 docker image rm "${image}" >/dev/null; then
      printf 'ERROR: could not remove GUI smoke image %s\n' "${image}" >&2
      return 1
    fi
  fi
}
__gui_test_cleanup() {
  local result=$?
  trap - EXIT INT TERM
  __cleanup_gui_image || result=1
  __test_cleanup || result=1
  exit "${result}"
}
trap __gui_test_cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

timeout "${DOCKER_TIMEOUT:-3600}" docker build -f "${__test_dir}/gui-smoke.Dockerfile" -t "${image}" "${__test_dir}"
image_built=1
runtime_name=$(__test_name)
__owned_containers+=("${runtime_name}")
timeout "${GUI_SMOKE_TIMEOUT:-300}" docker run --rm --no-healthcheck --name "${runtime_name}" \
  --memory="${DOCKER_MEM:-8g}" --cpus="${DOCKER_CPUS:-2}" \
  -e HOST_UID="$(id -u)" -e HOST_GID="$(id -g)" \
  -v "${gui_binary}:/usr/local/bin/casai:ro" \
  -v "${__test_dir}/gui_smoke_container.sh:/run/gui_smoke_container.sh:ro" "${image}" \
  'exec /bin/sh /run/gui_smoke_container.sh'
