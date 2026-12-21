#!/usr/bin/env bash
# codeg 残留 adapter 回收器的用户级安装器（无需 sudo）。
#
# 用法：
#   bash deploy/bridge-sched-reaper/install.sh --enable      # 每分钟实际清理
#   bash deploy/bridge-sched-reaper/install.sh --observe     # 每分钟只记录不杀
#   bash deploy/bridge-sched-reaper/install.sh --disable     # 移除 cron 行
#   bash deploy/bridge-sched-reaper/install.sh --status      # 查看安装/最近日志
#   bash deploy/bridge-sched-reaper/install.sh --uninstall [--purge]
#
# 二进制默认 $HOME/.local/bin/bridge-reaper；用 --binary 覆盖。
# 规则：只改带 # bridge-sched-reaper 标记的那一行，不碰用户其它 crontab。
set -euo pipefail

MARK="# bridge-sched-reaper"
HOME_DIR="${HOME:-/home/collin}"
BIN="${BRIDGE_REAPER_BIN:-$HOME_DIR/.local/bin/bridge-reaper}"
STATE_DIR="$HOME_DIR/.local/state/bridge"
CRON_LOG="$STATE_DIR/reaper.cron.log"
REAP_LOG="$STATE_DIR/reaper.log"
MODE="enforce"
ACTION=""
PURGE=0

usage() {
  sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//'
}

while [ $# -gt 0 ]; do
  case "$1" in
    --enable) ACTION=enable ;;
    --observe|--dry-run) ACTION=enable; MODE=observe ;;
    --disable) ACTION=disable ;;
    --status) ACTION=status ;;
    --uninstall) ACTION=uninstall ;;
    --purge) PURGE=1 ;;
    --binary) BIN="${2:?--binary 需要路径}"; shift ;;
    --binary=*) BIN="${1#*=}" ;;
    -h|--help) usage; exit 0 ;;
    *) echo "未知参数: $1" >&2; usage >&2; exit 2 ;;
  esac
  shift
done

if [ -z "$ACTION" ]; then
  usage >&2
  exit 2
fi

need_crontab() {
  command -v crontab >/dev/null 2>&1 || {
    echo "未找到 crontab；请安装 cron 或改用 'bridge sched reap -watch' 常驻。" >&2
    exit 1
  }
}

cron_line() {
  local extra=""
  [ "$MODE" = "observe" ] && extra=" -dry-run"
  printf '* * * * * HOME=%s %s sched reap -quiet%s >>%s 2>&1 %s\n' \
    "$HOME_DIR" "$BIN" "$extra" "$CRON_LOG" "$MARK"
}

rewrite_cron() {
  local add="$1" tmp
  tmp="$(mktemp)"
  crontab -l 2>/dev/null | grep -vF "$MARK" >"$tmp" || true
  if [ "$add" = "yes" ]; then
    cron_line >>"$tmp"
  fi
  # crontab(1) 要求文件以换行结尾；grep 在最后一行无换行时会保留原样。
  if [ -s "$tmp" ]; then
    printf '\n' >>"$tmp"
  fi
  crontab "$tmp"
  rm -f "$tmp"
}

mkdir -p "$STATE_DIR"

case "$ACTION" in
  enable)
    need_crontab
    if [ ! -x "$BIN" ]; then
      echo "二进制不存在或不可执行: $BIN" >&2
      echo "先构建：cd /home/collin/bridge && go build -o $BIN ./cmd/bridge" >&2
      exit 1
    fi
    rewrite_cron yes
    echo "已安装 $MODE 模式（每分钟）："
    cron_line
    echo "日志：$REAP_LOG （错误/panic：$CRON_LOG）"
    echo "关闭：bash $0 --disable   或   touch $STATE_DIR/reaper.disabled"
    ;;
  disable)
    need_crontab
    rewrite_cron no
    echo "已移除 bridge-sched-reaper cron 行。"
    ;;
  status)
    need_crontab
    echo "== cron =="
    crontab -l 2>/dev/null | grep -F "$MARK" || echo "(未安装)"
    echo "== 开关 =="
    if [ -e "$STATE_DIR/reaper.disabled" ]; then
      echo "已禁用：$STATE_DIR/reaper.disabled 存在"
    else
      echo "未禁用"
    fi
    echo "== 二进制 =="
    ls -l "$BIN" 2>/dev/null || echo "(不存在)"
    echo "== 最近清理 =="
    tail -n 5 "$REAP_LOG" 2>/dev/null || echo "(暂无日志)"
    ;;
  uninstall)
    need_crontab
    rewrite_cron no
    echo "已移除 cron 行。"
    if [ "$PURGE" = "1" ]; then
      rm -f "$BIN"
      echo "已删除 $BIN。状态/日志保留在 $STATE_DIR（审计用）。"
    else
      echo "二进制保留：$BIN（加 --purge 可删除）。"
    fi
    ;;
esac
