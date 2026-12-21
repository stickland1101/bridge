#!/usr/bin/env bash
# 会话放置回测：面板拖拽 → 规则文件 → shim 选路，端到端。
#
#   A. 目录规则 → 本地：明确不分流
#   B. 目录规则 → agent：走执行端
#   C. 规则指向不存在的后端：快速失败，且绝不悄悄回落本地
#   D. 会话 id 规则优先于目录规则
#   E. 清除规则：恢复默认选路
#   F. 面板 API 写入的规则，shim 立即可见
#   G. 放置的后端离线：等待时限内不可用则失败，不换地方跑
#
# 用法: bash test/placement_regress.sh [./bridge]
set -u
BIN=$(readlink -f "${1:-./bridge}")
[ -x "$BIN" ] || { echo "找不到 $BIN"; exit 2; }

WORK=$(mktemp -d /tmp/bridge-place.XXXXXX)
export BRIDGE_TASKS="$WORK/tasks.jsonl"
export BRIDGE_QUEUE="$WORK/exec-queue.json"
RPORT=18893 BPORT=19013
TOKEN="placement-regress-token-0123456789ab"
export BRIDGE_TOKEN="$TOKEN" RELAY_TOKEN="$TOKEN"
export BRIDGE_CONFIG="$WORK/backends.json"
# 回归测试固定旧选路：不要读线上 sched.json/leases。
export BRIDGE_SCHED=off
export BRIDGE_LEASES="$WORK/leases.json"
export BRIDGE_PLACEMENT="$WORK/placement.json"
export BRIDGE_LOG="$WORK/shim.log"
export BRIDGE_SESSIONS_FILE="$WORK/sessions.jsonl"
export BRIDGE_REMOTE_BIN="$WORK/remote.sh"
export BRIDGE_LOCAL_BIN="$WORK/local.sh"
export BRIDGE_FALLBACK=0
PIDS=""
cleanup() {
  for p in $PIDS; do kill -9 "$p" 2>/dev/null; wait "$p" 2>/dev/null; done
  rm -rf "$WORK"
}
trap cleanup EXIT

PASS=0; FAIL=0
ok()  { echo "  ok   $1"; PASS=$((PASS+1)); }
bad() { echo "  FAIL $1"; FAIL=$((FAIL+1)); }
ck()  { if [ "$2" = "$3" ]; then ok "$1"; else bad "$1  期望[$3] 实际[$2]"; fi; }

mkdir -p "$WORK/proj"
printf '#!/bin/sh\necho REMOTE\n' > "$WORK/remote.sh"
printf '#!/bin/sh\necho LOCAL\n' > "$WORK/local.sh"
chmod +x "$WORK/remote.sh" "$WORK/local.sh"
# 一条"已有会话"：header 里的 id 就是 panel 里能拖拽的会话 id。
printf '{"type":"session","id":"sid-123","cwd":"%s"}\n' "$WORK/proj" > "$WORK/proj/s.jsonl"

cat > "$BRIDGE_CONFIG" <<JSON
{ "backends": [{"name":"agent","url":"http://127.0.0.1:$BPORT","token":"$TOKEN",
                "priority":100,"session":true,"exec":true,"max_concurrent":4},
               {"name":"local","local":true,"priority":0,"session":true,"exec":true}],
  "auto_push": false, "sync_pi_auth": false, "fallback_local": false, "health_ttl_s": 1 }
JSON

RELAY_TOKEN="$TOKEN" "$BIN" relay -listen "127.0.0.1:$RPORT" -backend "agent=127.0.0.1:$BPORT" \
  -token-env RELAY_TOKEN >> "$WORK/relay.log" 2>&1 &
RPID=$!; PIDS="$PIDS $RPID"
BRIDGE_TOKEN="$TOKEN" "$BIN" serve -connect "ws://127.0.0.1:$RPORT/v1/tunnel/register" -name agent \
  -roots "$WORK" -token-env BRIDGE_TOKEN -max-jobs 4 -session-detach-grace 30s >> "$WORK/serve.log" 2>&1 &
SPID=$!; PIDS="$PIDS $SPID"
for _ in $(seq 1 50); do curl -fsS "http://127.0.0.1:$BPORT/v1/health" >/dev/null 2>&1 && break; sleep 0.1; done

