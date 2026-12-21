#!/usr/bin/env bash
# 全量回测流水线：构建 → 单元/集成 → 接口契约 → 模拟端到端 → 实机。
#
# 顺序是刻意的：接口契约先固定"形状"，模拟端到端证明"逻辑"，实机证明
# "真模型 + 真进程"也成立。任何一步失败立即停止，不再往下跑。
#
# 用法:
#   bash test/run_all.sh [./bridge]
#   MOX_KEY=... bash test/run_all.sh [./bridge]    # 含实机（真实 pi + 模型）
#
# 端口与线上（18880/19001/8765/3080）全部错开；所有状态文件在临时目录。
set -u
ROOT=$(cd "$(dirname "$0")/.." && pwd)
BIN=$(readlink -f "${1:-$ROOT/bridge}")
cd "$ROOT" || exit 2

export GOFLAGS=${GOFLAGS:--p=1}
export PATH="$HOME/.local/go/bin:$PATH"
export BRIDGE_SESSIONS_FILE=0

STEPS=()
FAILED=0
step() { # 名称 命令...
  local name=$1; shift
  echo
  echo "════════ $name ════════"
  local t0=$(date +%s)
  if "$@"; then
    echo "✔ $name ($(( $(date +%s) - t0 ))s)"
    STEPS+=("✔ $name ($(( $(date +%s) - t0 ))s)")
  else
    echo "✘ $name ($(( $(date +%s) - t0 ))s)"
    STEPS+=("✘ $name")
    FAILED=1
    return 1
  fi
}

[ -x "$BIN" ] || { echo "找不到 $BIN（先 make build）"; exit 2; }
echo "二进制: $BIN ($("$BIN" version))"
echo "主机:   $(nproc) 核 / $(awk '/MemTotal/{printf "%.1fG", $2/1048576}' /proc/meminfo) 内存"

step "构建与静态检查" bash -c 'go build ./... && go vet ./...' || exit 1
step "单元/集成测试（-race）" go test -race -count=1 ./... || exit 1
step "面板 JS 语法" bash -c '
  python3 - <<PY
import re
src=open("internal/dash/page.go").read()
i=src.index("const Page = \`")
body=src[i+len("const Page = \`"):]
body=body[:body.index("\`\n")]
scripts=re.findall(r"<script>(.*?)</script>", body, re.S)
open("/tmp/bridge-dash-check.js","w").write("\n".join(scripts))
PY
  node --check /tmp/bridge-dash-check.js && rm -f /tmp/bridge-dash-check.js' || exit 1
step "接口契约" bash test/api_contract.sh "$BIN" || exit 1
step "反向挂载端到端" bash test/regress.sh "$BIN" || exit 1
step "反向专项（空载/重连/断联）" bash test/reverse_test.sh "$BIN" || exit 1
step "会话全生命周期" bash test/lifecycle_regress.sh "$BIN" || exit 1
step "会话放置" bash test/placement_regress.sh "$BIN" || exit 1
step "资源调度" bash test/sched_regress.sh "$BIN" || exit 1
step "新旧二进制混跑" bash test/mixed_regress.sh "$BIN" || exit 1
if [ -n "${MOX_KEY:-}" ]; then
  step "实机会话（真实 pi + 模型）" bash test/real_agent_test.sh "$BIN" || exit 1
else
  echo
  echo "──────────────── 实机会话：跳过（未提供 MOX_KEY）────────────────"
  STEPS+=("⤼ 实机会话（未提供 MOX_KEY，已跳过）")
fi

echo
echo "════════ 汇总 ════════"
for s in "${STEPS[@]}"; do echo "  $s"; done
if [ "$FAILED" = 0 ]; then echo "全部通过"; else echo "存在失败"; fi
[ "$FAILED" = 0 ]
