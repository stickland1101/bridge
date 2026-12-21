#!/usr/bin/env bash
# 先失败复现/验收脚本：后端从 BackendsSource 消失时，旧隧道上的在途请求
# 必须自然跑完（drain），不能 closeDetached("backend-removed") 直接杀流。
#
# 用法：
#   scripts/relay-stream-drop-root2-repro.sh                  # 当前支验收（必须 PASS）
#   scripts/relay-stream-drop-root2-repro.sh --baseline [rev] # 把同一测试放进旧代码
#                                                             # worktree，必须 FAIL（默认 rev=origin/beta）
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"
TEST='^TestBackendRemovedDrainsActiveTunnel$'

if [[ "${1:-}" == "--baseline" ]]; then
  rev=${2:-origin/beta}
  wt=$(mktemp -d /tmp/lane-keeper0048-root2-baseline.XXXXXX)
  cleanup() {
    git -C "$ROOT" worktree remove --force "$wt" >/dev/null 2>&1 || true
    rm -rf "$wt"
  }
  trap cleanup EXIT
  git -C "$ROOT" worktree add --detach "$wt" "$rev" >/dev/null
  # 旧代码没有这条回归测试；只把测试文件贴进旧 tree，保持旧生产代码不动。
  cp "$ROOT/internal/relay/relay_backend_removed_drain_test.go" "$wt/internal/relay/"
  set +e
  (cd "$wt" && go test ./internal/relay -run "$TEST" -count=1 -v)
  rc=$?
  set -e
  if [[ $rc -eq 0 ]]; then
    echo "BASELINE_UNEXPECTED_PASS rev=$rev" >&2
    exit 1
  fi
  echo "BASELINE_FAIL_CONFIRMED rev=$rev (expected: 在途流被 tunnel-closed/backend-removed 切断)"
  exit 0
fi

go test ./internal/relay -run "$TEST" -count=1 -v
echo "ACCEPTANCE_PASS $TEST"
