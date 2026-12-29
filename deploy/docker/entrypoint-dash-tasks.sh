#!/bin/sh
# dash-tasks 入口：Basic 凭据只从 0600 文件读，命令行只传 -auth-file <路径>。
# 口令值不进 argv/ps（旧写法把文件内容拼进 -auth 参数，会暴露在进程参数里）。
set -eu

BIN="${BRIDGE_BIN:-/usr/local/bin/bridge}"
STATE="${BRIDGE_STATE_DIR:-/home/bridge/.local/state/bridge}"
CONFIG="${BRIDGE_CONFIG:-/home/bridge/.config/bridge/backends.json}"
auth_file="${BRIDGE_DASH_AUTH_FILE:-$STATE/dash-tasks.auth}"

set -- dash -listen 127.0.0.1:8767 -interval "${BRIDGE_DASH_INTERVAL:-10}" -procs 8 \
  -tasks "$STATE/tasks.jsonl" \
  -exec-queue "$STATE/exec-queue.json" \
  -events-file "$STATE/sessions.jsonl" \
  -relay-control "$STATE/relay-control.json" \
  -relay-status "$STATE/relay-status.json" \
  -creds-broker-socket "${BRIDGE_CREDS_BROKER_SOCKET:-$STATE/cred-broker/admin.sock}" \
  -config "$CONFIG"

if [ -s "$auth_file" ]; then
  # 权限过宽时 dash 自己会拒绝启动；这里先提醒一句，免得只看到崩溃循环。
  mode=$(stat -c %a "$auth_file" 2>/dev/null || echo "?")
  [ "$mode" = "600" ] || echo "dash-tasks: WARNING: $auth_file 权限 $mode 不是 0600，dash 将拒绝启动" >&2
  set -- "$@" -auth-file "$auth_file"
else
  echo "dash-tasks: WARNING: $auth_file 缺失或为空，面板以无认证启动（仅回环监听）" >&2
fi

exec "$BIN" "$@"
