#!/usr/bin/env bash
# Ensure the Colab runtime has the ACP adapters, CLI prerequisites and the
# /home/collin/bridge symlink. Idempotent: repeat runs only stat/sha256.
#
#   bridge artifacts ensure -backend colab -v
#
# The manifest lives in internal/artifact/colab.json (built into the binary);
# override it with ~/.config/bridge/artifacts.json or -manifest.
set -euo pipefail

BRIDGE="${BRIDGE_BIN:-/home/collin/.local/bin/bridge}"
command -v "$BRIDGE" >/dev/null 2>&1 || { echo "bridge not found: $BRIDGE" >&2; exit 2; }

if ! "$BRIDGE" sched colab 2>/dev/null | grep -q 'admit: *true'; then
  echo "Colab lease is not active. Start/renew the Colab runtime first (bridge sched colab)." >&2
  exit 2
fi

exec "$BRIDGE" artifacts ensure -backend colab -timeout 20m -v
