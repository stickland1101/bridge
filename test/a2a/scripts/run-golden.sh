#!/usr/bin/env bash
# Run the golden task against a backend and apply the harness verdict.
#
# Usage: run-golden.sh CARD_URL [WORKSPACE]
#   CARD_URL   agent card URL, e.g. http://127.0.0.1:19999/.well-known/agent-card.json
#   WORKSPACE  server-side workspace (stub only; omit for real a2a-server
#              deployments, where the server derives it from the session)
set -euo pipefail

CARD="${1:?usage: run-golden.sh CARD_URL [WORKSPACE]}"
WS="${2:-}"
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"

cd "$ROOT"
exec go run ./test/a2a/cmd/golden \
  -card "$CARD" \
  -fixture test/a2a/testdata/goldenfix \
  -workspace "$WS" \
  -file calc/calc.go \
  -find "return a - b" \
  -replace "return a + b" \
  -test-cmd "go test ./..."