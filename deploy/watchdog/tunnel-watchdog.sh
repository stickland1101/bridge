#!/usr/bin/env bash
# 隧道看门狗（执行端）：确认自己仍挂载在 relay 上，掉线且无法自愈时重启 bridge-runner。
#
# 为什么需要它：bridge 自身的重连循环只管网络抖动，管不了「配置被改错」这类
# 永久性失联（如 BRIDGE_RELAY_URL 被写回错误值）——那种情况重连永远失败，
# 但进程还活着。看门狗从控制面 /v1/agents 反查「agent 是否在线」作为事实源。
#
# 注意：这是「重启执行端 bridge-runner」，不是重启控制面。执行端机器在NAT后，
# 只能通过控制面 API 观察自身在线状态，故用 AGENTS_URL 指向 https 反代端点。
#
# 可测试性：外部命令与路径均可用环境变量覆盖；连续失败 N 次才重启，避免误判。
#   AGENTS_URL    - /v1/agents 端点（默认 https://code.stickland.top/v1/agents）
#   AGENT_NAME    - 期望在线的 agent 名（默认 agent）
#   SERVICE       - 要重启的服务（默认 bridge-runner.service）
#   MAINT_FLAG    - 维护 flag（默认 /run/bridge-maintenance）
#   FAIL_FILE     - 连续失败计数文件（默认 /run/tunnel-watchdog.fails）
#   FAIL_THRESHOLD- 连续失败阈值（默认 2，即约 60s 才动手）
#   CURL_BIN/SYSTEMCTL_BIN/LOGGER_BIN - 外部命令路径
#   DRY_RUN=1     - 只判定、不真正重启
set -uo pipefail

AGENTS_URL="${AGENTS_URL:-https://code.stickland.top/v1/agents}"
AGENT_NAME="${AGENT_NAME:-agent}"
SERVICE="${SERVICE:-bridge-runner.service}"
MAINT_FLAG="${MAINT_FLAG:-/run/bridge-maintenance}"
FAIL_FILE="${FAIL_FILE:-/run/tunnel-watchdog.fails}"
FAIL_THRESHOLD="${FAIL_THRESHOLD:-2}"
CURL_BIN="${CURL_BIN:-curl}"
SYSTEMCTL_BIN="${SYSTEMCTL_BIN:-systemctl}"
LOGGER_BIN="${LOGGER_BIN:-logger}"
TIMEOUT="${TIMEOUT:-8}"
DRY_RUN="${DRY_RUN:-0}"

TAG="tunnel-watchdog"
log() { "$LOGGER_BIN" -t "$TAG" "$*" 2>/dev/null || echo "[$TAG] $*"; }

if [ -e "$MAINT_FLAG" ]; then
  log "maintenance flag present, skip"
  exit 0
fi

body="$("$CURL_BIN" -fsS -m "$TIMEOUT" "$AGENTS_URL" 2>/dev/null)"
rc=$?

# 判定 agent 是否在线：优先用 grep 匹配 "name":"<AGENT_NAME>"；
# 若环境有 python3 则用 JSON 解析更稳，失败回退 grep。
online=0
if [ $rc -eq 0 ] && [ -n "$body" ]; then
  if command -v python3 >/dev/null 2>&1; then
    online=$(printf '%s' "$body" | python3 -c "
import sys,json
try:
    d=json.load(sys.stdin)
    print(1 if any(a.get('name')=='$AGENT_NAME' for a in d.get('agents',[])) else 0)
except Exception:
    print(0)
" 2>/dev/null)
  else
    printf '%s' "$body" | grep -q "\"name\"[[:space:]]*:[[:space:]]*\"$AGENT_NAME\"" && online=1 || online=0
  fi
fi

if [ "$online" = "1" ]; then
  # 在线：清零连续失败计数
  rm -f "$FAIL_FILE"
  exit 0
fi

# 不在线（含接口不可达）：累计连续失败次数
fails=0
[ -f "$FAIL_FILE" ] && fails=$(cat "$FAIL_FILE" 2>/dev/null || echo 0)
case "$fails" in ''|*[!0-9]*) fails=0;; esac
fails=$((fails+1))
echo "$fails" > "$FAIL_FILE" 2>/dev/null || true
log "agent '$AGENT_NAME' not online (rc=$rc, streak=$fails/$FAIL_THRESHOLD)"

if [ "$fails" -lt "$FAIL_THRESHOLD" ]; then
  exit 0
fi

# 达到阈值 → 重启 bridge-runner，并清零计数
log "streak reached threshold, restarting ${SERVICE}"
if [ "$DRY_RUN" = "1" ]; then
  log "DRY_RUN: would restart ${SERVICE}"
  exit 0
fi
if "$SYSTEMCTL_BIN" restart "$SERVICE"; then
  rm -f "$FAIL_FILE"
  log "restart ${SERVICE} OK"
else
  log "restart ${SERVICE} FAILED"
fi
