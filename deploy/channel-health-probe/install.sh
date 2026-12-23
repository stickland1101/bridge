#!/usr/bin/env bash
# Idempotent installer for the channel-health probe schedule.
#
# Usage:
#   sudo bash deploy/channel-health-probe/install.sh --ensure
#   sudo bash deploy/channel-health-probe/install.sh --enable
#   sudo bash deploy/channel-health-probe/install.sh --status
#   sudo bash deploy/channel-health-probe/install.sh --check
#   sudo bash deploy/channel-health-probe/install.sh --disable
#   sudo bash deploy/channel-health-probe/install.sh --uninstall
#   bash deploy/channel-health-probe/install.sh --ensure --dry-run
#   sudo bash deploy/channel-health-probe/install.sh --enable --cron-dir DIR --log FILE
#   bash deploy/channel-health-probe/install.sh --ensure --systemd-dir DIR --no-activate
#   bash deploy/channel-health-probe/install.sh --check --systemd-dir DIR --cron-dir DIR
#   BRIDGE_CHANNEL_HEALTH_PROBE_DISABLED=1 sudo bash deploy/channel-health-probe/install.sh --ensure
#
# --ensure is the deployment entrypoint: an already-matching target is silent
# rc=0, a missing target is created once, and a target with different content
# is a conflict (reported, never overwritten; audit it then use --enable).
# --enable atomically overwrites the single managed target.
# --check is read-only: target must match the checked-in source and the two
# deployment shapes must agree on the wrapper/log/cadence. It also fails when
# both the systemd timer and the managed cron file exist (dual scheduler).
# --dry-run prints the planned action and writes nothing.
#
# Exactly one managed target is touched: <cron-dir>/bridge-channel-health-probe
# (or --cron-file FILE) OR the systemd user units in --systemd-dir.
# Activation only happens for the real owner systemd dir
# (${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user); --no-activate keeps the old
# write-units-only behavior and --activate forces it for a custom dir (smoke).
#
# Escape switch (default ON): BRIDGE_CHANNEL_HEALTH_PROBE_DISABLED=1|true|yes|on
# removes the managed target and does not recreate it. The runtime wrapper
# checks the same variable, so an installed target can also be paused without
# uninstalling it.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
NAME=bridge-channel-health-probe
SRC_CRON="$HERE/../cron/bridge-channel-health-probe.cron"
SRC_SYSTEMD="$HERE/../systemd"
UNITS=("$NAME.service" "$NAME.timer")
CRON_DIR=/etc/cron.d
CRON_FILE=""
SYSTEMD_DIR=""
LOG=/home/collin/.local/state/bridge/channel-health-probe.log
ACTION=""
DRY_RUN=0
ACTIVATE=""
ENV_DISABLED=BRIDGE_CHANNEL_HEALTH_PROBE_DISABLED
WRAPPER_REL=deploy/channel-health-probe/run-probe.sh
LOG_REL=.local/state/bridge/channel-health-probe.log

usage() {
  sed -n '2,/^set -euo pipefail$/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'
}

escape_disabled() {
  case "$(printf '%s' "${!ENV_DISABLED:-}" | tr '[:upper:]' '[:lower:]')" in
    1|true|yes|on) return 0 ;;
    *) return 1 ;;
  esac
}

while [ $# -gt 0 ]; do
  case "$1" in
    --ensure) ACTION=ensure ;;
    --enable) ACTION=enable ;;
    --disable|--uninstall) ACTION=disable ;;
    --status) ACTION=status ;;
    --check) ACTION=check ;;
    --dry-run) DRY_RUN=1 ;;
    --cron-dir) CRON_DIR=${2:?--cron-dir 需要目录}; shift ;;
    --cron-dir=*) CRON_DIR=${1#*=} ;;
    --cron-file|--crontab-file) CRON_FILE=${2:?--cron-file 需要文件}; shift ;;
    --cron-file=*|--crontab-file=*) CRON_FILE=${1#*=} ;;
    --systemd-dir) SYSTEMD_DIR=${2:?--systemd-dir 需要目录}; shift ;;
    --systemd-dir=*) SYSTEMD_DIR=${1#*=} ;;
    --log) LOG=${2:?--log 需要文件}; shift ;;
    --log=*) LOG=${1#*=} ;;
    --no-activate) ACTIVATE=0 ;;
    --activate) ACTIVATE=1 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "未知参数: $1" >&2; exit 2 ;;
  esac
  shift
