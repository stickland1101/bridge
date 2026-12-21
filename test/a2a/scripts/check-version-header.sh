#!/usr/bin/env bash
# Acceptance item 6: a request without A2A-Version must be rejected with
# JSON-RPC error -32009, not silently interpreted as 0.3.
#
# Usage: check-version-header.sh SUT_URL
set -euo pipefail

SUT="${1:?usage: check-version-header.sh SUT_URL}"
BODY='{"jsonrpc":"2.0","id":"1","method":"SendMessage","params":{"message":{"messageId":"ver-check","role":"ROLE_USER","parts":[{"text":"hi"}]}}}'

fail() { echo "FAIL: $*" >&2; exit 1; }

missing=$(curl -sS -X POST "$SUT/" -H 'Content-Type: application/json' -d "$BODY")
echo "[version] missing header -> $missing"
echo "$missing" | grep -q '"code":-32009' || fail "missing A2A-Version did not return -32009"

wrong=$(curl -sS -X POST "$SUT/" -H 'Content-Type: application/json' -H 'A2A-Version: 99.0' -d "$BODY")
echo "[version] 99.0 header -> $wrong"
echo "$wrong" | grep -q '"code":-32009' || fail "unsupported A2A-Version did not return -32009"

ok=$(curl -sS -X POST "$SUT/" -H 'Content-Type: application/json' -H 'A2A-Version: 1.0' -d "$BODY")
echo "[version] 1.0 header -> ${ok:0:120}..."
echo "$ok" | grep -q '"error"' && fail "valid A2A-Version returned an error"

echo "OK: version header enforcement"