#!/usr/bin/env bash
# Fail-first acceptance: shadow diff convergence for the dash DB-read cutover.
#
# RED today: the shadow report is only an in-memory snapshot plus throttled
# stderr.  There is no append-only JSONL ledger, no window statistics and no
# reader CLI, so "7-day diff convergence" cannot be replayed or audited.  This
# script (1) integrity-checks the real /api/state snapshot, (2) reports the
# current pool diff state, and (3) attempts the not-yet-wired ledger flag.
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
if ! dash_cutover_shadow; then
  echo "GAP db_read_shadow missing from real /api/state"
  exit 1
fi
python3 "$repo/scripts/lib/dash_cutover_integrity.py" shadow "$work/shadow.json"
rc=$?
echo "shadow_integrity_rc=$rc"
[ "$rc" -eq 0 ] || exit 2

python3 - "$work/shadow.json" <<'PY'
import json, sys
rep = json.load(open(sys.argv[1]))
pools = {p["pool"]: p["status"] for p in rep.get("pools", [])}
print("snapshot_status=%s pools=%s" % (rep.get("status"), json.dumps(pools, sort_keys=True)))
print("window_stats=ABSENT (single snapshot only)")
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
print("PASS shadow converged to match")
PY
rc=$?
echo "DIFF_VERIFY_RC=$rc"
exit "$rc"
