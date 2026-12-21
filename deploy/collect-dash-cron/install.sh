#!/usr/bin/env bash
# Idempotent installer for the collect-dash cron wiring (deploy/cron/bridge-collect-dash.cron).
#
# Usage:
#   sudo bash deploy/collect-dash-cron/install.sh --enable
#   bash deploy/collect-dash-cron/install.sh --enable --dry-run
#   sudo bash deploy/collect-dash-cron/install.sh --status
#   sudo bash deploy/collect-dash-cron/install.sh --check
#   sudo bash deploy/collect-dash-cron/install.sh --disable
#   sudo bash deploy/collect-dash-cron/install.sh --uninstall
#   sudo bash deploy/collect-dash-cron/install.sh --enable --cron-dir DIR --log FILE  # tests/staging
#   bash deploy/collect-dash-cron/install.sh --enable --cron-file FILE --log FILE    # temp crontab file smoke
#
# Only the single managed target is touched (<cron-dir>/bridge-collect-dash, or
# --cron-file FILE). Re-running --enable atomically overwrites that target with
# the checked-in content, so there is never a duplicate schedule line.
# --dry-run prints the planned create/update/unchanged/remove action and makes
# no filesystem changes (no target, parent directory, or log creation).
# --check is read-only: the target must match the checked-in source, and unless
# --no-db-check is given, the running dash container must be able to open its DB
# with `bridge db health`. A missing DB fails; it is never created.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
NAME=bridge-collect-dash
SRC="$HERE/../cron/bridge-collect-dash.cron"
CRON_DIR=/etc/cron.d
CRON_FILE=""
LOG=/home/collin/.local/state/bridge/collect-dash.cron.log
ACTION=""
DRY_RUN=0
DOCKER=${DOCKER:-docker}
DASH_CONTAINER=bridge-dash
DASH_DB=/home/bridge/.local/state/bridge/bridge.db
DASH_BRIDGE=/usr/local/bin/bridge
DB_CHECK=1

usage() {
  sed -n '2,21p' "$0" | sed 's/^# \{0,1\}//'
}

while [ $# -gt 0 ]; do
  case "$1" in
    --enable) ACTION=enable ;;
    --disable|--uninstall) ACTION=disable ;;
    --status) ACTION=status ;;
    --check) ACTION=check ;;
    --dry-run) DRY_RUN=1 ;;
    --docker) DOCKER=${2:?--docker 需要命令}; shift ;;
    --docker=*) DOCKER=${1#*=} ;;
    --container) DASH_CONTAINER=${2:?--container 需要名字}; shift ;;
    --container=*) DASH_CONTAINER=${1#*=} ;;
    --dash-db) DASH_DB=${2:?--dash-db 需要路径}; shift ;;
    --dash-db=*) DASH_DB=${1#*=} ;;
    --dash-bridge) DASH_BRIDGE=${2:?--dash-bridge 需要路径}; shift ;;
    --dash-bridge=*) DASH_BRIDGE=${1#*=} ;;
    --no-db-check) DB_CHECK=0 ;;
    --cron-dir) CRON_DIR=${2:?--cron-dir 需要目录}; shift ;;
    --cron-dir=*) CRON_DIR=${1#*=} ;;
    --cron-file|--crontab-file) CRON_FILE=${2:?--cron-file 需要文件}; shift ;;
    --cron-file=*|--crontab-file=*) CRON_FILE=${1#*=} ;;
    --log) LOG=${2:?--log 需要文件}; shift ;;
    --log=*) LOG=${1#*=} ;;
    --source) SRC=${2:?--source 需要文件}; shift ;;
    --source=*) SRC=${1#*=} ;;
    -h|--help) usage; exit 0 ;;
    *) echo "未知参数: $1" >&2; usage >&2; exit 2 ;;
  esac
  shift
done

if [ -z "$ACTION" ]; then
  if [ "$DRY_RUN" = 1 ]; then
    ACTION=enable
  else
    usage >&2
    exit 2
  fi
fi
[ -r "$SRC" ] || { echo "找不到 cron 源文件: $SRC" >&2; exit 1; }

if [ -n "$CRON_FILE" ]; then
  TARGET=$CRON_FILE
else
  TARGET="$CRON_DIR/$NAME"
fi

