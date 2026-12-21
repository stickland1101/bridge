#!/usr/bin/env bash
# 端到端回归：不需要 Docker，不需要云主机，单机自洽。
# 唯一挂载方式：relay 反向隧道。所有测试流量都经 relay 后端端口到达执行端。
# 用法: bash test/regress.sh [bridge 二进制路径]
set -uo pipefail

# 取二进制：位置参数 > BRIDGE_BIN > 仓库根 ./bridge > 已安装的那份
BIN_ARG=${1:-${BRIDGE_BIN:-}}
if [ -z "$BIN_ARG" ]; then
  for c in ./bridge /home/collin/.local/bin/bridge; do [ -x "$c" ] && { BIN_ARG=$c; break; }; done
fi
BIN_ARG=${BIN_ARG:-./bridge}
[ -x "$BIN_ARG" ] || { echo "找不到可执行文件: $BIN_ARG（用 $0 <二进制路径> 或 BRIDGE_BIN 指定）"; exit 1; }
BIN=$(cd "$(dirname "$BIN_ARG")" && pwd)/$(basename "$BIN_ARG")

WORK=$(mktemp -d)
export BRIDGE_TASKS="$WORK/tasks.jsonl"
export BRIDGE_QUEUE="$WORK/exec-queue.json"
SRV_ROOT="$WORK/srv"
LOCAL="$WORK/local"
RELAY_PORT=${RELAY_PORT:-18881}
BACKEND_PORT=${BACKEND_PORT:-19012}
TOKEN="regress-$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')"
export BRIDGE_TOKEN="$TOKEN"

PIDS=""
cleanup() {
  for p in $PIDS; do kill "$p" 2>/dev/null; done
  rm -rf "$WORK"
}
trap cleanup EXIT

mkdir -p "$SRV_ROOT" "$LOCAL"
cat > "$WORK/backends.json" <<EOF
{
  "backends": [{"name":"agent","url":"http://127.0.0.1:$BACKEND_PORT","token_env":"BRIDGE_TOKEN",
                "priority":100,"session":true,"exec":true,"max_concurrent":4}],
  "path_map": {"$LOCAL": "$SRV_ROOT/work"},
  "auto_push": true,
  "fallback_local": false,
  "health_ttl_s": 3
}
EOF
export BRIDGE_CONFIG="$WORK/backends.json"
# 回归测试固定旧选路：不要读线上 sched.json/leases。
export BRIDGE_SCHED=off
export BRIDGE_LEASES="$WORK/leases.json"
export BRIDGE_LOG="$WORK/shim.log"
# 会话事件也要隔离：否则测试里的 shim 会把事件写进真实的 sessions.jsonl，出现在线上面板里。
export BRIDGE_SESSIONS_FILE="$WORK/sessions.jsonl"

# 1) relay（注册端点 + 后端端口）
RELAY_TOKEN="$TOKEN" "$BIN" relay -listen "127.0.0.1:$RELAY_PORT" \
  -backend "agent=127.0.0.1:$BACKEND_PORT" -token-env RELAY_TOKEN \
  > "$WORK/relay.log" 2>&1 &
PIDS="$PIDS $!"
# 2) 执行端主动外连注册（唯一模式，不监听入站）
BRIDGE_TOKEN="$TOKEN" "$BIN" serve -connect "ws://127.0.0.1:$RELAY_PORT/v1/tunnel/register" \
  -name agent -roots "$SRV_ROOT" -token-env BRIDGE_TOKEN \
  -max-jobs 4 -timeout 30s -max-output 1048576 -reconnect-delay 1s \
  > "$WORK/serve.log" 2>&1 &
SPID=$!; PIDS="$PIDS $SPID"
for _ in $(seq 1 40); do
  curl -fsS "http://127.0.0.1:$BACKEND_PORT/v1/health" >/dev/null 2>&1 && break
  sleep 0.2
done

PASS=0; FAIL=0
ck() { # 名称 实际 期望
  if [ "$2" = "$3" ]; then echo "  ok   $1"; PASS=$((PASS+1));
  else echo "  FAIL $1  期望[$3] 实际[$2]"; FAIL=$((FAIL+1)); fi
}
# bridge 在执行失败/选路时会把结构化诊断（DISPATCH-DECISION/EXEC-END）写到
# stderr；它们不是被执行的用户命令输出，精确比对命令 stdout/stderr 前先按
# 稳定前缀剥离，保留诊断能力本身（下方单独断言诊断行仍可见）。
strip_exec_diag() {
  printf '%s\n' "$1" | grep -vE '^\[bridge\] (DISPATCH-DECISION|EXEC-END)( |$)'
}
ckin() { # 名称 实际 子串
  case "$2" in *"$3"*) echo "  ok   $1"; PASS=$((PASS+1));;
  *) echo "  FAIL $1  期望包含[$3] 实际[$2]"; FAIL=$((FAIL+1));; esac
}