# run_shim [额外参数...] —— 在 proj 里跑一次会话，stdout 汇总
run_shim() {
  ( cd "$WORK/proj" && printf 'ping\n' | "$BIN" shim "$@" 2>"$WORK/shim.err" )
}
place() { # place 键 后端
  python3 - "$BRIDGE_PLACEMENT" "$1" "$2" <<'PY'
import json,sys,time
path,key,backend=sys.argv[1],sys.argv[2],sys.argv[3]
try: d=json.load(open(path))
except Exception: d={"pins":{}}
d.setdefault("pins",{})[key]={"backend":backend,"updated_at":int(time.time())}
json.dump(d,open(path,"w"),ensure_ascii=False)
PY
}
unplace() { rm -f "$BRIDGE_PLACEMENT"; }
CWDKEY="cwd:$(readlink -f "$WORK/proj")"

echo "[A] 目录规则 → 本地：明确不分流"
place "$CWDKEY" local
ck "在本地运行" "$(run_shim)" "LOCAL"
ck "事件记录了放置" "$(grep -c '"kind":"PLACE"' "$BRIDGE_SESSIONS_FILE" 2>/dev/null || true)" "1"
unplace

echo "[B] 目录规则 → agent"
place "$CWDKEY" agent
ck "在执行端运行" "$(run_shim)" "REMOTE"
unplace

echo "[C] 规则指向不存在的后端：快速失败，不回落本地"
place "$CWDKEY" ghost
BRIDGE_PLACEMENT_WAIT=1 run_shim > "$WORK/c.out" 2>/dev/null
ck "退出码非 0" "$?" "1"
ck "没有在任何地方偷偷运行" "$(grep -c -E 'LOCAL|REMOTE' "$WORK/c.out" 2>/dev/null || true)" "0"
unplace

echo "[D] 会话 id 规则优先于目录规则"
place "$CWDKEY" agent
place "sid:sid-123" local
ck "会话规则生效（本地）" "$(run_shim -- --session "$WORK/proj/s.jsonl")" "LOCAL"
unplace

echo "[E] 清除规则 → 默认选路"
ck "默认走执行端" "$(run_shim)" "REMOTE"

echo "[F] 面板 API 写入的规则，shim 立即可见"
"$BIN" dash -listen 127.0.0.1:18765 -config "$BRIDGE_CONFIG" -placement "$BRIDGE_PLACEMENT" \
  -events-file "$WORK/sessions.jsonl" -history 5 -procs 0 > "$WORK/dash.log" 2>&1 &
DPID=$!; PIDS="$PIDS $DPID"
for _ in $(seq 1 30); do curl -fsS http://127.0.0.1:18765/api/placement >/dev/null 2>&1 && break; sleep 0.1; done
CODE=$(curl -s -o "$WORK/place-resp.json" -w '%{http_code}' -X POST http://127.0.0.1:18765/api/placement \
  -H 'Content-Type: application/json' -H 'X-Bridge-Dash: 1' \
  -d "{\"op\":\"set\",\"key\":\"$CWDKEY\",\"backend\":\"local\"}")
ck "面板写入成功" "$CODE" "200"
ck "shim 读到面板写的规则（本地）" "$(run_shim)" "LOCAL"
CODE=$(curl -s -o /dev/null -w '%{http_code}' -X POST http://127.0.0.1:18765/api/placement \
  -H 'Content-Type: application/json' -d "{\"op\":\"set\",\"key\":\"$CWDKEY\",\"backend\":\"local\"}")
ck "面板写接口要求 CSRF 头" "$CODE" "403"
unplace

echo "[G] 放置的后端离线：等待时限内不可用则失败，不换地方跑"
place "$CWDKEY" agent
kill "$SPID" 2>/dev/null; wait "$SPID" 2>/dev/null
for _ in $(seq 1 30); do curl -sf "http://127.0.0.1:$BPORT/v1/health" >/dev/null 2>&1 || break; sleep 0.1; done
BRIDGE_PLACEMENT_WAIT=1 run_shim > "$WORK/g.out" 2>/dev/null
ck "退出码非 0" "$?" "1"
ck "没有回落本地" "$(grep -c LOCAL "$WORK/g.out" 2>/dev/null || true)" "0"
unplace

echo
echo "===== 放置回测: 通过 $PASS / 失败 $FAIL ====="
[ "$FAIL" = 0 ] || { echo "--- shim.log ---"; tail -20 "$WORK/shim.log"; echo "--- shim.err ---"; tail -10 "$WORK/shim.err"; }
[ "$FAIL" = 0 ]
