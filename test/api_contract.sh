#!/usr/bin/env bash
# 接口契约回测：不跑业务语义，只核对每个端点的状态码与关键字段。
# 覆盖控制面 relay 与执行端 serve 的公开接口；签名端点未签名必须 401。
# 用法: bash test/api_contract.sh [./bridge]
set -u
BIN=$(readlink -f "${1:-./bridge}")
[ -x "$BIN" ] || { echo "找不到 $BIN"; exit 2; }
WORK=$(mktemp -d /tmp/bridge-api.XXXXXX)
export BRIDGE_TASKS="$WORK/tasks.jsonl"
export BRIDGE_QUEUE="$WORK/exec-queue.json"
RPORT=18887 BPORT=19007 TOKEN="api-contract-token-0123456789abcdef"
PIDS=""
cleanup() { for p in $PIDS; do kill -9 "$p" 2>/dev/null; wait "$p" 2>/dev/null; done; rm -rf "$WORK"; }
trap cleanup EXIT
mkdir -p "$WORK/root"
cat > "$WORK/backends.json" <<JSON
{ "backends": [{"name":"agent","url":"http://127.0.0.1:$BPORT","token":"$TOKEN","priority":100,"session":true,"exec":true}],
  "fallback_local": false }
JSON
RELAY_TOKEN="$TOKEN" "$BIN" relay -listen "127.0.0.1:$RPORT" -backend "agent=127.0.0.1:$BPORT" \
  -token-env RELAY_TOKEN >"$WORK/relay.log" 2>&1 & PIDS="$PIDS $!"
BRIDGE_TOKEN="$TOKEN" "$BIN" serve -connect "ws://127.0.0.1:$RPORT/v1/tunnel/register" -name agent \
  -roots "$WORK" -token-env BRIDGE_TOKEN -session-detach-grace 30s >"$WORK/serve.log" 2>&1 & PIDS="$PIDS $!"
for _ in $(seq 1 50); do curl -fsS "http://127.0.0.1:$BPORT/v1/health" >/dev/null 2>&1 && break; sleep 0.1; done

PASS=0; FAIL=0
code() { curl -s -o /dev/null -w '%{http_code}' --max-time 4 "$@" 2>/dev/null || echo 000; }
body() { curl -s --max-time 4 "$@" 2>/dev/null; }
ck() { if [ "$2" = "$3" ]; then echo "  ok   $1"; PASS=$((PASS+1)); else echo "  FAIL $1  期望[$3] 实际[$2]"; FAIL=$((FAIL+1)); fi; }
ckin() { case "$2" in *"$3"*) echo "  ok   $1"; PASS=$((PASS+1));; *) echo "  FAIL $1  期望包含[$3] 实际[$2]"; FAIL=$((FAIL+1));; esac; }

B="http://127.0.0.1:$BPORT"; R="http://127.0.0.1:$RPORT"
echo "[relay]"
ck "GET /v1/health" "$(code $R/v1/health)" "200"
ckin "健康响应结构" "$(body $R/v1/health)" '"role":"relay"'
ck "GET /v1/agents" "$(code $R/v1/agents)" "200"
AG=$(body $R/v1/agents)
ckin "agents 契约字段" "$AG" '"count":1'
for f in name remote since uptime_s mux streams rtt_ms bytes_in bytes_out; do
  ckin "agents 含字段 $f" "$AG" "\"$f\""
done
ck "未知路径 404" "$(code $R/nope)" "404"

echo "[执行端 · 免签名]"
ck "GET /" "$(code $B/)" "200"
ck "GET /v1/health" "$(code $B/v1/health)" "200"
ckin "health 能力字段" "$(body $B/v1/health)" '"session_resume":true'
ckin "health 协议版本" "$(body $B/v1/health)" '"proto":2'
ckin "health 支持单文件端点" "$(body $B/v1/health)" '"fs_file":true'

echo "[执行端 · 签名端点未签名必须 401]"
for p in sysinfo procs sessions; do
  ck "GET /v1/$p" "$(code $B/v1/$p)" "401"
done
for p in exec; do
  ck "POST /v1/$p" "$(code -X POST -H 'Content-Type: application/json' -d '{}' $B/v1/$p)" "401"
done
for p in "fs/get?src=/" "fs/stat?path=/" "fs/file?path=/etc/hostname"; do
  ck "GET /v1/$p" "$(code "$B/v1/$p")" "401"
done
ck "POST /v1/kill" "$(code -X POST -H 'Content-Type: application/json' -d '{}' $B/v1/kill)" "401"
ck "POST /v1/sessions/kill" "$(code -X POST -H 'Content-Type: application/json' -d '{"id":"x"}' $B/v1/sessions/kill)" "401"
ck "GET /v1/session 未签名" "$(code "$B/v1/session?cwd=/work&arg=sh")" "401"
ck "错误版本签名" "$(code -H 'X-Bridge-V: 1' -H 'X-Bridge-Ts: 1' -H 'X-Bridge-Nonce: n' -H 'X-Bridge-Sig: x' $B/v1/sysinfo)" "401"

echo "[执行端 · 已签名（经真实客户端）]"
out=$(BRIDGE_CONFIG="$WORK/backends.json" "$BIN" session ps 2>&1); ckin "session ps 列表可用" "$out" "无会话"
out=$(BRIDGE_CONFIG="$WORK/backends.json" "$BIN" exec -cwd "$WORK/root" -- /bin/echo api-ok 2>&1); ck "exec 往返" "$out" "api-ok"
out=$(BRIDGE_CONFIG="$WORK/backends.json" "$BIN" status 2>&1); ckin "status 可用" "$out" "agent"

echo
echo "===== 接口契约回测: 通过 $PASS / 失败 $FAIL ====="
[ "$FAIL" = 0 ]
