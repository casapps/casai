#!/usr/bin/env bash
# @@License : MIT
set -eo pipefail

app=${CASAI_BINARY:-/usr/local/bin/casai}
run_dir=${CASAI_RUN_DIR:?set CASAI_RUN_DIR to an isolated runtime directory}
config_dir=${CASAI_CONFIG_DIR:-$run_dir/config}
base_url=${CASAI_BASE_URL:-http://127.0.0.1:64580}
failures=0
server_pid=

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  failures=$((failures + 1))
}

pass() {
  printf 'PASS: %s\n' "$*"
}

status() {
  curl -q -sS -o /dev/null -w '%{http_code}' --max-time 4 "$@"
}

expect_status() {
  expected=$1
  label=$2
  shift 2
  actual=$(status "$@" || printf '000')
  if [ "$actual" = "$expected" ]; then pass "$label"; else fail "$label (HTTP $actual, expected $expected)"; fi
}

cleanup() {
  if [ -n "$server_pid" ]; then
    kill "$server_pid" 2>/dev/null || true
    wait "$server_pid" 2>/dev/null || true
  fi
}
trap cleanup EXIT HUP INT TERM

mkdir -p "$run_dir/config" "$run_dir/data" "$run_dir/cache" "$run_dir/log" "$run_dir/backup" "$config_dir"

check_application_binary() {
  version=$("$app" --version 2>&1 || true)
  case "$version" in casai\ *) pass 'application --version identifies casai' ;; *) fail 'application --version omits runtime name' ;; esac
  help=$("$app" --help 2>&1 || true)
  case "$help" in *casai*) pass 'application --help identifies casai' ;; *) fail 'application --help does not identify casai' ;; esac
  licenses=$("$app" --licenses 2>&1 || true)
  case "$licenses" in
    *"# 1. Source Code"*"# 2. Built Binaries"*"# 3. Attributions"*) pass 'application --licenses prints embedded license inventory' ;;
    *) fail 'application --licenses omits embedded license inventory' ;;
  esac
  credits=$("$app" --credits 2>&1 || true)
  case "$credits" in
    *"# 1. Source Code"*"# 2. Built Binaries"*"# 3. Attributions"*) pass 'application --credits prints embedded license inventory' ;;
    *) fail 'application --credits omits embedded license inventory' ;;
  esac
  if file "$app" >/dev/null 2>&1; then pass 'application binary file information'; else fail 'application binary file information'; fi
  cp "$app" "$run_dir/casai-renamed"
  chmod 0755 "$run_dir/casai-renamed"
  renamed_help=$("$run_dir/casai-renamed" --help 2>&1 || true)
  case "$renamed_help" in *casai-renamed*) pass 'renamed application reports its invoked name' ;; *) fail 'renamed application --help omits invoked name' ;; esac
  if "$app" --server user --help >/dev/null 2>&1; then pass 'server CLI help'; else fail 'server CLI help'; fi
  if "$app" completion bash >/dev/null 2>&1; then pass 'native completion generation'; else fail 'native completion generation'; fi
  if "$app" unknown-test-command >/dev/null 2>&1; then fail 'unknown application command unexpectedly succeeded'; else pass 'unknown application command fails'; fi
}

check_application_binary

if [ "${CASAI_SERVER_RUNNING:-0}" != 1 ]; then
  "$app" --server user --config "$config_dir" --data "$run_dir/data" \
    --cache "$run_dir/cache" --log "$run_dir/log" --backup "$run_dir/backup" \
    --address 127.0.0.1 --port 64580 >"$run_dir/server.log" 2>&1 &
  server_pid=$!
  attempt=0
  until [ "$(status "$base_url/server/healthz" || printf '000')" = 200 ]; do
    attempt=$((attempt + 1))
    if [ "$attempt" -ge 60 ]; then
      fail 'server starts and serves health within 60 seconds'
      break
    fi
    sleep 1
  done
fi

expect_status 200 'health route responds' "$base_url/server/healthz"
expect_status 200 'versioned health API responds' "$base_url/api/v1/server/healthz"
expect_status 200 'health API .txt form responds' "$base_url/api/v1/server/healthz.txt"
health_body=$(curl -q -sS --max-time 4 "$base_url/api/v1/server/healthz" || true)
case "$health_body" in
  *'/etc/'* | *'/var/'* | *'/home/'* | *'/config/'* | *'/data/'*) fail 'health response leaks a filesystem path' ;;
  *) pass 'health response omits filesystem paths' ;;
