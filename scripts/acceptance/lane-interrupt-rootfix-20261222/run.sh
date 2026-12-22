#!/usr/bin/env bash
# LANE-INTERRUPT S0 fail-first acceptance wrapper.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
if [[ -n "${BRIDGE_BIN:-}" ]]; then
  exec python3 "$HERE/acceptance.py" --bin "$BRIDGE_BIN" "$@"
fi
exec python3 "$HERE/acceptance.py" "$@"
