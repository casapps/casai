#!/usr/bin/env bash
# @@License : MIT
# shellcheck source=tests/lib.sh
set -eo pipefail

source "$(dirname -- "${BASH_SOURCE[0]}")/lib.sh"

mode=${1:-all}
case ${mode} in
  systemd) modes=(systemd) ;;
  openrc) modes=(openrc) ;;
  all) modes=(systemd openrc) ;;
  *)
    printf '%s\n' 'Usage: incus.sh [systemd|openrc|all]' >&2
    exit 2
    ;;
esac
if ! command -v incus >/dev/null 2>&1 || ! timeout "${INCUS_OP_TIMEOUT:-60}" incus info >/dev/null 2>&1; then
  printf '%s\n' 'ERROR: Incus is unavailable or not initialized' >&2
  exit 69
fi
__test_require_docker

__test_init
trap __test_cleanup EXIT INT TERM
binary="${__project_tmp_dir}/go/bin/casai"
suite="${__run_dir}/guest-suite.sh"
cp "${__test_dir}/guest-suite.sh" "${suite}"
__test_build_binary "${binary}"

incus_names=()
cleanup_incus() {
  local name listed remaining failed=0
  for name in "${incus_names[@]}"; do
    if ! listed=$(timeout "${INCUS_OP_TIMEOUT:-60}" incus list "^${name}$" --format csv -c n 2>/dev/null); then
      printf 'ERROR: could not inspect owned Incus instance %s during cleanup\n' "${name}" >&2
      failed=1
      continue
    fi
    if printf '%s\n' "${listed}" | grep -Fx -- "${name}" >/dev/null; then
      if ! timeout "${INCUS_OP_TIMEOUT:-60}" incus delete --force "${name}" >/dev/null; then
        printf 'ERROR: could not delete owned Incus instance %s\n' "${name}" >&2
        failed=1
      fi
    fi
    if ! remaining=$(timeout "${INCUS_OP_TIMEOUT:-60}" incus list "^${name}$" --format csv -c n 2>/dev/null); then
      printf 'ERROR: could not verify cleanup of Incus instance %s\n' "${name}" >&2
      failed=1
    elif printf '%s\n' "${remaining}" | grep -Fx -- "${name}" >/dev/null; then
      printf 'ERROR: owned Incus instance remains after cleanup: %s\n' "${name}" >&2
      failed=1
    fi
  done
  __test_cleanup || failed=1
  return "${failed}"
}
trap cleanup_incus EXIT INT TERM

iexec() {
  local seconds=$1 name=$2
  shift 2
  local status
  if timeout "${seconds}" incus exec "${name}" -- "$@"; then
    return 0
  else
    status=$?
    printf 'ERROR: Incus command failed in %s (exit %s):' "${name}" "${status}" >&2
    printf ' %q' "$@" >&2
    printf '\n' >&2
    return "${status}"
  fi
}

wait_boot() {
  local name=$1 init=$2 attempt state
  for ((attempt = 0; attempt < ${INCUS_BOOT_WAIT:-180}; attempt++)); do
    if iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" true >/dev/null 2>&1; then break; fi
    sleep 1
  done
  ((attempt < ${INCUS_BOOT_WAIT:-180})) || {
    printf 'ERROR: Incus guest %s did not boot\n' "${name}" >&2
    return 1
  }
  if [[ ${init} == systemd ]]; then
    for ((attempt = 0; attempt < 60; attempt++)); do
      state=$(iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl is-system-running 2>/dev/null || true)
      [[ -n ${state} && ${state} != starting ]] && break
      sleep 1
    done
    [[ -n ${state} && ${state} != starting ]] || {
      printf 'ERROR: systemd did not become ready in %s\n' "${name}" >&2
      return 1
    }
  else
    iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" test -d /run/openrc || return 1
  fi
  local network_ready=false
  for ((attempt = 0; attempt < 60; attempt++)); do
    if iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" sh -c 'ip route | grep "^default" >/dev/null' 2>/dev/null; then
      network_ready=true
      break
    fi
    sleep 1
  done
  [[ ${network_ready} == true ]] || {
    printf 'ERROR: default network route did not become ready in %s\n' "${name}" >&2
    return 1
  }
}

