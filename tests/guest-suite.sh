#!/usr/bin/env bash
# @@License : MIT
set -eo pipefail

app=${CASAI_BINARY:-/usr/local/bin/casai}
run_dir=${CASAI_RUN_DIR:?set CASAI_RUN_DIR to an isolated runtime directory}
config_dir=${CASAI_CONFIG_DIR:-$run_dir/config}
base_url=${CASAI_BASE_URL:-http://127.0.0.1:64580}
failures=0
server_pid=
__daemon_pid=

__is_true() {
  case "$(printf '%s' "${1:-}" | tr '[:upper:]' '[:lower:]')" in
    1 | y | t | yes | true | on | ok | okay | enable | enabled | yep | yup | \
      yeah | ja | aye | si | oui | da | hai | affirmative | accept | allow | grant | agree | \
      approve | confirm | permit | include | active | sure | totally | always) return 0 ;;
    *) return 1 ;;
  esac
}

__is_false() {
  case "$(printf '%s' "${1:-}" | tr '[:upper:]' '[:lower:]')" in
    0 | n | f | no | false | off | disable | disabled | nope | nah | nay | nee | \
      nix | nein | non | niet | iie | lie | negative | reject | block | revoke | deny | disagree | \
      decline | cancel | forbid | exclude | inactive | noway | never | none) return 0 ;;
    *) return 1 ;;
  esac
}

__fail() {
  printf 'FAIL: %s\n' "$*" >&2
  failures=$((failures + 1))
}

__pass() {
  printf 'PASS: %s\n' "$*"
}

__status() {
  curl -q -sS -o /dev/null -w '%{http_code}' --max-time 4 "$@"
}

__expect_status() {
  local expected label actual
  expected=$1
  label=$2
  shift 2
  actual=$(__status "$@" || printf '000')
  if [ "$actual" = "$expected" ]; then __pass "$label"; else __fail "$label (HTTP $actual, expected $expected)"; fi
}

__cleanup() {
  local daemon_wait
  if [ -n "$__daemon_pid" ]; then
    kill -TERM "$__daemon_pid" 2>/dev/null || true
    daemon_wait=0
    while kill -0 "$__daemon_pid" 2>/dev/null && [ "$daemon_wait" -lt 30 ]; do
      daemon_wait=$((daemon_wait + 1))
      sleep 1
    done
    if kill -0 "$__daemon_pid" 2>/dev/null; then kill -KILL "$__daemon_pid" 2>/dev/null || true; fi
  fi
  if [ -n "$server_pid" ]; then
    kill "$server_pid" 2>/dev/null || true
    wait "$server_pid" 2>/dev/null || true
  fi
}
trap __cleanup EXIT HUP INT TERM

mkdir -p "$run_dir/config" "$run_dir/data" "$run_dir/cache" "$run_dir/log" "$run_dir/backup" "$config_dir"

__check_application_binary() {
  local version help licenses credits renamed_help
  version=$("$app" --version 2>&1 || true)
  case "$version" in casai\ *) __pass 'application --version identifies casai' ;; *) __fail 'application --version omits runtime name' ;; esac
  help=$("$app" --help 2>&1 || true)
  case "$help" in *casai*) __pass 'application --help identifies casai' ;; *) __fail 'application --help does not identify casai' ;; esac
  licenses=$("$app" --licenses 2>&1 || true)
  case "$licenses" in
    *"# 1. Source Code"*"# 2. Built Binaries"*"# 3. Attributions"*) __pass 'application --licenses prints embedded license inventory' ;;
    *) __fail 'application --licenses omits embedded license inventory' ;;
  esac
  credits=$("$app" --credits 2>&1 || true)
  case "$credits" in
    *"# 1. Source Code"*"# 2. Built Binaries"*"# 3. Attributions"*) __pass 'application --credits prints embedded license inventory' ;;
    *) __fail 'application --credits omits embedded license inventory' ;;
  esac
  if file "$app" >/dev/null 2>&1; then __pass 'application binary file information'; else __fail 'application binary file information'; fi
  cp "$app" "$run_dir/casai-renamed"
  chmod 0755 "$run_dir/casai-renamed"
  renamed_help=$("$run_dir/casai-renamed" --help 2>&1 || true)
  case "$renamed_help" in *casai-renamed*) __pass 'renamed application reports its invoked name' ;; *) __fail 'renamed application --help omits invoked name' ;; esac
  if "$app" --server user --help >/dev/null 2>&1; then __pass 'server CLI help'; else __fail 'server CLI help'; fi
  if "$app" completion bash >/dev/null 2>&1; then __pass 'native completion generation'; else __fail 'native completion generation'; fi
  if "$app" unknown-test-command >/dev/null 2>&1; then __fail 'unknown application command unexpectedly succeeded'; else __pass 'unknown application command fails'; fi
}

