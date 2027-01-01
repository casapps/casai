#!/usr/bin/env bash
# shellcheck shell=bash
# - - - - - - - - - - - - - - - - - - - - - - - - -
##@Version           :  202612292100-git
# @@Author           :  Jason Hempstead
# @@Contact          :  git-admin@casjaysdev.pro
# @@License          :  WTFPL
# @@ReadME           :  README.md
# @@Copyright        :  Copyright: (c) 2026 Jason Hempstead, Casjays Developments
# @@Created          :  Thursday, December 24, 2026 20:31 EST
# @@File             :  verify-licenses.sh
# @@Description      :  Verify Go module license policy and attribution drift
# @@Changelog        :  Enforce source-package license policy and reviewed overrides
# @@TODO             :  None
# @@Other            :  Runs go-licenses inside casjaysdev/go:latest
# @@Resource         :  AI.md PART 1 and PART 24
# @@Terminal App     :  no
# @@sudo/root        :  no
# @@Template         :  shell/bash
# - - - - - - - - - - - - - - - - - - - - - - - - -
# shellcheck disable=SC1001,SC1003,SC2001,SC2003,SC2016,SC2031,SC2034,SC2090,SC2115,SC2120,SC2155,SC2199,SC2229,SC2317,SC2329
# - - - - - - - - - - - - - - - - - - - - - - - - -
set -eo pipefail

APPNAME="${0##*/}"
VERSION="202612292100-git"
SCRIPT_SRC_DIR="${BASH_SOURCE[0]%/*}"
PROJECT_DIR="$(cd "${SCRIPT_SRC_DIR}/.." && pwd -P)"
PROJECT_TMP_DIR="${TMPDIR:-$HOME/.local/tmp}/casapps/casai"
RUN_DIR=""
printf -v CONTAINER_SUFFIX '%04x%04x' "${RANDOM}" "${RANDOM}"

__cleanup() {
  local status=$?
  if [[ -n "${RUN_DIR}" && -d "${RUN_DIR}" ]]; then
    if ! chmod -R u+rwX -- "${RUN_DIR}" || ! rm -r -- "${RUN_DIR}"; then
      printf '%s: failed to clean license run directory\n' "${APPNAME}" >&2
      status=1
    fi
  fi
  exit "${status}"
}
trap '__cleanup' EXIT

__fail() {
  printf '%s: %s\n' "${APPNAME}" "$1" >&2
  exit 1
}

mkdir -p "${PROJECT_TMP_DIR}/runs"
RUN_DIR="$(mktemp -d "${PROJECT_TMP_DIR}/runs/casai-XXXXXX")"
mkdir -p "${RUN_DIR}/home/.config" "${RUN_DIR}/go-build" "${RUN_DIR}/go-mod"
REPORT_FILE="${RUN_DIR}/report.csv"
EXPECTED_FILE="${RUN_DIR}/expected.md"
COMMITTED_FILE="${RUN_DIR}/committed.md"
OVERRIDES_FILE="${PROJECT_DIR}/.github/license-overrides.txt"
EXCEPTIONS_FILE="${PROJECT_DIR}/.github/license-exceptions.txt"

