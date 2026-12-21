#!/usr/bin/env bash
# Acceptance for spawn artifact probe failure failover (2026-12-20).
# Synthetic resident unicom artifact 403 + healthy colab:
#   - old main fails artifact_failed without switching (codeg cancelled shell)
#   - fixed branch opens minute-level breaker and lands session on colab
# Also checks persisted breaker skips the failed backend on the next spawn and
# that all-candidates-fail becomes fatal after trying every candidate.
# Usage: scripts/acceptance-spawn-probe-failed-failover-20261220.sh <repo-dir>
set -euo pipefail
repo_arg="${1:?usage: $0 <repo-dir>}"
repo="$(cd "$repo_arg" && pwd)"
script_dir="$(cd "$(dirname "$0")" && pwd)"
fixture="$script_dir/acceptance/spawn-probe-failed-failover-20261220/resident403_colab_fixture_test.go.fixture"
[ -f "$fixture" ] || { echo "fixture missing: $fixture" >&2; exit 2; }
tmp="$(mktemp -d "${TMPDIR:-/tmp}/acc-spawn-failover-XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
overlay="$tmp/overlay.json"
python3 - "$fixture" "$repo/cmd/acp-remote/zz_acceptance_spawn_failover_test.go" "$overlay" <<'PY'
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
run_case f2p_resident403_to_colab case_go '^TestAcceptanceSpawnResident403FailsOverToColab$'
run_case f2p_breaker_skips_second case_go '^TestAcceptanceSpawnResident403BreakerSkipsSecondSpawn$'
run_case f2p_all_candidates_fatal case_go '^TestAcceptanceAllCandidates403FatalAfterTryingAll$'
run_case p2p_adapter_step case_go '^TestAdapterStepErrorDoesNotCoolBackend$'
run_case p2p_handle_step case_go '^TestHandleStepError$'
run_case p2p_artifact_breaker_unit case_go '^(TestArtifactBreakerShortTTLSkipAndExpiry|TestRemoteTargetsSkipsOpenArtifactBreaker)$'
echo "=== SUMMARY pass=$pass fail=$fail ==="
[ "$fail" -eq 0 ]
