#!/usr/bin/env bash
# Fail-first acceptance: shadow diff convergence for the dash DB-read cutover.
#
# Regression contract: before the wiring fix the shadow report was only an
# in-memory snapshot plus throttled stderr, with no append-only JSONL ledger to
# replay/audit convergence.  This script (1) integrity-checks the real
# /api/state snapshot, (2) reports the current pool diff state, (3) starts dash
# with the ledger flag, and (4) verifies the persisted ledger rows.
#
# Exit: 0 = ledger present, integrity OK and every pool converged to match;
#       1 = GAP (no ledger or non-match pools); 2 = malformed evidence;
#       3 = fixture/runtime error.
set -uo pipefail
repo="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo"
work="$(mktemp -d "${TMPDIR:-/tmp}/dash-diff-verify-XXXXXX")"
bin="${BRIDGE_BIN:-$work/bridge}"
dash_pid=""
cleanup() { dash_cutover_stop 2>/dev/null || true; rm -rf "$work"; }
trap cleanup EXIT
# shellcheck source=lib/dash_cutover_fixture.sh
. "$repo/scripts/lib/dash_cutover_fixture.sh"
ledger="$work/dash-db-read-shadow.jsonl"

echo "== build =="
if [ -n "${BRIDGE_BIN:-}" ]; then
  echo "using BRIDGE_BIN=$bin"
else
  GOMAXPROCS=2 go build -o "$bin" ./cmd/bridge || { echo "BUILD_RC=$?"; exit 3; }
  echo "BUILD_RC=0"
fi

echo "== fixture =="
dash_cutover_make_fixture || exit 3
dash_cutover_start || exit 3

echo "== real /api/state shadow snapshot =="
# Refresh is asynchronous: a fetch immediately after /healthz can observe the
# pre-Refresh UNKNOWN. Wait a bounded time for the first real snapshot; a
# persistent UNKNOWN still fails the convergence assertion below and is never
# treated as PASS.
snap_status=UNKNOWN
for _ in $(seq 1 50); do
  if ! dash_cutover_shadow; then
    echo "GAP db_read_shadow missing from real /api/state"
    exit 1
  fi
  snap_status="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("status",""))' "$work/shadow.json")"
  [ "$snap_status" != "UNKNOWN" ] && break
  sleep 0.2
done
echo "snapshot_wait_status=$snap_status"
python3 "$repo/scripts/lib/dash_cutover_integrity.py" shadow "$work/shadow.json"
rc=$?
echo "shadow_integrity_rc=$rc"
[ "$rc" -eq 0 ] || exit 2

python3 - "$work/shadow.json" <<'PY'
import json, sys
rep = json.load(open(sys.argv[1]))
pools = {p["pool"]: p["status"] for p in rep.get("pools", [])}
print("snapshot_status=%s pools=%s" % (rep.get("status"), json.dumps(pools, sort_keys=True)))
PY

echo "== ledger flag attempt (fail-first) =="
dash_cutover_stop
if dash_cutover_start --dash-db-read-shadow-ledger "$ledger"; then
  echo "unexpected: ledger flag accepted"
  dash_cutover_stop
else
  dash_rc=$?
  dash_pid=""
  echo "GAP --dash-db-read-shadow-ledger not wired; dash_rc=$dash_rc"
fi

echo "== ledger integrity =="
if [ -e "$ledger" ]; then
  python3 "$repo/scripts/lib/dash_cutover_integrity.py" ledger "$ledger"
  rc=$?
  echo "ledger_integrity_rc=$rc"
  [ "$rc" -eq 0 ] || exit 2
else
  echo "ledger_integrity=ABSENT (no writer implemented)"
fi

echo "== convergence assertion =="
python3 - "$work/shadow.json" "$ledger" <<'PY'
import json, os, sys
rep = json.load(open(sys.argv[1])); ledger = sys.argv[2]
pools = {p["pool"]: p["status"] for p in rep.get("pools", [])}
bad = {k: v for k, v in pools.items() if v != "match"}
if not os.path.exists(ledger):
    print("GAP no persistent ledger at %s; snapshot_status=%s non_match=%s" %
          (ledger, rep.get("status"), json.dumps(bad, sort_keys=True)))
    sys.exit(1)
if bad or rep.get("status") != "match":
    print("GAP snapshot not converged: status=%s non_match=%s" %
          (rep.get("status"), json.dumps(bad, sort_keys=True)))
    sys.exit(1)
rows = [json.loads(line) for line in open(ledger) if line.strip()]
statuses = sorted({row.get("status") for row in rows})
print("window_stats rows=%d ts_first=%s ts_last=%s statuses=%s all_match=%s" % (
    len(rows), rows[0]["ts"], rows[-1]["ts"], statuses,
    all(row.get("status") == "match" for row in rows)))
print("PASS shadow converged to match")
PY
rc=$?
echo "DIFF_VERIFY_RC=$rc"
exit "$rc"
