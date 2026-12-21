#!/usr/bin/env bash
# One-shot harness run against a throwaway stub server:
#   go test -> version header -> a2a-cli -> golden task; TCK is opt-in (slow).
#
# Usage: run_all.sh
#   RUN_TCK=1 run_all.sh   # also run the upstream TCK MUST level
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"
PORT="${STUB_PORT:-19999}"
SUT="http://127.0.0.1:$PORT"
BASE="$(mktemp -d)"
WS="$BASE/ws"
cp -r "$ROOT/test/a2a/testdata/goldenfix" "$WS"

cd "$ROOT"
export PATH="$(go env GOPATH)/bin:/usr/local/go/bin:$PATH"

echo "== go test ./test/a2a =="
go test ./test/a2a/ -count=1 -timeout 10m

echo "== starting stub on $PORT =="
go build -o "$BASE/stub" ./test/a2a/stub
"$BASE/stub" -addr "127.0.0.1:$PORT" -base-dir "$BASE" >"$BASE/stub.log" 2>&1 &
STUB_PID=$!
trap 'kill $STUB_PID 2>/dev/null || true; rm -rf "$BASE"' EXIT

for _ in $(seq 1 50); do
  curl -sf -m 1 "$SUT/.well-known/agent-card.json" >/dev/null && break
  sleep 0.1
done

"$SCRIPT_DIR/check-version-header.sh" "$SUT"
"$SCRIPT_DIR/run-cli.sh" "$SUT"
"$SCRIPT_DIR/run-golden.sh" "$SUT/.well-known/agent-card.json" "$WS"

if [ "${RUN_TCK:-0}" = "1" ]; then
  "$SCRIPT_DIR/run-tck.sh" "$SUT"
else
  echo "[skip] TCK (set RUN_TCK=1 to run)"
fi

echo "ALL CHECKS PASSED"