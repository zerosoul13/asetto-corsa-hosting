#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
# shellcheck source=./assettoserver.env
source "$HERE/assettoserver.env"

CACHE="${SMOKE_CACHE:-$HOME/.cache/ac-smoke}"
TIMEOUT="${SMOKE_TIMEOUT:-90}"
WORK=""
HOSTD_PID=""
HOSTD_LOG=""
SERVER_DIR=""

log() { printf '==> %s\n' "$*"; }

# CI logs are public. AssettoServer logs the host's public IP in its invite
# link, so mask every IPv4 address before printing a log.
redact_ips() { sed -E 's/([0-9]{1,3}\.){3}[0-9]{1,3}/x.x.x.x/g'; }

dump_logs() {
  if [[ -n "$HOSTD_LOG" && -f "$HOSTD_LOG" ]]; then
    printf '\n--- hostd log (last 50 lines) ---\n' >&2
    tail -n 50 "$HOSTD_LOG" | redact_ips >&2
  fi
  if [[ -n "$SERVER_DIR" && -d "$SERVER_DIR" ]]; then
    while IFS= read -r -d '' file; do
      printf '\n--- AssettoServer log: %s (last 50 lines) ---\n' "$file" >&2
      tail -n 50 "$file" | redact_ips >&2
    done < <(find "$SERVER_DIR" -type f -iname '*.log' -print0)
  fi
}

fail() {
  printf 'error: %s\n' "$*" >&2
  dump_logs
  exit 1
}

# Prints the PIDs of processes started from this run's AssettoServer binary.
# It reads /proc directly so the runner needs neither pgrep nor python3.
server_processes() {
  local cmdline_file exe argv0
  exe="$SERVER_DIR/AssettoServer"
  for cmdline_file in /proc/[0-9]*/cmdline; do
    argv0=""
    IFS= read -r -d '' argv0 2>/dev/null <"$cmdline_file" || true
    if [[ "$argv0" == "$exe" ]]; then
      cmdline_file="${cmdline_file#/proc/}"
      printf '%s\n' "${cmdline_file%/cmdline}"
    fi
  done
}

stop_server_processes() {
  local pids pid
  pids="$(server_processes)"
  [[ -n "$pids" ]] || return 0
  while IFS= read -r pid; do
    if [[ -n "$pid" ]]; then
      kill -TERM "$pid" 2>/dev/null || true
    fi
  done <<<"$pids"
  sleep 1
  pids="$(server_processes)"
  while IFS= read -r pid; do
    if [[ -n "$pid" ]]; then
      kill -KILL "$pid" 2>/dev/null || true
    fi
  done <<<"$pids"
}

cleanup() {
  set +e
  if [[ -n "$HOSTD_PID" ]] && kill -0 "$HOSTD_PID" 2>/dev/null; then
    kill -TERM "$HOSTD_PID" 2>/dev/null
    wait "$HOSTD_PID" 2>/dev/null
  fi
  if [[ -n "$SERVER_DIR" ]]; then
    stop_server_processes
  fi
  if [[ -n "$WORK" ]]; then
    rm -rf -- "$WORK"
  fi
}
trap cleanup EXIT
trap 'status=$?; dump_logs; exit "$status"' ERR

[[ "$TIMEOUT" =~ ^[1-9][0-9]*$ ]] || fail "SMOKE_TIMEOUT must be a positive number of seconds"
command -v curl >/dev/null || fail "curl is required"
command -v go >/dev/null || fail "go is required to build hostd"
[[ -d /proc/self ]] || fail "/proc is required to verify server cleanup"

WORK="$(mktemp -d)"
HOSTD_LOG="$WORK/hostd.log"
SERVER_DIR="$WORK/assettoserver"
ARCHIVE="$CACHE/assetto-server-${AS_VERSION}-linux-x64.tar.gz"

mkdir -p "$CACHE"
if [[ ! -f "$ARCHIVE" ]]; then
  log "Downloading AssettoServer $AS_VERSION"
  curl -fsSL --retry 2 -o "$ARCHIVE" "$AS_URL" ||
    fail "could not download AssettoServer $AS_VERSION from $AS_URL"
