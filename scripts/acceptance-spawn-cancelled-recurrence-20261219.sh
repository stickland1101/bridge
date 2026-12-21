#!/usr/bin/env bash
# Acceptance for spawn-cancelled recurrence (transient repo-probe failure).
#
# Usage: scripts/acceptance-spawn-cancelled-recurrence-20261219.sh <repo-dir>
#
# Criterion:
#   FAIL_TO_PASS
#     - transient post-spawn repo probe (HTTP 503) on the first lease must not
#       turn the spawn into a terminal/cancelled failure: bounded retry switches
#       to the next lease, establishes the session, and never forwards
#       session/new to the rejected lease or twice to the accepted lease;
#     - persistent transient failures (HTTP 502) are bounded by
#       BRIDGE_SESSION_MIGRATE_LEASE_RETRIES and end with structured
#       error_code=dispatch_repo_probe_failed (not an unbounded retry loop).
#   PASS_TO_PASS
#     - healthy normal spawn probes once and forwards initialize/session/new once;
#     - lane_notify workspace tool/inbox test suite still passes;
#     - clone shape with Git insteadOf rewrite still clones the expected commit.
#
# The production-shaped fixture is overlaid at test time and is not modified
# after the first FAIL run.
set -euo pipefail

repo_arg="${1:?usage: $0 <repo-dir>}"
repo="$(cd "$repo_arg" && pwd)"
script_dir="$(cd "$(dirname "$0")" && pwd)"
fixture="$script_dir/acceptance/spawn-cancelled-recurrence-20261219/cred_repo_probe_retry_fixture_test.go.fixture"
[ -f "$fixture" ] || { echo "fixture missing: $fixture" >&2; exit 2; }

tmp="$(mktemp -d "${TMPDIR:-/tmp}/acc-spawn-cancelled-XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
overlay="$tmp/overlay.json"
python3 - "$fixture" "$repo/cmd/acp-remote/zz_acceptance_spawn_cancelled_recurrence_test.go" "$overlay" <<'PY'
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

case_probe() {
  local pattern="$1"
  (cd "$repo" && go test -overlay "$overlay" ./cmd/acp-remote -run "$pattern" -count=1 -v)
}

case_lane_notify() {
  (cd "$repo" && python3 deploy/test_lane_notify_inbox.py)
}

case_clone_shape() {
  local root="$tmp/clone-shape"
  mkdir -p "$root/remotes"
  git init -q "$root/src"
  git -C "$root/src" config user.name acceptance
  git -C "$root/src" config user.email acceptance@example.invalid
  printf 'clone shape\n' > "$root/src/README.md"
  git -C "$root/src" add README.md
  git -C "$root/src" commit -qm 'clone shape'
  git clone -q --bare "$root/src" "$root/remotes/demo.git"
  printf '[url "file://%s/remotes/"]\n\tinsteadOf = https://github.com/stickland1101/\n' "$root" > "$root/gitconfig"
  GIT_CONFIG_GLOBAL="$root/gitconfig" GIT_CONFIG_NOSYSTEM=1 \
    git clone -q https://github.com/stickland1101/demo.git "$root/cloned"
  test -f "$root/cloned/README.md"
  test "$(git -C "$root/cloned" rev-parse --is-inside-work-tree)" = "true"
  test "$(git -C "$root/cloned" rev-parse HEAD)" = "$(git -C "$root/src" rev-parse HEAD)"
  echo "clone-shape origin=$(git -C "$root/cloned" config --get remote.origin.url) head=$(git -C "$root/cloned" rev-parse HEAD)"
}

echo "repo=$repo head=$(git -C "$repo" rev-parse HEAD) branch=$(git -C "$repo" symbolic-ref --short -q HEAD || echo detached)"
run_case f2p_transient_retry case_probe '^TestAcceptanceSpawnCancelledRecurrenceTransientProbeRetries$'
run_case f2p_retry_bounded case_probe '^TestAcceptanceSpawnCancelledRecurrenceRetryBounded$'
run_case p2p_normal_spawn case_probe '^TestAcceptanceSpawnCancelledRecurrenceNormalSpawn$'
run_case p2p_lane_notify case_lane_notify
run_case p2p_clone_shape case_clone_shape

echo "=== SUMMARY pass=$pass fail=$fail ==="
[ "$fail" -eq 0 ]