echo "[0] 反向挂载注册"
AG=$(curl -s "http://127.0.0.1:$RELAY_PORT/v1/agents")
ckin "执行端已挂载" "$AG" '"agent"'

echo "[1] 健康检查"
ckin "health ok" "$(curl -s "http://127.0.0.1:$BACKEND_PORT/v1/health")" '"ok":true'

echo "[2] exec 基础 / 流分离 / 退出码"
EXEC_ECHO=$("$BIN" exec -cwd "$SRV_ROOT" -- echo hello 2>&1)
ckin "决策诊断仍输出" "$EXEC_ECHO" "[bridge] DISPATCH-DECISION "
ck "echo" "$(strip_exec_diag "$EXEC_ECHO")" "hello"
ck "stdout" "$("$BIN" exec -cwd "$SRV_ROOT" -- sh -c 'echo O; echo E 1>&2' 2>/dev/null)" "O"
ck "stderr" "$(strip_exec_diag "$("$BIN" exec -cwd "$SRV_ROOT" -- sh -c 'echo O; echo E 1>&2' 2>&1 1>/dev/null)")" "E"
"$BIN" exec -cwd "$SRV_ROOT" -- sh -c 'exit 42' >/dev/null 2>&1; ck "exit=42" "$?" "42"
ckin "任务历史 start" "$(cat "$BRIDGE_TASKS" 2>/dev/null)" '"phase":"start"'
ckin "任务历史 end" "$(cat "$BRIDGE_TASKS" 2>/dev/null)" '"phase":"end"'

echo "[3] 超时与输出上限"
"$BIN" exec -cwd "$SRV_ROOT" -timeout 2 -- sleep 30 >/dev/null 2>&1; ck "timeout=124" "$?" "124"
N=$("$BIN" exec -cwd "$SRV_ROOT" -timeout 20 -- sh -c 'head -c 3000000 /dev/zero | tr "\0" a' 2>/dev/null | wc -c)
[ "$N" -le 1100000 ] && { echo "  ok   截断 $N"; PASS=$((PASS+1)); } || { echo "  FAIL 未截断 $N"; FAIL=$((FAIL+1)); }

echo "[4] 安全边界"
ckin "越权 cwd" "$("$BIN" exec -cwd /etc -- ls 2>&1)" "outside allowed roots"
ck "未签名 401" "$(curl -s -o /dev/null -w '%{http_code}' -X POST "http://127.0.0.1:$BACKEND_PORT/v1/exec" -d '{}')" "401"
ck "错误签名 401" "$(curl -s -o /dev/null -w '%{http_code}' -X POST "http://127.0.0.1:$BACKEND_PORT/v1/exec" \
    -H "X-Bridge-Ts: $(date +%s)" -H "X-Bridge-Sig: deadbeef" -d '{}')" "401"

echo "[5] 会话双工与路径映射"
echo HELLO > "$LOCAL/f.txt"; mkdir -p "$LOCAL/sub"; echo SUB > "$LOCAL/sub/g.txt"
OUT=$(cd "$LOCAL" && printf 'duplex\n' | BRIDGE_REMOTE_BIN=/bin/cat BRIDGE_FALLBACK=0 "$BIN" shim 2>/dev/null)
ck "回显" "$OUT" "duplex"
ck "自动推送" "$(cat "$SRV_ROOT/work/f.txt" 2>/dev/null)" "HELLO"
( cd "$LOCAL" && printf '' | BRIDGE_REMOTE_BIN=/bin/sh BRIDGE_FALLBACK=0 "$BIN" shim -- -c 'exit 7' >/dev/null 2>&1 )
ck "会话退出码" "$?" "7"

