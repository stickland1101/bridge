# Session-backups retention

## Writer location (not in bridge repo)

The control-plane snapshot writer is outside this repository:

- `colab-lab/harness/session_backup_cron.sh:29-30` (`ROOT`, default
  `~/.local/state/colab-lab/session-backups`, and `KEEP`, default 24)
- `colab-lab/harness/session_backup_cron.sh:39-40` creates
  `<root>/YYYYMMDD-HHMMSS/`
- `colab-lab/harness/session_backup_cron.sh:119-122` prunes by count only
  (no age/total-byte cap)

`bridge` therefore ships an independent governor in
`deploy/session-backups-retention.py`; it does not modify colab-lab.

## Policy

- Default limits: max **6** snapshots, max age **24h**, max total **1 GiB**
  (`BRIDGE_SESSION_BACKUPS_MAX_COUNT`,
  `BRIDGE_SESSION_BACKUPS_MAX_AGE_HOURS`,
  `BRIDGE_SESSION_BACKUPS_MAX_TOTAL_BYTES`; CLI overrides env).
- Only real directories directly under `--root` named `YYYYMMDD-HHMMSS`
  are candidates. Foreign names, regular files, `latest`, timestamp-named
  symlinks and symlink targets are untouched/never followed.
- The newest snapshot (and `latest` target) is never deleted, even when
  over age/size limits.
- Every deletion re-validates realpath inside the backup root, directory
  type, non-symlink and same inode before `shutil.rmtree`.
- Dry-run by default; `--apply` deletes. Exactly one summary log line per
  run.

## Deploy checklist (control plane, not run by this lane)

1. Put `deploy/session-backups-retention.py` on the control host (sync via
   normal deploy/merge process; do not deploy from lane branch directly).
2. Dry-run against the real root and inspect the single log line/candidate
   list:
   `python3 deploy/session-backups-retention.py --root ~/.local/state/colab-lab/session-backups`
3. If candidates match only own timestamp dirs, enable one mechanism:
   cron file `deploy/cron/bridge-session-backups-retention.cron` (offsets
   `:07,:37`) or systemd timer
   `deploy/systemd/bridge-session-backups-retention.{service,timer}`.
4. Verify after 1-2 cycles: `ls -1dt ~/.local/state/colab-lab/session-backups/*/ | wc -l`
   is `<= 6` and newest + `latest` remain; tail log for one-line summaries.
5. Optional writer-side follow-up in colab-lab (separate repo/lane):
   lower `COLAB_LAB_SESSION_BACKUP_KEEP` or call this tool directly from
   the writer after snapshot creation.
