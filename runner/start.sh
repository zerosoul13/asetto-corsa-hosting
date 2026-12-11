#!/usr/bin/env bash
set -euo pipefail

container_name="${RUNNER_CONTAINER_NAME:-assetto-corsa-github-runner}"

if ! command -v podman >/dev/null 2>&1; then
    echo "Podman is required to start the runner." >&2
    exit 1
fi
if ! podman container exists "$container_name"; then
    echo "Runner container '$container_name' is not deployed; run ./runner/deploy.sh first." >&2
    exit 1
fi

running="$(podman inspect --format '{{.State.Running}}' "$container_name")"
if [[ "$running" == "true" ]]; then
    echo "Runner container '$container_name' is already running."
    exit 0
fi

podman start "$container_name" >/dev/null
echo "Started runner container '$container_name'."
