#!/usr/bin/env bash
# 会话全生命周期端到端回测：真实二进制，shim → relay → 执行端。
#
#   建立 → 链路中断（杀 relay）→ 续传 → 离线输入 → 正常退出
#   → 被信号终止 → shim 被强杀（挂起 → 宽限到期回收）
#   → 排队 → 按 id 销毁
#
# 端口与线上（18880/19001）及其他回归脚本错开；所有状态文件都在临时目录里。
# 用法: bash test/lifecycle_regress.sh [./bridge]
set -u
BIN=$(readlink -f "${1:-./bridge}")
[ -x "$BIN" ] || { echo "找不到可执行文件 $BIN（先 make build）"; exit 2; }

WORK=$(mktemp -d /tmp/bridge-life.XXXXXX)
export BRIDGE_TASKS="$WORK/tasks.jsonl"
export BRIDGE_QUEUE="$WORK/exec-queue.json"
RELAY_PORT=${RELAY_PORT:-18895}
BACKEND_PORT=${BACKEND_PORT:-19015}
GRACE=${GRACE:-6}
TOKEN="lifecycle-regress-token-0123456789abcdef"
export BRIDGE_TOKEN="$TOKEN" RELAY_TOKEN="$TOKEN"
export BRIDGE_CONFIG="$WORK/backends.json"
# 回归测试固定旧选路：不要读线上 sched.json/leases。
export BRIDGE_SCHED=off
export BRIDGE_LEASES="$WORK/leases.json"
export BRIDGE_LOG="$WORK/shim.log"
export BRIDGE_SESSIONS_FILE="$WORK/sessions.jsonl"
export BRIDGE_REMOTE_BIN=/bin/sh BRIDGE_FALLBACK=0 BRIDGE_HEARTBEAT=0

