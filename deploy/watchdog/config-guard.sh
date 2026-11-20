#!/usr/bin/env bash
# 配置漂移守卫（控制面）：校验两个关键配置的「正确值」，漂移则从黄金副本恢复。
#
# 为什么需要它：2026-11-20 曾用旧快照回滚 nginx，冲掉了 443 隧道入口，导致断链。
# 这个守卫直接堵住「旧快照回滚 / 手改配置」这两类风险。
#
# 校验项：
#   1) /etc/bridge/relay.env   必须含 RELAY_LISTEN=127.0.0.1:18880（回环，绝不外网）
#   2) nginx code.stickland.top 必须含 `listen 443 ssl` 与 443 段的隧道注册 location
#
# 黄金副本放在 /opt/canonical/（只读、非 git 仓库，避免被服务器上的 WIP 误伤）。
#
# 可测试性：路径与命令均可用环境变量覆盖；DRY_RUN=1 只判定不改动。
#   RELAY_ENV      - relay.env 路径
#   NGINX_CONF     - nginx 站点配置路径
#   CANON_DIR      - 黄金副本目录（内含 relay.env 与 code.stickland.top）
#   GREP_BIN/CP_BIN/NGINX_BIN/SYSTEMCTL_BIN/LOGGER_BIN - 外部命令
#   DRY_RUN=1      - 只判定、不恢复、不 reload
set -uo pipefail

RELAY_ENV="${RELAY_ENV:-/etc/bridge/relay.env}"
NGINX_CONF="${NGINX_CONF:-/etc/nginx/sites-available/code.stickland.top}"
CANON_DIR="${CANON_DIR:-/opt/canonical}"
MAINT_FLAG="${MAINT_FLAG:-/run/codeg-maintenance}"
GREP_BIN="${GREP_BIN:-grep}"
CP_BIN="${CP_BIN:-cp}"
NGINX_BIN="${NGINX_BIN:-nginx}"
SYSTEMCTL_BIN="${SYSTEMCTL_BIN:-systemctl}"
LOGGER_BIN="${LOGGER_BIN:-logger}"
DRY_RUN="${DRY_RUN:-0}"

TAG="config-guard"
log() { "$LOGGER_BIN" -t "$TAG" "$*" 2>/dev/null || echo "[$TAG] $*"; }

if [ -e "$MAINT_FLAG" ]; then
  log "maintenance flag present, skip"
  exit 0
fi

drift=0
need_nginx_reload=0
need_relay_restart=0

# --- 校验 1：RELAY_LISTEN 必须绑回环 ---
if [ ! -f "$RELAY_ENV" ] || ! "$GREP_BIN" -q '^RELAY_LISTEN=127\.0\.0\.1:18880' "$RELAY_ENV"; then
  log "DRIFT: ${RELAY_ENV} RELAY_LISTEN not 127.0.0.1:18880"
  drift=1
  if [ "$DRY_RUN" != "1" ] && [ -f "$CANON_DIR/relay.env" ]; then
    "$CP_BIN" -f "$CANON_DIR/relay.env" "$RELAY_ENV" && need_relay_restart=1
    log "restored ${RELAY_ENV} from canonical"
  fi
fi

# --- 校验 2：nginx 443 隧道入口必须存在 ---
# 检查 443 监听块与隧道注册 location（两个标记缺一不可）
if [ ! -f "$NGINX_CONF" ] || ! "$GREP_BIN" -q 'listen 443 ssl' "$NGINX_CONF" \
   || ! "$GREP_BIN" -q '/v1/tunnel/register' "$NGINX_CONF"; then
  log "DRIFT: ${NGINX_CONF} missing 443 tunnel entry"
  drift=1
  if [ "$DRY_RUN" != "1" ] && [ -f "$CANON_DIR/code.stickland.top" ]; then
    "$CP_BIN" -f "$CANON_DIR/code.stickland.top" "$NGINX_CONF" && need_nginx_reload=1
    log "restored ${NGINX_CONF} from canonical"
  fi
fi

if [ "$drift" -eq 0 ]; then
  exit 0
fi

if [ "$DRY_RUN" = "1" ]; then
  log "DRY_RUN: drift detected, would restore from ${CANON_DIR}"
  exit 0
fi

# nginx 变更先 -t 校验语法，通过才 reload，避免把坏配置 reload 上去。
if [ "$need_nginx_reload" -eq 1 ]; then
  if "$NGINX_BIN" -t >/dev/null 2>&1; then
    "$SYSTEMCTL_BIN" reload nginx && log "nginx reloaded" || log "nginx reload FAILED"
  else
    log "nginx -t FAILED, skip reload"
  fi
fi
[ "$need_relay_restart" -eq 1 ] && { "$SYSTEMCTL_BIN" restart bridge-relay && log "bridge-relay restarted"; } || true
