#!/usr/bin/env bash
# Acceptance for deploy-window spawn loss (6246): broker unavailable during
# container rebuild must backoff/requeue spawn, never immediate capability
# fatal/cancelled. Production-shaped fixture uses lease-mode dispatch, exact
# per-repo token map, 0600 unix admin socket, refresh proof, real adapter.
# Usage: scripts/acceptance-deploy-drain-requeue-20261221.sh <repo-dir>
set -euo pipefail
repo_arg="${1:?usage: $0 <repo-dir>}"
repo="$(cd "$repo_arg" && pwd)"
script_dir="$(cd "$(dirname "$0")" && pwd)"
fixture="$script_dir/acceptance/deploy-drain-requeue-20261221/cred_drain_requeue_fixture_test.go.fixture"
[ -f "$fixture" ] || { echo "fixture missing: $fixture" >&2; exit 2; }
tmp="$(mktemp -d "${TMPDIR:-/tmp}/acc-drain-XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
overlay="$tmp/overlay.json"
python3 - "$fixture" "$repo/cmd/acp-remote/zz_acceptance_deploy_drain_test.go" "$overlay" <<'PY'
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
run_case f2p_broker_deploy_window_backoff_retry case_go '^TestAcceptanceDeployDrainBrokerWindowBackoffRetry$'
run_case f2p_broker_outage_bounded case_go '^TestAcceptanceDeployDrainBrokerOutageBounded$'
run_case p2p_healthy_normal_spawn case_go '^TestAcceptanceDeployDrainHealthyNormalSpawn$'
run_case p2p_existing_capability_fail_closed case_go '^(TestCapabilityFailureTerminalNoLocalFallback|TestCredRefreshFailureStepsToNextLease|TestCredFailureInDeferredModeRequeues|TestDispatchProofRequiredBeforeIssuerContact)$'
run_case p2p_lane_notify bash -c "cd '$repo' && python3 deploy/test_lane_notify_inbox.py"
echo "=== SUMMARY pass=$pass fail=$fail ==="
[ "$fail" -eq 0 ]
