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

Incremental zstd archiving + restore + archive retention exit live in
`deploy/session-backups-archive.py` (see `docs/session-backups-archive.md`);
the governor can archive each snapshot before deleting it with
`--archive-root DIR` and expire archives with `--archive-gc`.

## Policy

- Default limits: max **3** snapshots (2026-12-22 metric correction from 6; delete-one-add-one keeps the newest 3), max age **24h**, max total **1 GiB**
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
- **Settled-session migration gate**: destructive `--apply` is fail-closed
  until a non-empty regular marker file exists at
  `<root>/SETTLED-SESSIONS-MIGRATED` (override with `--migration-gate PATH`
  or `BRIDGE_SESSION_BACKUPS_MIGRATION_GATE`). Missing, empty, non-regular
  or symlink markers block every deletion. Dry-run still writes nothing and
  reports `gate=blocked gate_reason=gate-missing` plus planned candidates
  (exit 0); `--apply` with a closed gate deletes nothing, emits the single
  summary line and exits **3**. Open the gate only after confirming settled
  sessions that still need history were migrated/archived elsewhere; the
  marker itself is a foreign file and never becomes a deletion candidate.
- Dry-run by default; `--apply` deletes only when the migration gate is
  open. Exactly one summary log line per run (includes
  `gate=open|blocked` and `gate_reason=...`).

## Deploy checklist (control plane, not run by this lane)

1. Put `deploy/session-backups-retention.py` on the control host (sync via
   normal deploy/merge process; do not deploy from lane branch directly).
2. Dry-run against the real root and inspect the single log line/candidate
   list (works with gate still closed; should show `gate=blocked` and only
   `would_delete`):
   `python3 deploy/session-backups-retention.py --root ~/.local/state/colab-lab/session-backups`
3. Open the settled-session migration gate only after verifying settled
   sessions needed for history are migrated/archived elsewhere; record a
   short note in the marker:
   `printf 'settled-sessions-migrated: 2026-12-18\n' > ~/.local/state/colab-lab/session-backups/SETTLED-SESSIONS-MIGRATED`
   A closed gate also makes `--apply` exit 3 with `deleted=0` (fail-closed,
   cron/systemd log will show why). Use `--migration-gate` only if the
   marker lives elsewhere.
4. If candidates match only own timestamp dirs and gate is open, enable one
   mechanism: cron file
   `deploy/cron/bridge-session-backups-retention.cron` (offsets `:07,:37`)
   or systemd timer
   `deploy/systemd/bridge-session-backups-retention.{service,timer}`.
   Retention is checked every 30 minutes (`:07,:37`); with the fixed count at 3
   each new snapshot pushes out exactly one old snapshot, so delete-one-add-one
   is exercised on the next cycle after the writer adds a backup.
5. Verify after 1-2 cycles: `ls -1dt ~/.local/state/colab-lab/session-backups/*/ | wc -l`
   is `<= 3` (2026-12-22 metric correction from 6) and newest + `latest` remain; tail log for one-line summaries
   with `gate=open`.
6. Optional writer-side follow-up in colab-lab (separate repo/lane):
   lower `COLAB_LAB_SESSION_BACKUP_KEEP` or call this tool directly from
   the writer after snapshot creation.
