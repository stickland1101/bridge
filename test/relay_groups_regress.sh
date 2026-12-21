#!/usr/bin/env bash
# 单进程多 relay group 回归：
#   - 一个进程同时托管 18894(agent) / 18895(colab)
#   - 两个执行端各自注册到自己的 group
#   - 控制文件停用 colab group：新注册被拒、已挂载执行端断开、agent group 不受影响
#   - 重新启用：执行端按退避重连
#   - SIGHUP 重读控制文件/策略，不重启进程
#
# 用法: bash test/relay_groups_regress.sh [./bridge]
set -u
cd "$(dirname "$0")/.."
BIN=$(readlink -f "${1:-./bridge}")
[ -x "$BIN" ] || { echo "找不到 $BIN（先 make build）"; exit 2; }

WORK=$(mktemp -d /tmp/bridge-groups.XXXXXX)
AGENT_TOKEN="groups-agent-token-0123456789abcdef"
COLAB_TOKEN="groups-colab-token-0123456789abcdef"
CONTROL="$WORK/control.json"
STATUS="$WORK/status.json"
PIDS=""
cleanup() {
	for p in $PIDS; do kill -9 "$p" 2>/dev/null; wait "$p" 2>/dev/null; done
	rm -rf "$WORK"
}
trap cleanup EXIT

mkdir -p "$WORK/executors"
printf '%s' "$AGENT_TOKEN" >"$WORK/agent.token"
printf '%s' "$COLAB_TOKEN" >"$WORK/colab.token"
# colab 组 require_lease=true：relay 侧读取 admin 发布的活跃租约文件，
# 执行端注册时带同一个 lease id；两者缺一注册都会被门控拒绝。
LEASE_ID="groups-colab-lease-0123456789abcdef"
cat >"$WORK/lease.json" <<EOF
{"version":1,"leases":[{"backend":"colab","id":"$LEASE_ID","status":"active","expires_at":$(( $(date +%s) + 3600 ))}]}
EOF
cat >"$WORK/executors/agent.json" <<EOF
{"version":1,"name":"agent","token_file":"$WORK/agent.token",
 "roots":["$WORK","/tmp"],"sessions":{"max":2},"agents":["pi"],
 "listen":{"backend":19014,"relay":18894}}
EOF
cat >"$WORK/executors/colab.json" <<EOF
{"version":1,"name":"colab","kind":"colab","token_file":"$WORK/colab.token",
 "lease_file":"$WORK/lease.json","roots":["$WORK","/tmp"],
 "sessions":{"max":2},"agents":["pi"],
 "listen":{"backend":19015,"relay":18895}}
EOF

PASS=0
FAIL=0
ok()  { echo "  ok   $1"; PASS=$((PASS+1)); }
bad() { echo "  FAIL $1"; FAIL=$((FAIL+1)); }
has() { case "$2" in *"$3"*) ok "$1";; *) bad "$1 (got: $2)";; esac; }
hasnt() { case "$2" in *"$3"*) bad "$1 (got: $2)";; *) ok "$1";; esac; }

echo "=== [1] 启动单进程多 group ==="
"$BIN" executor relay -all -dir "$WORK/executors" \
	-control "$CONTROL" -status "$STATUS" -policy-refresh 200ms >"$WORK/relay.log" 2>&1 &
RPID=$!; PIDS="$PIDS $RPID"
sleep 0.5

echo "=== [2] 两个执行端分别注册 ==="
for spec in "agent:18894:$AGENT_TOKEN" "colab:18895:$COLAB_TOKEN"; do
	name=${spec%%:*}; rest=${spec#*:}; port=${rest%%:*}; token=${rest#*:}
	lease=""; [ "$name" = "colab" ] && lease="$LEASE_ID"
	BRIDGE_TOKEN="$token" "$BIN" serve -connect "ws://127.0.0.1:$port/v1/tunnel/register" \
		-name "$name" -roots "$WORK,/tmp" -reconnect-delay 100ms -lease-id "$lease" \
		-max-jobs 2 -max-sessions 2 >"$WORK/serve-$name.log" 2>&1 &
	PIDS="$PIDS $!"
done
for _ in $(seq 1 50); do
	a=$(curl -s --max-time 1 http://127.0.0.1:18894/v1/agents 2>/dev/null || true)
	c=$(curl -s --max-time 1 http://127.0.0.1:18895/v1/agents 2>/dev/null || true)
	printf '%s' "$a" | grep -q '"count":1' && printf '%s' "$c" | grep -q '"count":1' && break
	sleep 0.1
done
has "agent group 已注册" "$a" '"count":1'
has "colab group 已注册" "$c" '"count":1'

echo "=== [3] 状态文件包含两个 group ==="
sleep 5.2
S=$(cat "$STATUS" 2>/dev/null || true)
has "status 有 18894" "$S" '"id": "18894"'
has "status 有 18895" "$S" '"id": "18895"'
has "status 记录了 agent 数" "$S" '"agents": 1'

echo "=== [4] 停用 colab group ==="
cat >"$CONTROL" <<EOF
{"version":1,"groups":{"18895":{"enabled":false,"reason":"regress","updated":$(date +%s)}}}
EOF
sleep 1.5
H=$(curl -s --max-time 1 http://127.0.0.1:18895/v1/health)
A=$(curl -s --max-time 1 http://127.0.0.1:18895/v1/agents)
AG=$(curl -s --max-time 1 http://127.0.0.1:18894/v1/agents)
has "停用后 health 报 enabled=false" "$H" '"enabled":false'
has "停用后 colab group 空载" "$A" '"count":0'
has "agent group 不受影响" "$AG" '"count":1'

echo "=== [5] 重新启用 colab group ==="
cat >"$CONTROL" <<EOF
{"version":1,"groups":{"18895":{"enabled":true,"reason":"regress","updated":$(date +%s)}}}
EOF
for _ in $(seq 1 60); do
	C=$(curl -s --max-time 1 http://127.0.0.1:18895/v1/agents 2>/dev/null || true)
	printf '%s' "$C" | grep -q '"count":1' && break
	sleep 0.1
done
has "启用后 colab 重新注册" "$C" '"count":1'

echo "=== [6] SIGHUP 不重启进程 ==="
kill -HUP "$RPID" 2>/dev/null || true
sleep 0.5
kill -0 "$RPID" 2>/dev/null && ok "relay 进程仍在" || bad "relay 进程退出"
A=$(curl -s --max-time 1 http://127.0.0.1:18894/v1/agents)
has "SIGHUP 后 agent 仍在" "$A" '"count":1'

echo
echo "通过 $PASS / 失败 $FAIL"
[ "$FAIL" -eq 0 ]