done

[ -n "$ACTION" ] || { usage >&2; exit 2; }
[ -r "$SRC_CRON" ] || { echo "缺少调度源文件: $SRC_CRON" >&2; exit 2; }
for u in "${UNITS[@]}"; do
  [ -r "$SRC_SYSTEMD/$u" ] || { echo "缺少 systemd 源文件: $SRC_SYSTEMD/$u" >&2; exit 2; }
done

CRON_TARGET=${CRON_FILE:-$CRON_DIR/$NAME}
owner_systemd_dir() { printf '%s\n' "${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"; }
is_owner_systemd() {
  [ -n "$SYSTEMD_DIR" ] || return 1
  [ "$(cd "$SYSTEMD_DIR" 2>/dev/null && pwd)" = "$(owner_systemd_dir)" ]
}
want_activate() {
  case "$ACTIVATE" in
    1) return 0 ;;
    0) return 1 ;;
    *) is_owner_systemd ;;
  esac
}

targets() {
  if [ -n "$SYSTEMD_DIR" ]; then
    for u in "${UNITS[@]}"; do printf '%s\n' "$SYSTEMD_DIR/$u"; done
  else
    printf '%s\n' "$CRON_TARGET"
  fi
}

source_for() {
  case "$1" in
    */"$NAME.service") printf '%s\n' "$SRC_SYSTEMD/$NAME.service" ;;
    */"$NAME.timer") printf '%s\n' "$SRC_SYSTEMD/$NAME.timer" ;;
    *) printf '%s\n' "$SRC_CRON" ;;
  esac
}

target_state() { # path -> missing|match|conflict
  local dst=$1 src
  src=$(source_for "$dst")
  [ -e "$dst" ] || { echo missing; return; }
  if cmp -s "$dst" "$src"; then echo match; else echo conflict; fi
}

write_atomic() {
  local dst=$1 src=$2 dir tmp
  dir=$(dirname "$dst")
  mkdir -p "$dir"
  tmp=$(mktemp "$dir/.$NAME.XXXXXX")
  cp "$src" "$tmp"
  chmod 644 "$tmp"
  mv -f "$tmp" "$dst"
}

remove_managed() {
  local dst
  while IFS= read -r dst; do
    if [ "$DRY_RUN" = 1 ]; then
      echo "dry-run: remove $dst"
      continue
    fi
    rm -f "$dst"
    echo "removed $dst"
  done < <(targets)
}

activate_timer() {
  want_activate || return 0
  command -v systemctl >/dev/null 2>&1 || { echo "systemctl 不可用，无法激活 timer" >&2; return 1; }
  if [ "$DRY_RUN" = 1 ]; then
    echo "dry-run: systemctl --user daemon-reload && systemctl --user enable --now $NAME.timer"
    return 0
  fi
  systemctl --user daemon-reload
  systemctl --user enable --now "$NAME.timer"
  echo "activated $NAME.timer"
}

deactivate_timer() {
  [ -n "$SYSTEMD_DIR" ] || return 0
  is_owner_systemd || return 0
  command -v systemctl >/dev/null 2>&1 || return 0
  [ "$DRY_RUN" = 1 ] && { echo "dry-run: systemctl --user disable --now $NAME.timer"; return 0; }
  systemctl --user disable --now "$NAME.timer" 2>/dev/null || true
}

check_shape_agreement() {
  local cron="$SRC_CRON" svc="$SRC_SYSTEMD/$NAME.service" timer="$SRC_SYSTEMD/$NAME.timer"
  grep -Fq "$WRAPPER_REL" "$cron" || { echo "cron 未引用 $WRAPPER_REL" >&2; return 1; }
  grep -Fq "$WRAPPER_REL" "$svc" || { echo "service 未引用 $WRAPPER_REL" >&2; return 1; }
  grep -Fq "$LOG_REL" "$cron" || { echo "cron 未引用日志 $LOG_REL" >&2; return 1; }
  grep -Fq "$LOG_REL" "$svc" || { echo "service 未引用日志 $LOG_REL" >&2; return 1; }
  grep -Eq '^\*/5 ' "$cron" || { echo "cron 节奏不是 */5" >&2; return 1; }
  grep -Fq 'OnUnitActiveSec=5min' "$timer" || { echo "timer 节奏不是 5min" >&2; return 1; }
}

