#!/usr/bin/env bash
# Build the hostd container image and prove it works (issue #129): it must reach
# "state":"Running" with examples/cfg, and `stop` must shut AssettoServer down
# within the grace period without a SIGKILL. Same idea as deploy/linux/smoke-test.sh,
# but the admin screen listens on the container's loopback, so the status is read
# from inside the container with bash's /dev/tcp (the image has no curl).
#
# Usage: bash deploy/container/smoke-test.sh
# Env:   CONTAINER_ENGINE  docker or podman (default: whichever is installed)
#        SMOKE_IMAGE       skip the build and test this image
#        SMOKE_TIMEOUT     seconds to wait for Running (default 120)
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
TIMEOUT="${SMOKE_TIMEOUT:-120}"
NAME="hostd-smoke-$$"
WORK=""
ENGINE="${CONTAINER_ENGINE:-}"

log() { printf '==> %s\n' "$*"; }

# CI logs are public and AssettoServer logs the host's public IP.
redact_ips() { sed -E 's/([0-9]{1,3}\.){3}[0-9]{1,3}/x.x.x.x/g'; }

dump_logs() {
  if [[ -n "$ENGINE" ]]; then
    printf '\n--- container log (last 60 lines) ---\n' >&2
    "$ENGINE" logs --tail 60 "$NAME" 2>&1 | redact_ips >&2 || true
  fi
}

fail() {
  printf 'error: %s\n' "$*" >&2
  dump_logs
  exit 1
}

cleanup() {
  set +e
  if [[ -n "$ENGINE" ]]; then
    "$ENGINE" rm -f "$NAME" >/dev/null 2>&1
    "$ENGINE" volume rm -f "$NAME-state" >/dev/null 2>&1
  fi
  if [[ -n "$WORK" ]]; then
    # AssettoServer creates files in cfg/ as UID 10001, which may not be ours.
    rm -rf -- "$WORK" 2>/dev/null ||
      "$ENGINE" run --rm --user 0 --volume "$WORK:/work" --entrypoint /bin/rm "${IMAGE:-hostd:smoke}" -rf /work/cfg
    rm -rf -- "$WORK"
  fi
}
trap cleanup EXIT

if [[ -z "$ENGINE" ]]; then
  for candidate in docker podman; do
    if command -v "$candidate" >/dev/null 2>&1; then ENGINE="$candidate"; break; fi
  done
fi
[[ -n "$ENGINE" ]] || fail "neither docker nor podman is installed"
[[ "$TIMEOUT" =~ ^[1-9][0-9]*$ ]] || fail "SMOKE_TIMEOUT must be a positive number of seconds"

IMAGE="${SMOKE_IMAGE:-}"
if [[ -z "$IMAGE" ]]; then
  IMAGE="hostd:smoke"
  log "Building $IMAGE with $ENGINE"
  GO_VERSION="$(tr -d '[:space:]' <"$ROOT/.go-version")"
  "$ENGINE" build -f "$HERE/Containerfile" -t "$IMAGE" \
    --build-arg "GO_VERSION=$GO_VERSION" "$ROOT"
fi

WORK="$(mktemp -d)"
cp -R "$ROOT/deploy/linux/examples/cfg" "$WORK/cfg"
admin_password="$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
sed -i "s/^ADMIN_PASSWORD=CHANGE_ME$/ADMIN_PASSWORD=$admin_password/" "$WORK/cfg/server_cfg.ini"
# UID 10001 is neither the owner nor in the owner's group. AssettoServer writes
# cfg/data_track_params.ini, so the directory must be writable by it.
chmod 755 "$WORK"
chmod 777 "$WORK/cfg"
chmod 644 "$WORK"/cfg/*

log "Starting the container"
# The flags below are the ones compose.yaml sets; the image's default command
# is used unchanged.
"$ENGINE" run --detach --name "$NAME" --init \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  --tmpfs /tmp \
  --volume "$WORK/cfg:/opt/assettoserver/cfg" \
  --volume "$NAME-state:/var/lib/assettoserver" \
  "$IMAGE" >/dev/null

probe() {
  "$ENGINE" exec "$NAME" bash -c '
    exec 3<>/dev/tcp/127.0.0.1/8080 || exit 1
    printf "GET /api/status HTTP/1.0\r\nHost: 127.0.0.1\r\n\r\n" >&3
    cat <&3'
}

log "Waiting up to ${TIMEOUT}s for hostd to report Running"
deadline=$((SECONDS + TIMEOUT))
running=false
while ((SECONDS < deadline)); do
  if status="$(probe 2>/dev/null)" &&
    grep -Eq '"state"[[:space:]]*:[[:space:]]*"Running"' <<<"$status"; then
    running=true
    break
  fi
  [[ "$("$ENGINE" inspect --format '{{.State.Running}}' "$NAME")" == true ]] ||
    fail "the container exited before hostd reported Running"
  sleep 1
done
[[ "$running" == true ]] || fail "hostd did not report Running within ${TIMEOUT}s"
log "AssettoServer is Running"

# The root filesystem is read-only, so AssettoServer's own files (admins.txt,
# logs/...) must land in the state volume through the links in the image.
"$ENGINE" exec "$NAME" bash -c 'test -e /var/lib/assettoserver/admins.txt && compgen -G "/var/lib/assettoserver/logs/*" >/dev/null' ||
  fail "AssettoServer wrote nothing to /var/lib/assettoserver"
if grep -q UnauthorizedAccessException <("$ENGINE" logs "$NAME" 2>&1); then
  fail "AssettoServer could not write a file it needs"
fi

log "Stopping with a 30s grace period"
started=$SECONDS
"$ENGINE" stop --time 30 "$NAME" >/dev/null
elapsed=$((SECONDS - started))
code="$("$ENGINE" inspect --format '{{.State.ExitCode}}' "$NAME")"
((code != 137)) || fail "the container was killed (exit 137): AssettoServer did not stop within the grace period"
((code == 0)) || fail "hostd exited with status $code after the stop signal"
((elapsed < 30)) || fail "stop took ${elapsed}s, the whole grace period"
log "Stopped cleanly in ${elapsed}s (exit 0)"
