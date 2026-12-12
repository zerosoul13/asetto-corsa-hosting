#!/usr/bin/env bash
# Keeps one ephemeral container runner alive: register, run exactly one job,
# throw the container and its storage away, repeat. Started by deploy.sh and
# start.sh (or a systemd user unit); needs the host account's `gh` login.
set -euo pipefail

usage() {
    echo "Usage: $0 --index N" >&2
}

if [[ $# -ne 2 || "$1" != "--index" || ! "$2" =~ ^[0-9]+$ ]] || (( 10#$2 < 1 )); then
    usage
    exit 2
fi
index=$((10#$2))

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=../lib.sh
source "$script_dir/../lib.sh"
container_instance_names "$index"
image="$CONTAINER_RUNNER_IMAGE"
max_log_bytes=$((10 * 1024 * 1024))

check_gh_token_file
mkdir -p "$container_state_root"
chmod 700 "$container_state_root"
if supervisor_pid >/dev/null && [[ "$(supervisor_pid)" != "$$" ]]; then
    echo "Container runner $index is already running (pid $(supervisor_pid))." >&2
    exit 1
fi
echo "$$" > "$container_pidfile"

log() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"; }

stopping=false
child=""
secret=""
cleanup_secret() {
    if [[ -n "$secret" ]]; then
        podman secret rm "$secret" >/dev/null 2>&1 || true
        secret=""
    fi
}
cleanup_instance() {
    podman rm --force --volumes "$container_name" >/dev/null 2>&1 || true
    podman rm --force "${container_name}-configure" >/dev/null 2>&1 || true
    cleanup_secret
    wipe_instance_dir "$container_instance_dir"
}
on_term() {
    stopping=true
    log "stop requested"
    if [[ -n "$child" ]]; then
        # podman run forwards the signal to the runner, which exits.
        kill -TERM "$child" 2>/dev/null || true
    fi
}
on_exit() {
    cleanup_instance
    rm -f -- "$container_pidfile"
}
trap on_term TERM INT
trap on_exit EXIT

# wait_for CMD...: run in the background so a TERM interrupts the wait.
run_interruptible() {
    "$@" &
    child=$!
    local rc=0
    wait "$child" || rc=$?
    # A trapped signal ends the first wait early; wait again for the real exit.
    while kill -0 "$child" 2>/dev/null; do
        wait "$child" || rc=$?
    done
    child=""
    return "$rc"
}

# register runs inside an `if`, where `set -e` is off: every step is checked.
register() {
    secret="ac-container-runner-reg-$index-$$"
    # The registration token goes from gh to podman over a pipe: never an
    # argument, a variable or a log line. gh gets the PAT from the token file,
    # re-read each time so a rotated file takes effect without a restart.
    check_gh_token_file || return 1
    registration_token_to_secret "$secret" || return 1
    run_interruptible podman run --rm \
        --name "${container_name}-configure" \
        --security-opt=no-new-privileges \
        --cap-drop=ALL \
        --read-only \
        --tmpfs /tmp:rw,exec,nosuid,nodev \
        --volume "$container_instance_dir/runner:/ci/runner:U,Z" \
        --secret "${secret},target=runner-registration-token" \
        --env HOME=/tmp/home \
        --env "REPOSITORY_URL=https://github.com/$RUNNER_REPOSITORY" \
        --env "RUNNER_NAME=$container_runner_name" \
        --env "RUNNER_LABELS=$CONTAINER_RUNNER_LABELS" \
        --env RUNNER_EPHEMERAL=1 \
        --entrypoint /usr/local/bin/configure-runner \
        "$image" || return 1
    cleanup_secret
}

delay=0
while ! $stopping; do
    cleanup_instance
    if [[ -f "$container_logfile" ]] && (( $(stat -c %s "$container_logfile") > max_log_bytes )); then
        : > "$container_logfile"
    fi
    prepare_instance_dir "$container_instance_dir"

    rc=0
    log "registering $container_runner_name (ephemeral, labels: $CONTAINER_RUNNER_LABELS)"
    if register; then
        job_container_flags "$container_instance_dir"
        log "waiting for one job"
        run_interruptible podman run \
            --name "$container_name" \
            --stop-timeout 30 \
            "${job_flags[@]}" \
            "$image" || rc=$?
    else
        rc=$?
    fi
    cleanup_instance
    $stopping && break

    if (( rc == 0 )); then
        delay=0
        log "job finished; recreating the runner"
    else
        delay=$(( delay == 0 ? 10 : (delay * 2 > 300 ? 300 : delay * 2) ))
        log "runner exited with status $rc; retrying in ${delay}s"
        sleep "$delay" &
        child=$!
        wait "$child" || true
        child=""
    fi
done
log "stopped"
