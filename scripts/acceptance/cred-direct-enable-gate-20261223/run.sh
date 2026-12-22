#!/usr/bin/env bash
# Fail-first enable-gate checks for cred-direct fetch (disposable only).
#
# Evaluates the three canary acceptance surfaces without touching production
# config, credentials, nft rules or the direct_fetch flag:
#   1. git downlink >=90% drop via eth0 rx evidence caliber (10x60s, 8/10);
#   2. single-repo, <=1h installation token (real broker smoke + TTL test);
#   3. push stays on the broker relay with ref_allow enforced.
#
# Exit: 0 all cases pass; 1 any case fails; 3 Gate0 blocked.
set -u

ROOT=$(cd "$(dirname "$0")/../../.." && pwd)
cd "$ROOT" || exit 2
TMP=$(mktemp -d "${TMPDIR:-/tmp}/cred-direct-enable-gate.XXXXXX")
trap 'rm -rf "$TMP"' EXIT
PY=python3
VERIFY="$ROOT/scripts/verify-cred-traffic-20261222.py"
FAILED=0

pass_case() { printf 'CASE %-48s PASS %s\n' "$1" "$2"; }
fail_case() { printf 'CASE %-48s FAIL %s\n' "$1" "$2"; FAILED=1; }

printf '== Gate0 ==\n'
HOST=$(hostname)
GIT_OK=$(git rev-parse --is-inside-work-tree 2>/dev/null)
REMOTE=$(git remote get-url origin 2>/dev/null)
BROKER_OK=0
case "$REMOTE" in *code.stickland.top*) BROKER_OK=1 ;; esac
if [ "$BROKER_OK" -eq 0 ] && git config --get-regexp 'url\..*\.insteadOf' 2>/dev/null | grep -q 'code.stickland.top'; then
  BROKER_OK=1
fi
DF_GIB=$(( $(df -Pk /work 2>/dev/null | awk 'NR==2 {print $4}') / 1024 / 1024 ))
printf 'GATE0 host=%s note=12hex-hostname-alone-is-not-sandbox-proof git=%s broker_remote=%s df_avail_gib=%s\n' \
  "$HOST" "${GIT_OK:-missing}" "$BROKER_OK" "${DF_GIB:-0}"
if [ "$GIT_OK" != true ] || [ "$BROKER_OK" -ne 1 ] || [ "${DF_GIB:-0}" -lt 20 ]; then
  echo 'GATE0 FAIL (no writes)'
  exit 3
fi
printf 'GATE0 PASS\n'

