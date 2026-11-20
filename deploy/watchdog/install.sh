#!/usr/bin/env bash
# 看门狗安装器：在目标机上一次性安装自愈体系（脚本 + systemd timer + 黄金副本）。
#
# 用法（在仓库根目录执行）：
#   控制面： sudo bash deploy/watchdog/install.sh --role control
#   执行端： sudo bash deploy/watchdog/install.sh --role agent
#
# 设计要点：
#   - 只往系统路径写（/usr/local/bin、/etc/systemd/system、/opt/canonical），
#     绝不触碰 ~/bridge 这个 git 仓库里的未提交 WIP / 未推送提交。
#   - relay.env 黄金副本在本机从「当前正确配置」生成，含真实 token，不进 git。
#   - nginx 黄金副本来自仓库 canonical/（无密钥，可安全版本化）。
set -euo pipefail

SRC_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROLE=""
for arg in "$@"; do
  case "$arg" in
    --role=*) ROLE="${arg#--role=}" ;;
    --role) shift; ROLE="${1:-}" ;;
  esac
done
case "$ROLE" in
  control|agent) ;;
  *) echo "用法: $0 --role {control|agent}" >&2; exit 2 ;;
esac

[ "$(id -u)" -eq 0 ] || { echo "请以 root 运行（sudo bash ...）" >&2; exit 1; }

log() { echo "[install][$ROLE] $*"; }

install -d -m 0755 /usr/local/bin
install -d -m 0755 /etc/systemd/system

case "$ROLE" in
  control)
    log "安装 codeg-watchdog + config-guard"
    install -m 0755 "$SRC_DIR/codeg-watchdog.sh" /usr/local/bin/codeg-watchdog
    install -m 0755 "$SRC_DIR/config-guard.sh"   /usr/local/bin/config-guard
    install -m 0644 "$SRC_DIR/systemd/codeg-watchdog.service" /etc/systemd/system/
    install -m 0644 "$SRC_DIR/systemd/codeg-watchdog.timer"   /etc/systemd/system/
    install -m 0644 "$SRC_DIR/systemd/config-guard.service"   /etc/systemd/system/
    install -m 0644 "$SRC_DIR/systemd/config-guard.timer"     /etc/systemd/system/

    # 生成黄金副本：relay.env 从当前正确配置本地复制（保留真实 token，绝不进 git）
    install -d -m 0755 /opt/canonical
    if [ -f /etc/bridge/relay.env ]; then
      install -m 0600 /etc/bridge/relay.env /opt/canonical/relay.env
      log "已生成 /opt/canonical/relay.env（含本机真实 token，权限 600）"
    else
      log "WARN: /etc/bridge/relay.env 不存在，跳过 relay 黄金副本"
    fi
    install -m 0644 "$SRC_DIR/canonical/code.stickland.top" /opt/canonical/code.stickland.top
    log "已生成 /opt/canonical/code.stickland.top"

    UNITS="codeg-watchdog.timer config-guard.timer"
    ;;
  agent)
    log "安装 tunnel-watchdog"
    install -m 0755 "$SRC_DIR/tunnel-watchdog.sh" /usr/local/bin/tunnel-watchdog
    install -m 0644 "$SRC_DIR/systemd/tunnel-watchdog.service" /etc/systemd/system/
    install -m 0644 "$SRC_DIR/systemd/tunnel-watchdog.timer"   /etc/systemd/system/
    UNITS="tunnel-watchdog.timer"
    ;;
esac

systemctl daemon-reload
for u in $UNITS; do
  systemctl enable --now "$u"
  log "已启用 $u"
done

log "完成。查看状态: systemctl list-timers | grep -E 'watchdog|config-guard'"
log "查看日志: journalctl -t codeg-watchdog / -t tunnel-watchdog / -t config-guard"
