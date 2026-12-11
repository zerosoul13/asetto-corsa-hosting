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

dump_logs() {
  if [[ -n "$HOSTD_LOG" && -f "$HOSTD_LOG" ]]; then
    printf '\n--- hostd log (last 50 lines) ---\n' >&2
    tail -n 50 "$HOSTD_LOG" >&2
  fi
  if [[ -n "$SERVER_DIR" && -d "$SERVER_DIR" ]]; then
    while IFS= read -r -d '' file; do
      printf '\n--- AssettoServer log: %s (last 50 lines) ---\n' "$file" >&2
      tail -n 50 "$file" >&2
    done < <(find "$SERVER_DIR" -type f -iname '*.log' -print0)
  fi
}

fail() {
  printf 'error: %s\n' "$*" >&2
  dump_logs
  exit 1
}

server_processes() {
  local pattern
  pattern="$(python3 -c 'import re, sys; print(re.escape(sys.argv[1]))' "$SERVER_DIR/AssettoServer")"
  pgrep -f -- "$pattern" || true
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
command -v python3 >/dev/null || fail "python3 is required to allocate isolated game ports"
command -v pgrep >/dev/null || fail "pgrep is required to verify server cleanup"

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
admin_password="$(python3 -c 'import secrets; print(secrets.token_hex(8))')"
sed -i "s/^ADMIN_PASSWORD=CHANGE_ME$/ADMIN_PASSWORD=$admin_password/" \
  "$SERVER_DIR/cfg/server_cfg.ini"

mapfile -t ports < <(python3 - <<'PY'
import socket

ports = []
held = []
try:
    while len(ports) < 2:
        tcp = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        udp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        held.extend((tcp, udp))
        tcp.bind(("0.0.0.0", 0))
        port = tcp.getsockname()[1]
        try:
            udp.bind(("0.0.0.0", port))
        except OSError:
            continue
        if port not in ports:
            ports.append(port)
    while True:
        admin = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        try:
            admin.bind(("127.0.0.1", 0))
        except OSError:
            admin.close()
            continue
        admin_port = admin.getsockname()[1]
        if admin_port not in ports:
            held.append(admin)
            ports.append(admin_port)
            break
        admin.close()
    print(*ports, sep="\n")
finally:
    for sock in held:
        sock.close()
PY
)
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

log "Sending SIGTERM to hostd for a clean shutdown"
kill -TERM "$HOSTD_PID"
exited=false
for _ in {1..20}; do
  if ! kill -0 "$HOSTD_PID" 2>/dev/null; then
    exited=true
    break
  fi
  process_state="$(ps -o stat= -p "$HOSTD_PID" 2>/dev/null || true)"
  if [[ "$process_state" == Z* ]]; then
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
