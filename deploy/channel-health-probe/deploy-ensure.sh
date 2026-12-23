#!/usr/bin/env bash
# Single deploy entrypoint for the channel-health probe schedule.
#
# Prefer the systemd user timer (bridge-channel-health-probe.timer). Only when
# the user systemd manager is unavailable fall back to the checked-in cron file
# (/etc/cron.d/bridge-channel-health-probe). Installation/activation failures
# are fatal: this script never reports success when no scheduler was enabled.
#
# Migration order (no double run): install/activate the new scheduler and prove
# it (install.sh --check), then remove the old managed scheduler. Hand-installed
# crontab lines are never deleted automatically (owner keeper).
#
# Usage:
#   bash deploy/channel-health-probe/deploy-ensure.sh
#   bash deploy/channel-health-probe/deploy-ensure.sh --check
#   bash deploy/channel-health-probe/deploy-ensure.sh --status
#   bash deploy/channel-health-probe/deploy-ensure.sh --disable
#   bash deploy/channel-health-probe/deploy-ensure.sh --dry-run
#   bash deploy/channel-health-probe/deploy-ensure.sh --systemd-dir DIR \
#       --cron-dir DIR --log FILE --sudo ''   # tests/staging
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)

SYSTEMD_DIR=${HOME}/.config/systemd/user
CRON_DIR=/etc/cron.d
LOG=/home/collin/.local/state/bridge/channel-health-probe.log
SUDO=sudo
ACTION=ensure
NO_ACTIVATE=0
KEEP_CRON=0
FORCE_CRON=0
DRY_RUN=0

while [ $# -gt 0 ]; do
  case "$1" in
    --ensure) ACTION=ensure ;;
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
    --cron) FORCE_CRON=1 ;;
    --dry-run) DRY_RUN=1 ;;
    -h|--help) sed -n '2,22p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "未知参数: $1" >&2; exit 2 ;;
  esac
  shift
done

systemd_available() {
  [ "$FORCE_CRON" = 0 ] || return 1
  command -v systemctl >/dev/null 2>&1 || return 1
  systemctl --user show-environment >/dev/null 2>&1
}

run_installer() { bash "$HERE/install.sh" "$@"; }
run_installer_privileged() {
  if [ -z "$SUDO" ]; then run_installer "$@"; else $SUDO bash "$HERE/install.sh" "$@"; fi
}

mode=systemd
if ! systemd_available; then mode=cron; fi

case "$ACTION" in
  ensure)
    if [ "$mode" = systemd ]; then
      echo "channel-health: systemd user timer 优先（$SYSTEMD_DIR）"
      args=(--ensure --systemd-dir "$SYSTEMD_DIR" --log "$LOG")
      [ "$NO_ACTIVATE" = 1 ] && args+=(--no-activate)
      [ "$DRY_RUN" = 1 ] && args+=(--dry-run)
      run_installer "${args[@]}"
      if [ "$NO_ACTIVATE" = 0 ] && [ "$DRY_RUN" = 0 ] && [ "$KEEP_CRON" = 0 ]; then
        # Timer is active (installer verified it): now remove the old managed
        # cron target so the same probe never runs twice.
        run_installer_privileged --disable --cron-dir "$CRON_DIR" --log "$LOG"
      fi
    else
      echo "channel-health: systemd user manager 不可用，回退 cron（$CRON_DIR）"
      args=(--ensure --cron-dir "$CRON_DIR" --log "$LOG")
      [ "$DRY_RUN" = 1 ] && args+=(--dry-run)
      run_installer_privileged "${args[@]}"
    fi
    ;;
  check)
    if [ "$mode" = systemd ]; then
      args=(--check --systemd-dir "$SYSTEMD_DIR" --log "$LOG")
      [ "$NO_ACTIVATE" = 1 ] && args+=(--no-activate)
      run_installer "${args[@]}"
    else
      run_installer_privileged --check --cron-dir "$CRON_DIR" --log "$LOG"
    fi
    ;;
  status)
    run_installer --status --systemd-dir "$SYSTEMD_DIR" --cron-dir "$CRON_DIR" --log "$LOG" || true
    ;;
  disable)
    if [ -e "$SYSTEMD_DIR/bridge-channel-health-probe.timer" ]; then
      run_installer --disable --systemd-dir "$SYSTEMD_DIR" --log "$LOG"
    fi
    run_installer_privileged --disable --cron-dir "$CRON_DIR" --log "$LOG"
    ;;
esac
