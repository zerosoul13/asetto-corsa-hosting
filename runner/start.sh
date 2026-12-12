#!/usr/bin/env bash
set -euo pipefail

usage() {
    echo "Usage: $0 [--kind standard|container] [--index N]" >&2
}

kind="${RUNNER_KIND:-standard}"
index=0
while [[ $# -gt 0 ]]; do
    case "$1" in
        --index)
            if [[ $# -lt 2 || ! "$2" =~ ^[0-9]+$ ]] || (( 10#$2 < 1 )); then
                usage
                exit 2
            fi
            index=$((10#$2))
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

if ! command -v podman >/dev/null 2>&1; then
    echo "Podman is required to start the runner." >&2
    exit 1
fi

if [[ "$kind" == "container" ]]; then
    script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
    # shellcheck source=lib.sh
    source "$script_dir/lib.sh"
    container_each_index "$index" supervisor_start
    exit 0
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
