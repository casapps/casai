#!/usr/bin/env bash
# @@License : MIT
# shellcheck source=tests/lib.sh
set -eo pipefail

source "$(dirname -- "${BASH_SOURCE[0]}")/lib.sh"
__test_require_docker
__test_init
trap __test_cleanup EXIT INT TERM

binary="${__project_tmp_dir}/go/bin/casai"
suite="${__run_dir}/guest-suite.sh"
cp "${__test_dir}/guest-suite.sh" "${suite}"
__test_build_binary "${binary}"

test_container=$(__test_name)
__owned_containers+=("${test_container}")
timeout "${DOCKER_TIMEOUT:-3600}" docker run --rm --no-healthcheck --name "${test_container}" \
  --memory="${DOCKER_MEM:-8g}" --cpus="${DOCKER_CPUS:-2}" --cpu-shares="${DOCKER_CPU_SHARES:-256}" \
  -v "${__project_tmp_dir}/go/bin:/app:ro" -v "${__run_dir}:/run/casai" \
  alpine:latest sh -ec '
    apk add --no-cache curl bash file jq tzdata ca-certificates >/dev/null
    chmod 0755 /run/casai/guest-suite.sh
    CASAI_BINARY=/app/casai CASAI_RUN_DIR=/run/casai /run/casai/guest-suite.sh
  '
