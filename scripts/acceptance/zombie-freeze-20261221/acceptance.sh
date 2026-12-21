#!/usr/bin/env bash
# 先失败验收脚本（zombie-freeze 审计 20261221）。
#
# 三个测试用 go test -overlay 挂进对应包，不改工作树：
#   A internal/server     attach 必须解冻“已 stopped 但 frozen=false”的会话
#   B internal/sessionclient  心跳有应答但数据面无进展时必须重连
#   C cmd/acp-remote      startSessionSync 不得跨 stop 持有 syncMu
#
# 用法：
#   ./acceptance.sh                # 修复前：要求全部 FAIL（默认）
#   ./acceptance.sh --expect-pass  # 修复后：要求全部 PASS
#
# 只依赖 go；不需要网络（模块已在本地缓存时）。
#
# 三个 _test.go 放在 testdata/ 下：go 工具链会忽略 testdata 目录，避免
# 同一目录混有 server/sessionclient/main 三个 package 而让 go build ./... 失败；
# -overlay 仍按原样把它们挂进目标包，测试语义不变。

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

tmp="$(mktemp -d "${TMPDIR:-/tmp}/zombie-accept.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT

cat >"$tmp/overlay.json" <<EOF
{"Replace":{
 "$root/internal/server/zz_zombie_acceptance_test.go":"$here/testdata/attach_revive_test.go",
 "$root/internal/sessionclient/zz_zombie_acceptance_test.go":"$here/testdata/pump_no_progress_test.go",
 "$root/cmd/acp-remote/zz_zombie_acceptance_test.go":"$here/testdata/sync_stop_test.go"
}}
EOF

fail=0
run_one() { # pkg test want(fail|pass) label
  local pkg="$1" test="$2" want="$3" label="$4"
  local out status
  out="$(cd "$root" && go test -overlay="$tmp/overlay.json" "$pkg" -run "^${test}$" -count=1 2>&1)"
  status=$?
  local got="pass"
  [ $status -ne 0 ] && got="fail"
  if [ "$got" = "$want" ]; then
    echo "OK   [$label] $test -> $got (期望 $want)"
  else
    echo "BAD  [$label] $test -> $got (期望 $want)"
    echo "$out" | tail -n 25
    fail=1
  fi
}

if [ "$mode" = "fail-first" ]; then
  run_one ./internal/server       TestAttachRevivesUntrackedStoppedSession          fail A
  run_one ./internal/sessionclient TestPumpNoProgressCapReconnectsDespiteHeartbeatReplies fail B
  run_one ./cmd/acp-remote        TestStartSessionSyncDoesNotBlockOnSlowStop        fail C
else
  run_one ./internal/server       TestAttachRevivesUntrackedStoppedSession          pass A
  run_one ./internal/sessionclient TestPumpNoProgressCapReconnectsDespiteHeartbeatReplies pass B
  run_one ./cmd/acp-remote        TestStartSessionSyncDoesNotBlockOnSlowStop        pass C
fi

if [ $fail -ne 0 ]; then
  echo "acceptance: 有测试与期望不符（mode=$mode）" >&2
  exit 1
fi
echo "acceptance: 全部符合期望（mode=$mode）"
