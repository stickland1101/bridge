#!/usr/bin/env bash
# Fail-first acceptance: applied=true evidence for the dash DB-read cutover.
#
# RED today (and the point of this script): the shadow report hardcodes
# applied=false and there is no persistent marker writer/reader.  With the
# cutover switch explicitly enabled (and the review date simulated for the
# status CLI), the real dash /api/state still reports applied=false and the
# default marker path is absent.  Malformed evidence is rejected by the
# integrity checker before it is interpreted.
#
# Exit: 0 = applied=true and marker integrity OK; 1 = GAP (not applied yet);
#       2 = malformed evidence (integrity failure); 3 = fixture/runtime error.
set -uo pipefail
repo="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo"
work="$(mktemp -d "${TMPDIR:-/tmp}/dash-applied-verify-XXXXXX")"
bin="${BRIDGE_BIN:-$work/bridge}"
dash_pid=""
cleanup() { dash_cutover_stop 2>/dev/null || true; rm -rf "$work"; }
trap cleanup EXIT
# shellcheck source=lib/dash_cutover_fixture.sh
. "$repo/scripts/lib/dash_cutover_fixture.sh"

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

echo "== real /api/state shadow report =="
if ! dash_cutover_shadow; then
  echo "GAP db_read_shadow missing from real /api/state"
  exit 1
fi
python3 "$repo/scripts/lib/dash_cutover_integrity.py" shadow "$work/shadow.json"
integrity_rc=$?
echo "shadow_integrity_rc=$integrity_rc"
if [ "$integrity_rc" -ne 0 ]; then exit 2; fi

echo "== cutover status precondition (review date simulated read-only) =="
DASH_DB_READ_NOW_DATE=2026-12-28 BRIDGE_DASH_DB_READ_ENABLE=1 \
  bash "$repo/scripts/dash-db-read-cutover-status.sh" >"$work/status.txt" 2>&1
status_rc=$?
cat "$work/status.txt"
echo "status_rc=$status_rc"
if ! grep -q 'state=enabled' "$work/status.txt"; then
  echo "FAIL cutover status did not reach state=enabled at the simulated review date"
  exit 1
fi

echo "== persistent applied marker =="
marker="${BRIDGE_DASH_DB_READ_MARKER:-$home/.local/state/bridge/dash-db-read-applied.json}"
echo "marker_path=$marker"
if [ -e "$marker" ]; then
  python3 "$repo/scripts/lib/dash_cutover_integrity.py" marker "$marker"
  marker_rc=$?
  echo "marker_integrity_rc=$marker_rc"
  if [ "$marker_rc" -ne 0 ]; then exit 2; fi
else
  echo "marker_integrity=ABSENT (no writer/reader implemented)"
fi

echo "== applied=true assertion =="
python3 - "$work/shadow.json" "$marker" <<'PY'
import json, os, sys
rep = json.load(open(sys.argv[1])); marker = sys.argv[2]
if rep.get("applied") is not True:
    print("GAP applied=%r want true after explicit cutover enable; marker_exists=%s" %
          (rep.get("applied"), os.path.exists(marker)))
    sys.exit(1)
if not os.path.exists(marker):
    print("GAP applied=true in memory but no persistent marker at %s" % marker)
    sys.exit(1)
print("PASS applied=true and marker present")
PY
rc=$?
echo "APPLIED_VERIFY_RC=$rc"
exit "$rc"
