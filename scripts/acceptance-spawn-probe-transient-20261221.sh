#!/usr/bin/env bash
# Acceptance for SPAWN-PROBE-TRANSIENT-DONE (2026-12-21).
# Transient post-spawn repo-probe transport deadline over 4 candidates:
# pre-fix exhausts 4 attempts and ends NOEXT/cancelled; post-fix bounded
# minute-level retry budget reuses candidates and establishes the session.
# PASS_TO_PASS locks deterministic 401 fast fail-closed, normal 200 spawn, and
# the 7264 artifact/spawn breaker tests.
# Usage: scripts/acceptance-spawn-probe-transient-20261221.sh <repo-dir>
set -euo pipefail
repo_arg="${1:?usage: $0 <repo-dir>}"
repo="$(cd "$repo_arg" && pwd)"
script_dir="$(cd "$(dirname "$0")" && pwd)"
fixture="$script_dir/acceptance/spawn-probe-transient-20261221/probe_transient_fixture_test.go.fixture"
[ -f "$fixture" ] || { echo "fixture missing: $fixture" >&2; exit 2; }
tmp="$(mktemp -d "${TMPDIR:-/tmp}/acc-spawn-probe-transient-XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
overlay="$tmp/overlay.json"
python3 - "$fixture" "$repo/cmd/acp-remote/zz_acceptance_spawn_probe_transient_test.go" "$overlay" <<'PY'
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
case_probe() {
  local pattern="$1"
  (cd "$repo" && go test -overlay "$overlay" ./cmd/acp-remote -run "$pattern" -count=1 -v)
}
case_go() {
  local pattern="$1"
  (cd "$repo" && go test ./cmd/acp-remote -run "$pattern" -count=1 -v)
}
case_rootfix2() {
  bash "$repo/scripts/acceptance-okx-spawn-rootfix2-20261221.sh" "$repo"
}
echo "repo=$repo head=$(git -C "$repo" rev-parse HEAD) branch=$(git -C "$repo" symbolic-ref --short -q HEAD || echo detached)"
run_case f2p_transient_timeout_candidate_reuse case_probe '^TestAcceptanceProbeTransientTimeoutReusesCandidatesWithinBudget$'
run_case f2p_transient_budget_bounded case_probe '^TestAcceptanceProbeTransientBudgetBounded$'
run_case p2p_deterministic_401_no_retry case_probe '^TestAcceptanceProbeDeterministic401FastNoRetry$'
run_case p2p_deterministic_403_blocked case_go '^TestDispatchRepoProbeFailureMarksBlocked$'
run_case p2p_normal_200_no_regression case_probe '^TestAcceptanceProbeNormal200NoRegression$'
run_case p2p_7264_breaker_unit case_go '^(TestArtifactBreakerShortTTLSkipAndExpiry|TestRemoteTargetsSkipsOpenArtifactBreaker|TestSpawnBudgetF2CanceledContextNeverNextOrBreaker)$'
run_case p2p_7264_rootfix2_acceptance case_rootfix2
echo "=== SUMMARY pass=$pass fail=$fail ==="
[ "$fail" -eq 0 ]
