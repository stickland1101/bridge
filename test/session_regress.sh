#!/usr/bin/env bash
# 会话生命周期管理（P0-P2）的统一回测脚本。
# 覆盖：协议扩展、状态机、replay、退避、server attach/resume、排队、
# shim 重连去重、文件增量同步、可观测子命令。
set -uo pipefail
cd "$(dirname "$0")/.."

PASS=0; FAIL=0
run() {
  local label="$1"; shift
  printf '%-46s' "$label"
  if "$@" >/tmp/sr-out.$$ 2>&1; then
    echo "PASS"; PASS=$((PASS+1))
  else
    echo "FAIL"; FAIL=$((FAIL+1)); sed 's/^/    /' /tmp/sr-out.$$ | tail -20
  fi
  rm -f /tmp/sr-out.$$
}

echo "========== P0-a proto 扩展 =========="
run "proto: 帧类型/编解码/向后兼容" go test ./internal/proto/ -count=1

echo "========== P0-b 状态机/replay/退避/注册表 =========="
run "session: 状态机+ReplayBuffer+Backoff+Registry" go test ./internal/session/ -count=1

echo "========== P1-a server 断联保活/attach/resume =========="
run "server: 可恢复会话集成测试" go test ./internal/server/ -run 'TestResumable|TestResumeDisabled' -count=1

echo "========== P1-b shim 重连/退避/去重/fallback =========="
run "shim: resilient pump 重连去重" go test ./cmd/bridge/ -run 'TestSeqDeduper|TestResilientPump' -count=1

echo "========== P1-c 文件 cursor 增量同步 =========="
run "sessionfile: cursor 合并逻辑" go test ./internal/sessionfile/ -run 'TestComputeCursor|TestMerge' -count=1
run "shim: 重连后增量 reconcile" go test ./cmd/bridge/ -run 'TestReconcile' -count=1

echo "========== P2 排队 + 零执行器 =========="
run "server: 排队 helper + 端到端" go test ./internal/server/ -run 'TestWaitSessionSlot|TestSessionQueue' -count=1

echo "========== P0-c 可观测子命令 =========="
run "cmd: session list/status" go test ./cmd/bridge/ -run 'TestCmdSession' -count=1
run "server: health 韧性字段" go test ./internal/server/ -run 'TestHealthReportsResilienceFields' -count=1

echo "========== 全量编译/vet =========="
run "go build ./..." go build ./...
run "go vet ./..." go vet ./...

echo ""
echo "========== 汇总: $PASS PASS / $FAIL FAIL =========="
[ "$FAIL" -eq 0 ]
