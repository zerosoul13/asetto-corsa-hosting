#!/usr/bin/env bash
# Install or update appd, the platform server, as a hardened systemd service.
#
# Usage: sudo ./install-appd.sh [--appd-archive FILE | --appd-version vX.Y.Z]
#
#   --appd-archive FILE  appd-<tag>-linux-amd64.tar.gz from a release, with that
#                        release's SHA256SUMS in the same folder. For servers
#                        that can't reach GitHub.
#   --appd-version TAG   appd release to download (default below).
#
# Safe to re-run: it converges to the same end state and restarts appd only when
# the binary or unit changed. It writes /etc/appd/appd.env from the example only
# when that file is missing, and never overwrites your config. See README.md.
set -euo pipefail

APPD_VERSION="v0.3.0"
REPO="zerosoul13/asetto-corsa-hosting"
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

BIN="/usr/local/bin/appd"
UNIT="/etc/systemd/system/appd.service"
CONF_DIR="/etc/appd"
ENV_FILE="$CONF_DIR/appd.env"
SERVICE_USER="appd"

appd_archive=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --appd-archive) appd_archive="${2:?--appd-archive needs a file}"; shift 2 ;;
    --appd-version) APPD_VERSION="${2:?--appd-version needs a tag}"; shift 2 ;;
    -h|--help) sed -n '2,14p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

log() { printf '==> %s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

[[ $EUID -eq 0 ]] || die "run as root (sudo $0 ...)"
[[ "$(uname -m)" == "x86_64" ]] || die "only x86_64 is supported (got $(uname -m))"
command -v systemctl >/dev/null || die "systemd is required"
command -v curl >/dev/null || die "curl is required"
[[ -f "$HERE/appd.service" ]] || die "appd.service not found next to this script"
[[ -f "$HERE/examples/appd.env.example" ]] || die "examples/appd.env.example not found next to this script"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

if [[ -n "$appd_archive" ]]; then
  log "Using appd from $appd_archive"
  appd_tgz="$(basename "$appd_archive")"
  sums="$(dirname "$appd_archive")/SHA256SUMS"
  [[ -f "$sums" ]] || die "SHA256SUMS not found next to $appd_archive (download it from the same release)"
  cp "$appd_archive" "$work/$appd_tgz"; cp "$sums" "$work/SHA256SUMS"
else
  log "Downloading appd $APPD_VERSION"
  appd_tgz="appd-${APPD_VERSION}-linux-amd64.tar.gz"
  base="https://github.com/$REPO/releases/download/$APPD_VERSION"
  if ! curl -fsSL -o "$work/$appd_tgz" "$base/$appd_tgz" || ! curl -fsSL -o "$work/SHA256SUMS" "$base/SHA256SUMS"; then
    die "could not download appd $APPD_VERSION; check the tag, or download the release elsewhere and pass --appd-archive"
  fi
fi
grep -q " $appd_tgz\$" "$work/SHA256SUMS" || die "$appd_tgz is not listed in SHA256SUMS"
(cd "$work" && grep " $appd_tgz\$" SHA256SUMS | sha256sum -c --quiet -) || die "appd checksum mismatch"
tar -xzf "$work/$appd_tgz" -C "$work" appd

id "$SERVICE_USER" >/dev/null 2>&1 ||
  useradd --system --home-dir /var/lib/appd --no-create-home --shell /usr/sbin/nologin "$SERVICE_USER"

changed=0
if ! cmp -s "$work/appd" "$BIN"; then
  install -m 755 "$work/appd" "$BIN"; changed=1
fi
log "appd $("$BIN" -version 2>/dev/null || echo "$APPD_VERSION")"

# root:appd 0750 lets appd read its files and nobody else; appd cannot rewrite them.
install -d -m 750 -o root -g "$SERVICE_USER" "$CONF_DIR"
# Secret files the operator adds later: fix owner and mode on every run.
for f in "$CONF_DIR"/*.pem "$CONF_DIR"/*secret* "$CONF_DIR"/platform-admins; do
  [[ -f "$f" ]] || continue
  chown "$SERVICE_USER:$SERVICE_USER" "$f"; chmod 600 "$f"
done

fresh_env=0
if [[ ! -f "$ENV_FILE" ]]; then
  install -m 640 -o root -g "$SERVICE_USER" "$HERE/examples/appd.env.example" "$ENV_FILE"
  fresh_env=1
  log "Wrote $ENV_FILE from the example"
fi

if ! cmp -s "$HERE/appd.service" "$UNIT"; then
  install -m 644 "$HERE/appd.service" "$UNIT"; changed=1
fi
systemctl daemon-reload
systemctl enable -q appd

if (( fresh_env )); then
  log "Edit $ENV_FILE, add the files it names to $CONF_DIR, then run this script again."
  log "Not starting appd: the example values are placeholders."
  exit 0
fi

if (( changed )) || ! systemctl is-active -q appd; then
  log "Restarting appd"
  systemctl restart appd
else
  log "Nothing changed; appd keeps running"
fi

# Probe the address and scheme appd was configured with. With -tls-cert, /healthz
# is https and the certificate names the public host, so skip the name check.
args="$(grep -v '^#' "$ENV_FILE" | tr -d '\n' | sed 's/[\\"]//g')"
listen="$(grep -o -e '-listen [^ ]*' <<<"$args" | cut -d' ' -f2 || true)"
listen="${listen:-127.0.0.1:8090}"
host="${listen%:*}"
[[ -n "$host" && "$host" != "0.0.0.0" && "$host" != "[::]" ]] || host="127.0.0.1"
port="${listen##*:}"
scheme="http"
if grep -q -e '-tls-cert' <<<"$args"; then scheme="https"; fi
url="$scheme://$host:$port/healthz"

log "Waiting for appd to answer $url"
for _ in $(seq 1 30); do
  if curl -fsSk "$url" >/dev/null 2>&1; then
    log "appd is healthy"
    exit 0
  fi
  sleep 1
done
die "appd did not become healthy within 30 seconds: journalctl -u appd -e"
