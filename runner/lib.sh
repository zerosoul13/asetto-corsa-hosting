#!/usr/bin/env bash
# Shared helpers for the ephemeral container runner (RUNNER_KIND=container).
# Sourced by deploy.sh, start.sh, stop.sh and container/supervisor.sh; not run.
# shellcheck disable=SC2034 # variables are consumed by the scripts that source this

RUNNER_REPOSITORY="zerosoul13/asetto-corsa-hosting"
CONTAINER_RUNNER_LABELS="ac-ci-container"
CONTAINER_BASE_IMAGE="localhost/assetto-corsa-runner-base:2.339.0"
CONTAINER_RUNNER_IMAGE="localhost/assetto-corsa-runner-container:2.339.0"

# The inner (nested) rootless Podman gets this subuid/subgid range, as seen
# from inside the runner container. The image under test runs as UID 10001
# (deploy/container/Containerfile), so the range must cover at least 10001 IDs.
# Must match the ARGs in container/Containerfile (deploy passes them on).
INNER_SUBID_START="${INNER_SUBID_START:-1001}"
INNER_SUBID_SIZE="${INNER_SUBID_SIZE:-20000}"

# The runner container sees the host account as UID 0 and the host's subuid
# range as UIDs 1..N, so IDs 0..INNER_SUBID_START+INNER_SUBID_SIZE-1 must all
# be mapped for the inner range to exist.
container_required_ids() {
    echo $((INNER_SUBID_START + INNER_SUBID_SIZE))
}

# container_instance_names INDEX: sets the instance names, paths and runner name.
container_instance_names() {
    local index="$1"
    local suffix=""
    if (( index > 1 )); then
        suffix="-$index"
    fi
    container_name="${RUNNER_CONTAINER_NAME:-assetto-corsa-container-runner}$suffix"
    container_runner_name="${RUNNER_NAME:-assetto-corsa-podman-container-x64}$suffix"
    container_state_root="${RUNNER_STATE_DIR:-${XDG_STATE_HOME:-$HOME/.local/state}/ac-container-runner}"
    container_instance_dir="$container_state_root/$container_name"
    container_pidfile="$container_state_root/$container_name.pid"
    container_logfile="$container_state_root/$container_name.log"
}

