#!/usr/bin/env bash
# 统一变更脚本：所有对 codeg 的 stop/restart/升级/回滚都必须走这里。
#
# 铁律：禁止裸调 `systemctl stop codeg`。本脚本用 trap 保证——无论变更成功失败，
# 退出时一定会 start codeg、清维护 flag、做健康检查。config-guard / tunnel-watchdog
# 看到维护 flag 会跳过，不与人工操作打架。
#
# codeg-watchdog 已于 2026-11-21 移除（它会重启 codeg、误杀在途 ACP 会话），
# 因此本脚本的 trap 是「stop 完忘了 start」的最后一道兜底，不能绕过。
#
# 用法：
#   sudo bash deploy/safe-change.sh -- <任意变更命令...>
#   例：sudo bash deploy/safe-change.sh -- systemctl restart codeg.service
#   例：sudo bash deploy/safe-change.sh -- bash /opt/deploy/rollback.sh
#
# 可测试性：
#   MAINT_FLAG/SYSTEMCTL_BIN/CURL_BIN/LOGGER_BIN/HEALTH_URL/DRY_RUN 可覆盖。
set -euo pipefail

MAINT_FLAG="${MAINT_FLAG:-/run/codeg-maintenance}"
SERVICE="${SERVICE:-codeg.service}"
HEALTH_URL="${HEALTH_URL:-http://127.0.0.1:3080/hello}"
SYSTEMCTL_BIN="${SYSTEMCTL_BIN:-systemctl}"
CURL_BIN="${CURL_BIN:-curl}"
LOGGER_BIN="${LOGGER_BIN:-logger}"
TIMEOUT="${TIMEOUT:-5}"
DRY_RUN="${DRY_RUN:-0}"

TAG="safe-change"
log() { "$LOGGER_BIN" -t "$TAG" "$*" 2>/dev/null || echo "[$TAG] $*"; }

finish() {
  local rc=$?
  set +e
  log "退出清理：start ${SERVICE} + 清维护 flag + healthcheck"
  if [ "$DRY_RUN" != "1" ]; then
    "$SYSTEMCTL_BIN" start "$SERVICE" && log "start ${SERVICE} OK" || log "start ${SERVICE} FAILED"
  fi
  rm -f "$MAINT_FLAG"
  if "$CURL_BIN" -fsS -m "$TIMEOUT" "$HEALTH_URL" >/dev/null 2>&1; then
    log "healthcheck OK"
  else
    log "healthcheck FAILED - 需人工介入检查 ${SERVICE}"
  fi
  exit "$rc"
}
trap finish EXIT

# 解析 `--` 之后的命令
while [ $# -gt 0 ] && [ "$1" != "--" ]; do shift; done
[ $# -gt 0 ] && [ "$1" = "--" ] && shift
if [ $# -eq 0 ]; then
  echo "用法: $0 -- <变更命令...>" >&2
  exit 2
fi

log "设置维护 flag，开始变更: $*"
touch "$MAINT_FLAG"

if [ "$DRY_RUN" = "1" ]; then
  log "DRY_RUN: 不执行实际变更命令: $*"
  exit 0
fi

"$@"
log "变更命令执行完毕（退出码将在 trap 中处理）"
