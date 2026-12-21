#!/usr/bin/env bash
# Acceptance for spawn fatal failover (2026-12-20):
#   A: single candidate MCP tunnel 503 busy -> fail before fix, backoff/requeue+retry after
#   B: two candidates, first 503 busy -> lands on second (PASS_TO_PASS)
#   C: old artifact_failed acceptance cases PASS_TO_PASS + normal spawn no regression
# Usage: scripts/acceptance-spawn-fatal-failover-all-20261220.sh <repo-dir>
set -euo pipefail
repo_arg="${1:?usage: $0 <repo-dir>}"
repo="$(cd "$repo_arg" && pwd)"
script_dir="$(cd "$(dirname "$0")" && pwd)"
fixture="$script_dir/acceptance/spawn-fatal-failover-all-20261220/spawn503_fixture_test.go.fixture"
[ -f "$fixture" ] || { echo "fixture missing: $fixture" >&2; exit 2; }
tmp="$(mktemp -d "${TMPDIR:-/tmp}/acc-spawn-fatal-XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
overlay="$tmp/overlay.json"
python3 - "$fixture" "$repo/cmd/acp-remote/zz_acceptance_spawn_fatal_test.go" "$overlay" <<'PY'
import json, sys
fixture, target, out = sys.argv[1:4]
json.dump({"Replace": {target: fixture}}, open(out, "w"))
PY
fail=0; pass=0
run_case() {
  local name="$1"; shift
  local log="$tmp/$name.log"; local rc=0
  set +e; "$@" >"$log" 2>&1; rc=$?; set -e
  echo "=== CASE $name rc=$rc ==="; cat "$log"
  if [ "$rc" -eq 0 ]; then echo "=== RESULT $name PASS ==="; pass=$((pass+1)); else echo "=== RESULT $name FAIL rc=$rc ==="; fail=$((fail+1)); fi
}
case_go() {
  local pattern="$1"
  (cd "$repo" && go test -overlay "$overlay" ./cmd/acp-remote -run "$pattern" -count=1 -v)
}
echo "repo=$repo head=$(git -C "$repo" rev-parse HEAD) branch=$(git -C "$repo" symbolic-ref --short -q HEAD || echo detached)"
run_case f2p_single_candidate_503_busy_retry case_go '^TestAcceptanceSpawnSingleCandidate503BusyBacksOffAndRetries$'
run_case p2p_two_candidates_first_503_to_second case_go '^TestAcceptanceSpawnTwoCandidatesFirst503BusyLandsSecond$'
run_case p2p_503_breaker_skips_second_spawn case_go '^TestAcceptanceSpawn503BreakerSkipsSecondSpawn$'
# C: old artifact_failed acceptance cases must stay PASS_TO_PASS.
old_log="$tmp/old_artifact_acceptance.log"
old_rc=0
set +e
bash "$repo/scripts/acceptance-spawn-probe-failed-failover-20261220.sh" "$repo" >"$old_log" 2>&1
old_rc=$?
set -e
echo "=== CASE c_old_artifact_acceptance rc=$old_rc ==="
cat "$old_log"
if [ "$old_rc" -eq 0 ]; then echo "=== RESULT c_old_artifact_acceptance PASS ==="; pass=$((pass+1)); else echo "=== RESULT c_old_artifact_acceptance FAIL rc=$old_rc ==="; fail=$((fail+1)); fi
# Normal spawn no regression: existing unit subset.
run_case p2p_normal_spawn_units case_go '^(TestHandleStepError|TestAdapterStepErrorDoesNotCoolBackend|TestMCPTunnelFailureStepsToNextLease|TestMCPTunnelFailureTerminalExplicitNoLocalFallback|TestCredRefreshFailureStepsToNextLease|TestCredRefreshFailureTerminalNoLocalFallback|TestSurfaceFatalDrainSkipsAnsweredIDs)$'
echo "=== SUMMARY pass=$pass fail=$fail ==="
[ "$fail" -eq 0 ]
