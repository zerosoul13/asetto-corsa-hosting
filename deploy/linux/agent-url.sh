# shellcheck shell=bash
# Helpers for install.sh's agent enrollment flags. Sourced, never run directly,
# so a test can exercise them without root or apt.

# agent_url_error URL: prints why URL is not an acceptable hostd -agent value
# and returns 1, or prints nothing and returns 0. It mirrors ValidateURL in
# internal/agent/client.go: https anywhere, and http only where the credential
# cannot leave the machine or a Tailscale tunnel (WireGuard encrypts that).
agent_url_error() {
  local url="$1" rest authority host
  # The URL is written into a systemd drop-in: whitespace or a control
  # character could split ExecStart or add a directive.
  [[ "$url" != *[[:space:][:cntrl:]]* ]] || { echo "--agent-url must not contain spaces or control characters"; return 1; }
  case "$url" in
    https://*) rest="${url#https://}" ;;
    http://*) rest="${url#http://}" ;;
    *) echo "--agent-url must start with https:// (or http:// for a loopback or tailnet host), got: $url"; return 1 ;;
  esac
  authority="${rest%%[/?#]*}"
  [[ -n "$authority" ]] || { echo "--agent-url has no host: $url"; return 1; }
  [[ "$authority" != *@* ]] || { echo "--agent-url must not carry a user name or password"; return 1; }
  [[ "$url" == https://* ]] && return 0

  # Plain http: take the host out of host, host:port, [v6] or [v6]:port.
  if [[ "$authority" == \[* ]]; then
    host="${authority#\[}"; host="${host%%\]*}"
  else
    host="${authority%%:*}"
  fi
  host="${host,,}"; host="${host%.}"
  if agent_host_is_local "$host"; then
    return 0
  fi
  echo "--agent-url: http:// is only allowed for a loopback host, a Tailscale address (100.64.0.0/10, fd7a:115c:a1e0::/48) or a *.ts.net name; use https:// for $host"
  return 1
}

# agent_host_is_local HOST: loopback, tailnet IP or MagicDNS name (lower case).
agent_host_is_local() {
  local host="$1" a b c d
  [[ "$host" == localhost || "$host" == ::1 ]] && return 0
  # Loopback is all of 127.0.0.0/8.
  [[ "$host" =~ ^127(\.[0-9]{1,3}){3}$ ]] && return 0
  # Tailnet IPv4 is 100.64.0.0/10: second octet 64 to 127.
  if [[ "$host" =~ ^([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})$ ]]; then
    a="${BASH_REMATCH[1]}"; b="${BASH_REMATCH[2]}"; c="${BASH_REMATCH[3]}"; d="${BASH_REMATCH[4]}"
    (( 10#$a == 100 && 10#$b >= 64 && 10#$b <= 127 && 10#$c <= 255 && 10#$d <= 255 )) && return 0
    return 1
  fi
  # Tailnet IPv6 is fd7a:115c:a1e0::/48: the first three groups are fixed.
  [[ "$host" == fd7a:115c:a1e0:* || "$host" == fd7a:115c:a1e0::* ]] && return 0
  # MagicDNS: at least one non-empty label before .ts.net.
  [[ "$host" =~ ^[a-z0-9_-]+(\.[a-z0-9_-]+)*\.ts\.net$ ]] && return 0
  return 1
}

# render_agent_dropin EXEC_LINE URL [CREDENTIAL_FILE]: prints the systemd
# drop-in. A drop-in cannot append to ExecStart, so it clears it and restates
# the shipped line. With no credential file hostd pairs by code.
render_agent_dropin() {
  local exec_line="$1" url="$2" credential="${3:-}"
  if [[ -n "$credential" ]]; then
    printf '[Service]\nExecStart=\nExecStart=%s -agent %s -agent-credential-file %s\n' "$exec_line" "$url" "$credential"
  else
    printf '[Service]\nExecStart=\nExecStart=%s -agent %s\n' "$exec_line" "$url"
  fi
}
