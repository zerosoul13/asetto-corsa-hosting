#!/usr/bin/env bash
set -euo pipefail

repository="zerosoul13/asetto-corsa-hosting"
runner_name="${RUNNER_NAME:-assetto-corsa-podman-x64}"
runner_labels="${RUNNER_LABELS:-ac-ci}"
container_name="${RUNNER_CONTAINER_NAME:-assetto-corsa-github-runner}"
volume_name="${RUNNER_VOLUME_NAME:-assetto-corsa-github-runner-state}"
image="localhost/assetto-corsa-runner:2.339.0"
secret_name="runner-registration-$$"
preflight_volume="${volume_name}-preflight-$$-$(date +%s)"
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
if ! gh auth status --hostname github.com >/dev/null 2>&1; then
    echo "Authenticate gh with repository administration access before deploying." >&2
    exit 1
fi
if podman container exists "$container_name"; then
    echo "Container '$container_name' already exists; inspect it instead of replacing it." >&2
    exit 1
fi

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
podman build --file "$script_dir/Containerfile" --tag "$image" "$script_dir"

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

podman volume create "$volume_name" >/dev/null

registration_token="$(gh api --method POST \
    "repos/$repository/actions/runners/registration-token" --jq .token)"
printf '%s' "$registration_token" | podman secret create "$secret_name" -
unset registration_token

cleanup_secret() {
    podman secret rm "$secret_name" >/dev/null 2>&1 || true
}
trap cleanup_secret EXIT

podman run --rm \
    --name "${container_name}-configure" \
    --userns=host \
    --user "$runner_uid:$runner_gid" \
    --security-opt=no-new-privileges \
    --cap-drop=ALL \
    --read-only \
    --tmpfs /tmp:rw,exec,nosuid,nodev \
    --volume "${volume_name}:/home/runner/actions-runner:Z" \
    --secret "${secret_name},target=runner-registration-token" \
    --env HOME=/tmp/home \
    --env "REPOSITORY_URL=https://github.com/$repository" \
    --env "RUNNER_NAME=$runner_name" \
    --env "RUNNER_LABELS=$runner_labels" \
    --entrypoint /usr/local/bin/configure-runner \
    "$image"

cleanup_secret
trap - EXIT

podman run --detach \
    --name "$container_name" \
    --restart=unless-stopped \
    --userns=host \
    --user "$runner_uid:$runner_gid" \
    --security-opt=no-new-privileges \
    --cap-drop=ALL \
    --read-only \
    --tmpfs /tmp:rw,exec,nosuid,nodev \
    --volume "${volume_name}:/home/runner/actions-runner:Z" \
    --env HOME=/tmp/home \
    "$image"

echo "Runner '$runner_name' deployed. Check it with: podman logs $container_name"