PIDS=""
cleanup() {
  for p in $PIDS; do kill -9 "$p" 2>/dev/null; wait "$p" 2>/dev/null; done
  # 执行端被强杀时来不及回收会话：把测试里起的 agent 进程清掉。
  for f in "$WORK"/*.pid; do
    [ -f "$f" ] || continue
    kill -9 "$(cat "$f")" 2>/dev/null
  done
  [ "${KEEP:-0}" = 1 ] && echo "保留现场: $WORK" || rm -rf "$WORK"
}
trap cleanup EXIT

PASS=0; FAIL=0
ok()   { echo "  ok   $1"; PASS=$((PASS+1)); }
bad()  { echo "  FAIL $1"; FAIL=$((FAIL+1)); }
ck()   { if [ "$2" = "$3" ]; then ok "$1"; else bad "$1  期望[$3] 实际[$2]"; fi; }
ckin() { case "$2" in *"$3"*) ok "$1";; *) bad "$1  期望包含[$3] 实际[$2]";; esac; }
# wait_for 秒数 描述 命令...   —— 轮询直到命令成功
wait_for() {
  local t=$1 what=$2; shift 2
  local end=$(( $(date +%s%N) + t * 1000000000 ))
  while [ "$(date +%s%N)" -lt "$end" ]; do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 0.1
  done
  return 1
}
gone() { ! kill -0 "$1" 2>/dev/null; }
ps_out() { "$BIN" session ps 2>&1; }
ps_has() { ps_out | grep -q -- "$1"; }

mkdir -p "$WORK/proj"
cat > "$WORK/backends.json" <<EOF
{ "backends": [{"name":"agent","url":"http://127.0.0.1:$BACKEND_PORT","token_env":"BRIDGE_TOKEN",
                "priority":100,"session":true,"exec":true,"max_concurrent":4}],
  "auto_push": false, "sync_pi_auth": false, "fallback_local": false, "health_ttl_s": 1 }
EOF

# 被测"agent"：把 pid 写到文件，逐行应答；burst 连续吐 40 行（4 秒），quit 以 7 退出。
cat > "$WORK/agent.sh" <<'EOF'
echo $$ > "$1"
echo READY
while IFS= read -r l; do
  case "$l" in
    quit)  exit 7 ;;
    burst) i=0; while [ $i -lt 40 ]; do echo "burst-$i"; i=$((i+1)); sleep 0.1; done ;;
    *)     echo "got:$l" ;;
  esac
done
EOF

start_relay() {
  "$BIN" relay -listen "127.0.0.1:$RELAY_PORT" -backend "agent=127.0.0.1:$BACKEND_PORT" \
    -token-env RELAY_TOKEN >> "$WORK/relay.log" 2>&1 &
  RPID=$!; PIDS="$PIDS $RPID"
}
start_serve() {
  "$BIN" serve -connect "ws://127.0.0.1:$RELAY_PORT/v1/tunnel/register" -name agent \
    -roots "$WORK" -token-env BRIDGE_TOKEN -max-jobs 4 -max-sessions 1 \
    -session-detach-grace "${GRACE}s" -session-queue-wait 30s -reconnect-delay 1s \
    >> "$WORK/serve.log" 2>&1 &
  SPID=$!; PIDS="$PIDS $SPID"
}
agent_up() { curl -fsS "http://127.0.0.1:$BACKEND_PORT/v1/health" | grep -q '"ok":true'; }

# start_shim 名字 fd —— 起一个 shim，stdin 接 fifo（由本脚本持有写端）。
start_shim() {
  local name=$1 fd=$2
  mkfifo "$WORK/$name.in"
  ( cd "$WORK/proj" && exec "$BIN" shim -- "$WORK/agent.sh" "$WORK/$name.pid" \
      < "$WORK/$name.in" > "$WORK/$name.out" 2> "$WORK/$name.err" ) &
  eval "SHIM_$name=$!"
  PIDS="$PIDS $!"
  eval "exec $fd> \"$WORK/$name.in\""
}
shim_pid() { eval "echo \$SHIM_$1"; }
out_has() { grep -q -- "$2" "$WORK/$1.out"; }

start_relay; start_serve
wait_for 10 "执行端挂载" agent_up || { echo "执行端未能挂载"; cat "$WORK"/*.log; exit 1; }

echo "[1] 建立：ACTIVE，可恢复"
start_shim A 3
wait_for 10 "A 就绪" out_has A READY && ok "会话建立并收到首个输出" || bad "会话未建立: $(cat "$WORK/A.err" "$WORK/shim.log" 2>/dev/null | tail -5)"
ckin "health 报告支持恢复" "$(curl -s "http://127.0.0.1:$BACKEND_PORT/v1/health")" '"session_resume":true'
PS1OUT=$(ps_out)
ckin "session ps 显示 ACTIVE" "$PS1OUT" "ACTIVE"
ckin "session ps 显示已连接" "$PS1OUT" "已连接"
APID=$(cat "$WORK/A.pid")

echo "[2] 链路中断期间持续输出：续传后不丢、不重、不乱序"
echo burst >&3
wait_for 5 "burst 开始" out_has A burst-3
kill -9 "$RPID"; wait "$RPID" 2>/dev/null     # relay 猝死：shim 与执行端的连接同时断
sleep 0.4
if gone "$APID"; then bad "链路中断后远端进程被杀"; else ok "链路中断后远端进程存活"; fi
start_relay
wait_for 20 "burst 收齐" out_has A burst-39 && ok "重连后收到断线期间的输出" || bad "burst 未收齐: $(grep -c '^burst-' "$WORK/A.out") / 40"
WANT=$(seq 0 39 | sed 's/^/burst-/' | tr '\n' ' ')
ck "40 行各出现一次且有序" "$(grep '^burst-' "$WORK/A.out" | tr '\n' ' ')" "$WANT"
ckin "shim 记录了续传" "$(cat "$WORK/shim.log")" "SESSION-RESUMED"
ckin "session ps 显示重连次数" "$(ps_out)" "已重连"
ck "远端仍是同一个进程" "$(cat "$WORK/A.pid")" "$APID"

echo "[3] 离线期间的输入：重连后送达，恰好一次"
kill -9 "$RPID"; wait "$RPID" 2>/dev/null
sleep 0.3
echo "typed-while-offline" >&3
sleep 0.5
start_relay
wait_for 20 "离线输入送达" out_has A "got:typed-while-offline" && ok "离线输入送达" || bad "离线输入丢失"
echo "after" >&3
wait_for 5 "后续输入" out_has A "got:after"
ck "离线输入恰好一次" "$(grep -c 'got:typed-while-offline' "$WORK/A.out")" "1"

echo "[4] 正常退出：退出码透传，会话出表，槽位归还"
echo quit >&3
wait "$(shim_pid A)"; ck "shim 退出码 = 远端退出码" "$?" "7"
exec 3>&-
wait_for 5 "会话出表" ps_has "无会话 0/1" && ok "会话出表，槽位 0/1" || bad "会话未出表: $(ps_out)"
ckin "事件流记录了结束" "$(grep '"END"' "$WORK/sessions.jsonl" | tail -1)" '"code":7'
ckin "执行端日志有结束原因" "$(cat "$WORK/serve.log")" 'reason="exit delivered"'

echo "[5] shim 被信号终止：远端立即回收，不等宽限期"
start_shim B 4
wait_for 10 "B 就绪" out_has B READY
BPID=$(cat "$WORK/B.pid")
T0=$(date +%s%N)
kill -TERM "$(shim_pid B)"; wait "$(shim_pid B)"; ck "shim 以 143 退出" "$?" "143"
exec 4>&-
if wait_for 4 "远端回收" gone "$BPID"; then
  MS=$(( ($(date +%s%N) - T0) / 1000000 ))
  [ "$MS" -lt $((GRACE * 1000)) ] && ok "远端 ${MS}ms 内回收（宽限期 ${GRACE}s）" || bad "回收用了 ${MS}ms，不早于宽限期"
else bad "shim 被终止后远端进程仍在"; fi
wait_for 5 "槽位归还" ps_has "无会话 0/1" && ok "槽位归还" || bad "槽位未归还: $(ps_out)"

echo "[6] shim 被强杀：SUSPENDED → 宽限到期 → 冻结保活 → 按需销毁"
start_shim C 5
wait_for 10 "C 就绪" out_has C READY
CPID=$(cat "$WORK/C.pid")
kill -9 "$(shim_pid C)"; wait "$(shim_pid C)" 2>/dev/null
exec 5>&-
wait_for 5 "进入 SUSPENDED" ps_has SUSPENDED && ok "进入 SUSPENDED" || bad "未进入 SUSPENDED: $(ps_out)"
ckin "显示剩余宽限" "$(ps_out)" "后回收"
if gone "$CPID"; then bad "宽限期内进程就被杀了"; else ok "宽限期内进程保活"; fi
CID=$(ps_out | awk '$3=="SUSPENDED"{print $2}')
# 宽限到期不再杀进程：冻结（SIGSTOP）保活，等重连续传；超过 suspend TTL 才回收。
wait_for $((GRACE + 10)) "宽限到期冻结" ps_has "已冻结保活" && ok "宽限到期转入冻结保活" || bad "未进入冻结: $(ps_out)"
if gone "$CPID"; then bad "冻结时不该杀进程"; else ok "冻结后进程仍保活（可重连续传）"; fi
# 冻结的会话仍在列表里（可接回），但不再占槽位：看 health 的 sessions 计数。
ckin "冻结即归还槽位" "$(curl -s "http://127.0.0.1:$BACKEND_PORT/v1/health")" '"sessions":0'
ckin "冻结的会话仍可观察" "$(ps_out)" "SUSPENDED"
ckin "执行端日志有冻结记录" "$(cat "$WORK/serve.log")" "session frozen"
# 冻结的会话仍然可以被显式销毁（不依赖 TTL 到期）。
ckin "冻结会话可被销毁" "$("$BIN" session kill "$CID" 2>&1)" "已销毁会话"
wait_for 5 "冻结会话进程回收" gone "$CPID" && ok "销毁后进程被回收" || bad "销毁后进程仍在"

echo "[7] 排队：槽位满时 QUEUED，释放后自动接上"
start_shim D 6
wait_for 10 "D 就绪" out_has D READY
start_shim E 7
wait_for 5 "E 排队" ps_has QUEUED && ok "第二条会话 QUEUED" || bad "未见 QUEUED: $(ps_out)"
ckin "显示排队位置" "$(ps_out)" "排队第 1 位"
ckin "health 报告排队数" "$(curl -s "http://127.0.0.1:$BACKEND_PORT/v1/health")" '"queued":1'
if out_has E READY; then bad "E 没排队就运行了"; fi
echo "early-input" >&7                      # 排队期间敲的输入也不能丢
echo quit >&6
wait "$(shim_pid D)"; exec 6>&-
wait_for 10 "E 接上" out_has E READY && ok "槽位释放后排队的会话自动开始" || bad "E 未能开始: $(tail -3 "$WORK/shim.log")"
wait_for 5 "E 的早期输入" out_has E "got:early-input" && ok "排队期间的输入送达" || bad "排队期间的输入丢失"

echo "[8] 按 id 销毁"
EID=$(ps_out | awk '$3=="ACTIVE"{print $2}')
KOUT=$("$BIN" session kill "$EID" 2>&1); ckin "session kill 成功" "$KOUT" "已销毁会话"
EPID=$(cat "$WORK/E.pid")
wait_for 5 "进程回收" gone "$EPID" && ok "进程被回收" || bad "销毁后进程仍在"
wait "$(shim_pid E)"; ck "shim 以 255 退出（不回落、不重启远端）" "$?" "255"
exec 7>&-
ckin "shim 得知会话已不存在" "$(cat "$WORK/shim.log")" "unknown_session"
"$BIN" session kill no-such-id >/dev/null 2>&1; ck "销毁不存在的 id 报错" "$?" "1"
wait_for 5 "最终清空" ps_has "无会话 0/1" && ok "最终无残留会话" || bad "有残留: $(ps_out)"

echo "[9] 全程状态机零违例"
ck "执行端日志无非法状态转换" "$(grep -c 'BUG session illegal transition' "$WORK/serve.log")" "0"

echo
echo "===== 生命周期回测: 通过 $PASS / 失败 $FAIL ====="
[ "$FAIL" = 0 ] || { echo "--- shim.log ---"; tail -30 "$WORK/shim.log"; echo "--- serve.log ---"; tail -30 "$WORK/serve.log"; }
[ "$FAIL" = 0 ]
