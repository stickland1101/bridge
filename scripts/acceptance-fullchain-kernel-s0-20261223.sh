#!/usr/bin/env bash
# Frozen fail-first acceptance gate for the full-chain transition kernel S0
# skeleton. The imported test package is black-box (exported API only); do not
# loosen this script or test/fullchain_kernel_s0 after it turns green.
set -euo pipefail
repo="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo"
exec go test ./test/fullchain_kernel_s0 -count=1 -v
