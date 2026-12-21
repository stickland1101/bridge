#!/usr/bin/env bash
# Acceptance for artifact 403 resident backend switch + short breaker.
# Usage: scripts/acceptance-dispatch-probe-failed-rootcause-20261219.sh <repo-dir>
set -euo pipefail
repo_arg="${1:?usage: $0 <repo-dir>}"
repo="$(cd "$repo_arg" && pwd)"
script_dir="$(cd "$(dirname "$0")" && pwd)"
fixture="$script_dir/acceptance/dispatch-probe-failed-rootcause-20261219/artifact403_fixture_test.go.fixture"
[ -f "$fixture" ] || { echo "fixture missing: $fixture" >&2; exit 2; }
tmp="$(mktemp -d "${TMPDIR:-/tmp}/acc-artifact403-XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
overlay="$tmp/overlay.json"
python3 - "$fixture" "$repo/cmd/acp-remote/zz_acceptance_artifact403_test.go" "$overlay" <<'PY'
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
run_case f2p_artifact403_switch case_go '^TestAcceptanceArtifact403SwitchesResidentBackend$'
run_case f2p_artifact403_20_rounds case_go '^TestAcceptanceArtifact403TwentyConsecutive$'
run_case p2p_adapter_step case_go '^TestAdapterStepErrorDoesNotCoolBackend$'
run_case p2p_handle_step case_go '^TestHandleStepError$'
run_case p2p_artifact_breaker_unit case_go '^(TestArtifactBreakerShortTTLSkipAndExpiry|TestRemoteTargetsSkipsOpenArtifactBreaker)$'
echo "=== SUMMARY pass=$pass fail=$fail ==="
[ "$fail" -eq 0 ]
