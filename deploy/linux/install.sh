#!/usr/bin/env bash
# Install or update hostd and AssettoServer on an existing Linux server.
#
# Usage: sudo ./install.sh [--cfg DIR] [--hostd-archive FILE | --hostd-version vX.Y.Z]
#
#   --cfg DIR             Install server_cfg.ini, entry_list.ini and extra_cfg.yml
#                         from DIR. Needed on the first install; on later runs the
#                         installed config is kept unless --cfg is given again.
#   --hostd-archive FILE  hostd-<tag>-linux-amd64.tar.gz from a release, with that
#                         release's SHA256SUMS in the same folder. For servers
#                         that can't reach GitHub.
#   --hostd-version TAG   hostd release to download (default below).
#
# Safe to re-run: it converges to the same end state, and restarts hostd only
# when something it installs changed. Tested on Ubuntu 24.04. See README.md.
set -euo pipefail

HOSTD_VERSION="v0.1.1"
REPO="zerosoul13/asetto-corsa-hosting"
# AssettoServer is pinned with its checksum: its releases publish no SHA256SUMS.
AS_VERSION="v0.0.54"
AS_SHA256="1067344bd8a98e1fa3575c43a55dcc9ce64f4da20ae6db6da335715e4187e36f"
AS_URL="https://github.com/compujuckel/AssettoServer/releases/download/${AS_VERSION}/assetto-server-linux-x64.tar.gz"

PREFIX="/opt/assettoserver"
BIN="/usr/local/bin/hostd"
UNIT="/etc/systemd/system/hostd.service"
SERVICE_USER="acserver"
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

cfg_dir=""
hostd_archive=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --cfg) cfg_dir="${2:?--cfg needs a directory}"; shift 2 ;;
    --hostd-archive) hostd_archive="${2:?--hostd-archive needs a file}"; shift 2 ;;
    --hostd-version) HOSTD_VERSION="${2:?--hostd-version needs a tag}"; shift 2 ;;
    -h|--help) sed -n '2,18p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