wait_systemd_active() {
  local name=$1 attempt
  for ((attempt = 0; attempt < 60; attempt++)); do
    if iexec 5 "${name}" systemctl is-active --quiet casai; then return 0; fi
    if iexec 5 "${name}" systemctl is-failed --quiet casai; then
      iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl status --no-pager casai || true
      return 1
    fi
    sleep 1
  done
  printf 'ERROR: systemd service did not become active in %s\n' "${name}" >&2
  iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl status --no-pager casai || true
  return 1
}

wait_openrc_active() {
  local name=$1 attempt
  for ((attempt = 0; attempt < 60; attempt++)); do
    if iexec 5 "${name}" rc-service casai status >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  printf 'ERROR: OpenRC service did not become active in %s\n' "${name}" >&2
  iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" rc-status -a || true
  iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" rc-service casai start || true
  iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" rc-service casai status || true
  iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" sh -c 'tail -n 80 /var/log/casapps/casai/server.log /var/log/casapps/casai/error.log 2>/dev/null | grep -Ei "ERROR|WARN|panic|failed|permission|denied|unavailable|bind|address" | sed -E "s/((token|secret|password|credential)[^[:space:]:=]*[=:][[:space:]]*)[^[:space:],}]+/\\1xxxxx/Ig; s/(adm|sys|own)_[[:alnum:]_-]{20,}/xxxxx/g"' || true
  return 1
}

report_health_diagnostics() {
  local name=$1 init=$2
  printf 'Health diagnostics for %s (%s):\n' "${name}" "${init}" >&2
  if [[ ${init} == systemd ]]; then
    iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl show -p ActiveState -p SubState -p MainPID -p ExecMainCode -p ExecMainStatus casai || true
    iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" sh -c 'systemctl status --full --no-pager casai 2>&1 | sed -E "s/((token|secret|password|credential)[^[:space:]:=]*[=:][[:space:]]*)[^[:space:],}]+/\\1xxxxx/Ig; s/(adm|sys|own)_[[:alnum:]_-]{20,}/xxxxx/g"'
    iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" sh -c 'journalctl -u casai -n 80 --no-pager -o cat | grep -Ei "ERROR|WARN|panic|failed|permission|denied|unavailable" | sed -E "s/((token|secret|password|credential)[^[:space:]:=]*[=:][[:space:]]*)[^[:space:]]+/\\1xxxxx/Ig; s/(adm|sys|own)_[[:alnum:]_-]{20,}/xxxxx/g" || true'
    iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" sh -c 'tail -n 80 /var/log/casapps/casai/server.log /var/log/casapps/casai/error.log 2>/dev/null | grep -Ei "ERROR|WARN|panic|failed|permission|denied|unavailable|bind|address" | sed -E "s/((token|secret|password|credential)[^[:space:]:=]*[=:][[:space:]]*)[^[:space:],}]+/\\1xxxxx/Ig; s/(adm|sys|own)_[[:alnum:]_-]{20,}/xxxxx/g"' || true
  else
    iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" rc-service casai status || true
    iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" cat /var/run/casapps-casai.pid || true
  fi
  iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" ss -ltnp || true
  iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" curl -q -sS -D - -o /dev/null -w 'Health HTTP status: %{http_code}\n' --max-time 3 http://127.0.0.1:64580/server/healthz || true
}

