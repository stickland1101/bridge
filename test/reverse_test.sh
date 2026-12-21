#!/usr/bin/env bash
# 反向连接（执行端主动外连）模式端到端测试。
#
# 拓扑：
#   relay :18890（注册端点） + 后端 agent 映射到本地 :19011
#   执行端 serve -connect ws://relay:18890/... 主动外连注册，不对外监听
#   shim/exec/status 的 backends.json 把 agent url 指向 relay 的 :19011
#
# 覆盖：空载 503 / 注册发现 / exec / cwd / WS 会话双工 / 断线自动重连
set -u
cd "$(dirname "$0")/.."
BRIDGE=./bridge
TOKEN="reversetest-token-0123456789abcdef"
WORK=$(mktemp -d /tmp/bridge-reverse.XXXXXX)
export BRIDGE_TASKS="$WORK/tasks.jsonl"
export BRIDGE_QUEUE="$WORK/exec-queue.json"
LOG_R="$WORK/relay.log"
LOG_S="$WORK/serve.log"
CFG="$WORK/backends.json"
PIDS=""
cleanup() {
  for p in $PIDS; do kill "$p" 2>/dev/null || true; done
  sleep 0.2
}
trap cleanup EXIT

RELAY_PORT=18890
BACKEND_PORT=19011

cat >"$CFG" <<EOF
{
  "backends": [
    {"name":"agent","url":"http://127.0.0.1:$BACKEND_PORT","token":"$TOKEN",
     "priority":100,"session":true,"exec":true,"max_concurrent":4}
  ],
  "fallback_local": false
}
EOF

start_relay() {
  RELAY_TOKEN="$TOKEN" "$BRIDGE" relay -listen 127.0.0.1:$RELAY_PORT \
    -backend agent=127.0.0.1:$BACKEND_PORT -token-env RELAY_TOKEN >>"$LOG_R" 2>&1 &
  echo $!
}

pass=0; fail=0
ck() { if [ "$2" = "$3" ]; then echo "  ok   $1"; pass=$((pass+1)); else echo "  FAIL $1 (got=[$2] want=[$3])"; fail=$((fail+1)); fi; }
has() { case "$2" in *"$3"*) echo yes;; *) echo no;; esac; }

echo "=== 构建 WS 检查器 ==="
go build -o "$WORK/wscheck" ./cmd/wscheck || exit 1

echo "=== [1] 启动 relay ==="
RPID=$(start_relay); PIDS="$PIDS $RPID"
sleep 0.5

echo "=== [1b] 空载：无执行端挂载时后端端口返回 503 ==="
EMPTY_CODE=$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 \
  "http://127.0.0.1:$BACKEND_PORT/v1/health" 2>/dev/null || echo "000")
ck "空载返回 503" "$EMPTY_CODE" "503"
AGENTS0=$(curl -s http://127.0.0.1:$RELAY_PORT/v1/agents)
ck "空载 agents=0" "$(printf '%s' "$AGENTS0" | grep -o '"count":[0-9]*' | head -1)" '"count":0'

echo "=== [2] 启动执行端（主动外连，不对外监听）==="
BRIDGE_TOKEN="$TOKEN" "$BRIDGE" serve -connect ws://127.0.0.1:$RELAY_PORT/v1/tunnel/register \
  -name agent -roots "$WORK,/tmp" -token-env BRIDGE_TOKEN -max-jobs 4 -reconnect-delay 1s >"$LOG_S" 2>&1 &
SPID=$!; PIDS="$PIDS $SPID"
sleep 1.2
echo "--- serve log ---"; cat "$LOG_S"

echo "=== [3] 注册发现 ==="
AGENTS=$(curl -s http://127.0.0.1:$RELAY_PORT/v1/agents)
ck "执行端已主动注册" "$(has x "$AGENTS" '"agent"')" "yes"

echo "=== [4] exec 经反向隧道 ==="
OUT=$("$BRIDGE" exec -config "$CFG" -cwd "$WORK" -- echo HELLO_REVERSE 2>&1)
ck "exec 往返" "$(has x "$OUT" HELLO_REVERSE)" "yes"

echo "=== [5] exec -cwd / -roots 透传 ==="
mkdir -p "$WORK/sub"; printf 'reverse-fs-ok' > "$WORK/sub/f.txt"
OUT2=$("$BRIDGE" exec -config "$CFG" -cwd "$WORK/sub" -- cat f.txt 2>&1)
ck "cwd 透传" "$(has x "$OUT2" reverse-fs-ok)" "yes"

echo "=== [6] WebSocket 会话双工经反向隧道 ==="
WSOUT=$(timeout 15 "$WORK/wscheck" http://127.0.0.1:$BACKEND_PORT "$TOKEN" "$WORK" 2>&1)
echo "  $WSOUT"
ck "WS upgrade + 双工回显" "$(has x "$WSOUT" WS_TUNNEL_OK)" "yes"

echo "=== [7] 断线自动重连 ==="
kill $RPID 2>/dev/null; sleep 0.4
RPID=$(start_relay); PIDS="$PIDS $RPID"
sleep 3
OUT3=$("$BRIDGE" exec -config "$CFG" -cwd "$WORK" -- echo AFTER_RECONNECT 2>&1)
ck "重连后恢复服务" "$(has x "$OUT3" AFTER_RECONNECT)" "yes"
RECONN=$(grep -c "reconnecting" "$LOG_S" || true)
ck "触发过重连逻辑" "$([ "$RECONN" -ge 1 ] && echo yes || echo no)" "yes"

echo "=== [8] 断联即时感知：杀掉执行端后归零空载 ==="
kill $SPID 2>/dev/null; wait $SPID 2>/dev/null || true
sleep 0.8
AGENTS2=$(curl -s http://127.0.0.1:$RELAY_PORT/v1/agents)
ck "断联后 agents=0" "$(printf '%s' "$AGENTS2" | grep -o '"count":[0-9]*' | head -1)" '"count":0'
EMPTY2=$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 \
  "http://127.0.0.1:$BACKEND_PORT/v1/health" 2>/dev/null || echo "000")
ck "断联后后端 503" "$EMPTY2" "503"

echo ""
echo "===== 反向模式测试: 通过 $pass / 失败 $fail ====="
[ "$fail" -eq 0 ]
