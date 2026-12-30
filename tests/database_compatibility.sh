#!/usr/bin/env bash
# @@License : MIT
set -euo pipefail

PROJECT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)
PROJECT_TMP_DIR="${TMPDIR:-$HOME/.local/tmp}/casapps/casai"
RUN_DIR=""
NETWORK=""
DATABASE_NAME=""
TEST_NAME=""

random_suffix() {
  od -An -N4 -tx1 /dev/urandom | tr -d ' \n'
}

cleanup() {
  if [[ -n "${DATABASE_NAME}" ]]; then
    docker stop "${DATABASE_NAME}" >/dev/null 2>&1 || true
  fi
  if [[ -n "${NETWORK}" ]]; then
    docker network rm "${NETWORK}" >/dev/null 2>&1 || true
  fi
  if [[ -n "${RUN_DIR}" && -d "${RUN_DIR}" ]]; then
    rm -r -- "${RUN_DIR}"
  fi
}
trap cleanup EXIT

if ! command -v docker >/dev/null 2>&1; then
  printf '%s\n' 'Docker is required for database compatibility checks.' >&2
  exit 69
fi

mkdir -p "${PROJECT_TMP_DIR}/runs" "${PROJECT_TMP_DIR}/go/mod" "${PROJECT_TMP_DIR}/go/build"
RUN_DIR=$(mktemp -d "${PROJECT_TMP_DIR}/runs/casai-XXXXXX")
SUFFIX=$(random_suffix)
NETWORK="casai-net-${SUFFIX}"
DATABASE_NAME="casai-${SUFFIX}"
TEST_NAME="casai-$(random_suffix)"

docker network create "${NETWORK}" >/dev/null
docker run --detach --rm --name "${DATABASE_NAME}" --network "${NETWORK}" --network-alias libsql \
  -e SQLD_NODE=primary ghcr.io/tursodatabase/libsql-server:latest >/dev/null
DATABASE_IP=$(docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "${DATABASE_NAME}")
if [[ -z "${DATABASE_IP}" ]]; then
  printf '%s\n' 'Could not resolve the disposable libSQL container address.' >&2
  exit 1
fi

docker run --rm --name "${TEST_NAME}" --network "${NETWORK}" \
  -v "${PROJECT_DIR}:/app" -v "${RUN_DIR}:/run" \
  -v "${PROJECT_TMP_DIR}/go/mod:/usr/local/share/go/pkg/mod" \
  -v "${PROJECT_TMP_DIR}/go/build:/usr/local/share/go/cache" \
  -w /app -e TMPDIR=/run -e GOMODCACHE=/usr/local/share/go/pkg/mod \
  -e GOCACHE=/usr/local/share/go/cache -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
  -e "CASAI_TEST_LIBSQL_URL=http://${DATABASE_IP}:8080" casjaysdev/go:latest sh -ec '
    for attempt in $(seq 1 60); do
      if curl -sS -o /dev/null --max-time 2 "$CASAI_TEST_LIBSQL_URL"; then
        break
      fi
      if [ "$attempt" -eq 60 ]; then
        echo "disposable libSQL server did not accept connections" >&2
        exit 1
      fi
      sleep 1
    done
    go mod download
    go test ./src/server/database -run "Test(Signed64BitEpochTimestampRoundTrips|LibSQLSigned64BitEpochTimestampRoundTrips)$" -count=1
  '