__check_application_binary

__check_daemon_lifecycle() {
  local daemon_dir daemon_config daemon_pidfile daemon_start_output daemon_status_output
  local daemon_pid attempt health_json health_state status_exit expected_exit status_ready stopped pid_reporting
  daemon_dir="$run_dir/daemon"
  daemon_config="$daemon_dir/config"
  daemon_pidfile="$daemon_dir/casai.pid"
  mkdir -p "$daemon_dir/data" "$daemon_dir/cache" "$daemon_dir/log" "$daemon_dir/backup" "$daemon_config"

  if ! daemon_start_output=$("$app" --server user --daemon --config "$daemon_config" \
    --data "$daemon_dir/data" --cache "$daemon_dir/cache" --log "$daemon_dir/log" \
    --backup "$daemon_dir/backup" --pid "$daemon_pidfile" --address 127.0.0.1 --port 64581 2>&1); then
    __fail 'Unix daemon parent starts the detached server'
    return
  fi
  daemon_pid=$(printf '%s\n' "$daemon_start_output" | awk '$1 == "Daemon" && $2 == "started" && $3 == "with" && $4 == "PID" {print $5; exit}')
  case "$daemon_pid" in
    '' | *[!0-9]*)
      __fail 'Unix daemon parent prints its child PID'
      daemon_pid=$(cat "$daemon_pidfile" 2>/dev/null || true)
      case "$daemon_pid" in '' | *[!0-9]*)
        __fail "Unix daemon starts and reports a PID: $daemon_start_output"
        return
        ;;
      esac
      ;;
    *) __pass 'Unix daemon parent prints its child PID' ;;
  esac
  __daemon_pid=$daemon_pid
  pid_reporting=1
  if [ -n "${container:-}" ] || [ -n "${KUBERNETES_SERVICE_HOST:-}" ] || [ -e /.dockerenv ] || [ -e /run/.containerenv ]; then
    pid_reporting=0
  fi

  status_ready=0
  attempt=0
  while [ "$attempt" -lt 60 ]; do
    health_json=$(curl -q -sS --max-time 4 -H 'Accept: application/json' \
      http://127.0.0.1:64581/api/v1/server/healthz 2>/dev/null || true)
    health_state=$(printf '%s' "$health_json" | jq -r '.status // empty' 2>/dev/null || true)
    if [ -n "$health_state" ]; then
      status_exit=0
      if daemon_status_output=$("$app" --server user --status --config "$daemon_config" \
        --data "$daemon_dir/data" --cache "$daemon_dir/cache" --log "$daemon_dir/log" \
        --backup "$daemon_dir/backup" --pid "$daemon_pidfile" --address 127.0.0.1 --port 64581 2>&1); then
        status_exit=0
      else
        status_exit=$?
      fi
      expected_exit=1
      if [ "$health_state" = healthy ]; then expected_exit=0; fi
      if [ "$status_exit" -eq "$expected_exit" ]; then
        if [ "$pid_reporting" -eq 0 ]; then
          status_ready=1
        else
          case "$daemon_status_output" in
            *"Server process: running (PID $daemon_pid)"*) status_ready=1 ;;
          esac
        fi
      fi
      if [ "$status_ready" -eq 1 ]; then break; fi
    fi
    attempt=$((attempt + 1))
    sleep 1
  done
  if [ "$status_ready" -eq 1 ]; then
    if [ "$pid_reporting" -eq 1 ]; then
      __pass 'Unix --status matches health and reports the daemon PID'
    else
      __pass 'container --status exit code matches healthy or degraded health'
    fi
  else
    __fail "Unix --status matches daemon health and PID: $daemon_status_output"
    return
  fi

  if kill -TERM "$daemon_pid" 2>/dev/null; then
    __pass 'Unix daemon accepts graceful SIGTERM'
  else
    __fail 'Unix daemon accepts graceful SIGTERM'
    return
  fi
  stopped=0
  attempt=0
  while [ "$attempt" -lt 30 ]; do
    if daemon_status_output=$("$app" --server user --status --config "$daemon_config" \
      --data "$daemon_dir/data" --cache "$daemon_dir/cache" --log "$daemon_dir/log" \
      --backup "$daemon_dir/backup" --pid "$daemon_pidfile" --address 127.0.0.1 --port 64581 2>&1); then
      attempt=$((attempt + 1))
      sleep 1
      continue
    fi
    if [ ! -e "$daemon_pidfile" ]; then
      stopped=1
      break
    fi
    attempt=$((attempt + 1))
    sleep 1
  done
  if [ "$stopped" -eq 1 ]; then __pass 'Unix daemon stops and --status reports unhealthy'; else __fail 'Unix daemon stops and --status reports unhealthy'; fi
  if [ -e "$daemon_pidfile" ]; then
    __fail 'Unix daemon removes its PID file after graceful shutdown'
  else
    if [ "$pid_reporting" -eq 1 ]; then
      __pass 'Unix daemon removes its PID file after graceful shutdown'
      case "$daemon_status_output" in
        *'Server process: not running'*) __pass 'stale Unix PID remains informational in --status' ;;
        *) __fail 'stale Unix PID remains informational in --status' ;;
      esac
    else
      __pass 'container daemon omits its PID file'
    fi
  fi
  __daemon_pid=
}

