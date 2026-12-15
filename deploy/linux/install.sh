#!/usr/bin/env bash
# Install or update hostd and AssettoServer on an existing Linux server.
#
# Usage: sudo ./install.sh [--cfg DIR] [--hostd-archive FILE | --hostd-version vX.Y.Z]
#                        [--agent-url URL [--agent-credential-file FILE]]
#
#   --cfg DIR             Install server_cfg.ini, entry_list.ini and extra_cfg.yml
#                         from DIR. Needed on the first install; on later runs the
#                         installed config is kept unless --cfg is given again.
#   --hostd-archive FILE  hostd-<tag>-linux-amd64.tar.gz from a release, with that
#                         release's SHA256SUMS in the same folder. For servers
#                         that can't reach GitHub.
#   --hostd-version TAG   hostd release to download (default below).
#   --agent-url URL       appd base URL to connect this server to (issues #61, #132).
#                         On its own, hostd pairs by code: it prints a code to
#                         `journalctl -u hostd -f`, and an owner enters it in the
#                         portal under Servers -> Add server. With
#                         --agent-credential-file it uses that credential instead.
#                         Either way it is added to hostd through a systemd
#                         drop-in, leaving hostd.service itself alone. The URL
#                         must be https://, or http:// for a loopback host, a
#                         Tailscale address or a *.ts.net name.
#   --agent-credential-file FILE
#                         credential minted for this server by a platform admin
#                         (needs --agent-url); installed as
#                         /etc/hostd-agent-credential (mode 600).
#
# Safe to re-run: it converges to the same end state, and restarts hostd only
# when something it installs changed. Tested on Ubuntu 24.04. See README.md.
set -euo pipefail

HOSTD_VERSION="v0.5.4"
REPO="zerosoul13/asetto-corsa-hosting"
# AssettoServer is pinned with its checksum: its releases publish no SHA256SUMS.
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=./assettoserver.env
source "$HERE/assettoserver.env"
# shellcheck source=./agent-url.sh
source "$HERE/agent-url.sh"

PREFIX="/opt/assettoserver"
BIN="/usr/local/bin/hostd"
UNIT="/etc/systemd/system/hostd.service"
DROPIN_DIR="/etc/systemd/system/hostd.service.d"
DROPIN="$DROPIN_DIR/agent.conf"
CREDENTIAL_DEST="/etc/hostd-agent-credential"
SERVICE_USER="acserver"

cfg_dir=""
hostd_archive=""
agent_url=""
agent_credential_file=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --cfg) cfg_dir="${2:?--cfg needs a directory}"; shift 2 ;;
    --hostd-archive) hostd_archive="${2:?--hostd-archive needs a file}"; shift 2 ;;
    --hostd-version) HOSTD_VERSION="${2:?--hostd-version needs a tag}"; shift 2 ;;
    --agent-url) agent_url="${2:?--agent-url needs a URL}"; shift 2 ;;
    --agent-credential-file) agent_credential_file="${2:?--agent-credential-file needs a file}"; shift 2 ;;
    -h|--help) awk 'NR>1 && /^set -euo pipefail/{exit} NR>1' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

log() { printf '==> %s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

# A credential file needs a URL to go with it; a URL alone means pair by code.
# The URL must not send a credential in clear text except over loopback or the
# tailnet. Check first, before anything else, so a wrong flag fails fast.
if [[ -n "$agent_credential_file" && -z "$agent_url" ]]; then
  die "--agent-credential-file needs --agent-url"
fi
if [[ -n "$agent_url" ]]; then
  url_error="$(agent_url_error "$agent_url")" || die "$url_error"
  [[ -z "$agent_credential_file" || -f "$agent_credential_file" ]] || die "$agent_credential_file not found"
fi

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

# Enrollment lives in a drop-in, so hostd.service stays exactly as shipped. A
# drop-in cannot append to ExecStart, so it clears it and restates the shipped
# line with -agent added, plus -agent-credential-file when one was given. Without
# --agent-url the drop-in is left as it is.
paired_by_code=0
if [[ -n "$agent_url" ]]; then
  log "Connecting this server to appd at $agent_url"
  if [[ -n "$agent_credential_file" ]]; then
    if ! cmp -s "$agent_credential_file" "$CREDENTIAL_DEST"; then
      install -m 600 -o "$SERVICE_USER" "$agent_credential_file" "$CREDENTIAL_DEST"; changed=1
    else
      chown "$SERVICE_USER" "$CREDENTIAL_DEST"
      chmod 600 "$CREDENTIAL_DEST"
    fi
  else
    paired_by_code=1
  fi
  install -d -m 755 "$DROPIN_DIR"
  exec_line="$(sed -n 's/^ExecStart=//p' "$HERE/hostd.service")"
  [[ -n "$exec_line" ]] || die "hostd.service has no ExecStart line"
  rendered="$(mktemp)"
  render_agent_dropin "$exec_line" "$agent_url" \
    "$([[ -n "$agent_credential_file" ]] && echo "$CREDENTIAL_DEST")" > "$rendered"
  if ! cmp -s "$rendered" "$DROPIN"; then
    install -m 644 "$rendered" "$DROPIN"; changed=1
  fi
  rm -f "$rendered"
fi

systemctl daemon-reload
systemctl enable -q hostd

if (( changed )) || ! systemctl is-active -q hostd; then
  log "Restarting hostd"
  systemctl restart hostd
else
  log "Nothing changed; hostd keeps running"
fi

if (( paired_by_code )); then
  log "Pair this server: run 'journalctl -u hostd -f' to see its code, then enter it in the portal under Servers -> Add server (a code lasts 10 minutes; 'systemctl restart hostd' prints a new one)"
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
