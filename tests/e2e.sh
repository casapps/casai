#!/usr/bin/env bash
# @@License : MIT
# shellcheck source=tests/lib.sh
set -eo pipefail

source "$(dirname -- "${BASH_SOURCE[0]}")/lib.sh"
__test_require_docker
__test_init
trap __test_cleanup EXIT INT TERM

network=$(__test_name)
browser=$(__test_name "${__project_name}-browser")
runner=$(__test_name)
module_fetch=$(__test_name)
__owned_networks+=("${network}")
__owned_containers+=("${browser}" "${runner}" "${module_fetch}")

timeout "${DOCKER_TIMEOUT:-3600}" docker run --rm --no-healthcheck --name "${module_fetch}" \
  --memory="${DOCKER_MEM:-8g}" --cpus="${DOCKER_CPUS:-2}" \
  -v "${__project_dir}:/work:ro" -v "${__project_tmp_dir}/go/mod:/go/pkg/mod" \
  -v "${__project_tmp_dir}/go/build:/go/cache" -w /work \
  -e GOMODCACHE=/go/pkg/mod -e GOCACHE=/go/cache -e CGO_ENABLED=0 \
  -e GOFLAGS=-buildvcs=false casjaysdev/go:latest go mod download

timeout "${DOCKER_TIMEOUT:-3600}" docker network create --internal "${network}" >/dev/null
timeout "${DOCKER_TIMEOUT:-3600}" docker run -d --rm --no-healthcheck --name "${browser}" --network "${network}" \
  --memory="${BROWSER_MEM:-2g}" --cpus="${BROWSER_CPUS:-1}" --shm-size=512m \
  chromedp/headless-shell:latest --ignore-certificate-errors >/dev/null
browser_ip=$(timeout "${DOCKER_TIMEOUT:-3600}" docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "${browser}")
if [[ -z "${browser_ip}" ]]; then
  printf 'ERROR: browser container has no address on the E2E network\n' >&2
  exit 1
fi

timeout "${DOCKER_TIMEOUT:-3600}" docker run -d --rm --no-healthcheck --name "${runner}" --network "${network}" \
  --network-alias casai-e2e --memory="${DOCKER_MEM:-8g}" --cpus="${DOCKER_CPUS:-2}" \
  -v "${__project_dir}:/work:ro" -v "${__project_tmp_dir}/go/mod:/go/pkg/mod" \
  -v "${__project_tmp_dir}/go/build:/go/cache" -v "${__run_dir}:/run/casai" \
  -w /work -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
  -e GOMODCACHE=/go/pkg/mod -e GOCACHE=/go/cache casjaysdev/go:latest \
  sh -c 'trap "exit 0" INT TERM; while :; do sleep 1; done' >/dev/null
runner_ip=$(timeout "${DOCKER_TIMEOUT:-3600}" docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "${runner}")
if [[ -z "${runner_ip}" ]]; then
  printf 'ERROR: test runner container has no address on the E2E network\n' >&2
  exit 1
fi
# shellcheck disable=SC2016
timeout "${DOCKER_TIMEOUT:-3600}" docker exec \
  -e CHROME_WS_URL="http://${browser_ip}:9222" -e E2E_SERVER_ADDR=127.0.0.1:64525 \
  -e E2E_BASE_URL=http://127.0.0.1:64525 -e E2E_WEB_BASE_URL="https://${runner_ip}:64526" \
  -e E2E_ARTIFACT_DIR=/run/casai -e E2E_TEST_FILTER="${E2E_TEST_FILTER:-.}" "${runner}" \
  sh -ec 'mkdir -p /run/casai/go-tmp /run/casai/tmp; export GOTMPDIR=/run/casai/go-tmp TMPDIR=/run/casai/tmp; go build -buildvcs=false -gcflags "all=-N -l" -o /run/casai/casai ./src; E2E_CASAI_BINARY=/run/casai/casai go test -tags=e2e -run "$E2E_TEST_FILTER" -v ./tests/e2e/...'
