#!/usr/bin/env bash
set -euo pipefail

# Rootless Podman wants a runtime dir owned by the current user. A tmpfs mount
# is owned by root, so make one under /tmp (itself a tmpfs).
mkdir -p "$XDG_RUNTIME_DIR"
chmod 700 "$XDG_RUNTIME_DIR"
exec /usr/local/bin/runner-entrypoint
