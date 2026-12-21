#!/usr/bin/env bash
# 实机回测：真实 pi + 真实模型端点，经 bridge 反向隧道跑完整会话。
#
#   1. 会话命令真的在执行端执行（工作目录、文件落在执行端）
#   2. 中断（relay 被杀）后会话自动接续：同一个 pi 进程、输出不丢、命令继续跑完
#   3. 全程密钥不落日志；结束后清理临时目录
#
# 密钥只用环境变量 MOX_KEY 传入，写入临时 auth.json（0600），不经过命令行参数。
# 用法: MOX_KEY=... bash test/real_agent_test.sh [./bridge]
set -u
BIN=$(readlink -f "${1:-./bridge}")
[ -x "$BIN" ] || { echo "找不到 $BIN"; exit 2; }
: "${MOX_KEY:?需要 MOX_KEY 环境变量（模型端点密钥）}"

WORK=$(mktemp -d /tmp/bridge-real.XXXXXX)
RPORT=18894 BPORT=19014
TOKEN="real-agent-regress-token-0123456789"
export BRIDGE_TOKEN="$TOKEN" RELAY_TOKEN="$TOKEN"
export BRIDGE_CONFIG="$WORK/backends.json"
# 回归测试固定旧选路：不要读线上 sched.json/leases。
export BRIDGE_SCHED=off
export BRIDGE_LEASES="$WORK/leases.json"
export BRIDGE_PLACEMENT="$WORK/placement.json"
export BRIDGE_LOG="$WORK/shim.log"
export BRIDGE_SESSIONS_FILE="$WORK/sessions.jsonl"
export BRIDGE_REMOTE_BIN=pi
export BRIDGE_REMOTE_AGENT_DIR="$WORK/agent-home/.pi/agent"
export BRIDGE_FALLBACK=0
LOCAL_PROJ="$WORK/proj"
REMOTE_PROJ="$WORK/remote/proj"
AGENT_HOME="$WORK/agent-home"
PIDS=""
cleanup() {
  exec 9>&- 2>/dev/null
  for p in $PIDS; do kill -9 "$p" 2>/dev/null; wait "$p" 2>/dev/null; done
  # 执行端的 pi 子进程由 serve 的会话组管理；serve 被 -9 后兜底清一次。
  pkill -9 -f "$AGENT_HOME" 2>/dev/null
  rm -rf "$WORK"
}
trap cleanup EXIT

PASS=0; FAIL=0
ok()  { echo "  ok   $1"; PASS=$((PASS+1)); }
bad() { echo "  FAIL $1"; FAIL=$((FAIL+1)); }
ck()  { if [ "$2" = "$3" ]; then ok "$1"; else bad "$1  期望[$3] 实际[$2]"; fi; }
wait_for() { # 秒 描述 命令...
  local t=$1 what=$2; shift 2
  local end=$(( $(date +%s) + t ))
  while [ "$(date +%s)" -lt "$end" ]; do
    "$@" >/dev/null 2>&1 && return 0
    sleep 0.5
  done
  bad "超时：$what"
  return 1
}

