#!/usr/bin/env bash
# 保持控制面 codeg-mcp WebSocket 桥常驻（用户级，无需 root）。
#
#   ~/.local/bin/bridge mcp-bridge -listen 127.0.0.1:18995 \
#     -target 127.0.0.1:18990 -secret-file ~/.local/state/bridge/mcp-relay.secret
#
# 公网入口由 Cloudflare tunnel 的 /v1/mcp path 规则转发到 18995：
#   colab.uglycat.cc/v1/mcp -> http://127.0.0.1:18995
#
# 安装：crontab 每分钟执行本脚本；或 --status/--stop 手工管理。
set -u

BRIDGE="${BRIDGE_BIN:-$HOME/.local/bin/bridge}"
STATE="${BRIDGE_STATE_DIR:-$HOME/.local/state/bridge}"
PIDFILE="$STATE/mcp-bridge.pid"
LOG="$STATE/mcp-bridge.log"
SECRET="$STATE/mcp-relay.secret"
ADDR="${BRIDGE_MCP_LISTEN:-127.0.0.1:18995}"
TARGET="${BRIDGE_MCP_TARGET:-127.0.0.1:18990}"

mkdir -p "$STATE"

alive() {
  [ -f "$PIDFILE" ] || return 1
  local pid
  pid="$(cat "$PIDFILE" 2>/dev/null || true)"
  [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null
}

case "${1:-start}" in
  --status|status)
    if alive; then
      echo "running pid=$(cat "$PIDFILE") listen=$ADDR target=$TARGET"
      curl -fsS "http://$ADDR/healthz" >/dev/null 2>&1 && echo "health=ok" || echo "health=fail"
      exit 0
    fi
    echo "stopped"
    exit 1 ;;
  --stop|stop)
    if alive; then
      kill "$(cat "$PIDFILE")" 2>/dev/null || true
      rm -f "$PIDFILE"
      echo "stopped"
    else
      echo "not running"
    fi
    exit 0 ;;
esac

# start：已在跑就不动；secret 不存在则不启动（避免和 relay 的 secret 不一致）。
if alive; then
  exit 0
fi
if [ ! -s "$SECRET" ]; then
  echo "$(date -Is) secret missing: $SECRET (mcp-bridge not started)" >>"$LOG"
  exit 0
fi
setsid nohup "$BRIDGE" mcp-bridge \
  -listen "$ADDR" -target "$TARGET" -secret-file "$SECRET" \
  >>"$LOG" 2>&1 </dev/null &
pid=$!
echo "$pid" >"$PIDFILE"
sleep 1
if kill -0 "$pid" 2>/dev/null; then
  echo "$(date -Is) started pid=$pid listen=$ADDR target=$TARGET" >>"$LOG"
else
  echo "$(date -Is) failed to start (see log)" >>"$LOG"
  rm -f "$PIDFILE"
  exit 1
fi