run_mode() {
  local init=$1 image=$2 name install_run unit_file service_pid_before service_pid_after
  name=$(__test_name)
  name="${name}-${init}"
  incus_names+=("${name}")
  printf 'Starting Incus %s guest %s\n' "${init}" "${name}"
  timeout "${INCUS_OP_TIMEOUT:-60}" incus launch "${image}" "${name}" \
    -c "limits.cpu=${INCUS_CPUS:-2}" -c "limits.memory=${INCUS_MEM:-6GiB}" \
    -c "limits.cpu.priority=${INCUS_CPU_PRIORITY:-2}"
  wait_boot "${name}" "${init}"
  if [[ ${init} == systemd ]]; then
    unit_file=/etc/systemd/system/casai.service
    iexec "${INCUS_INSTALL_TIMEOUT:-900}" "${name}" bash -c 'apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq bash curl jq file'
  else
    unit_file=/etc/init.d/casai
    iexec "${INCUS_INSTALL_TIMEOUT:-900}" "${name}" sh -c 'apk add --no-cache bash curl jq file tzdata ca-certificates'
  fi
  timeout "${INCUS_OP_TIMEOUT:-60}" incus file push "${binary}" "${name}/usr/local/bin/casai"
  timeout "${INCUS_OP_TIMEOUT:-60}" incus file push "${suite}" "${name}/run/casai-guest-suite.sh"
  iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" chmod 0755 /usr/local/bin/casai /run/casai-guest-suite.sh
  iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" mkdir -p /etc/casapps/casai /var/lib/casapps/casai
  iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" sh -c 'printf "server:\\n  address: 127.0.0.1\\n  port: 64580\\n" > /etc/casapps/casai/server.yml; chmod 0600 /etc/casapps/casai/server.yml'

  if [[ ${init} == systemd ]]; then
    init_name=$(iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" cat /proc/1/comm)
    [[ ${init_name} == systemd ]] || {
      printf 'ERROR: PID 1 is %s in systemd guest %s\n' "${init_name}" "${name}" >&2
      return 1
    }
    iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" test -d /run/systemd/system || {
      printf 'ERROR: systemd is not PID 1 in %s\n' "${name}" >&2
      return 1
    }
  else
    init_name=$(iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" cat /proc/1/comm)
    [[ ${init_name} == init ]] || {
      printf 'ERROR: PID 1 is %s in OpenRC guest %s\n' "${init_name}" "${name}" >&2
      return 1
    }
    iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" test -d /run/openrc || {
      printf 'ERROR: OpenRC is not initialized in %s\n' "${name}" >&2
      return 1
    }
  fi
  iexec "${INCUS_RUN_TIMEOUT:-3600}" "${name}" env CONFIG_DIR=/etc/casapps/casai PORT=64580 casai --server system --service --install
  if [[ ${init} == systemd ]]; then
    iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl is-enabled casai
    for ((install_run = 0; install_run < 60; install_run++)); do
      if iexec 5 "${name}" systemctl is-active --quiet casai; then break; fi
      if iexec 5 "${name}" systemctl is-failed --quiet casai; then
        iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl status --no-pager casai || true
        return 1
      fi
      sleep 1
    done
    ((install_run < 60)) || {
      printf 'ERROR: systemd service did not become active in %s\n' "${name}" >&2
      iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl status --no-pager casai || true
      return 1
    }
    service_pid_before=$(iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl show -p MainPID --value casai)
  else
    iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" rc-update show default
    iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" rc-service casai status
    service_pid_before=$(iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" cat /var/run/casapps-casai.pid)
  fi
  for ((install_run = 0; install_run < 60; install_run++)); do
    if iexec 5 "${name}" curl -q -fsS --max-time 3 http://127.0.0.1:64580/server/healthz >/dev/null 2>&1; then break; fi
    sleep 1
  done
  ((install_run < 60)) || {
    printf 'ERROR: server health unavailable in %s\n' "${name}" >&2
    report_health_diagnostics "${name}" "${init}"
    return 1
  }
  iexec "${INCUS_RUN_TIMEOUT:-3600}" "${name}" env CASAI_SERVER_RUNNING=1 CASAI_BINARY=/usr/local/bin/casai \
    CASAI_BASE_URL=http://127.0.0.1:64580 CASAI_RUN_DIR=/root/.local/tmp/casapps/casai/runs/casai-incus \
    CASAI_CONFIG_DIR=/etc/casapps/casai \
    sh /run/casai-guest-suite.sh

  iexec "${INCUS_RUN_TIMEOUT:-3600}" "${name}" env CONFIG_DIR=/etc/casapps/casai PORT=64580 casai --server system --service restart
  if [[ ${init} == systemd ]]; then
    service_pid_after=$(iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl show -p MainPID --value casai)
  else
    service_pid_after=$(iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" cat /var/run/casapps-casai.pid)
  fi
  [[ -n ${service_pid_before} && -n ${service_pid_after} && ${service_pid_before} != "${service_pid_after}" ]] || {
    printf 'ERROR: %s service restart did not change its PID (%s to %s)\n' "${init}" "${service_pid_before}" "${service_pid_after}" >&2
    return 1
  }
  iexec "${INCUS_RUN_TIMEOUT:-3600}" "${name}" env CONFIG_DIR=/etc/casapps/casai PORT=64580 casai --server system --service stop
  if [[ ${init} == systemd ]]; then
    if iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl is-active casai; then
      printf 'ERROR: systemd service stayed active after stop\n' >&2
      return 1
    fi
  else
    if iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" rc-service casai status; then
      printf 'ERROR: OpenRC service stayed active after stop\n' >&2
      return 1
    fi
  fi
  if iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" curl -q -fsS --max-time 3 http://127.0.0.1:64580/server/healthz >/dev/null 2>&1; then
    printf 'ERROR: HTTP health endpoint stayed available after stopping %s\n' "${name}" >&2
    return 1
  fi
  iexec "${INCUS_RUN_TIMEOUT:-3600}" "${name}" env CONFIG_DIR=/etc/casapps/casai PORT=64580 casai --server system --service start
  if [[ ${init} == systemd ]]; then wait_systemd_active "${name}"; fi
  timeout "${INCUS_OP_TIMEOUT:-60}" incus restart "${name}"
  wait_boot "${name}" "${init}"
  if [[ ${init} == systemd ]]; then
    iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl is-enabled casai
    wait_systemd_active "${name}"
  else
    wait_openrc_active "${name}"
  fi
  for ((install_run = 0; install_run < 120; install_run++)); do
    if iexec 5 "${name}" curl -q -fsS --max-time 3 http://127.0.0.1:64580/server/healthz >/dev/null 2>&1; then break; fi
    sleep 1
  done
  ((install_run < 120)) || {
    printf 'ERROR: service did not recover after reboot in %s\n' "${name}" >&2
    report_health_diagnostics "${name}" "${init}"
    return 1
  }
  iexec "${INCUS_RUN_TIMEOUT:-3600}" "${name}" env CONFIG_DIR=/etc/casapps/casai PORT=64580 casai --server system --service --disable
  if [[ ${init} == systemd ]]; then
    if iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl is-enabled casai; then
      printf 'ERROR: systemd service remained enabled after disable\n' >&2
      return 1
    fi
    if iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl is-active casai; then
      printf 'ERROR: systemd service remained active after disable\n' >&2
      return 1
    fi
  else
    if iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" rc-service casai status; then
      printf 'ERROR: OpenRC service remained active after disable\n' >&2
      return 1
    fi
    default_services=$(iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" rc-update show default)
    if printf '%s\n' "${default_services}" | grep -E '(^|[[:space:]])casai([[:space:]]|$)' >/dev/null; then
      printf 'ERROR: OpenRC service remained enabled after disable\n' >&2
      return 1
    fi
  fi
  iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" test -f "${unit_file}"
  iexec "${INCUS_RUN_TIMEOUT:-3600}" "${name}" env CONFIG_DIR=/etc/casapps/casai PORT=64580 casai --server system --service --install
  if [[ ${init} == systemd ]]; then
    iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl is-active casai
  else
    iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" rc-service casai status
  fi
  for ((install_run = 0; install_run < 60; install_run++)); do
    if iexec 5 "${name}" curl -q -fsS --max-time 3 http://127.0.0.1:64580/server/healthz >/dev/null 2>&1; then break; fi
    sleep 1
  done
  ((install_run < 60)) || {
    printf 'ERROR: reinstalled service did not return health in %s\n' "${name}" >&2
    report_health_diagnostics "${name}" "${init}"
    return 1
  }
  iexec "${INCUS_RUN_TIMEOUT:-3600}" "${name}" sh -c 'printf "y\\n" | CONFIG_DIR=/etc/casapps/casai PORT=64580 casai --server system --service --uninstall'
  if iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" test -e "${unit_file}"; then
    printf 'ERROR: service uninstall kept %s in %s\n' "${unit_file}" "${name}" >&2
    return 1
  fi
  if [[ ${init} == systemd ]]; then
    if iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl is-active casai; then
      printf 'ERROR: systemd service remained active after uninstall\n' >&2
      return 1
    fi
    if iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" systemctl is-enabled casai; then
      printf 'ERROR: systemd service remained enabled after uninstall\n' >&2
      return 1
    fi
  else
    if iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" rc-service casai status; then
      printf 'ERROR: OpenRC service remained active after uninstall\n' >&2
      return 1
    fi
  fi
  if iexec "${INCUS_OP_TIMEOUT:-60}" "${name}" test -d /var/lib/casapps/casai; then
    printf 'ERROR: service uninstall kept application data in %s\n' "${name}" >&2
    return 1
  fi
}

for init in "${modes[@]}"; do
  if [[ ${init} == systemd ]]; then
    run_mode systemd "${INCUS_IMAGE_SYSTEMD:-images:debian/trixie}"
  else
    run_mode openrc "${INCUS_IMAGE_OPENRC:-images:alpine/3.25}"
  fi
done

printf 'Incus lifecycle checks completed for: %s\n' "${modes[*]}"