log() { printf '==> %s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

[[ $EUID -eq 0 ]] || die "run as root (sudo $0 ...)"
[[ "$(uname -m)" == "x86_64" ]] || die "only x86_64 is supported (got $(uname -m))"
command -v apt-get >/dev/null || die "apt-get not found: on other distributions install libicu, curl and tar, then follow README.md by hand"
[[ -f "$HERE/hostd.service" ]] || die "hostd.service not found next to this script"

# Check the config before touching the system, so a bad --cfg changes nothing.
if [[ -n "$cfg_dir" ]]; then
  for f in server_cfg.ini entry_list.ini extra_cfg.yml; do
    [[ -f "$cfg_dir/$f" ]] || die "$cfg_dir/$f is missing (see examples/cfg/)"
  done
  admin_pw="$(sed -n 's/^ADMIN_PASSWORD=//p' "$cfg_dir/server_cfg.ini" | tr -d '\r')"
  [[ "$admin_pw" != "CHANGE_ME" ]] || die "set ADMIN_PASSWORD in $cfg_dir/server_cfg.ini"
  (( ${#admin_pw} >= 8 )) || die "ADMIN_PASSWORD in $cfg_dir/server_cfg.ini must be at least 8 characters (AssettoServer refuses shorter)"
elif [[ ! -f "$PREFIX/cfg/server_cfg.ini" ]]; then
  die "no config installed yet: pass --cfg DIR (start from $HERE/examples/cfg)"
fi

log "Installing packages"
apt-get update -qq
DEBIAN_FRONTEND=noninteractive apt-get install -y -qq ca-certificates curl tar libicu74 >/dev/null 2>&1 ||
  DEBIAN_FRONTEND=noninteractive apt-get install -y -qq ca-certificates curl tar libicu-dev >/dev/null

id "$SERVICE_USER" >/dev/null 2>&1 ||
  useradd --system --home "$PREFIX" --shell /usr/sbin/nologin "$SERVICE_USER"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
changed=0

if [[ -n "$hostd_archive" ]]; then
  log "Using hostd from $hostd_archive"
  hostd_tgz="$(basename "$hostd_archive")"
  sums="$(dirname "$hostd_archive")/SHA256SUMS"
  [[ -f "$sums" ]] || die "SHA256SUMS not found next to $hostd_archive (download it from the same release)"
  cp "$hostd_archive" "$work/$hostd_tgz"; cp "$sums" "$work/SHA256SUMS"
else
  log "Downloading hostd $HOSTD_VERSION"
  hostd_tgz="hostd-${HOSTD_VERSION}-linux-amd64.tar.gz"
  base="https://github.com/$REPO/releases/download/$HOSTD_VERSION"
  curl -fsSL -o "$work/$hostd_tgz" "$base/$hostd_tgz" && curl -fsSL -o "$work/SHA256SUMS" "$base/SHA256SUMS" ||
    die "could not download hostd $HOSTD_VERSION; check the tag, or download the release elsewhere and pass --hostd-archive (README.md)"
fi
grep -q " $hostd_tgz\$" "$work/SHA256SUMS" || die "$hostd_tgz is not listed in SHA256SUMS"
(cd "$work" && grep " $hostd_tgz\$" SHA256SUMS | sha256sum -c --quiet -) || die "hostd checksum mismatch"
tar -xzf "$work/$hostd_tgz" -C "$work" hostd
if ! cmp -s "$work/hostd" "$BIN"; then
  install -m 755 "$work/hostd" "$BIN"; changed=1
fi
# Releases before v0.2.1 have no -version flag; a rollback must not abort here.
log "hostd $("$BIN" -version 2>/dev/null || echo "$HOSTD_VERSION (no -version flag)")"

log "Downloading AssettoServer $AS_VERSION"
curl -fsSL -o "$work/as.tgz" "$AS_URL"
echo "$AS_SHA256  $work/as.tgz" | sha256sum -c --quiet - || die "AssettoServer checksum mismatch"
stamp="$PREFIX/.assettoserver-version"
if [[ "$(cat "$stamp" 2>/dev/null)" != "$AS_VERSION" ]]; then
  # Stop first: the binary must not be replaced under a running server.
  systemctl stop hostd 2>/dev/null || true
  install -d -m 755 "$PREFIX"
  tar -xzf "$work/as.tgz" -C "$PREFIX"
  echo "$AS_VERSION" > "$stamp"
  changed=1
fi

if [[ -n "$cfg_dir" ]]; then
  log "Installing config from $cfg_dir"
  install -d -m 750 "$PREFIX/cfg"
  for f in server_cfg.ini entry_list.ini extra_cfg.yml; do
    if ! cmp -s "$cfg_dir/$f" "$PREFIX/cfg/$f"; then
      install -m 640 "$cfg_dir/$f" "$PREFIX/cfg/$f"; changed=1
    fi
  done
fi
for f in admins.txt blacklist.txt whitelist.txt; do
  [[ -f "$PREFIX/$f" ]] || install -m 640 /dev/null "$PREFIX/$f"
done
chown -R "$SERVICE_USER:$SERVICE_USER" "$PREFIX"

if ! cmp -s "$HERE/hostd.service" "$UNIT"; then
  install -m 644 "$HERE/hostd.service" "$UNIT"; changed=1
fi
systemctl daemon-reload
systemctl enable -q hostd

if (( changed )) || ! systemctl is-active -q hostd; then
  log "Restarting hostd"
  systemctl restart hostd
else
  log "Nothing changed; hostd keeps running"
fi

log "Waiting for the game server to report ready"
for _ in $(seq 1 60); do
  status="$(curl -fsS 127.0.0.1:8080/api/status 2>/dev/null || true)"
  if grep -q '"state":"Running"' <<<"$status"; then
    log "Running. Invite links (use the tailnet one over Tailscale):"
    grep -o '"[a-zA-Z]*[iI]nvite":"[^"]*"' <<<"$status" | sed 's/\\u0026/\&/g; s/^/    /'
    log "Admin screen: ssh -L 8080:127.0.0.1:8080 <user>@<this server>, then http://localhost:8080"
    exit 0
  fi
  sleep 2
done
die "hostd did not report Running within 2 minutes: journalctl -u hostd -e"
