#!/usr/bin/env bash
# Acceptance for OKX-SPAWN-ROOTFIX2-DONE (2026-12-21).
# Synthetic production shape: explicit unicom checkout probe reports
# checkout_not_ready reason=工作区目录不存在 with non-authoritative/missing local
# mirror; old code allow_skip continues on the broken checkout (later cancelled),
# fixed code quarantines + short-circuits unicom and lands session on colab.
# Also locks origin UNKNOWN allow-through and all-candidates-fail fatal.
# Usage: scripts/acceptance-okx-spawn-rootfix2-20261221.sh <repo-dir>
set -euo pipefail
repo_arg="${1:?usage: $0 <repo-dir>}"
repo="$(cd "$repo_arg" && pwd)"
script_dir="$(cd "$(dirname "$0")" && pwd)"
fixture="$script_dir/acceptance/okx-spawn-rootfix2-20261221/checkout_not_ready_fixture_test.go.fixture"
[ -f "$fixture" ] || { echo "fixture missing: $fixture" >&2; exit 2; }
tmp="$(mktemp -d "${TMPDIR:-/tmp}/acc-okx-rootfix2-XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
overlay="$tmp/overlay.json"
python3 - "$fixture" "$repo/cmd/acp-remote/zz_acceptance_okx_rootfix2_test.go" "$overlay" <<'PY'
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
run_case f2p_checkout_not_ready_to_colab case_go '^TestAcceptanceCheckoutNotReadyFailsOverToColab$'
run_case f2p_breaker_skips_second case_go '^TestAcceptanceCheckoutNotReadyBreakerSkipsSecondSpawn$'
run_case p2p_unknown_origin_dispatches case_go '^TestAcceptanceCheckoutUnknownOriginStillDispatchesWithoutSwitch$'
run_case f2p_all_candidates_fatal case_go '^TestAcceptanceAllCheckoutNotReadyCandidatesFatalAfterTryingAll$'
run_case p2p_checkout_origin_unknown case_go '^TestCheckoutGateOriginProbeUnknownDoesNotQuarantine$'
run_case p2p_spawn_breaker_unit case_go '^(TestArtifactBreakerShortTTLSkipAndExpiry|TestRemoteTargetsSkipsOpenArtifactBreaker|TestSpawnBudgetF2CanceledContextNeverNextOrBreaker)$'
echo "=== SUMMARY pass=$pass fail=$fail ==="
[ "$fail" -eq 0 ]
