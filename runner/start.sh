#!/usr/bin/env bash
set -euo pipefail

usage() {
    echo "Usage: $0 [--index N]" >&2
}

if [[ $# -gt 0 ]]; then
    if [[ $# -ne 2 ]]; then
        usage
        exit 2
    fi
    if [[ "$1" != "--index" || ! "$2" =~ ^[0-9]+$ ]] || (( 10#$2 < 1 )); then
        usage
        exit 2
    fi
    index=$((10#$2))
else
    index=0
fi

if ! command -v podman >/dev/null 2>&1; then
    echo "Podman is required to start the runner." >&2
    exit 1
fi

container_names=()
if (( index > 0 )); then
    if (( index == 1 )) && [[ -n "${RUNNER_CONTAINER_NAME:-}" ]]; then
        container_names=("$RUNNER_CONTAINER_NAME")
    elif (( index == 1 )); then
        container_names=("assetto-corsa-github-runner")
    else
        container_names=("assetto-corsa-github-runner-$index")
    fi
elif [[ -n "${RUNNER_CONTAINER_NAME:-}" ]]; then
    container_names=("$RUNNER_CONTAINER_NAME")
else
    discovered_containers="$(podman ps -a \
        --filter name=assetto-corsa-github-runner \
        --format '{{.Names}}')"
    while IFS= read -r candidate; do
        if [[ "$candidate" =~ ^assetto-corsa-github-runner(-[0-9]+)?$ ]]; then
            container_names+=("$candidate")
        fi
    done <<< "$discovered_containers"
fi

if [[ ${#container_names[@]} -eq 0 ]]; then
    echo "No runner containers are deployed; run ./runner/deploy.sh first." >&2
    exit 1
fi

for container_name in "${container_names[@]}"; do
    if ! podman container exists "$container_name"; then
        echo "Runner container '$container_name' is not deployed; run ./runner/deploy.sh first." >&2
        exit 1
    fi

    running="$(podman inspect --format '{{.State.Running}}' "$container_name")"
    if [[ "$running" == "true" ]]; then
        echo "Runner container '$container_name' is already running."
        continue
    fi

    podman start "$container_name" >/dev/null
    echo "Started runner container '$container_name'."
done
