#!/usr/bin/env bash
# Fail-first acceptance: collect-dash timer solidification.
#
# Repo/installer form is testable in a lease; production scheduler state is
# not.  This script integrity-checks the installed systemd units, then shows
# the two postdeploy verifiers cannot consume the preferred timer form:
#   scripts/acceptance-dash-collect-postdeploy-20261221.sh --systemd-dir -> 64
#   scripts/verify-collect-cron-freshness.py --systemd-dir             -> 2
#
# Exit: 0 = timer form installed and both verifiers support it;
#       1 = GAP (verifier does not support timer form / production UNKNOWN);
#       2 = malformed timer/service evidence; 3 = installer/test error.
set -uo pipefail
repo="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo"
work="$(mktemp -d "${TMPDIR:-/tmp}/collect-timer-verify-XXXXXX")"
trap 'rm -rf "$work"' EXIT
systemd_dir="$work/systemd"
log="$work/collect-dash.cron.log"
mkdir -p "$systemd_dir"

echo "== installer unit tests =="
python3 deploy/test_collect_dash_cron_install.py
installer_test_rc=$?
echo "installer_test_rc=$installer_test_rc"
[ "$installer_test_rc" -eq 0 ] || exit 3

echo "== isolated systemd install =="
bash deploy/collect-dash-cron/install.sh --ensure --systemd-dir "$systemd_dir" \
  --log "$log" --no-activate
install_rc=$?
echo "systemd_install_rc=$install_rc"
if [ "$install_rc" -ne 0 ]; then exit 3; fi
ls -1 "$systemd_dir"

echo "== unit integrity (malformed evidence is rejected before interpretation) =="
python3 - "$systemd_dir" <<'PY'
import re, sys
from pathlib import Path
d = Path(sys.argv[1])
timer = d / "bridge-collect-dash.timer"
service = d / "bridge-collect-dash.service"
def fail(m):
    print("INTEGRITY_FAIL: " + m); sys.exit(2)
def keyvals(path):
    out = {}
    for raw in path.read_text().splitlines():
        line = raw.strip()
        if not line or line.startswith(("#", ";", "[")):
            continue
        if "=" not in line:
            fail("%s has malformed line %r" % (path.name, raw))
        k, v = line.split("=", 1)
        if k in out:
            fail("%s duplicate key %s" % (path.name, k))
        out[k] = v
    return out
if not timer.exists() or not service.exists():
    fail("timer/service missing")
t = keyvals(timer); s = keyvals(service)
for k, want in (("OnBootSec", "30s"), ("OnUnitActiveSec", "60s"), ("AccuracySec", "5s"), ("WantedBy", "timers.target")):
    if t.get(k) != want:
        fail("timer %s=%r want %r" % (k, t.get(k), want))
execs = [v for k, v in s.items() if k == "ExecStart"]
if len(execs) != 1:
    fail("service must have exactly one ExecStart, got %d" % len(execs))
cmd = execs[0]
for needle in ("flock -n", "docker exec bridge-dash", "db collect-dash -once"):
    if needle not in cmd:
        fail("ExecStart missing %r: %s" % (needle, cmd))
if cmd.count("db collect-dash -once") != 1:
    fail("ExecStart has more than one collect-dash invocation")
print("unit_integrity=OK timer_keys=%d service_ExecStart_single=1" % len(t))
PY
integrity_rc=$?
echo "unit_integrity_rc=$integrity_rc"
[ "$integrity_rc" -eq 0 ] || exit 2

echo "== install --check (active state is expected UNKNOWN in a lease) =="
bash deploy/collect-dash-cron/install.sh --check --systemd-dir "$systemd_dir"
echo "install_check_rc=$?"

gaps=0

echo "== postdeploy acceptance with the preferred timer form (fail-first) =="
bash scripts/acceptance-dash-collect-postdeploy-20261221.sh \
  --systemd-dir "$systemd_dir" --db "$work/no-such.db" >"$work/acceptance.out" 2>&1
postdeploy_rc=$?
cat "$work/acceptance.out"
echo "postdeploy_timer_rc=$postdeploy_rc"
if [ "$postdeploy_rc" -eq 64 ]; then
  echo "GAP acceptance has no --systemd-dir (rc=64)"
  gaps=1
fi

echo "== freshness verifier with the preferred timer form (fail-first) =="
python3 scripts/verify-collect-cron-freshness.py --systemd-dir "$systemd_dir" \
  --db "$work/no-such.db" >"$work/freshness.out" 2>&1
freshness_rc=$?
tail -n 5 "$work/freshness.out"
echo "freshness_timer_rc=$freshness_rc"
if [ "$freshness_rc" -eq 2 ]; then
  echo "GAP freshness verifier has no --systemd-dir (rc=2)"
  gaps=1
fi

echo "production_scheduler_state=UNKNOWN (lease cannot read the host timer/cron)"
if [ "$gaps" -ne 0 ]; then
  echo "GAP timer form installed in isolation but postdeploy verification path is incomplete"
  echo "TIMER_VERIFY_RC=1"
  exit 1
fi
echo "TIMER_VERIFY_RC=0"