__check_daemon_lifecycle

if __is_true "${CASAI_SERVER_RUNNING:-false}"; then
  :
elif __is_false "${CASAI_SERVER_RUNNING:-false}"; then
  "$app" --server user --config "$config_dir" --data "$run_dir/data" \
    --cache "$run_dir/cache" --log "$run_dir/log" --backup "$run_dir/backup" \
    --address 127.0.0.1 --port 64580 >"$run_dir/server.log" 2>&1 &
  server_pid=$!
  attempt=0
  until [ "$(__status "$base_url/server/healthz" || printf '000')" = 200 ]; do
    attempt=$((attempt + 1))
    if [ "$attempt" -ge 60 ]; then
      __fail 'server starts and serves health within 60 seconds'
      break
    fi
    sleep 1
  done
else
  __fail 'CASAI_SERVER_RUNNING uses a recognized boolean value'
fi

__expect_status 200 'health route responds' "$base_url/server/healthz"
__expect_status 200 'versioned health API responds' "$base_url/api/v1/server/healthz"
__expect_status 200 'health API .txt form responds' "$base_url/api/v1/server/healthz.txt"
health_body=$(curl -q -sS --max-time 4 "$base_url/api/v1/server/healthz" || true)
case "$health_body" in
  *'/etc/'* | *'/var/'* | *'/home/'* | *'/config/'* | *'/data/'*) __fail 'health response leaks a filesystem path' ;;
  *) __pass 'health response omits filesystem paths' ;;
esac

json=$(curl -q -sS --max-time 4 -H 'Accept: application/json' "$base_url/api/v1/server/healthz" || true)
if printf '%s' "$json" | jq . >/dev/null 2>&1; then __pass 'health API negotiates JSON'; else __fail 'health API negotiates valid JSON'; fi
text_type=$(curl -q -sS -D - -o /dev/null --max-time 4 -H 'Accept: text/plain' "$base_url/api/v1/server/healthz" | awk 'tolower($1) == "content-type:" {print tolower($2)}')
case "$text_type" in text/plain*) __pass 'health API negotiates plain text' ;; *) __fail "health API text/plain negotiation (Content-Type $text_type)" ;; esac

