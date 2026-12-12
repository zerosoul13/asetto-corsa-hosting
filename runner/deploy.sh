#!/usr/bin/env bash
set -euo pipefail

usage() {
    cat >&2 <<'MSG'
Usage: deploy.sh [--kind standard|container] [--count N] [--self-test]

  --kind       standard (default, label ac-ci) or container (ephemeral,
               label ac-ci-container, can build and run containers).
               RUNNER_KIND sets the default.
  --count N    number of runners to deploy
  --self-test  container kind only: build the image and prove nested Podman
               works with the job flags, without contacting GitHub; deploys nothing
MSG
}

kind="${RUNNER_KIND:-standard}"
count=1
self_test=false
while [[ $# -gt 0 ]]; do
    case "$1" in
        --count)
            if [[ $# -lt 2 || ! "$2" =~ ^[0-9]+$ ]] || (( 10#$2 < 1 )); then
                usage
                exit 2
            fi
            count=$((10#$2))
            shift 2
            ;;
        --kind)
            if [[ $# -lt 2 ]]; then
                usage
                exit 2
            fi
            kind="$2"
            shift 2
            ;;
        --self-test)
            self_test=true
            shift
            ;;
        *)
            usage
            exit 2
            ;;
    esac
done
if [[ "$kind" != "standard" && "$kind" != "container" ]]; then
    echo "Unknown runner kind '$kind'; use standard or container." >&2
    usage
    exit 2
fi
if $self_test && [[ "$kind" != "container" ]]; then
    echo "--self-test applies to --kind container only." >&2
    exit 2
fi

if (( count > 1 )) && {
    [[ -v RUNNER_NAME ]] || [[ -v RUNNER_CONTAINER_NAME ]] \
        || [[ -v RUNNER_VOLUME_NAME ]] || [[ -v RUNNER_LABELS ]]
}; then
    echo "Runner environment overrides cannot be used with --count greater than 1." >&2
    exit 2
fi
if [[ "$kind" == "container" && -v RUNNER_LABELS ]]; then
    echo "The container runner's label is fixed (ac-ci-container); RUNNER_LABELS cannot be set." >&2
    exit 2
fi

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
source "$script_dir/lib.sh"

repository="$RUNNER_REPOSITORY"
runner_name="${RUNNER_NAME:-assetto-corsa-podman-x64}"
runner_labels="${RUNNER_LABELS:-ac-ci}"
container_name="${RUNNER_CONTAINER_NAME:-assetto-corsa-github-runner}"
volume_name="${RUNNER_VOLUME_NAME:-assetto-corsa-github-runner-state}"
image="localhost/assetto-corsa-runner:2.339.0"
runner_uid="$(id -u)"
runner_gid="$(id -g)"

if [[ "$EUID" -eq 0 ]]; then
    echo "Run this script as a non-root user with rootless Podman." >&2
    exit 1
fi
if [[ "$(uname -m)" != "x86_64" ]]; then
    echo "This runner image is for x86_64 hosts; found $(uname -m)." >&2
    exit 1
fi
for command in gh podman; do
    if ! command -v "$command" >/dev/null 2>&1; then
        echo "Required command not found: $command" >&2
        exit 1
    fi
done
if ! $self_test && [[ "$kind" == "standard" ]] && ! gh auth status --hostname github.com >/dev/null 2>&1; then
    echo "Authenticate gh with repository administration access before deploying." >&2
    exit 1
fi

if [[ "$kind" == "container" ]]; then
    check_container_host_ids
    if [[ ! -c /dev/fuse ]]; then
        echo "/dev/fuse is missing; nested rootless Podman needs it for fuse-overlayfs." >&2
        exit 1
    fi
    # The variant image is built on the standard runner image, so the pinned
    # and checksummed Actions runner archive is verified in one place. It gets
    # its own tag so this never replaces the image the standard runners use.
    podman build --file "$script_dir/Containerfile" --tag "$CONTAINER_BASE_IMAGE" "$script_dir"
    podman build --file "$script_dir/container/Containerfile" \
        --build-arg "BASE_IMAGE=$CONTAINER_BASE_IMAGE" \
        --build-arg "INNER_SUBID_START=$INNER_SUBID_START" \
        --build-arg "INNER_SUBID_SIZE=$INNER_SUBID_SIZE" \
        --tag "$CONTAINER_RUNNER_IMAGE" "$script_dir"
    if ! container_self_test "$CONTAINER_RUNNER_IMAGE"; then
        echo "Nested Podman did not work under the container runner's flags (see above)." >&2
        echo "An error from the UID 10001 step (setgroups, setresuid, lchown: invalid argument) means the subuid/subgid range is too small." >&2
        exit 1
    fi
    if $self_test; then
        echo "Self-test passed; nothing was deployed."
        exit 0
    fi
    check_gh_token_file
    for ((index = 1; index <= count; index++)); do
        supervisor_start "$index"
    done
    exit 0
fi

podman build --file "$script_dir/Containerfile" --tag "$image" "$script_dir"

preflight_volume="${volume_name}-preflight-$$-$(date +%s)"
podman volume create "$preflight_volume" >/dev/null
cleanup_preflight_volume() {
    podman volume rm "$preflight_volume" >/dev/null 2>&1 || true
}
trap cleanup_preflight_volume EXIT
if ! podman run --rm \
    --userns=host \
    --user "$runner_uid:$runner_gid" \
    --volume "$preflight_volume:/runner-state:Z" \
    --entrypoint /bin/bash \
    "$image" -c 'test -w /runner-state'; then
    echo "Podman could not start the runner as the host account with a writable volume." >&2
    exit 1
fi
cleanup_preflight_volume
trap - EXIT

# The registration secret being created, if any. Global so the EXIT trap can
# still name it when a failure exits from inside deploy_runner.
current_secret=""
cleanup_secret() {
    if [[ -n "$current_secret" ]]; then
        podman secret rm "$current_secret" >/dev/null 2>&1 || true
        current_secret=""
    fi
}
trap cleanup_secret EXIT

deploy_runner() {
    local index="$1"
    local indexed_runner_name="$runner_name"
    local indexed_container_name="$container_name"
    local indexed_volume_name="$volume_name"
    local registration_token

    if (( index > 1 )); then
        indexed_runner_name="${runner_name}-$index"
        indexed_container_name="${container_name}-$index"
        indexed_volume_name="${volume_name}-$index"
    fi

    if podman container exists "$indexed_container_name"; then
        echo "runner $index already deployed, skipping"
        return
    fi

    # A deploy that failed after this point left the volume behind; reuse it.
    # configure-runner skips registration if the volume already holds one.
    if ! podman volume exists "$indexed_volume_name"; then
        podman volume create "$indexed_volume_name" >/dev/null
    fi
    registration_token="$(gh api --method POST \
        "repos/$repository/actions/runners/registration-token" --jq .token)"
    current_secret="runner-registration-$$-$index"
    printf '%s' "$registration_token" | podman secret create "$current_secret" - >/dev/null
    unset registration_token

    podman run --rm \
        --name "${indexed_container_name}-configure" \
        --userns=host \
        --user "$runner_uid:$runner_gid" \
        --security-opt=no-new-privileges \
        --cap-drop=ALL \
        --read-only \
        --tmpfs /tmp:rw,exec,nosuid,nodev \
        --volume "${indexed_volume_name}:/home/runner/actions-runner:Z" \
        --secret "${current_secret},target=runner-registration-token" \
        --env HOME=/tmp/home \
        --env "REPOSITORY_URL=https://github.com/$repository" \
        --env "RUNNER_NAME=$indexed_runner_name" \
        --env "RUNNER_LABELS=$runner_labels" \
        --entrypoint /usr/local/bin/configure-runner \
        "$image"

    cleanup_secret

    podman run --detach \
        --name "$indexed_container_name" \
        --restart=unless-stopped \
        --userns=host \
        --user "$runner_uid:$runner_gid" \
        --security-opt=no-new-privileges \
        --cap-drop=ALL \
        --read-only \
        --tmpfs /tmp:rw,exec,nosuid,nodev \
        --volume "${indexed_volume_name}:/home/runner/actions-runner:Z" \
        --env HOME=/tmp/home \
        "$image"

    echo "Runner '$indexed_runner_name' deployed. Check it with: podman logs $indexed_container_name"
}

for ((index = 1; index <= count; index++)); do
    deploy_runner "$index"
done