case "$ACTION" in
  ensure)
    if escape_disabled; then
      echo "$NAME: escape $ENV_DISABLED=1 -> remove managed target"
      remove_managed
      deactivate_timer
      exit 0
    fi
    rc=0
    while IFS= read -r dst; do
      case "$(target_state "$dst")" in
        match) ;;
        missing)
          if [ "$DRY_RUN" = 1 ]; then
            echo "dry-run: create $dst"
          else
            write_atomic "$dst" "$(source_for "$dst")"
            cmp -s "$dst" "$(source_for "$dst")" || { echo "写入校验失败: $dst" >&2; exit 1; }
            echo "created $dst"
          fi
          ;;
        conflict)
          echo "CONFLICT $dst 与 $SRC_CRON/$SRC_SYSTEMD 不一致：先审计，再用 --enable 显式采纳或 --disable" >&2
          rc=1
          ;;
      esac
    done < <(targets)
    [ "$rc" = 0 ] || exit "$rc"
    activate_timer
    ;;
  enable)
    if escape_disabled; then
      echo "$NAME: escape $ENV_DISABLED=1 -> remove managed target"
      remove_managed
      deactivate_timer
      exit 0
    fi
    while IFS= read -r dst; do
      if [ "$DRY_RUN" = 1 ]; then
        echo "dry-run: write $dst"
      else
        write_atomic "$dst" "$(source_for "$dst")"
        cmp -s "$dst" "$(source_for "$dst")" || { echo "写入校验失败: $dst" >&2; exit 1; }
        echo "wrote $dst"
      fi
    done < <(targets)
    activate_timer
    ;;
  disable)
    deactivate_timer
    remove_managed
    ;;
  status)
    while IFS= read -r dst; do
      printf '%s\t%s\n' "$(target_state "$dst")" "$dst"
    done < <(targets)
    if [ -n "$SYSTEMD_DIR" ]; then
      if command -v systemctl >/dev/null 2>&1; then
        if systemctl --user is-active --quiet "$NAME.timer"; then
          echo "timer\tactive"
        else
          echo "timer\tinactive"
        fi
      else
        echo "timer\tUNKNOWN (systemctl 不可用)"
      fi
    fi
    if [ -e "$CRON_TARGET" ] && [ -e "$SYSTEMD_DIR/$NAME.timer" ]; then
      echo "dual-write\tcron+systemd"
    fi
    ;;
  check)
    rc=0
    if escape_disabled; then
      while IFS= read -r dst; do
        [ -e "$dst" ] && { echo "escape 已开但目标仍存在: $dst" >&2; rc=1; }
      done < <(targets)
      exit "$rc"
    fi
    while IFS= read -r dst; do
      case "$(target_state "$dst")" in
        match) ;;
        missing) echo "MISSING $dst" >&2; rc=1 ;;
        conflict) echo "CONFLICT $dst (drift)" >&2; rc=1 ;;
      esac
    done < <(targets)
    if [ -e "$CRON_TARGET" ] && [ -e "$SYSTEMD_DIR/$NAME.timer" ]; then
      echo "DUAL-SCHEDULER: $CRON_TARGET 与 $SYSTEMD_DIR/$NAME.timer 同时存在" >&2
      rc=1
    fi
    check_shape_agreement || rc=1
    if [ "$rc" = 0 ] && [ -n "$SYSTEMD_DIR" ] && want_activate; then
      if command -v systemctl >/dev/null 2>&1; then
        systemctl --user is-active --quiet "$NAME.timer" || { echo "timer 未激活" >&2; rc=1; }
      else
        echo "systemctl 不可用，无法验证 timer 激活" >&2
        rc=1
      fi
    fi
    [ "$rc" = 0 ] && echo "OK $NAME"
    exit "$rc"
    ;;
esac
