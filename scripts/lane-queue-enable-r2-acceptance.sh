#!/usr/bin/env bash
# Failing-first acceptance draft for the lane-queue enable R2 wiring sub-lane.
#
# Scope: minimal wiring only (status observability, deploy env, registry).
# The scheduling chain itself is covered by
# scripts/lane-queue-true-scheduling-smoke.sh, run with R2_FULL=1.
#
# Expected on current main BEFORE the wiring sub-lane lands: RESULT=FAIL.
# Expected after: RESULT=PASS.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/lane-queue-enable-r2-accept.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT

FAIL=0
pass() { echo "PASS: $*"; }
fail() { echo "FAIL: $*"; FAIL=1; }

BIN="${BRIDGE_BIN:-$WORK/bridge}"
if [ ! -x "$BIN" ]; then
  echo "CMD: go build -o $BIN ./cmd/bridge"
  if ! (cd "$ROOT" && go build -o "$BIN" ./cmd/bridge); then
    echo "FAIL: go build ./cmd/bridge"
    exit 1
  fi
fi

echo "== 1. schedule flags are wired on the resident CLI =="
if "$BIN" reconciler-owner serve -h 2>&1 | grep -q -- '-schedule-mode'; then
  pass "reconciler-owner serve exposes -schedule-mode"
else
  fail "reconciler-owner serve has no -schedule-mode"
fi

echo "== 2. status exposes schedule state without reading tick logs =="
STATUS_JSON="$WORK/status.json"
"$BIN" reconciler-owner status -db "$WORK/bridge.db" -json >"$STATUS_JSON" 2>"$WORK/status.err"
rc=$?
echo "CMD: bridge reconciler-owner status -db <tmp>/bridge.db -json ; rc=$rc"
if [ "$rc" -ne 0 ]; then
  fail "status rc=$rc stderr=$(head -c 300 "$WORK/status.err")"
elif python3 - "$STATUS_JSON" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
need = ["schedule_mode", "schedule_ready", "schedule_cutover", "schedule_kill"]
missing = [k for k in need if k not in d]
if missing:
    print("FAIL: status json missing %r (have %r)" % (missing, sorted(d)))
    sys.exit(1)
print("PASS: status json has %r" % (need,))
PY
then
  :
else
  FAIL=1
fi

echo "== 3. deploy unit passes the schedule env explicitly =="
UNIT="$ROOT/deploy/systemd/bridge-reconciler-owner.service"
if grep -q 'BRIDGE_OWNER_SCHEDULE=' "$UNIT"; then
  pass "systemd unit sets BRIDGE_OWNER_SCHEDULE"
else
  fail "systemd unit has no BRIDGE_OWNER_SCHEDULE= line"
fi

echo "== 4. lifecycle registry has the shadow surface =="
REG="$ROOT/docs/lifecycle-registry.md"
if grep -q 'owner-schedule-shadow' "$REG"; then
  pass "registry registers owner-schedule-shadow"
else
  fail "registry has no owner-schedule-shadow entry"
fi

if [ "${R2_FULL:-0}" = "1" ]; then
  echo "== 5. full scheduling chain (existing smoke) =="
  if BRIDGE_BIN="$BIN" TMPDIR="$WORK" bash "$ROOT/scripts/lane-queue-true-scheduling-smoke.sh" >"$WORK/smoke.log" 2>&1; then
    pass "lane-queue-true-scheduling-smoke.sh"
  else
    fail "lane-queue-true-scheduling-smoke.sh rc=$?"
    tail -20 "$WORK/smoke.log"
  fi
fi

if [ "$FAIL" -ne 0 ]; then
  echo "RESULT=FAIL (expected before the wiring sub-lane lands)"
  exit 1
fi
echo "RESULT=PASS"