esac

json=$(curl -q -sS --max-time 4 -H 'Accept: application/json' "$base_url/api/v1/server/healthz" || true)
if printf '%s' "$json" | jq . >/dev/null 2>&1; then pass 'health API negotiates JSON'; else fail 'health API negotiates valid JSON'; fi
text_type=$(curl -q -sS -D - -o /dev/null --max-time 4 -H 'Accept: text/plain' "$base_url/api/v1/server/healthz" | awk 'tolower($1) == "content-type:" {print tolower($2)}')
case "$text_type" in text/plain*) pass 'health API negotiates plain text' ;; *) fail "health API text/plain negotiation (Content-Type $text_type)" ;; esac

for route in / /server/about /server/help /server/help/mcp /server/privacy /server/terms /server/contact /server/dpo /server/healthz /server/preferences; do
  html_type=$(curl -q -sS -D - -o "$run_dir/page.html" --max-time 4 -H 'Accept: text/html' -H 'User-Agent: Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/131.0 Safari/537.36' "$base_url$route" | awk 'tolower($1) == "content-type:" {print tolower($2)}')
  case "$html_type" in text/html*) pass "frontend HTML negotiation $route" ;; *) fail "frontend HTML negotiation $route (Content-Type $html_type)" ;; esac
  plain_type=$(curl -q -sS -D - -o "$run_dir/page.txt" --max-time 4 -H 'Accept: text/plain' "$base_url$route" | awk 'tolower($1) == "content-type:" {print tolower($2)}')
  case "$plain_type" in text/plain*) pass "frontend text negotiation $route" ;; *) fail "frontend text negotiation $route (Content-Type $plain_type)" ;; esac
done
about_body=$(curl -q -sS --max-time 4 "$base_url/server/about" || true)
case "$about_body" in
  *"Open source licenses"*"# 1. Source Code"*"# 3. Attributions"*) pass 'server About page displays embedded licenses' ;;
  *) fail 'server About page omits embedded license inventory' ;;
esac
health_json_type=$(curl -q -sS -D - -o /dev/null --max-time 4 -H 'Accept: application/json' "$base_url/server/healthz" | awk 'tolower($1) == "content-type:" {print tolower($2)}')
case "$health_json_type" in application/json*) pass 'health frontend negotiates JSON data' ;; *) fail "health frontend JSON negotiation (Content-Type $health_json_type)" ;; esac

token=$(awk '$1 == "token:" {print $2; exit}' "$config_dir/secrets.yml" 2>/dev/null || true)
protected_route="$base_url/api/v1/server/mcp"
mcp_body='{"jsonrpc":"2.0","id":1,"method":"tools/list","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}'
expect_status 401 'MCP rejects a missing bearer token' -d "$mcp_body" "$protected_route"
expect_status 401 'MCP rejects an invalid bearer token' -H 'Authorization: Bearer adm_invalid' -d "$mcp_body" "$protected_route"
if [ -n "$token" ]; then
  expect_status 401 'MCP rejects query-string credentials' -d "$mcp_body" "$protected_route?token=$token"
  expect_status 200 'MCP accepts the configured server token' \
    -H "Authorization: Bearer $token" \
    -H 'MCP-Protocol-Version: 2026-07-28' \
    -H 'Mcp-Method: tools/list' \
    -d "$mcp_body" \
    "$protected_route"
else
  fail 'server startup generates server.token in secrets.yml'
fi

for file_path in "$config_dir/server.yml" "$config_dir/secrets.yml"; do
  if [ -f "$file_path" ]; then
    mode=$(stat -c '%a' "$file_path" 2>/dev/null || stat -f '%Lp' "$file_path" 2>/dev/null || true)
    if [ "$mode" = 600 ]; then pass "config file permissions $(basename "$file_path")"; else fail "$(basename "$file_path") permissions are $mode, expected 600"; fi
  else
    fail "server creates $(basename "$file_path") under the test config directory"
  fi
done

if [ -n "$server_pid" ]; then
  kill "$server_pid" 2>/dev/null || fail 'server accepts graceful SIGTERM'
  if wait "$server_pid"; then pass 'server process exits cleanly after shutdown'; else fail 'server process exits cleanly after shutdown'; fi
  server_pid=
fi

if [ "$failures" -gt 0 ]; then
  printf 'ERROR: %s integration check(s) failed\n' "$failures" >&2
  exit 1
fi
printf '%s\n' 'All Docker binary integration checks passed'
