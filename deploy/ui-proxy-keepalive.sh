#!/usr/bin/env bash
# 保持 codeg UI ACP 补丁代理常驻（用户级，无需 root）。
#
#   ~/.local/bin/bridge ui-proxy -listen 127.0.0.1:18771 \
#     -target http://127.0.0.1:3080
#
# 浏览器/SSH 隧道把原来的 3080 换成 18771 即可；代理会把静态 JS 里的
# `?.is_acp_adapter===!0` 改成 `!==void 0`，让 custom:* agent 显示 ACP 视图。
# 其他请求（含 WebSocket Upgrade）原样转发到 codeg。
set -u

BRIDGE="${BRIDGE_BIN:-$HOME/.local/bin/bridge}"
STATE="${BRIDGE_STATE_DIR:-$HOME/.local/state/bridge}"
PIDFILE="$STATE/ui-proxy.pid"
LOG="$STATE/ui-proxy.log"
LISTEN="${BRIDGE_UI_PROXY_LISTEN:-127.0.0.1:18771}"
TARGET="${BRIDGE_UI_TARGET:-http://127.0.0.1:3080}"
AUTH_FILE="${BRIDGE_UI_AUTH_FILE:-$STATE/ui-proxy.auth}"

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
      echo "running pid=$(cat "$PIDFILE") listen=$LISTEN target=$TARGET"
      if [ -s "$AUTH_FILE" ]; then
        curl -fsS -u "$(cat "$AUTH_FILE")" "http://$LISTEN/" >/dev/null 2>&1 && echo "http=ok" || echo "http=fail"
      else
        curl -fsS "http://$LISTEN/" >/dev/null 2>&1 && echo "http=ok" || echo "http=fail"
      fi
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

if alive; then
  exit 0
fi
# codeg 不在时不拉起（避免每次重启都留一个连不上的代理）。
if ! curl -fsS --max-time 2 "$TARGET/" >/dev/null 2>&1; then
  echo "$(date -Is) codeg not reachable at $TARGET; ui-proxy not started" >>"$LOG"
  exit 0
fi
UI_AUTH=""
[ -f "$AUTH_FILE" ] && UI_AUTH="$(cat "$AUTH_FILE")"
BRIDGE_UI_AUTH="$UI_AUTH" setsid nohup "$BRIDGE" ui-proxy -listen "$LISTEN" -target "$TARGET" \
  >>"$LOG" 2>&1 </dev/null &
pid=$!
echo "$pid" >"$PIDFILE"
sleep 1
if kill -0 "$pid" 2>/dev/null; then
  echo "$(date -Is) started pid=$pid listen=$LISTEN target=$TARGET" >>"$LOG"
else
  echo "$(date -Is) failed to start (see log)" >>"$LOG"
  rm -f "$PIDFILE"
  exit 1
fi
