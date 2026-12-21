#!/usr/bin/env bash
# 资源实测：空闲状态下的常驻内存与 CPU（2C2G 控制面的预算依据）。
#
# 场景：relay + 执行端 + 一条空闲的可恢复会话（shim ↔ 远端 cat），静置观察。
# 用法: bash test/resource_probe.sh [./bridge]
set -u
BIN=$(readlink -f "${1:-./bridge}")
[ -x "$BIN" ] || { echo "找不到 $BIN"; exit 2; }

WORK=$(mktemp -d /tmp/bridge-res.XXXXXX)
RPORT=18891 BPORT=19021 TOKEN="resource-probe-token-0123456789abc"
PIDS=""
cleanup() {
  for p in $PIDS; do kill -9 "$p" 2>/dev/null; wait "$p" 2>/dev/null; done
  rm -rf "$WORK"
}
trap cleanup EXIT

cat > "$WORK/backends.json" <<JSON
{ "backends": [{"name":"agent","url":"http://127.0.0.1:$BPORT","token":"$TOKEN",
                "priority":100,"session":true,"exec":true,"max_concurrent":4}],
  "auto_push": false, "sync_pi_auth": false, "fallback_local": false, "health_ttl_s": 60 }
JSON
RELAY_TOKEN="$TOKEN" "$BIN" relay -listen "127.0.0.1:$RPORT" -backend "agent=127.0.0.1:$BPORT" \
  -token-env RELAY_TOKEN >"$WORK/relay.log" 2>&1 &
RPID=$!; PIDS="$PIDS $RPID"
BRIDGE_TOKEN="$TOKEN" "$BIN" serve -connect "ws://127.0.0.1:$RPORT/v1/tunnel/register" -name agent \
  -roots "$WORK" -token-env BRIDGE_TOKEN -max-jobs 4 -session-detach-grace 5m >"$WORK/serve.log" 2>&1 &
SPID=$!; PIDS="$PIDS $SPID"
for _ in $(seq 1 50); do curl -fsS "http://127.0.0.1:$BPORT/v1/health" >/dev/null 2>&1 && break; sleep 0.1; done

# 一条空闲会话：远端进程等待输入，没有任何输出。
mkfifo "$WORK/in"
( cd "$WORK" && BRIDGE_CONFIG="$WORK/backends.json" BRIDGE_SCHED=off BRIDGE_LOG="$WORK/shim.log" BRIDGE_SESSIONS_FILE=0 \
    BRIDGE_REMOTE_BIN=/bin/cat BRIDGE_FALLBACK=0 BRIDGE_HEARTBEAT=0 \
    exec "$BIN" shim < "$WORK/in" > "$WORK/out" 2>/dev/null ) &
SHIM=$!; PIDS="$PIDS $SHIM"
exec 3>"$WORK/in"
sleep 3

rss() { awk '/VmRSS/{print $2}' "/proc/$1/status" 2>/dev/null; }
ticks() { awk '{print $14+$15}' "/proc/$1/stat" 2>/dev/null; }

# 30s 窗口覆盖两个 15s 心跳；期间没有任何业务请求。
declare -A T0
for n in relay serve shim; do
  case $n in relay) p=$RPID;; serve) p=$SPID;; shim) p=$SHIM;; esac
  T0[$n]=$(ticks "$p")
done
sleep 30
HZ=$(getconf CLK_TCK)
echo "进程           RSS      空闲 CPU%（30s 窗口）"
for n in relay serve shim; do
  case $n in relay) p=$RPID; label="relay";; serve) p=$SPID; label="serve(执行端)";; shim) p=$SHIM; label="shim(1 空闲会话)";; esac
  cpu=$(awk -v a="${T0[$n]}" -v b="$(ticks "$p")" -v hz="$HZ" 'BEGIN{printf "%.2f", (b-a)/hz/30*100}')
  printf '%-14s %6s KB   %s%%\n' "$label" "$(rss "$p")" "$cpu"
done
echo
echo "对照：旧版实测 relay 空闲约 6.7–8.3% CPU（ping 回弹，随运行时长线性增长）。"
exec 3>&-
