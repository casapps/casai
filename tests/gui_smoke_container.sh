#!/bin/sh
# @@License : MIT
set -eu

xvfb_pid=
weston_pid=

cleanup() {
  for pid in "$weston_pid" "$xvfb_pid"; do
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
      kill -TERM "$pid" 2>/dev/null || true
      sleep 1
      kill -KILL "$pid" 2>/dev/null || true
    fi
  done
}
trap cleanup EXIT HUP INT TERM

run_gui_smoke() {
  backend=$1
  shift
  log="/tmp/gui-${backend}.log"
  # The child shell must expand its own variables after the timeout starts.
  # shellcheck disable=SC2016
  if env "$@" timeout -k 2s 15s sh -c '
    /usr/local/bin/casai &
    child=$!
    trap "kill -TERM $child 2>/dev/null || true; wait $child 2>/dev/null || true; exit 124" TERM
    wait "$child"
  ' >"$log" 2>&1; then
    cat "$log" >&2
    printf '%s GUI exited before its smoke interval\n' "$backend" >&2
    return 1
  else
    result=$?
    if [ "$result" -ne 124 ] && [ "$result" -ne 137 ]; then
      cat "$log" >&2
      if [ "$backend" = Wayland ]; then
        cat /tmp/weston.log >&2
      fi
      return "$result"
    fi
  fi
  cat "$log"
  printf '%s GUI stayed open for the smoke interval\n' "$backend"
}

mkdir -p /config/casai /tmp/xdg
printf 'display:\n  mode: gui\n' >/config/casai/cli.yml
chmod 0644 /config/casai/cli.yml
chmod 0700 /tmp/xdg

Xvfb :99 -screen 0 1280x800x24 >/tmp/xvfb.log 2>&1 &
xvfb_pid=$!
attempts=0
while [ ! -S /tmp/.X11-unix/X99 ]; do
  attempts=$((attempts + 1))
  if [ "$attempts" -ge 50 ]; then
    cat /tmp/xvfb.log >&2
    exit 1
  fi
  sleep 0.1
done
run_gui_smoke X11 DISPLAY=:99

env XDG_RUNTIME_DIR=/tmp/xdg weston --backend=headless --renderer=pixman --fake-seat --socket=wayland-0 --idle-time=0 >/tmp/weston.log 2>&1 &
weston_pid=$!
attempts=0
while [ ! -S /tmp/xdg/wayland-0 ]; do
  if ! kill -0 "$weston_pid" 2>/dev/null; then
    cat /tmp/weston.log >&2
    exit 1
  fi
  attempts=$((attempts + 1))
  if [ "$attempts" -ge 50 ]; then
    cat /tmp/weston.log >&2
    exit 1
  fi
  sleep 0.1
done
run_gui_smoke Wayland WAYLAND_DISPLAY=wayland-0 XDG_RUNTIME_DIR=/tmp/xdg
