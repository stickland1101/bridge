#!/usr/bin/env bash
# 先失败验收脚本（pool-collapse-colabh 20261221 调查）。
#
# 复现 21:29–21:36 UTC 窗口（8 条会话 migration_exhausted / 10–15m wall，
# colab5/kaggle3 未接管）的三条机制假设，测试通过 go test -overlay 挂进
# 目标包，不改工作树：
#   F2P-1 cmd/acp-remote   legacy BRIDGE_SESSION_MIGRATE_BUDGET=10m 不得把
#                          suspendCap 压成 10m（否则挂起路径永不启用）
#   F2P-2 internal/sched   fresh idle 租约不得被“稳定+在用”加权饿死
#   F2P-3 internal/preflight  连续 Choose（释放 inflight 后）不得全落 colab-h
#   PROBE-1 internal/preflight  colab 全饱和时确实会跨 tier 选 kaggle3
#                          （排除“tier 顺序导致 kaggle3 永不接管”）
#   PROBE-2 internal/preflight  共享端口时池路径 undecided 回退采样单租约，
#                          新租约 colab5 对选路不可见
#
# 用法：
#   ./acceptance.sh                # 修复前：F2P 必须 FAIL，PROBE 必须 PASS
#   ./acceptance.sh --expect-pass  # 修复后：全部必须 PASS
#
# 只依赖 go；不需要网络（模块已在本地缓存时）。

set -u

mode="fail-first"
if [ "${1:-}" = "--expect-pass" ]; then
  mode="expect-pass"
fi

here="$(cd "$(dirname "$0")" && pwd)"
root="$(git -C "$here" rev-parse --show-toplevel 2>/dev/null || true)"
if [ -z "$root" ]; then
  echo "acceptance: 无法定位仓库根（$here 不在 git 工作树内）" >&2
  exit 2
fi

tmp="$(mktemp -d "${TMPDIR:-/tmp}/poolh-accept.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT

cat >"$tmp/overlay.json" <<EOF
{"Replace":{
 "$root/cmd/acp-remote/zz_poolh_acceptance_test.go":"$here/testdata/suspend_cap_test.go",
 "$root/internal/sched/zz_poolh_acceptance_test.go":"$here/testdata/pool_score_test.go",
 "$root/internal/preflight/zz_poolh_acceptance_test.go":"$here/testdata/preflight_pool_test.go"
}}
EOF

fail=0
run_one() { # pkg test first_want pass_want label
  local pkg="$1" test="$2" first_want="$3" pass_want="$4" label="$5"
  local want="$first_want"
  [ "$mode" = "expect-pass" ] && want="$pass_want"
  local out status
  out="$(cd "$root" && go test -overlay="$tmp/overlay.json" "$pkg" -run "^${test}$" -count=1 2>&1)"
  status=$?
  local got="pass"
  [ $status -ne 0 ] && got="fail"
  if [ "$got" = "$want" ]; then
    echo "OK   [$label] $test -> $got (期望 $want)"
  else
    echo "BAD  [$label] $test -> $got (期望 $want)"
    echo "$out" | tail -n 30
    fail=1
  fi
}

run_one ./cmd/acp-remote        TestAcceptanceLegacyBudgetDoesNotCollapseSuspendCap fail pass F2P-1
run_one ./internal/sched        TestAcceptanceFreshIdleLeaseNotStarvedByStableBusyPreference fail pass F2P-2
run_one ./internal/preflight    TestAcceptanceSequentialChooseCollapsesOntoColabH fail pass F2P-3
run_one ./internal/preflight    TestAcceptanceKaggleTakeoverWhenColabSaturated pass pass PROBE-1
run_one ./internal/preflight    TestAcceptanceSharedPortHidesFreshLeaseFromPool pass pass PROBE-2

if [ $fail -ne 0 ]; then
  echo "acceptance: 有测试与期望不符（mode=$mode）" >&2
  exit 1
fi
echo "acceptance: 全部符合期望（mode=$mode）"
