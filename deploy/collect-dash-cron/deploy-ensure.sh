#!/usr/bin/env bash
# Single deploy entrypoint for the collect-dash schedule.
#
# Prefer the systemd user timer (bridge-collect-dash.timer). Only when the user
# systemd manager is unavailable fall back to the checked-in cron file
# (/etc/cron.d/bridge-collect-dash). Installation/activation failures are fatal:
# this script never reports success when no scheduler was actually enabled.
#
# Migration order (no double run):
#   1. install/activate the new scheduler and prove freshness
#      (install.sh --check / scripts/verify-collect-cron-freshness.py);
#   2. only then remove the old scheduler. In the systemd path this wrapper
#      removes the managed cron file after the timer is proven active.
#   3. hand-installed crontab lines are never deleted automatically:
#      install.sh --adopt-crontab is the explicit, backed-up migration step.
#
# Usage:
#   bash deploy/collect-dash-cron/deploy-ensure.sh
#   bash deploy/collect-dash-cron/deploy-ensure.sh --check [--no-db-check]
#   bash deploy/collect-dash-cron/deploy-ensure.sh --status
#   bash deploy/collect-dash-cron/deploy-ensure.sh --disable
#   bash deploy/collect-dash-cron/deploy-ensure.sh --dry-run
#   bash deploy/collect-dash-cron/deploy-ensure.sh --systemd-dir DIR --cron-dir DIR \
#       --log FILE --sudo ''   # tests/staging
#
# The deploy-time escape switch BRIDGE_COLLECT_DASH_CRON_DISABLED is forwarded
# explicitly through sudo (sudo's env_reset would otherwise drop it). --check
# is read-only and never invokes sudo, so it inspects the invoking user's
# crontab/systemd state instead of root's.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)

SYSTEMD_DIR=${HOME}/.config/systemd/user
CRON_DIR=/etc/cron.d
LOG=/home/collin/.local/state/bridge/collect-dash.cron.log
SUDO=sudo
ENV_DISABLED=BRIDGE_COLLECT_DASH_CRON_DISABLED
ACTION=ensure
NO_ACTIVATE=0
KEEP_CRON=0
DB_CHECK=1
DRY_RUN=0
FORCE_CRON=0

while [ $# -gt 0 ]; do
  case "$1" in
    --check) ACTION=check ;;
    --status) ACTION=status ;;
    --disable|--uninstall) ACTION=disable ;;
    --systemd-dir) SYSTEMD_DIR=${2:?--systemd-dir 需要目录}; shift ;;
    --systemd-dir=*) SYSTEMD_DIR=${1#*=} ;;
    --cron-dir) CRON_DIR=${2:?--cron-dir 需要目录}; shift ;;
    --cron-dir=*) CRON_DIR=${1#*=} ;;
    --log) LOG=${2:?--log 需要文件}; shift ;;
    --log=*) LOG=${1#*=} ;;
    --sudo) SUDO=${2-}; shift ;;
    --sudo=*) SUDO=${1#*=} ;;
    --no-activate) NO_ACTIVATE=1 ;;
    --keep-cron) KEEP_CRON=1 ;;
    --no-db-check) DB_CHECK=0 ;;
    --dry-run) DRY_RUN=1 ;;
    --cron) FORCE_CRON=1 ;;
    -h|--help) sed -n '2,25p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "未知参数: $1" >&2; exit 2 ;;
  esac
  shift
done

systemd_available() {
  [ "$FORCE_CRON" = 0 ] || return 1
  command -v systemctl >/dev/null 2>&1 || return 1
  systemctl --user show-environment >/dev/null 2>&1
}

run_installer() {
  bash "$HERE/install.sh" "$@"
}

# sudo cannot invoke a shell function; run the installer script under it.
run_installer_privileged() {
  if [ -z "$SUDO" ]; then
    run_installer "$@"
  elif [ -n "${BRIDGE_COLLECT_DASH_CRON_DISABLED+x}" ]; then
    # sudo resets env by default; forward the escape explicitly so the
    # deploy-time switch still disables the cron fallback.
    $SUDO env "$ENV_DISABLED=$BRIDGE_COLLECT_DASH_CRON_DISABLED" bash "$HERE/install.sh" "$@"
  else
    $SUDO bash "$HERE/install.sh" "$@"
  fi
}

mode=systemd
if ! systemd_available; then mode=cron; fi

case "$ACTION" in
  ensure)
    if [ "$mode" = systemd ]; then
      echo "collect: systemd user timer 优先（$SYSTEMD_DIR）"
      args=(--ensure --systemd-dir "$SYSTEMD_DIR" --log "$LOG")
      [ "$NO_ACTIVATE" = 1 ] && args+=(--no-activate)
      [ "$DRY_RUN" = 1 ] && args+=(--dry-run)
      run_installer "${args[@]}"
      if [ "$NO_ACTIVATE" = 0 ] && [ "$DRY_RUN" = 0 ] && [ "$KEEP_CRON" = 0 ]; then
        # Timer is active (install.sh verified it): now remove the old managed
        # cron target so the same command never runs twice.
        run_installer_privileged --disable --cron-dir "$CRON_DIR" --log "$LOG"
      fi
    else
      echo "collect: systemd user manager 不可用，回退 cron（$CRON_DIR）"
      args=(--ensure --cron-dir "$CRON_DIR" --log "$LOG")
      [ "$DRY_RUN" = 1 ] && args+=(--dry-run)
      run_installer_privileged "${args[@]}"
    fi
    # Advisory only: never deletes hand-installed crontab lines.
    run_installer --status --cron-dir "$CRON_DIR" --crontab-check --log "$LOG" 2>/dev/null \
      | sed -n '/^== crontab ==/,/^== log ==/p' | sed '$d' || true
    ;;
  check)
    if [ "$mode" = systemd ]; then
      args=(--check --systemd-dir "$SYSTEMD_DIR" --cron-dir "$CRON_DIR" --log "$LOG")
      [ "$DB_CHECK" = 0 ] && args+=(--no-db-check)
      [ "$NO_ACTIVATE" = 1 ] && args+=(--no-activate)
      run_installer "${args[@]}"
    else
      args=(--check --cron-dir "$CRON_DIR" --log "$LOG")
      [ "$DB_CHECK" = 0 ] && args+=(--no-db-check)
      # Read-only: run as the invoking user so crontab/systemd checks see the
      # same user state as the installed schedule.
      run_installer "${args[@]}"
    fi
    ;;
  status)
    if [ -d "$SYSTEMD_DIR" ]; then
      run_installer --status --systemd-dir "$SYSTEMD_DIR" --cron-dir "$CRON_DIR" --log "$LOG" --crontab-check || true
    fi
    run_installer --status --cron-dir "$CRON_DIR" --log "$LOG" --crontab-check || true
    ;;
  disable)
    if [ -d "$SYSTEMD_DIR" ]; then
      run_installer --disable --systemd-dir "$SYSTEMD_DIR" || true
    fi
    run_installer_privileged --disable --cron-dir "$CRON_DIR" --log "$LOG"
    ;;
esac