for route in / /server/about /server/help /server/help/mcp /server/privacy /server/terms /server/contact /server/dpo /server/healthz /server/preferences; do
  html_type=$(curl -q -sS -D - -o "$run_dir/page.html" --max-time 4 -H 'Accept: text/html' -H 'User-Agent: Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/131.0 Safari/537.36' "$base_url$route" | awk 'tolower($1) == "content-type:" {print tolower($2)}')
  case "$html_type" in text/html*) __pass "frontend HTML negotiation $route" ;; *) __fail "frontend HTML negotiation $route (Content-Type $html_type)" ;; esac
  plain_type=$(curl -q -sS -D - -o "$run_dir/page.txt" --max-time 4 -H 'Accept: text/plain' "$base_url$route" | awk 'tolower($1) == "content-type:" {print tolower($2)}')
  case "$plain_type" in text/plain*) __pass "frontend text negotiation $route" ;; *) __fail "frontend text negotiation $route (Content-Type $plain_type)" ;; esac
done
about_body=$(curl -q -sS --max-time 4 "$base_url/server/about" || true)
case "$about_body" in
  *"Open source licenses"*"# 1. Source Code"*"# 3. Attributions"*) __pass 'server About page displays embedded licenses' ;;
  *) __fail 'server About page omits embedded license inventory' ;;
esac
health_json_type=$(curl -q -sS -D - -o /dev/null --max-time 4 -H 'Accept: application/json' "$base_url/server/healthz" | awk 'tolower($1) == "content-type:" {print tolower($2)}')
case "$health_json_type" in application/json*) __pass 'health frontend negotiates JSON data' ;; *) __fail "health frontend JSON negotiation (Content-Type $health_json_type)" ;; esac

token=$(awk '$1 == "token:" {print $2; exit}' "$config_dir/secrets.yml" 2>/dev/null || true)
protected_route="$base_url/api/v1/server/mcp"
mcp_body='{"jsonrpc":"2.0","id":1,"method":"tools/list","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}'
__expect_status 401 'MCP rejects a missing bearer token' -d "$mcp_body" "$protected_route"
__expect_status 401 'MCP rejects an invalid bearer token' -H 'Authorization: Bearer adm_invalid' -d "$mcp_body" "$protected_route"
if [ -n "$token" ]; then
  __expect_status 401 'MCP rejects query-string credentials' -d "$mcp_body" "$protected_route?token=$token"
  __expect_status 200 'MCP accepts the configured server token' \
    -H "Authorization: Bearer $token" \
    -H 'MCP-Protocol-Version: 2026-07-28' \
    -H 'Mcp-Method: tools/list' \
    -d "$mcp_body" \
    "$protected_route"
else
  __fail 'server startup generates server.token in secrets.yml'
fi

for file_path in "$config_dir/server.yml" "$config_dir/secrets.yml"; do
  if [ -f "$file_path" ]; then
    mode=$(stat -c '%a' "$file_path" 2>/dev/null || stat -f '%Lp' "$file_path" 2>/dev/null || true)
    if [ "$mode" = 600 ]; then __pass "config file permissions $(basename "$file_path")"; else __fail "$(basename "$file_path") permissions are $mode, expected 600"; fi
  else
    __fail "server creates $(basename "$file_path") under the test config directory"
  fi
done

if [ -n "$server_pid" ]; then
  kill "$server_pid" 2>/dev/null || __fail 'server accepts graceful SIGTERM'
  if wait "$server_pid"; then __pass 'server process exits cleanly after shutdown'; else __fail 'server process exits cleanly after shutdown'; fi
  server_pid=
fi

if [ "$failures" -gt 0 ]; then
  printf 'ERROR: %s integration check(s) failed\n' "$failures" >&2
  exit 1
fi
printf '%s\n' 'All Docker binary integration checks passed'
