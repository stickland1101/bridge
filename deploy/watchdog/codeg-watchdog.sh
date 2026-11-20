#!/usr/bin/env bash
# codeg 看门狗（控制面）：检测 codeg 的 3080 /hello，异常时拉起 codeg.service。
#
# 为什么需要它：systemd 的 Restart=always 救不了 `systemctl stop` —— 人工 stop 后
# 没有 start 就会一直停着（2026-11-20 发生过一次）。只有外部看门狗能兜住。
#
# 可测试性：所有外部命令与路径都用环境变量注入，便于本地 mock 回测。
#   HEALTH_URL   - 健康探测地址（默认 http://127.0.0.1:3080/hello）
#   SERVICE      - 要拉起的服务名（默认 codeg.service）
#   MAINT_FLAG   - 维护 flag 路径（默认 /run/codeg-maintenance）
#   CURL_BIN     - curl 路径（默认 curl）
#   SYSTEMCTL_BIN- systemctl 路径（默认 systemctl）
#   LOGGER_BIN   - logger 路径（默认 logger）
#   DRY_RUN=1    - 只判定、不真正重启（回测用）
set -uo pipefail

HEALTH_URL="${HEALTH_URL:-http://127.0.0.1:3080/hello}"
SERVICE="${SERVICE:-codeg.service}"
MAINT_FLAG="${MAINT_FLAG:-/run/codeg-maintenance}"
CURL_BIN="${CURL_BIN:-curl}"
SYSTEMCTL_BIN="${SYSTEMCTL_BIN:-systemctl}"
LOGGER_BIN="${LOGGER_BIN:-logger}"
TIMEOUT="${TIMEOUT:-3}"
DRY_RUN="${DRY_RUN:-0}"

TAG="codeg-watchdog"
log() { "$LOGGER_BIN" -t "$TAG" "$*" 2>/dev/null || echo "[$TAG] $*"; }

# 1) 维护窗口：人工升级/回滚时 touch 这个 flag，看门狗跳过，避免与人工操作打架。
if [ -e "$MAINT_FLAG" ]; then
  log "maintenance flag present, skip"
  exit 0
fi

# 2) 健康探测：-f 让 4xx/5xx 也判失败；超时 3s 防止卡死。
if "$CURL_BIN" -fsS -m "$TIMEOUT" "$HEALTH_URL" >/dev/null 2>&1; then
  exit 0
fi

# 3) 不健康 → 拉起。DRY_RUN 下只记录不动手。
log "3080 unhealthy (${HEALTH_URL}), restarting ${SERVICE}"
if [ "$DRY_RUN" = "1" ]; then
  log "DRY_RUN: would restart ${SERVICE}"
  exit 0
fi
"$SYSTEMCTL_BIN" restart "$SERVICE" && log "restart ${SERVICE} OK" || log "restart ${SERVICE} FAILED"
