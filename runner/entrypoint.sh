#!/usr/bin/env bash
set -euo pipefail

runner_home="${RUNNER_HOME:-/home/runner/actions-runner}"
if [[ ! -f "$runner_home/.runner" ]]; then
    echo "Runner is not configured. Run runner/deploy.sh on the host." >&2
    exit 1
fi

mkdir -p /tmp/home /tmp/_work /tmp/toolcache
exec "$runner_home/run.sh"
