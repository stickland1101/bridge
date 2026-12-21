#!/usr/bin/env bash
# 本地 dash（含任务历史/排队票据），用户级、仅回环；可选 Basic 认证。
# 凭据由 0600 文件提供，启动参数只传 -auth-file <路径>，口令不进 argv/ps。
#
# 线上 8765 是 root 容器里的旧 dash；这个实例在 8767 提供同一份快照，
# 额外包含 /api/tasks 与 queue 票据。浏览器/SSH 隧道指向 127.0.0.1:8767 即可。
set -u

BRIDGE="${BRIDGE_BIN:-$HOME/.local/bin/bridge}"
STATE="${BRIDGE_STATE_DIR:-$HOME/.local/state/bridge}"
PIDFILE="$STATE/dash-tasks.pid"
LOG="$STATE/dash-tasks.log"
LISTEN="${BRIDGE_DASH_TASKS_LISTEN:-127.0.0.1:8767}"
AUTH_FILE="${BRIDGE_DASH_AUTH_FILE:-$STATE/dash-tasks.auth}"

mkdir -p "$STATE"

alive() {
  [ -f "$PIDFILE" ] || return 1
  local pid
  pid="$(cat "$PIDFILE" 2>/dev/null || true)"
  [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null
}

# auth_curl 把口令经 stdin 配置交给 curl（-K -），避免 -u user:pass 出现在 argv/ps。
auth_curl() {
  if [ -s "$AUTH_FILE" ]; then
    printf 'user = "%s"\n' "$(cat "$AUTH_FILE")" | curl -fsS -K - "$@"
  else
    curl -fsS "$@"
  fi
}

case "${1:-start}" in
  --status|status)
    if alive; then
      echo "running pid=$(cat "$PIDFILE") listen=$LISTEN"
      if auth_curl "http://$LISTEN/api/tasks?n=1" >/dev/null 2>&1; then
        echo "api=ok"
      else
        echo "api=fail"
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
# 只传文件路径：口令值不进 argv/ps（-auth 已废弃）。
DASH_AUTH=()
[ -s "$AUTH_FILE" ] && DASH_AUTH=(-auth-file "$AUTH_FILE")
setsid nohup "$BRIDGE" dash -listen "$LISTEN" -interval "${BRIDGE_DASH_INTERVAL:-10}" -procs 8 \
  -tasks "$STATE/tasks.jsonl" -exec-queue "$STATE/exec-queue.json" \
  -events-file "$STATE/sessions.jsonl" \
  -relay-control "$STATE/relay-control.json" -relay-status "$STATE/relay-status.json" \
  "${DASH_AUTH[@]}" >>"$LOG" 2>&1 </dev/null &
pid=$!
echo "$pid" >"$PIDFILE"
sleep 1
if kill -0 "$pid" 2>/dev/null; then
  echo "$(date -Is) started pid=$pid listen=$LISTEN" >>"$LOG"
else
  echo "$(date -Is) failed to start (see log)" >>"$LOG"
  rm -f "$PIDFILE"
  exit 1
fi
