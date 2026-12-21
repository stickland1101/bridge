#!/bin/sh
# ROOTFIX-L5R5-ITEM4 冷启动探针（本地，无部署、无控制面写入）。
#
# 复现「adapter 冷启动慢」路径并对照修复前后：
#   对照（等价修复前）  BRIDGE_COLDSTART=0 → codeg 侧只能等 adapter 冷启动完成，
#                       慢冷启动会把会话拖过 codeg 的 60s Initialize 硬截止；
#   修复后              默认分级预算 → 到点本地应答 initialize，超预算主动收场。
#
# 用法：scripts/probe-l5r5-item4-coldstart.sh [仓库根]
# 依赖：go（PATH 或 /tmp/go/bin），离线模块缓存。
set -u
ROOT=${1:-$(cd "$(dirname "$0")/.." && pwd)}
cd "$ROOT" || exit 1
[ -x /tmp/go/bin/go ] && PATH=/tmp/go/bin:$PATH
export PATH GOFLAGS=-mod=mod GOTOOLCHAIN=local GOPROXY=off GOCACHE=${GOCACHE:-/tmp/gocache-probe}

echo "== 1) 红：关掉分级预算（等价修复前）——冷启动窗口内不会有本地应答 =="
BRIDGE_COLDSTART=0 go test ./cmd/acp-remote/ \
  -run 'TestColdStartSlowAdapterAnsweredLocallyOnce' -count=1 2>&1 |
  grep -E '^(--- )?(FAIL|PASS|ok )|coldstart_test.go:' | head -5
echo "   期望：FAIL（本地应答断言不成立 → 只能等 adapter 冷启动）"

echo
echo "== 2) 绿：开启分级预算（默认 20s/45s，探针内缩短为 100ms/8s）——本地应答 + 迟到应答去重 =="
go test ./cmd/acp-remote/ \
  -run 'TestColdStartSlowAdapterAnsweredLocallyOnce|TestColdStartDeadAdapterRecycledFast|TestColdStartWriterDropsOnlyDuplicateInitialize' \
  -count=1 -v 2>&1 | grep -E '^(=== RUN|--- (PASS|FAIL))|^(PASS|FAIL|ok )' | head -20

echo
echo "== 3) 带宽：就绪 deadline 必须留在 codeg 60s 之内 =="
go test ./cmd/acp-remote/ -run 'TestColdStartConfigFromEnv' -count=1 -v 2>&1 |
  grep -E '^(--- (PASS|FAIL))|^(PASS|FAIL|ok )' | head -5