fi
printf '%s  %s\n' "$AS_SHA256" "$ARCHIVE" | sha256sum --check --status ||
  fail "AssettoServer $AS_VERSION checksum mismatch: $ARCHIVE"

log "Building hostd"
(
  cd "$ROOT"
  go build -o "$WORK/hostd" ./cmd/hostd
)
mkdir -p "$SERVER_DIR"
tar -xzf "$ARCHIVE" -C "$SERVER_DIR"
[[ -x "$SERVER_DIR/AssettoServer" ]] ||
  fail "AssettoServer binary not found at $SERVER_DIR/AssettoServer"
cp -R "$HERE/examples/cfg" "$SERVER_DIR/cfg"
admin_password="$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
sed -i "s/^ADMIN_PASSWORD=CHANGE_ME$/ADMIN_PASSWORD=$admin_password/" \
  "$SERVER_DIR/cfg/server_cfg.ini"

mapfile -t ports < <(cd "$ROOT" && go run "$HERE/freeports.go")
[[ "${#ports[@]}" -eq 3 ]] || fail "could not allocate isolated game-server and hostd ports"
sed -i \
  -e "s/^UDP_PORT=.*/UDP_PORT=${ports[0]}/" \
  -e "s/^TCP_PORT=.*/TCP_PORT=${ports[0]}/" \
  -e "s/^HTTP_PORT=.*/HTTP_PORT=${ports[1]}/" \
  "$SERVER_DIR/cfg/server_cfg.ini"
status_url="http://127.0.0.1:${ports[2]}/api/status"

log "Starting AssettoServer through hostd"
(
  cd "$SERVER_DIR"
  export DOTNET_SYSTEM_GLOBALIZATION_INVARIANT=1
  exec "$WORK/hostd" \
    -server-path "$SERVER_DIR/AssettoServer" \
    -server-dir "$SERVER_DIR" \
    -server-cfg "$SERVER_DIR/cfg/server_cfg.ini" \
    -ready-log 'Starting update loop with an update rate of' \
    -auto-start \
    -listen "127.0.0.1:${ports[2]}"
) >"$HOSTD_LOG" 2>&1 &
HOSTD_PID=$!

log "Waiting up to ${TIMEOUT}s for hostd to report Running"
deadline=$((SECONDS + TIMEOUT))
running=false
while (( SECONDS < deadline )); do
  if status="$(curl -fsS --max-time 2 "$status_url" 2>/dev/null)" &&
    grep -Eq '"state"[[:space:]]*:[[:space:]]*"Running"' <<<"$status"; then
    log "AssettoServer is Running"
    running=true
    break
  fi
  if ! kill -0 "$HOSTD_PID" 2>/dev/null; then
    wait "$HOSTD_PID" || true
    HOSTD_PID=""
    if grep -Eqi 'libicu|icuuc|icui18n' "$HOSTD_LOG"; then
      fail "AssettoServer could not load libicu; install the distribution's libicu package"
    fi
    fail "hostd exited before reporting Running"
  fi
  sleep 1
done
[[ "$running" == true ]] || fail "hostd did not report Running within ${TIMEOUT}s"
# Without this, the leftover-process check at the end would pass even if
# server_processes could not see the server at all.
[[ -n "$(server_processes)" ]] ||
  fail "hostd reports Running but no process runs $SERVER_DIR/AssettoServer"

log "Sending SIGTERM to hostd for a clean shutdown"
kill -TERM "$HOSTD_PID"
exited=false
for _ in {1..20}; do
  if ! kill -0 "$HOSTD_PID" 2>/dev/null; then
    exited=true
    break
  fi
  process_stat="$(cat "/proc/$HOSTD_PID/stat" 2>/dev/null || true)"
  if [[ "${process_stat##*) }" == Z* ]]; then
    exited=true
    break
  fi
  sleep 1
done
[[ "$exited" == true ]] || fail "hostd did not exit within 20 seconds after SIGTERM"
set +e
wait "$HOSTD_PID"
exit_status=$?
set -e
HOSTD_PID=""
(( exit_status == 0 )) || fail "hostd exited with status $exit_status after SIGTERM"

if [[ -n "$(server_processes)" ]]; then
  fail "AssettoServer process from the temporary directory remains after hostd exited"
fi

log "hostd exited cleanly and no AssettoServer process remains"