mkdir -p "$LOCAL_PROJ" "$REMOTE_PROJ" "$AGENT_HOME/.pi/agent" "$WORK/home/.pi/agent"
cat > "$WORK/home/.pi/agent/models.json" <<'JSON'
{"providers":{"moxuna":{"name":"Moxuna","baseUrl":"https://jpn.cdn.moxuna.com/v1","api":"openai-completions",
 "models":[{"id":"deepseek-flash","name":"deepseek-flash","input":["text"],"contextWindow":131072,"maxTokens":8192,
 "cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0}}]}}}
JSON
python3 - "$WORK/home/.pi/agent/auth.json" <<'PY'
import json,os,sys
json.dump({"moxuna":{"type":"api_key","key":os.environ["MOX_KEY"]}}, open(sys.argv[1],"w"))
PY
chmod 600 "$WORK/home/.pi/agent/auth.json"

cat > "$BRIDGE_CONFIG" <<JSON
{ "backends": [{"name":"agent","url":"http://127.0.0.1:$BPORT","token":"$TOKEN",
                "priority":100,"session":true,"exec":true,"max_concurrent":4}],
  "path_map": {"$LOCAL_PROJ": "$REMOTE_PROJ"},
  "auto_push": false, "sync_pi_auth": true, "fallback_local": false, "health_ttl_s": 1 }
JSON

start_relay() {
  RELAY_TOKEN="$TOKEN" "$BIN" relay -listen "127.0.0.1:$RPORT" -backend "agent=127.0.0.1:$BPORT" \
    -token-env RELAY_TOKEN >> "$WORK/relay.log" 2>&1 &
  RPID=$!; PIDS="$PIDS $RPID"
}
agent_up() { curl -fsS "http://127.0.0.1:$BPORT/v1/health" | grep -q '"ok":true'; }
settled() { [ "$(grep -c '"type":"agent_settled"' "$WORK/rpc.out" 2>/dev/null || true)" -ge "$1" ]; }

echo "== 启动反向隧道与执行端（真实 pi，隔离 HOME）=="
start_relay
"$BIN" serve -connect "ws://127.0.0.1:$RPORT/v1/tunnel/register" -name agent \
  -roots "$WORK" -token-env BRIDGE_TOKEN -max-jobs 4 -max-sessions 4 \
  -session-detach-grace 60s -child-home "$AGENT_HOME" >> "$WORK/serve.log" 2>&1 &
SPID=$!; PIDS="$PIDS $SPID"
wait_for 15 "执行端挂载" agent_up || { tail -20 "$WORK/serve.log"; exit 1; }

mkfifo "$WORK/in"
( cd "$LOCAL_PROJ" && exec env HOME="$WORK/home" BRIDGE_CONFIG="$BRIDGE_CONFIG" BRIDGE_LOG="$WORK/shim.log" \
    BRIDGE_SESSIONS_FILE="$WORK/sessions.jsonl" BRIDGE_PLACEMENT="$WORK/placement.json" \
    BRIDGE_REMOTE_BIN=pi BRIDGE_REMOTE_AGENT_DIR="$AGENT_HOME/.pi/agent" BRIDGE_FALLBACK=0 \
    "$BIN" shim -- --mode rpc --no-themes --offline --provider moxuna --model deepseek-flash \
    < "$WORK/in" > "$WORK/rpc.out" 2> "$WORK/rpc.err" ) &
SHIM=$!; PIDS="$PIDS $SHIM"
exec 9>"$WORK/in"

echo "[1] 会话在执行端执行命令"
echo '{"id":"p1","type":"prompt","message":"Use your bash tool to run this exact shell command: printf REAL-EXEC-OK > real-check.txt; pwd. Then reply with the command output only."}' >&9
if wait_for 90 "第一次任务完成" settled 1; then ok "模型与工具链完成第一轮"; fi
ck "命令在执行端工作目录生成文件" "$(cat "$REMOTE_PROJ/real-check.txt" 2>/dev/null)" "REAL-EXEC-OK"
ck "本地目录没有该文件（证明确实分流）" "$(ls "$LOCAL_PROJ/real-check.txt" 2>/dev/null | wc -l | tr -d ' ')" "0"
ck "shim 走了可恢复会话" "$(grep -c 'resume=true' "$WORK/shim.log" || true)" "1"
ck "执行端启动了会话进程" "$(grep -c 'session start' "$WORK/serve.log" || true)" "1"
ck "执行端 pi 的子目录是映射后的路径" "$(grep -o "$REMOTE_PROJ" "$WORK/rpc.out" | head -1)" "$REMOTE_PROJ"
PS0=$("$BIN" session ps -config "$BRIDGE_CONFIG" 2>&1)
ckin() { case "$2" in *"$3"*) ok "$1";; *) bad "$1  期望包含[$3] 实际[$2]";; esac; }
ckin "生命周期表显示 ACTIVE" "$PS0" "ACTIVE"
PID0=$(echo "$PS0" | awk '$3=="ACTIVE"{print $4; exit}')

echo "[2] 中断自动接续：杀 relay，命令继续跑完"
echo '{"id":"p2","type":"prompt","message":"Use your bash tool to run this exact shell command: sleep 8; printf RESUME-OK > resume-check.txt; echo RESUMED. Wait for it to finish, then reply with the command output only."}' >&9
wait_for 60 "工具调用已开始" grep -q 'sleep 8' "$WORK/rpc.out" || true
sleep 1
T0=$(date +%s)
kill -9 "$RPID"; wait "$RPID" 2>/dev/null
ok "relay 已被杀（模拟链路中断）"
sleep 1
start_relay
wait_for 30 "relay 重启后执行端重新挂载" agent_up || true
if wait_for 90 "第二次任务在中断后完成" settled 2; then ok "中断后任务仍由同一会话完成"; fi
ck "续传发生在断线期间" "$( [ -n "$(grep 'SESSION-RESUMED' "$WORK/shim.log")" ] && echo yes || echo no )" "yes"
ck "命令产物落在执行端" "$(cat "$REMOTE_PROJ/resume-check.txt" 2>/dev/null)" "RESUME-OK"
ck "执行端自始至终只有一个 pi 会话进程" "$(grep -c 'session start' "$WORK/serve.log" || true)" "1"
PS1=$("$BIN" session ps -config "$BRIDGE_CONFIG" 2>&1)
PID1=$(echo "$PS1" | awk '$3=="ACTIVE"{print $4; exit}')
ck "续传后仍是同一个进程" "$PID1" "$PID0"
ckin "生命周期表记录了重连" "$PS1" "已重连"
echo "  中断恢复耗时约 $(( $(date +%s) - T0 ))s"

echo "[3] 密钥与现场"
ck "shim 日志不含密钥" "$(grep -c 'sk-MOX' "$WORK/shim.log" 2>/dev/null || true)" "0"
ck "服务日志不含密钥" "$(grep -c 'sk-MOX' "$WORK/serve.log" "$WORK/relay.log" 2>/dev/null | awk -F: '{s+=$2} END{print s+0}')" "0"
ck "会话事件记录了 END" "$(grep -c '"kind":"END"' "$WORK/sessions.jsonl" 2>/dev/null || true)" "0"  # 会话还在运行

echo
echo "===== 实机会话回测: 通过 $PASS / 失败 $FAIL ====="
[ "$FAIL" = 0 ] || {
  echo "--- rpc.err ---"; tail -20 "$WORK/rpc.err"
  echo "--- shim.log ---"; tail -30 "$WORK/shim.log"
  echo "--- serve.log ---"; tail -30 "$WORK/serve.log"
}
[ "$FAIL" = 0 ]