make_log() {
  "$PY" - "$1" "$2" "$3" <<'PY'
import sys
from datetime import datetime, timedelta, timezone
out, rates, step = sys.argv[1], [float(x) for x in sys.argv[2].split(",")], int(sys.argv[3])
mib = 1048576.0
t0 = datetime(2026, 12, 23, 0, 0, 0, tzinfo=timezone.utc)
rx = tx = 0
lines = [t0.strftime("%Y-%m-%dT%H:%M:%SZ"), "0", "0"]
for i, rate in enumerate(rates):
    delta = int(round(rate * mib * step / 60.0))
    rx += delta
    tx += max(1, delta // 100)
    ts = (t0 + timedelta(seconds=step * (i + 1))).strftime("%Y-%m-%dT%H:%M:%SZ")
    lines.extend([ts, str(rx), str(tx)])
open(out, "w", encoding="utf-8").write("\n".join(lines) + "\n")
PY
}

evidence_case() {
  name=$1 want_status=$2 want_rc=$3 log=$4; shift 4
  out="$TMP/$name.out"
  "$PY" "$VERIFY" evidence --log "$log" "$@" >"$out" 2>&1
  rc=$?
  if grep -q "^STATUS=$want_status" "$out" && [ "$rc" -eq "$want_rc" ]; then
    pass_case "$name" "rc=$rc STATUS=$want_status"
  else
    fail_case "$name" "want rc=$want_rc STATUS=$want_status; got rc=$rc $(head -n1 "$out")"
  fi
}

printf '\n== traffic evidence caliber ==\n'
evidence_case traffic_missing UNKNOWN 2 "$TMP/missing.log"
make_log "$TMP/short.log" "5,5,5,5,5" 60
evidence_case traffic_short UNKNOWN 2 "$TMP/short.log"
make_log "$TMP/good.log" "5,5,5,5,5,5,5,5,50,50" 60
printf 'garbage\n' >>"$TMP/good.log"
evidence_case traffic_malformed UNKNOWN 2 "$TMP/good.log"
make_log "$TMP/reset.log" "5,5,5,5,5,5,5,5,5,5" 60
python3 - "$TMP/reset.log" <<'PY'
import sys
p = sys.argv[1]
lines = open(p, encoding="utf-8").read().splitlines()
lines[-2] = str(max(0, int(lines[-2]) - 10 * 1048576))
open(p, "w", encoding="utf-8").write("\n".join(lines) + "\n")
PY
evidence_case traffic_counter_reset UNKNOWN 2 "$TMP/reset.log"
make_log "$TMP/miss.log" "5,5,5,5,5,5,5,90,90,90" 60
evidence_case traffic_7_of_10 FAIL 1 "$TMP/miss.log"
make_log "$TMP/pass.log" "5,5,5,5,5,5,5,5,50,50" 60
evidence_case traffic_8_of_10 PASS 0 "$TMP/pass.log"
make_log "$TMP/overcap.log" "5,5,5,5,5,5,5,5,96,96" 60
evidence_case traffic_over_96_cap FAIL 1 "$TMP/overcap.log"
make_log "$TMP/slow.log" "5,5,5,5,5,5,5,5,5,5" 120
evidence_case traffic_120s_normalized PASS 0 "$TMP/slow.log"
grep -q 'dt_s=120.0' "$TMP/traffic_120s_normalized.out" \
  && pass_case traffic_120s_dt_field "dt_s=120.0 present" \
  || fail_case traffic_120s_dt_field "missing dt_s=120.0"
make_log "$TMP/unlimited.log" "40,40,40,40,40,40,40,40,90,90" 60
evidence_case traffic_unlimited_baseline PASS 0 "$TMP/unlimited.log" --baseline unlimited
evidence_case traffic_baseline_mismatch FAIL 1 "$TMP/unlimited.log" --baseline rate-limited

printf '\n== single-repo token and <=1h TTL ==\n'
if go test ./internal/credbroker -run 'TestDirectFetchMintNarrowingJWTClaimsCacheAndRevoke|TestDirectFetchRejectsInstallationTokenOverOneHour' -count=1 -timeout 180s >"$TMP/gotest_ttl.out" 2>&1; then
  pass_case token_single_repo_ttl_tests "ok credbroker directfetch TTL/pinning"
else
  fail_case token_single_repo_ttl_tests "see $TMP/gotest_ttl.out"
fi
if TMPDIR="$TMP" bash scripts/smoke-cred-direct-fetch.sh >"$TMP/smoke_real_broker.out" 2>&1; then
  pass_case smoke_real_broker "SMOKE_RC=0 real broker route + fake GitHub"
else
  fail_case smoke_real_broker "$(tail -n1 "$TMP/smoke_real_broker.out")"
fi

printf '\n== push ref_allow stays broker-enforced ==\n'
if go test ./internal/credbroker -run '^TestE2EDenyMatrix$/branch_outside_ref_allow$' -count=1 -timeout 180s >"$TMP/gotest_refallow.out" 2>&1; then
  pass_case push_ref_allow_denied "scope-exceeded outside ref_allow; no upstream ref"
else
  fail_case push_ref_allow_denied "see $TMP/gotest_refallow.out"
fi
if go test ./internal/credtools -run '^TestInstallDirectFetchRewriteSeparatesFetchAndPush$' -count=1 -timeout 180s >"$TMP/gotest_pushurl.out" 2>&1; then
  pass_case push_url_stays_broker "fetch github; push broker pushInsteadOf"
else
  fail_case push_url_stays_broker "see $TMP/gotest_pushurl.out"
fi

echo "ACCEPT_RC=$FAILED"
exit "$FAILED"
