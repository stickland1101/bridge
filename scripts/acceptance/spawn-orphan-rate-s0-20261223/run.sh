#!/usr/bin/env bash
# Spawn orphan/accounting/skip-no-followup S0 rate probe wrapper.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
CMD=(python3 "$HERE/three_rates.py")
if [[ -n "${BRIDGE_BIN:-}" ]]; then
  CMD+=(--bin "$BRIDGE_BIN")
fi
exec "${CMD[@]}" "$@"
