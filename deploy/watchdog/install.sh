#!/usr/bin/env bash
# 看门狗安装器：在目标机上一次性安装自愈体系（systemd timer + 黄金副本）。
#
# 2026-11-22 起两个 shell 看门狗本体已并入 bridge 二进制：
#   config-guard.sh   -> bridge config check -restore -reload
#   tunnel-watchdog.sh-> bridge serve -watchdog-timeout（进程内看门狗）
# 这里只保留"装 unit + 生成黄金副本 + 清理旧文件"，不再复制脚本。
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

# codeg-watchdog 已于 2026-11-21 废弃：健康探测抖动会 restart codeg，
# 连带杀掉全部在途 ACP 会话。codeg 进程崩溃由 systemd Restart=always 兜底。
# 重跑安装器时清掉旧版本残留，避免它继续在后台重启 codeg。
cleanup_codeg_watchdog() {
  [ -e /etc/systemd/system/codeg-watchdog.timer ] || \
  [ -e /etc/systemd/system/codeg-watchdog.service ] || \
  [ -e /usr/local/bin/codeg-watchdog ] || return 0
  systemctl disable --now codeg-watchdog.timer >/dev/null 2>&1 || true
  rm -f /etc/systemd/system/codeg-watchdog.service \
        /etc/systemd/system/codeg-watchdog.timer \
        /etc/systemd/system/timers.target.wants/codeg-watchdog.timer \
        /usr/local/bin/codeg-watchdog \
        /run/codeg-watchdog.fails
  log "已移除旧的 codeg-watchdog"
}

# 清掉已被二进制取代的旧脚本：留着它只会让下一个人以为它还在生效。
cleanup_old_script() {
  [ -e "$1" ] || return 0
  rm -f "$1" && log "已移除旧脚本 $1"
}

install -d -m 0755 /usr/local/bin
install -d -m 0755 /etc/systemd/system

case "$ROLE" in
  control)
    log "安装 config-guard（断言在 bridge config check 里）"
    cleanup_codeg_watchdog
    cleanup_old_script /usr/local/bin/config-guard
    install -m 0644 "$SRC_DIR/systemd/config-guard.service" /etc/systemd/system/
    install -m 0644 "$SRC_DIR/systemd/config-guard.timer"   /etc/systemd/system/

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

    UNITS="config-guard.timer"
    ;;
  agent)
    log "隧道看门狗已内建（bridge serve -watchdog-timeout），清理旧的 timer"
    cleanup_old_script /usr/local/bin/tunnel-watchdog
    for u in tunnel-watchdog.timer tunnel-watchdog.service; do
      systemctl disable --now "$u" >/dev/null 2>&1 || true
      rm -f "/etc/systemd/system/$u" "/etc/systemd/system/timers.target.wants/$u"
    done
    log "已移除旧的 tunnel-watchdog（改由 serve 进程内看门狗负责）"
    # 执行端本身不需要 timer；保留 config-guard 之外的 UNITS 为空。
    UNITS=""
    ;;
esac

systemctl daemon-reload
for u in $UNITS; do
  systemctl enable --now "$u"
  log "已启用 $u"
done

log "完成。查看状态: systemctl list-timers | grep -E 'watchdog|config-guard'"
log "查看日志: journalctl -u config-guard / -u bridge-runner"
