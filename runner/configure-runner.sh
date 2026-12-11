#!/usr/bin/env bash
set -euo pipefail

: "${REPOSITORY_URL:?REPOSITORY_URL is required}"
: "${RUNNER_NAME:?RUNNER_NAME is required}"
: "${RUNNER_LABELS:?RUNNER_LABELS is required}"

runner_home="${RUNNER_HOME:-/home/runner/actions-runner}"
cd "$runner_home"

if [[ ! -x ./run.sh ]]; then
    cp -R /opt/actions-runner/. "$runner_home"/
fi

if [[ -f .runner ]]; then
    echo "Runner is already configured."
    exit 0
fi

registration_token="$(cat /run/secrets/runner-registration-token)"
if [[ -z "$registration_token" ]]; then
    echo "Runner registration token is empty." >&2
    exit 1
fi

mkdir -p /tmp/home /tmp/_work
./config.sh \
    --url "$REPOSITORY_URL" \
    --token "$registration_token" \
    --name "$RUNNER_NAME" \
    --labels "$RUNNER_LABELS" \
    --work /tmp/_work \
    --unattended
unset registration_token