declare -A override_licenses=()
declare -A override_urls=()
declare -A approved_modules=()
ignore_args=()
if [[ -f "${OVERRIDES_FILE}" ]]; then
  while read -r module license reviewer_note; do
    [[ -z "${module:-}" || "${module}" == \#* ]] && continue
    [[ -n "${license:-}" && -n "${reviewer_note:-}" ]] || __fail "invalid license override for ${module}"
    [[ -z "${override_licenses[${module}]+set}" ]] || __fail "duplicate license override for ${module}"
    override_licenses["${module}"]="${license}"
    if [[ "${reviewer_note}" =~ (https?://[^[:space:]]+) ]]; then
      override_urls["${module}"]="${BASH_REMATCH[1]}"
    fi
    ignore_args+=(--ignore "${module}")
  done <"${OVERRIDES_FILE}"
fi
if [[ -f "${EXCEPTIONS_FILE}" ]]; then
  while read -r module remainder; do
    [[ -z "${module:-}" || "${module}" == \#* ]] && continue
    [[ -z "${remainder:-}" ]] || __fail "license exception must contain only one module path: ${module}"
    approved_modules["${module}"]=1
  done <"${EXCEPTIONS_FILE}"
fi

if ! docker run --rm --name "casai-${CONTAINER_SUFFIX}" \
  --user "$(id -u):$(id -g)" \
  -v "${PROJECT_DIR}:/app:ro" -v "${RUN_DIR}:/license-run" -w /app \
  -e HOME=/license-run/home -e XDG_CONFIG_HOME=/license-run/home/.config \
  -e GOCACHE=/license-run/go-build -e GOMODCACHE=/license-run/go-mod \
  -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
  --entrypoint sh \
  casjaysdev/go:latest \
  -c '
    command -v go-licenses >/dev/null 2>&1 || {
      printf "%s\n" "go-licenses not found — use casjaysdev/go:latest" >&2
      exit 69
    }
    go-licenses csv "$@" > /license-run/report.csv &&
      go-licenses save "$@" --save_path=/license-run/third_party_licenses
  ' \
  verify-licenses ./src/... "${ignore_args[@]}"; then
  __fail 'go-licenses scan or save failed'
fi

for module in "${!override_licenses[@]}"; do
  printf '%s,%s,%s\n' "${module}" "${override_urls[${module}]:-reviewed upstream license}" "${override_licenses[${module}]}" >>"${REPORT_FILE}"
done
LC_ALL=C sort "${REPORT_FILE}" -o "${REPORT_FILE}"

while IFS=, read -r module license_url license; do
  [[ "${module}" == github.com/casapps/casai || "${module}" == github.com/casapps/casai/* ]] && continue
  if [[ -n "${override_licenses[${module}]+set}" ]]; then
    license="${override_licenses[${module}]}"
    license_url="reviewed upstream license"
  fi
  case "${license}" in
    MIT | BSD-2-Clause | BSD-3-Clause | Apache-2.0 | ISC | MPL-2.0 | Zlib | BSL-1.0)
      ;;
    Unicode-DFS-2016 | Unicode-3.0 | CC0-1.0 | Unlicense | LGPL-2.1-* | LGPL-3.0-*)
      ;;
    GPL-2.0-or-later | GPL-3.0-*)
      ;;
    AGPL-3.0-* | GPL-2.0)
      [[ -n "${approved_modules[${module}]+set}" ]] || __fail "license exception required for ${license} module ${module}"
      ;;
    *)
      __fail "disallowed or unidentified license ${license} for ${module}"
      ;;
  esac
done <"${REPORT_FILE}"

while IFS=, read -r module license_url license; do
  [[ "${module}" == github.com/casapps/casai || "${module}" == github.com/casapps/casai/* ]] && continue
  if [[ -n "${override_licenses[${module}]+set}" ]]; then
    license="${override_licenses[${module}]}"
    license_url="${override_urls[${module}]:-}"
  fi
  if [[ "${license_url}" == http://* || "${license_url}" == https://* ]]; then
    printf '| `%s` | %s | [Upstream notice](%s) |\n' "${module}" "${license}" "${license_url}" >>"${RUN_DIR}/third-party-rows.md"
  else
    printf '| `%s` | %s | %s |\n' "${module}" "${license}" "${license_url}" >>"${RUN_DIR}/third-party-rows.md"
  fi
done <"${REPORT_FILE}"

{
  printf '%s\n' '<!-- GENERATED: third-party module attributions -->'
  printf '%s\n' '<!-- Generated by go-licenses from go.sum — do not edit by hand -->'
  printf '%s\n' '## 3. Attributions' '' '| Dependency | License | Upstream notice |' '|---|---|---|'
  cat "${RUN_DIR}/third-party-rows.md"
  printf '%s\n' '<!-- END GENERATED: third-party module attributions -->'
} >"${EXPECTED_FILE}"

sed -n '/^<!-- GENERATED: third-party module attributions -->$/,/^<!-- END GENERATED: third-party module attributions -->$/p' \
  "${PROJECT_DIR}/LICENSE.md" >"${COMMITTED_FILE}"
if [[ ! -s "${COMMITTED_FILE}" ]]; then
  __fail 'LICENSE.md has no generated attribution region'
fi
diff -u "${COMMITTED_FILE}" "${EXPECTED_FILE}" || __fail 'LICENSE.md attribution region is out of date'
printf 'License policy and attribution check passed.\n'

# ex: ts=2 sw=2 et filetype=sh
