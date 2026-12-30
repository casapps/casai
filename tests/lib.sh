#!/usr/bin/env bash
# @@License : MIT

__test_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
__project_dir=$(cd -- "${__test_dir}/.." && pwd)
__project_name=$(basename -- "${__project_dir}")
__project_org=$(basename -- "$(dirname -- "${__project_dir}")")
__internal_name=${INTERNAL_NAME:-${__project_name}}
__project_tmp_root=${TMPDIR:-${HOME}/.local/tmp}
__project_tmp_dir=${PROJECT_TMP_DIR:-${__project_tmp_root}/${__project_org}/${__internal_name}}
__run_dir=
__owned_containers=()
__owned_networks=()

__test_init() {
  mkdir -p "${__project_tmp_dir}/runs" "${__project_tmp_dir}/go/mod" "${__project_tmp_dir}/go/build" "${__project_tmp_dir}/go/bin"
  __run_dir=$(mktemp -d "${__project_tmp_dir}/runs/${__internal_name}-XXXXXX")
}

__test_name() {
  local prefix=${1:-${__project_name}}
  local suffix
  suffix=$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
  printf '%s-%s' "${prefix}" "${suffix}"
}

__test_cleanup() {
  local name listed cleanup_failed=0
  for name in "${__owned_containers[@]}"; do
    if ! listed=$(timeout 10 docker ps -a --filter "name=^${name}$" --format '{{.Names}}'); then
      printf 'ERROR: could not inspect owned container %s during cleanup\n' "${name}" >&2
      cleanup_failed=1
      continue
    fi
    if ! printf '%s\n' "${listed}" | grep -Fx -- "${name}" >/dev/null; then
      continue
    fi
    if ! listed=$(timeout 10 docker ps --filter "name=^${name}$" --format '{{.Names}}'); then
      printf 'ERROR: could not inspect running state of owned container %s\n' "${name}" >&2
      cleanup_failed=1
    elif printf '%s\n' "${listed}" | grep -Fx -- "${name}" >/dev/null; then
      if ! timeout 30 docker stop --time 10 "${name}" >/dev/null 2>&1; then
        printf 'ERROR: could not stop owned container %s\n' "${name}" >&2
        cleanup_failed=1
      fi
    fi
    if ! timeout 30 docker rm -v "${name}" >/dev/null 2>&1; then
      if ! listed=$(timeout 10 docker ps -a --filter "name=^${name}$" --format '{{.Names}}'); then
        printf 'ERROR: could not verify removal of owned container %s\n' "${name}" >&2
        cleanup_failed=1
      elif printf '%s\n' "${listed}" | grep -Fx -- "${name}" >/dev/null; then
        printf 'ERROR: could not remove owned container %s\n' "${name}" >&2
        cleanup_failed=1
      fi
    fi
  done
  for name in "${__owned_networks[@]}"; do
    if ! listed=$(timeout 10 docker network ls --filter "name=^${name}$" --format '{{.Name}}'); then
      printf 'ERROR: could not inspect owned network %s during cleanup\n' "${name}" >&2
      cleanup_failed=1
      continue
    fi
    if ! printf '%s\n' "${listed}" | grep -Fx -- "${name}" >/dev/null; then
      continue
    fi
    if ! timeout 30 docker network rm "${name}" >/dev/null 2>&1; then
      printf 'ERROR: could not remove owned network %s\n' "${name}" >&2
      cleanup_failed=1
    fi
  done
  if [[ -n ${__run_dir} && -d ${__run_dir} ]]; then
    if ! rm -r -- "${__run_dir}"; then
      printf 'ERROR: could not remove test run directory %s\n' "${__run_dir}" >&2
      cleanup_failed=1
    fi
  fi
  return "${cleanup_failed}"
}

__test_require_docker() {
  if ! command -v docker >/dev/null 2>&1 || ! timeout 10 docker info >/dev/null 2>&1; then
    printf '%s\n' 'ERROR: Docker is unavailable or not running' >&2
    exit 69
  fi
}

__test_build_binary() {
  local output package tags build_mode name
  output=$1
  package=${2:-./src}
  tags=${3:-}
  build_mode=${4:-debug}
  output=${output##*/}
  name=$(__test_name)
  __owned_containers+=("${name}")
  # The command string is evaluated by the container shell, which owns these variables.
  # shellcheck disable=SC2016
  timeout "${DOCKER_TIMEOUT:-3600}" docker run --rm --no-healthcheck --name "${name}" \
    --memory="${DOCKER_MEM:-8g}" --cpus="${DOCKER_CPUS:-2}" --cpu-shares="${DOCKER_CPU_SHARES:-256}" \
    -v "${__project_dir}:/work:ro" \
    -v "${__project_tmp_dir}/go/bin:/go/bin" \
    -v "${__project_tmp_dir}/go/mod:/go/pkg/mod" \
    -v "${__project_tmp_dir}/go/build:/go/cache" \
    -w /work -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
    -e GOMODCACHE=/go/pkg/mod -e GOCACHE=/go/cache \
    -e BUILD_OUTPUT="/go/bin/${output}" -e BUILD_PACKAGE="${package}" -e BUILD_TAGS="${tags}" -e BUILD_MODE="${build_mode}" casjaysdev/go:latest \
    sh -c 'set --; if [ -n "$BUILD_TAGS" ]; then set -- -tags "$BUILD_TAGS"; fi; if [ "$BUILD_MODE" = debug ]; then set -- "$@" -gcflags "all=-N -l"; fi; go build -buildvcs=false "$@" -o "$BUILD_OUTPUT" "$BUILD_PACKAGE"'
}

__test_fail() {
  printf 'ERROR: %s\n' "$*" >&2
}
