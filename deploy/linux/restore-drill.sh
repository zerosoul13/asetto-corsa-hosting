#!/usr/bin/env bash
# Restore drill for appd (issue #59): proves the latest backup brings back a
# working appd. It creates a database by starting appd, backs it up, restores
# the backup to a fresh path, starts appd on it, and checks /healthz.
#
# Usage: ./restore-drill.sh [--appd PATH]
#
#   --appd PATH   appd binary to test. Default: build ./cmd/appd from this
#                 repository (needs Go).
#
# Needs curl and sqlite3. Everything happens in a temporary directory on
# loopback with a kernel-chosen port, so it is safe on a machine that already
# runs appd. Exits non-zero on the first failed check.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
APPD=""
WORK="$(mktemp -d)"
PID=""

fail() { echo "drill FAILED: $*" >&2; exit 1; }
step() { echo "==> $*"; }

stop_appd() {
  if [[ -n "$PID" ]]; then
    kill -TERM "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
    PID=""
  fi
}

cleanup() {
  stop_appd
  rm -rf "$WORK"
}
trap cleanup EXIT

while [[ $# -gt 0 ]]; do
  case "$1" in
    --appd) APPD="${2:?--appd needs a path}"; shift 2 ;;
    *) fail "unknown argument: $1" ;;
  esac
done
for tool in curl sqlite3; do
  command -v "$tool" >/dev/null || fail "$tool is required"
done

if [[ -z "$APPD" ]]; then
  step "building appd"
  (cd "$REPO_ROOT" && go build -o "$WORK/appd" ./cmd/appd)
  APPD="$WORK/appd"
fi
[[ -x "$APPD" ]] || fail "$APPD is not executable"

# start_appd DB starts appd on a free loopback port and sets PID and ADDR.
start_appd() {
  local db="$1" log="$WORK/appd.log"
  : >"$log"
  "$APPD" -listen 127.0.0.1:0 -db "$db" 2>"$log" &
  PID=$!
  ADDR=""
  for _ in $(seq 1 100); do
    ADDR="$(sed -n 's/.*"msg":"appd listening".*"addr":"\([^"]*\)".*/\1/p' "$log" | head -n 1)"
    [[ -n "$ADDR" ]] && return 0
    kill -0 "$PID" 2>/dev/null || fail "appd exited early: $(cat "$log")"
    sleep 0.1
  done
  fail "appd never reported its address: $(cat "$log")"
}

# schema_state DB prints the migration versions and schema_created_at.
schema_state() {
  sqlite3 "$1" "SELECT group_concat(version) FROM schema_migrations; SELECT value FROM app_meta WHERE key = 'schema_created_at';"
}

mkdir -p "$WORK/live" "$WORK/backups" "$WORK/restored"

step "creating a database by starting appd"
start_appd "$WORK/live/appd.db"
stop_appd
BEFORE="$(schema_state "$WORK/live/appd.db")"
echo "schema before: $(echo "$BEFORE" | tr '\n' ' ')"

step "backing up while appd serves"
start_appd "$WORK/live/appd.db"
"$APPD" backup -db "$WORK/live/appd.db" -dir "$WORK/backups" -keep 3
stop_appd
LATEST="$(find "$WORK/backups" -name 'appd-*.db' | sort | tail -n 1)"
[[ -n "$LATEST" ]] || fail "no backup was written"
echo "latest backup: $(basename "$LATEST")"

step "restoring into a fresh path"
"$APPD" restore -backup "$LATEST" -db "$WORK/restored/appd.db"
AFTER="$(schema_state "$WORK/restored/appd.db")"
[[ "$BEFORE" == "$AFTER" ]] || fail "schema differs: before '$BEFORE', after '$AFTER'"
echo "schema survived: $(echo "$AFTER" | tr '\n' ' ')"

step "refusing to overwrite a live database"
if "$APPD" restore -backup "$LATEST" -db "$WORK/restored/appd.db" 2>/dev/null; then
  fail "restore overwrote an existing database"
fi

step "starting appd on the restored database"
start_appd "$WORK/restored/appd.db"
CODE="$(curl -s -o /dev/null -w '%{http_code}' "http://$ADDR/healthz")"
[[ "$CODE" == "200" ]] || fail "/healthz returned $CODE, want 200"
echo "/healthz -> $CODE"
stop_appd

echo "drill passed"
