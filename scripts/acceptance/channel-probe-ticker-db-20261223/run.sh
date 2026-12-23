#!/usr/bin/env bash
# CHANNEL-PROBE-TICKER-DONE acceptance wrapper (fail-first, real binary).
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
exec python3 "$HERE/acceptance.py" "$@"
