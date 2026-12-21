#!/usr/bin/env bash
# Real-binary smoke for OKX-SPAWN-ROOTFIX2 (2026-12-21):
# build cmd/acp-remote from this worktree, start it with explicit unicom whose
# checkout probe returns exists=0, assert short-breaker + failover to colab,
# real session/new answer, no external cancelled, clean exit 0.
# Usage: scripts/smoke-okx-spawn-rootfix2-20261221.sh <repo-dir>
set -euo pipefail
repo_arg="${1:?usage: $0 <repo-dir>}"
repo="$(cd "$repo_arg" && pwd)"
script_dir="$(cd "$(dirname "$0")" && pwd)"
fixture="$script_dir/acceptance/okx-spawn-rootfix2-20261221/checkout_not_ready_fixture_test.go.fixture"
[ -f "$fixture" ] || { echo "fixture missing: $fixture" >&2; exit 2; }
tmp="$(mktemp -d "${TMPDIR:-/tmp}/smoke-okx-rootfix2-XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
echo "== build cmd/acp-remote =="
(cd "$repo" && go build -o "$tmp/acp-remote" ./cmd/acp-remote)
overlay="$tmp/overlay.json"
python3 - "$fixture" "$repo/cmd/acp-remote/zz_acceptance_okx_rootfix2_test.go" "$overlay" <<'PY'
import json, sys
fixture, target, out = sys.argv[1:4]
json.dump({"Replace": {target: fixture}}, open(out, "w"))
PY
echo "== run real-binary smoke =="
set +e
(cd "$repo" && SMOKE_ACP_BIN="$tmp/acp-remote" go test -overlay "$overlay" ./cmd/acp-remote \
  -run '^TestSmokeRealBinaryCheckoutNotReadyFailover$' -count=1 -v)
rc=$?
set -e
echo "== SMOKE rc=$rc =="
exit "$rc"
