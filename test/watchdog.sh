#!/usr/bin/env bash
# 内建看门狗回归（替代 deploy/watchdog/tunnel-watchdog.sh 的那部分）。
#
# 两个必须区分开的场景：
#   A) 曾经连上过，之后连续失联超过阈值 → 退出码 1，让 systemd 重启。
#      （这是"隧道假死"：进程还在，但数据面已经不通。）
#   B) 从来没连上过（relay 没发布 / 地址写错）→ 只告警，进程必须活着。
#      重启解决不了配置错误，还会把 systemd 打进 start-limit 失败态。
#
# 用法: bash test/watchdog.sh [bridge 二进制路径]
set -uo pipefail

# 取二进制：位置参数 > BRIDGE_BIN > 仓库根 ./bridge > 已安装的那份
BIN_ARG=${1:-${BRIDGE_BIN:-}}
if [ -z "$BIN_ARG" ]; then
  for c in ./bridge /home/collin/.local/bin/bridge; do [ -x "$c" ] && { BIN_ARG=$c; break; }; done
fi
BIN_ARG=${BIN_ARG:-./bridge}
[ -x "$BIN_ARG" ] || { echo "找不到可执行文件: $BIN_ARG（用 $0 <二进制路径> 或 BRIDGE_BIN 指定）"; exit 1; }
BIN=$(cd "$(dirname "$BIN_ARG")" && pwd)/$(basename "$BIN_ARG")
# 二进制版本不对时立刻停：仓库根目录经常躺着上一次构建的 ./bridge，
# 用它跑出来的 5 条失败会让人以为是看门狗坏了，其实是"测了个旧二进制"。
"$BIN" serve -h 2>&1 | grep -q -- "-watchdog-timeout" || {
  echo "$BIN 不支持 -watchdog-timeout（旧版本二进制？）"; exit 1; }

WORK=$(mktemp -d)
RELAY_PORT=${RELAY_PORT:-$((18800 + RANDOM % 400))}
BACKEND_PORT=$((RELAY_PORT + 1000))
TOKEN="wd-$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"
export BRIDGE_TOKEN="$TOKEN"
export BRIDGE_SCHED=off
export BRIDGE_LEASES="$WORK/leases.json"
export BRIDGE_LOG="$WORK/shim.log"

PIDS=""
cleanup() {
  for p in $PIDS; do kill "$p" 2>/dev/null; done
  rm -rf "$WORK"
}
trap cleanup EXIT

PASS=0; FAIL=0
ck() {
  if [ "$2" = "$3" ]; then echo "  ok   $1"; PASS=$((PASS+1));
  else echo "  FAIL $1  期望[$3] 实际[$2]"; FAIL=$((FAIL+1)); fi
}

# 等到某个端口可连（最多 $2 秒）
wait_port() {
  for _ in $(seq 1 $(( $2 * 10 ))); do
    (exec 3<>/dev/tcp/127.0.0.1/"$1") 2>/dev/null && { exec 3>&-; return 0; }
    sleep 0.1
  done
  return 1
}

echo "[A] 连上过之后隧道死掉 → 退出码 1（让 systemd 重启）"
mkdir -p "$WORK/srv"
RELAY_TOKEN="$TOKEN" "$BIN" relay -listen "127.0.0.1:$RELAY_PORT" \
  -backend "agent=127.0.0.1:$BACKEND_PORT" -token-env RELAY_TOKEN \
  > "$WORK/relay-a.log" 2>&1 &
RPID=$!; PIDS="$PIDS $RPID"
wait_port "$RELAY_PORT" 10 || { echo "  FAIL relay 未起来"; cat "$WORK/relay-a.log"; }

BRIDGE_TOKEN="$TOKEN" "$BIN" serve -connect "ws://127.0.0.1:$RELAY_PORT/v1/tunnel/register" \
  -name agent -roots "$WORK/srv" -token-env BRIDGE_TOKEN \
  -reconnect-delay 500ms -watchdog-timeout 3s \
  > "$WORK/serve-a.log" 2>&1 &
SPID=$!; PIDS="$PIDS $SPID"

connected=0
for _ in $(seq 1 100); do
  grep -q "reverse: connected" "$WORK/serve-a.log" 2>/dev/null && { connected=1; break; }
  kill -0 "$SPID" 2>/dev/null || break
  sleep 0.1
done
ck "启动后连上隧道" "$connected" "1"

# 杀掉 relay：隧道假死，serve 应该在看门狗阈值后自杀而不是干等。
kill "$RPID" 2>/dev/null
rc=""; for _ in $(seq 1 100); do
  if ! kill -0 "$SPID" 2>/dev/null; then wait "$SPID" 2>/dev/null; rc=$?; break; fi
  sleep 0.1
done
ck "看门狗触发退出码" "${rc:-still-alive}" "1"
ck "日志说明是看门狗" "$(grep -c 'watchdog: 隧道连续失联' "$WORK/serve-a.log")" "1"

echo "[B] 从来没连上过 → 只告警，不退出"
# 指向一个没人监听的端口：注册永远失败。
DEAD_PORT=$((RELAY_PORT + 7))
BRIDGE_TOKEN="$TOKEN" "$BIN" serve -connect "ws://127.0.0.1:$DEAD_PORT/v1/tunnel/register" \
  -name agent -roots "$WORK/srv" -token-env BRIDGE_TOKEN \
  -reconnect-delay 200ms -watchdog-timeout 2s \
  > "$WORK/serve-b.log" 2>&1 &
BPID=$!; PIDS="$PIDS $BPID"
sleep 7   # 阈值 2s，等足 3.5 倍
if kill -0 "$BPID" 2>/dev/null; then alive=yes; else alive=no; fi
ck "从未连上时进程存活" "$alive" "yes"
ck "告警一次（不刷屏）" "$(grep -c '仍未注册成功' "$WORK/serve-b.log")" "1"
ck "没有误报失联退出" "$(grep -c '隧道连续失联' "$WORK/serve-b.log")" "0"

echo
echo "===== 通过 $PASS / 失败 $FAIL ====="
[ "$FAIL" -eq 0 ]