need_root_for_default_target() {
  if [ "$DRY_RUN" = 1 ]; then
    return 0
  fi
  if [ -z "$CRON_FILE" ] && [ "$CRON_DIR" = /etc/cron.d ] && [ "$(id -u)" != 0 ]; then
    echo "写入 $TARGET 需要 root；或用 --cron-dir/--cron-file 指向可写目标。" >&2
    exit 1
  fi
}

command_line() {
  grep -vE '^[[:space:]]*(#|$|[A-Za-z_]+=)' "$SRC" | tail -n 1
}

case "$ACTION" in
  enable)
    if [ "$DRY_RUN" = 1 ]; then
      if [ -f "$TARGET" ]; then
        if cmp -s "$SRC" "$TARGET"; then
          state=unchanged
        else
          state=update
        fi
      else
        state=create
      fi
      echo "[dry-run] would $state: $TARGET"
      if [ -e "$LOG" ]; then
        echo "[dry-run] log exists: $LOG"
      else
        echo "[dry-run] would create log: $LOG"
      fi
      command_line
      exit 0
    fi
    need_root_for_default_target
    target_dir=$(dirname "$TARGET")
    install -d -m 0755 "$target_dir"
    tmp=$(mktemp "$target_dir/.${NAME}.XXXXXX")
    trap 'rm -f "$tmp"' EXIT
    cat "$SRC" >"$tmp"
    chmod 0644 "$tmp"
    if [ -f "$TARGET" ] && cmp -s "$tmp" "$TARGET"; then
      rm -f "$tmp"
      trap - EXIT
      state="已安装（无变化，幂等）"
    else
      mv -f "$tmp" "$TARGET"
      trap - EXIT
      state="已安装（幂等覆盖，不会重复）"
    fi
    if [ ! -e "$LOG" ]; then
      mkdir -p "$(dirname "$LOG")"
      : >"$LOG"
    fi
    echo "$state：$TARGET"
    command_line
    echo "日志：$LOG"
    ;;
  disable)
    if [ "$DRY_RUN" = 1 ]; then
      if [ -e "$TARGET" ]; then
        echo "[dry-run] would remove: $TARGET"
      else
        echo "[dry-run] nothing to remove: $TARGET"
      fi
      echo "[dry-run] log kept: $LOG"
      exit 0
    fi
    need_root_for_default_target
    if [ -e "$TARGET" ]; then
      rm -f "$TARGET"
      echo "已移除：$TARGET（日志保留：$LOG）"
    else
      echo "未安装：$TARGET（无需移除；日志保留：$LOG）"
    fi
    ;;
  check)
    echo "== cron =="
    if [ ! -f "$TARGET" ]; then
      echo "not installed: $TARGET" >&2
      exit 1
    fi
    if ! cmp -s "$SRC" "$TARGET"; then
      echo "drift: $TARGET 与仓库源不一致（重跑 --enable 覆盖）" >&2
      exit 1
    fi
    echo "installed: $TARGET (与仓库源一致)"
    command_line
    if [ "$DB_CHECK" = 1 ]; then
      echo "== dash db read =="
      command -v "$DOCKER" >/dev/null 2>&1 || {
        echo "找不到 docker 命令: $DOCKER（或加 --no-db-check）" >&2
        exit 1
      }
      running=$("$DOCKER" inspect -f '{{.State.Running}}' "$DASH_CONTAINER" 2>/dev/null || true)
      if [ "$running" != true ]; then
        echo "dash 容器未运行: $DASH_CONTAINER（或加 --no-db-check）" >&2
        exit 1
      fi
      "$DOCKER" exec "$DASH_CONTAINER" "$DASH_BRIDGE" db health -db "$DASH_DB" -json
      echo "dash db read: ok ($DASH_CONTAINER:$DASH_DB)"
    fi
    ;;
  status)
    echo "== cron =="
    if [ -f "$TARGET" ]; then
      if cmp -s "$SRC" "$TARGET"; then
        echo "installed: $TARGET (与仓库源一致)"
      else
        echo "drift: $TARGET 与仓库源不一致（重跑 --enable 覆盖）"
      fi
      command_line
    else
      echo "not installed: $TARGET"
    fi
    echo "== log =="
    if [ -f "$LOG" ]; then
      ls -l "$LOG"
      tail -n 3 "$LOG" || true
    else
      echo "(无日志：$LOG)"
    fi
    ;;
esac