# check_gh_token_file: the supervisor never uses the ambient `gh auth` login.
# It reads a fine-grained token (this repository only, Administration: write)
# from RUNNER_GH_TOKEN_FILE, which must be an owner-only regular file, like
# hostd's credential files.
check_gh_token_file() {
    local file="${RUNNER_GH_TOKEN_FILE:-}" mode
    if [[ -z "$file" ]]; then
        echo "Set RUNNER_GH_TOKEN_FILE to a file holding a fine-grained token for this repository (Administration: read and write); see docs/private-github-runner.md." >&2
        return 1
    fi
    if [[ ! -f "$file" || ! -r "$file" ]]; then
        echo "RUNNER_GH_TOKEN_FILE '$file' is missing or not a readable file." >&2
        return 1
    fi
    mode="$(stat -c %a "$file")"
    if (( (8#$mode & 8#077) != 0 )); then
        echo "RUNNER_GH_TOKEN_FILE '$file' has mode $mode; group and others must have no access (chmod 600)." >&2
        return 1
    fi
    if [[ ! -s "$file" ]]; then
        echo "RUNNER_GH_TOKEN_FILE '$file' is empty." >&2
        return 1
    fi
}

# registration_token_to_secret SECRET: requests a registration token with the
# file's token (as GH_TOKEN for this one gh process only, with an empty gh
# config dir so no stored login is used) and pipes it into a Podman secret.
registration_token_to_secret() {
    local secret="$1" token cfg
    token="$(<"$RUNNER_GH_TOKEN_FILE")"
    cfg="$container_state_root/gh-empty-config"
    mkdir -p "$cfg"
    GH_TOKEN="$token" GH_CONFIG_DIR="$cfg" GITHUB_TOKEN="" \
        gh api --method POST "repos/$RUNNER_REPOSITORY/actions/runners/registration-token" --jq .token \
        | podman secret create "$secret" - >/dev/null
}

# Refuse to run unless the host account's user namespace is big enough.
check_container_host_ids() {
    local required map total
    required="$(container_required_ids)"
    for map in uid_map gid_map; do
        total="$(podman unshare cat "/proc/self/$map" | awk '{ sum += $3 } END { print sum + 0 }')"
        if (( total < required )); then
            cat >&2 <<MSG
This account maps only $total ${map%_map} IDs in rootless Podman; the container
runner needs at least $required. The smoke test's image runs as UID 10001, so
the runner container needs a nested user namespace that covers it, and that
namespace must fit inside the one the host gives the runner container.

Fix (as root), then run 'podman system migrate' and deploy again:
  /etc/subuid:  $(id -un):100000:65536
  /etc/subgid:  $(id -un):100000:65536
Changing the range changes how this account's existing rootless images and
containers are owned: use a dedicated account for the runner (see
docs/private-github-runner.md).
MSG
            return 1
        fi
    done
}

# job_container_flags: fills the array job_flags with the flags for the
# container that runs the job. deploy.sh --self-test runs exactly these.
#
# Only what nested rootless Podman needs is granted:
#   /dev/fuse                      fuse-overlayfs storage
#   CAP_SETUID, CAP_SETGID         newuidmap and newgidmap
#   CAP_SYS_CHROOT                 buildah chroots into the image it builds
# The default seccomp profile, a private user namespace, no-new-privileges,
# a read-only root filesystem and no other capabilities are all kept. Job
# containers share the runner container's network (see container/containers.conf).
job_container_flags() {
    local instance_dir="$1"
    job_flags=(
        --security-opt=no-new-privileges
        --cap-drop=ALL
        --cap-add=SETUID
        --cap-add=SETGID
        --cap-add=SYS_CHROOT
        --device /dev/fuse
        --read-only
        --tmpfs "/tmp:rw,exec,nosuid,nodev"
        --volume "$instance_dir/runner:/ci/runner:U,Z"
        --volume "$instance_dir/storage:/ci/storage:U,Z"
        --env HOME=/tmp/home
    )
}

# wipe_instance_dir DIR: the nested storage holds files owned by subordinate
# IDs, which only a process in the user namespace can delete.
wipe_instance_dir() {
    if [[ -e "$1" ]]; then
        podman unshare rm -rf -- "$1"
    fi
}

prepare_instance_dir() {
    wipe_instance_dir "$1"
    mkdir -p "$1/runner" "$1/storage"
    chmod 700 "$1" "$1/runner" "$1/storage"
}

# container_self_test: proves, without touching GitHub, that nested rootless
# Podman works under the flags the job container uses, including the UID the
# smoke test's image runs as.
container_self_test() {
    local image="$1"
    local dir
    dir="$(mktemp -d)"
    mkdir -m 700 "$dir/runner" "$dir/storage"
    job_container_flags "$dir"
    local rc=0
    podman run --rm "${job_flags[@]}" --entrypoint /bin/bash "$image" -euc '
        mkdir -p "$XDG_RUNTIME_DIR" "$HOME"
        chmod 700 "$XDG_RUNTIME_DIR"
        podman run --rm docker.io/library/alpine:3.20 true
        echo "nested podman: run ok"
        test "$(podman run --rm --user 10001:10001 docker.io/library/alpine:3.20 id -u)" = 10001
        echo "nested podman: UID 10001 ok"
        printf "FROM docker.io/library/alpine:3.20\nRUN echo built\n" > "$HOME/Containerfile"
        podman build --quiet --file "$HOME/Containerfile" "$HOME" >/dev/null
        echo "nested podman: build ok"
    ' || rc=$?
    podman unshare rm -rf -- "$dir"
    return "$rc"
}

# container_each_index INDEX COMMAND: run COMMAND for INDEX, or for every
# deployed container runner when INDEX is 0.
container_each_index() {
    local index="$1" command="$2"
    local marker
    if (( index > 0 )); then
        "$command" "$index"
        return
    fi
    local found=false
    container_instance_names 1
    for marker in "$container_state_root"/instance-*; do
        if [[ -e "$marker" ]]; then
            found=true
            "$command" "${marker##*instance-}"
        fi
    done
    if ! $found; then
        echo "No container runners are deployed; run ./runner/deploy.sh --kind container first." >&2
        return 1
    fi
}

supervisor_pid() {
    local pid
    if [[ -r "$container_pidfile" ]]; then
        pid="$(<"$container_pidfile")"
        if [[ "$pid" =~ ^[0-9]+$ ]] && kill -0 "$pid" 2>/dev/null \
            && tr '\0' ' ' < "/proc/$pid/cmdline" 2>/dev/null | grep -q 'supervisor.sh'; then
            echo "$pid"
            return 0
        fi
    fi
    return 1
}

# supervisor_start INDEX: runs the supervisor in the background. Without
# systemd this is how the runner stays up; see docs/private-github-runner.md
# for a systemd user unit that does the same.
supervisor_start() {
    local index="$1"
    local script_dir
    script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
    container_instance_names "$index"
    if supervisor_pid >/dev/null; then
        echo "Container runner $index is already running."
        return 0
    fi
    check_gh_token_file
    mkdir -p "$container_state_root"
    chmod 700 "$container_state_root"
    touch "$container_state_root/instance-$index"
    setsid nohup "$script_dir/container/supervisor.sh" --index "$index" \
        >>"$container_logfile" 2>&1 </dev/null &
    local waited=0
    until supervisor_pid >/dev/null; do
        sleep 0.2
        waited=$((waited + 1))
        if (( waited > 50 )); then
            echo "Container runner $index did not start; see $container_logfile" >&2
            return 1
        fi
    done
    echo "Started container runner $index (log: $container_logfile)."
}

supervisor_stop() {
    local index="$1"
    local pid waited=0
    container_instance_names "$index"
    if ! pid="$(supervisor_pid)"; then
        echo "Container runner $index is not running."
        return 0
    fi
    kill -TERM "$pid"
    while kill -0 "$pid" 2>/dev/null; do
        sleep 0.5
        waited=$((waited + 1))
        if (( waited > 120 )); then
            echo "Container runner $index (pid $pid) did not stop within 60s." >&2
            return 1
        fi
    done
    echo "Stopped container runner $index."
}