echo "[6] 文件同步"
echo MOD > "$SRV_ROOT/work/f.txt"
"$BIN" sync pull "$WORK/pulled" -from "$SRV_ROOT/work" >/dev/null 2>&1
ck "pull 内容" "$(cat "$WORK/pulled/f.txt" 2>/dev/null)" "MOD"
ck "pull 子目录" "$(cat "$WORK/pulled/sub/g.txt" 2>/dev/null)" "SUB"
mkdir -p "$LOCAL/node_modules"; echo junk > "$LOCAL/node_modules/x.js"
"$BIN" sync push "$LOCAL" -to "$SRV_ROOT/pushed" >/dev/null 2>&1
[ -d "$SRV_ROOT/pushed/node_modules" ] && { echo "  FAIL node_modules 被传"; FAIL=$((FAIL+1)); } \
  || { echo "  ok   跳过 node_modules"; PASS=$((PASS+1)); }

echo "[7] tar 穿越防护"
python3 - "$WORK/evil.tar.gz" <<'PY'
import sys, tarfile, io
buf = io.BytesIO()
with tarfile.open(fileobj=buf, mode='w:gz') as t:
    d = b'pwned'; ti = tarfile.TarInfo('../escape.txt'); ti.size = len(d)
    t.addfile(ti, io.BytesIO(d))
open(sys.argv[1], 'wb').write(buf.getvalue())
PY
TS=$(date +%s)
NONCE=$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')
# v2 签名：query 也参与（dest 按 url.Values.Encode 规范化为百分号转义）。
Q=$(python3 -c "import urllib.parse,sys;print('dest='+urllib.parse.quote_plus(sys.argv[1],safe=''))" "$SRV_ROOT/work")
SIG=$(python3 -c "
import hmac,hashlib,sys
payload=('2\n%s\n%s\nPOST\n/v1/fs/put\n%s\n\n' % (sys.argv[1],sys.argv[3],sys.argv[2])).encode()
print(hmac.new(sys.argv[4].encode(), payload, hashlib.sha256).hexdigest())" "$TS" "$Q" "$NONCE" "$TOKEN")
CODE=$(curl -s -o /dev/null -w '%{http_code}' -X POST \
  "http://127.0.0.1:$BACKEND_PORT/v1/fs/put?$Q" \
  -H "X-Bridge-V: 2" -H "X-Bridge-Nonce: $NONCE" \
  -H "X-Bridge-Ts: $TS" -H "X-Bridge-Sig: $SIG" \
  -H "Content-Type: application/gzip" --data-binary @"$WORK/evil.tar.gz")
[ "$CODE" != "200" ] && { echo "  ok   穿越包被拒 ($CODE)"; PASS=$((PASS+1)); } \
  || { echo "  FAIL 穿越包被接受"; FAIL=$((FAIL+1)); }
[ -f "$SRV_ROOT/escape.txt" ] && { echo "  FAIL 文件逃逸"; FAIL=$((FAIL+1)); } \
  || { echo "  ok   未逃逸"; PASS=$((PASS+1)); }

echo "[8] 断联空载即不生效，回落本地"
kill "$SPID" 2>/dev/null; wait "$SPID" 2>/dev/null || true
sleep 0.6
CODE=$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "http://127.0.0.1:$BACKEND_PORT/v1/health" 2>/dev/null || echo 000)
ck "断联后后端 503" "$CODE" "503"
echo LOCAL_FALLBACK | BRIDGE_REMOTE_BIN=/bin/cat BRIDGE_FALLBACK=1 \
  BRIDGE_LOCAL_BIN=/bin/cat "$BIN" shim >/dev/null 2>&1
ck "空载时本地兜底" "$?" "0"

echo "[9] 长静默会话保活（WS ping，经反向隧道）"
BRIDGE_TOKEN="$TOKEN" "$BIN" serve -connect "ws://127.0.0.1:$RELAY_PORT/v1/tunnel/register" \
  -name agent -roots "$SRV_ROOT" -token-env BRIDGE_TOKEN -max-jobs 4 \
  -timeout 30s -max-output 1048576 -reconnect-delay 1s > "$WORK/serve3.log" 2>&1 &
SPID=$!; PIDS="$PIDS $SPID"
for _ in $(seq 1 40); do
  curl -fsS "http://127.0.0.1:$BACKEND_PORT/v1/health" >/dev/null 2>&1 && break
  sleep 0.2
done
OUT=$(cd "$LOCAL" && printf 'ping-ok\n' \
  | BRIDGE_WS_PING=1 BRIDGE_REMOTE_BIN=/bin/sh BRIDGE_FALLBACK=0 "$BIN" shim -- -c 'sleep 4; cat' 2>/dev/null)
ck "静默 4s 后仍可用" "$OUT" "ping-ok"

echo
echo "===== 通过 $PASS / 失败 $FAIL ====="
[ "$FAIL" -eq 0 ]
