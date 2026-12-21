#!/usr/bin/env bash
# Acceptance for okx spawn rootfix (missing checkout provisioning failover +
# probe-fatal backend switch), fail-first on beta 554b1f5d.
#
# Usage: scripts/acceptance-okx-spawn-rootfix-20261221.sh <repo-dir>
#
# Criterion:
#   FAIL_TO_PASS
#     - missing /work/okx checkout (probe exists=0, local repair source
#       non-authoritative) is quarantined as checkout_not_ready and spawn
#       switches to healthy colab instead of allow_skip onto a broken lease;
#     - explicit single backend command-code probe fatal (exit 1) appends
#       healthy candidates from the full pool and lands on colab (outcome=next
#       error_code=agent_probe_failed backend=okx);
#     - real-binary smoke runs the spawn path and fails over missing checkout.
#   PASS_TO_PASS
#     - healthy new-lane spawn records external_id, grows transcript over two
#       prompts, and writes the dispatch ledger;
#     - checkout empty-workspace/origin-unknown/non-authoritative invariants
#       stay green;
#     - clone via insteadOf rewrite + commit + push round-trips.
#
# The fixture is overlaid at test time and is not modified after the first FAIL.
set -euo pipefail

repo_arg="${1:?usage: $0 <repo-dir>}"
repo="$(cd "$repo_arg" && pwd)"
script_dir="$(cd "$(dirname "$0")" && pwd)"
fixture="$script_dir/acceptance/okx-spawn-rootfix-20261221/rootfix_fixture_test.go.fixture"
[ -f "$fixture" ] || { echo "fixture missing: $fixture" >&2; exit 2; }

tmp="$(mktemp -d "${TMPDIR:-/tmp}/acc-okx-rootfix-XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
overlay="$tmp/overlay.json"
python3 - "$fixture" "$repo/cmd/acp-remote/zz_acceptance_okx_rootfix_test.go" "$overlay" <<'PY'
import json, sys
fixture, target, out = sys.argv[1:4]
json.dump({"Replace": {target: fixture}}, open(out, "w"))
PY

fail=0
pass=0
run_case() {
  local name="$1"; shift
  local log="$tmp/$name.log"
  local rc=0
  set +e
  "$@" >"$log" 2>&1
  rc=$?
  set -e
  echo "=== CASE $name rc=$rc ==="
  cat "$log"
  if [ "$rc" -eq 0 ]; then
    echo "=== RESULT $name PASS ==="
    pass=$((pass + 1))
  else
    echo "=== RESULT $name FAIL rc=$rc ==="
    fail=$((fail + 1))
  fi
}

case_fixture() {
  local pattern="$1"
  (cd "$repo" && go test -overlay "$overlay" ./cmd/acp-remote -run "$pattern" -count=1 -v)
}

case_checkout_invariants() {
  (cd "$repo" && go test ./cmd/acp-remote -count=1 -v -run '^(TestCheckoutGateAllowsEmptyWorkspace|TestCheckoutGateOriginProbeUnknownDoesNotQuarantine|TestSpawnShapeRemoteSessionCwdSkipsLocalMirrorPushAndAllows|TestCheckoutGateSkipsMissingLocalSourceAndAllows)$')
}

case_smoke_binary() {
  (cd "$repo" && go build -o "$tmp/acp-remote" ./cmd/acp-remote) || return $?
  (cd "$repo" && SMOKE_ACP_BIN="$tmp/acp-remote" go test -overlay "$overlay" ./cmd/acp-remote -run '^TestSmokeRealBinaryOkxRootfixCheckoutFailover$' -count=1 -v)
}

case_git_clone_push() {
  local root="$tmp/git-e2e"
  mkdir -p "$root/remotes"
  git init -q "$root/src"
  git -C "$root/src" config user.name acceptance
  git -C "$root/src" config user.email acceptance@example.invalid
  printf 'clone push e2e\n' > "$root/src/README.md"
  git -C "$root/src" add README.md
  git -C "$root/src" commit -qm 'clone push e2e'
  git clone -q --bare "$root/src" "$root/remotes/demo.git"
  printf '[url "file://%s/remotes/"]\n\tinsteadOf = https://github.com/stickland1101/\n' "$root" > "$root/gitconfig"
  GIT_CONFIG_GLOBAL="$root/gitconfig" GIT_CONFIG_NOSYSTEM=1 \
    git clone -q https://github.com/stickland1101/demo.git "$root/cloned"
  git -C "$root/cloned" config user.name acceptance
  git -C "$root/cloned" config user.email acceptance@example.invalid
  printf 'push roundtrip\n' > "$root/cloned/PUSH.md"
  git -C "$root/cloned" add PUSH.md
  git -C "$root/cloned" commit -qm 'push roundtrip'
  GIT_CONFIG_GLOBAL="$root/gitconfig" GIT_CONFIG_NOSYSTEM=1 \
    git -C "$root/cloned" push -q origin HEAD:refs/heads/acceptance-e2e
  local cloned_head bare_head
  cloned_head="$(git -C "$root/cloned" rev-parse HEAD)"
  bare_head="$(git -C "$root/remotes/demo.git" rev-parse refs/heads/acceptance-e2e)"
  [ "$cloned_head" = "$bare_head" ]
  echo "clone-push-ok origin=$(git -C "$root/cloned" config --get remote.origin.url) head=$cloned_head bare_head=$bare_head"
}

echo "repo=$repo head=$(git -C "$repo" rev-parse HEAD) branch=$(git -C "$repo" symbolic-ref --short -q HEAD || echo detached)"
run_case f2p_missing_checkout_failover case_fixture '^TestAcceptanceOkxRootfixMissingCheckoutFailover$'
run_case f2p_probe_fatal_failover case_fixture '^TestAcceptanceOkxRootfixProbeFatalFailover$'
run_case p2p_new_lane_spawn_external_growth case_fixture '^TestAcceptanceOkxRootfixNewLaneSpawnExternalGrowth$'
run_case p2p_checkout_invariants case_checkout_invariants
run_case smoke_binary_spawn_failover case_smoke_binary
run_case p2p_git_clone_push case_git_clone_push

echo "=== SUMMARY pass=$pass fail=$fail ==="
[ "$fail" -eq 0 ]
