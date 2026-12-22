#!/usr/bin/env bash
# Converge legacy destructive retention schedules to the single unified writer
# (deploy/disk-retention.py). Idempotent; called by both control-plane deploy
# scripts before installing the unified disk-retention schedule.
set -euo pipefail
SUDO=${SUDO-sudo}
CRON_DIR=${RETENTION_CRON_DIR:-/etc/cron.d}

# Old archive/backups/watermark/transcript timers would double-write/delete.
UNITS="bridge-session-archive-retention.timer bridge-session-backups-retention.timer bridge-disk-watermark-governor.timer bridge-transcript-retention.timer"
# Old cron.d writers (archive/backups/watermark/transcript archive+retention).
CRONS="$CRON_DIR/bridge-session-archive-retention $CRON_DIR/bridge-session-backups-retention $CRON_DIR/bridge-disk-watermark-governor $CRON_DIR/bridge-transcript-retention $CRON_DIR/bridge-transcript-archive"

for unit in $UNITS; do
  systemctl --user disable --now "$unit" 2>/dev/null || true
  $SUDO systemctl disable --now "$unit" 2>/dev/null || true
done

for f in $CRONS; do
  $SUDO rm -f "$f" 2>/dev/null || true
done

# Hand-installed user/root crontab lines invoking the old backups script.
for who in user root; do
  if [ "$who" = root ]; then
    list_cmd=("$SUDO" crontab -l)
    write_cmd=("$SUDO" crontab -)
  else
    list_cmd=(crontab -l)
    write_cmd=(crontab -)
  fi
  if "${list_cmd[@]}" 2>/dev/null | grep -v '^[[:space:]]*#' \
      | grep -E 'session-backups-retention\.py' >/dev/null; then
    "${list_cmd[@]}" 2>/dev/null \
      | sed '/session-backups-retention\.py/ s/^/# legacy-retired: /' \
      | "${write_cmd[@]}"
  fi
done

echo "legacy retention schedules retired; deploy/disk-retention.py is the sole destructive writer"
