# Disk retention enable gate acceptance (2026-12-23)

- Marker: `DISK-RETENTION-ENABLE-GATE-DONE`
- Branch: `fix/disk-retention-enable-gate-20261223`
- Base: `main@3bd5903`
- Isolated checkout: `/work/bridge-diskgate` (session temp: `mktemp -d` under `$TMPDIR`)
- Status: **settled, pending merge** (not complete until merged; production enable is not claimed)

## Scope / non-overlap

This lane only adds the pre-enable fail-first acceptance plus observation/rollback
criteria. It does **not** edit the retention orchestrator/policy owned by lane 8067
(`fix/retention-apply-prod-20261223@42a5ee7`). That branch's diff touches
`deploy/disk-retention.py`, `deploy/disk-retention-policy.json`,
`docs/disk-retention.md`, `deploy/retention-apply-prod.py` and session-git snapshot
code; this branch touches `internal/telemetry/rotation.go` (+ test) and
`scripts/acceptance/disk-retention-enable-gate-20261223/` only.

Production apply remains **UNKNOWN / not enabled** here. 8067's settlement is
“settled pending merge”; this report does not turn that into PASS.

## Gate0

| Condition | Observed | Result |
|---|---|---|
| Lease/sandbox host | `6e0505822068` (final run; earlier run `89d8a1af1ec2` after migration) | recorded; a 12-hex hostname alone is **not** proof of sandbox |
| `/work/bridge` is a git repo | `git rev-parse --is-inside-work-tree` = `true` | PASS |
| Remote via broker | `origin` host `code.stickland.top`; `url.*.insteadOf` rewrite for github.com present | PASS |
| Disk free | `df -Pk /` → 105 GiB available (Gate0 requires ≥20 GiB) | PASS |

Isolated clone created with a local no-hardlink clone and `origin` re-pointed to the
broker URL from `/work/bridge`; no anonymous direct github.com access, no credential
was printed or stored.

## Fail-first acceptance matrix

Driver: `bash scripts/acceptance/disk-retention-enable-gate-20261223/run.sh`
(disposable `$TMP` trees only; production roots are never written).

| Case | Real command (abridged) | Expected | Observed |
|---|---|---|---|
| apply gate, missing ack | `python3 deploy/disk-retention.py --config deploy/disk-retention-policy.json --root $D/root --index $D/index --lock $D/lock --state $D/state --heartbeat $D/hb --lane-inbox-root $D/inbox --bridge-db $D/db --disk-free-gib 8.0 --apply` | rc=2, `apply_gate=blocked`, `halted=true`, zero writes | PASS `rc=2 gate=blocked halted=true writes=0` |
| apply gate, wrong ack | same + `--apply-ack not-the-policy-ack` | rc=2, blocked, zero writes | PASS `rc=2 gate=blocked halted=true writes=0` |
| escape switch | `BRIDGE_DISK_RETENTION_DISABLED=1 ... --apply --apply-ack keeper-reviewed-dryrun` | rc=0, `event=escape`, `halted=true`, zero writes | PASS `rc=0 escape=on halted=true writes=0` |
| session-backups marker absent | `python3 deploy/session-backups-retention.py --root $D/root --max-count 2 --max-age-hours 24 --max-total-bytes 1048576 --apply` | rc=3, no deletion | PASS `rc=3 dirs=5 newest=kept` |
| session-backups marker empty | same, empty `SETTLED-SESSIONS-MIGRATED` | rc=3, no deletion | PASS `rc=3 dirs=5 newest=kept` |
| session-backups marker symlink | same, marker is a symlink | rc=3, no deletion | PASS `rc=3 dirs=5 newest=kept` |
| session-backups marker open | same but `--max-age-hours 8760` (count limit is the active limit) | rc=0, keep 2, newest+`latest` kept | PASS `rc=0 dirs=2 newest=kept` |
| telemetry rotation real call | `go run scripts/acceptance/disk-retention-enable-gate-20261223/testdata/telemetry_rotation_smoke.go` | all records preserved in order; corruption is an error | PASS `TELEMETRY_SMOKE_OK records=4 rotated=4 corruption=detected` |
| watermark alert true line | disk-retention dry-run at 8.0 GiB + `check_true_line.py` + `bridge snapshot` | event written; consumer critical from lane-inbox | PASS `retention_rc=0 alert_written=true true_line_rc=0 snapshot_rc=0 state=critical source=lane-inbox` |
| done-only event | one `done` event, no open writer | must not be critical | PASS `snapshot_rc=0 state=ok` |
| done must not mask another writer | governor blocked, retention blocked, governor done | stays critical | PASS `snapshot_rc=0 state=critical source=lane-inbox` |

Final line: `ACCEPT_RC=0`.

## Watermark alert “true line” criteria

A watermark alert counts only when **all** of the following hold for a lane-inbox
event file (status JSON, a directory name, or a symlink alone is not evidence):

1. Regular file (not symlink) directly under
   `~/.local/state/bridge/lane-inbox/disk-watermark-alerts/`.
2. Valid JSON object with `v=1`.
3. `lane_id=disk-watermark-alerts`, non-empty `external_id`, positive integer `seq`.
4. `kind=blocked` with `marker=DISK-WATERMARK-CRITICAL-ALERT` (or `kind=done` with
   `DISK-WATERMARK-RECOVERED` for recovery).
5. Parseable timezone-aware `ts` and non-empty `summary`.

Consumer truth is `bridge snapshot` → `disk_alert.state=critical`,
`disk_alert.source=lane-inbox`. A `done` closes only its own `external_id`; a newer
`done` must not hide another writer's still-open `blocked`.

Validator: `python3 scripts/acceptance/disk-retention-enable-gate-20261223/check_true_line.py --root <inbox> --lane disk-watermark-alerts --external-id disk-retention --marker DISK-WATERMARK-CRITICAL-ALERT --kind blocked`.

## Observation checklist (after enable)

| Surface | Watch | Fail / act when |
|---|---|---|
| Heartbeat | `~/.local/state/bridge/disk-retention-heartbeat.json`: age, `mode`, `tier`, `apply_gate`, `alert_written`, `reclaimed_bytes` | age >45 min or missing (never ran), `apply_gate` not passed on an apply run, or repeated `alert_written=false` at critical |
| Disk / watermark | `df -B1 /` every 15 min; policy `low=9.5 GiB`, `critical=8.5 GiB` | free keeps falling after two apply rounds, or critical persists >1 h |
| Schedule / gate | `deploy/disk-retention-cron/install.sh --status`; active line must carry `--apply-ack`; `--check --require-fresh` | active `--apply` without ack, duplicate cron/systemd writers, or check reports `unsafe` |
| session-backups | timestamp dir count ≤3, total ≤1 GiB, `latest` target exists, `SETTLED-SESSIONS-MIGRATED` non-empty regular file | newest or `latest` target disappears, count grows after delete-one-add-one, or gate is missing/empty/symlink |
| Telemetry rotation | contiguous `executor-telemetry.<n>.jsonl` indices, base file last, `ReadAllRecords` returns every record in order, corrupt segment returns error | index gap, record count drops, or consumer returns nil error with missing records |
| Telemetry wiring | `rg -n 'NewJSONLRotator\|ReadAllRecords' --glob '*.go'` | only tests/library found: rotation is **not wired in this repo** (see new issues) |
| Watermark alerts | true-line criteria above; `bridge snapshot` state/source; per-writer open set | status-file-only “alert”, malformed line, or one writer's done masks another |
| Dual-write | only `bridge-disk-retention` destructive writer; legacy archive/backups/watermark/transcript timers retired | two apply writers or a legacy `--apply` line reappears |

## Rollback checklist

1. **Stop writes immediately**: set `BRIDGE_DISK_RETENTION_DISABLED=1` (or pass
   `--disabled`) and confirm `event=escape`, `halted=true`, zero writes. Alternatively
   disable the schedule: `systemctl disable --now bridge-disk-retention.timer` or remove
   `/etc/cron.d/bridge-disk-retention`.
2. **Return to dry-run**: re-render with `deploy/disk-retention-cron/install.sh --dry-run`
   (no `--apply`), then `--check` and confirm the managed line has no active `--apply`.
3. **Prove quiescence**: heartbeat mtime stops advancing; no new lane-inbox events from
   `disk-retention`; session-backups count/bytes unchanged across two checks.
4. **Restore if needed**: use the newest protected session-backup, the archive index
   (`.jsonl.gz` + sha256) and the deploy DB/image rollback set; never delete the newest
   backup or `latest` during recovery.
5. **Re-enable only after**: rerunning `run.sh` with `ACCEPT_RC=0`, reviewing a fresh
   dry-run inventory, and recording the rollback evidence in the lane.

## Smoke section

| Module | Exact command | Result text (desensitized) |
|---|---|---|
| telemetry rotation (real call of exported writer+consumer) | `go run scripts/acceptance/disk-retention-enable-gate-20261223/testdata/telemetry_rotation_smoke.go` | `TELEMETRY_SMOKE_OK records=4 rotated=4 corruption=detected ...` `rc=0` |
| telemetry unit suite | `go test ./internal/telemetry -run 'TestJSONLRotation' -count=1` | `ok github.com/stickland1101/bridge/internal/telemetry 0.025s` `rc=0` |
| disk-retention CLI apply gate / escape | `bash scripts/acceptance/disk-retention-enable-gate-20261223/run.sh` | `apply-gate-missing-ack PASS rc=2 ... writes=0`; `escape-switch PASS rc=0 escape=on ... writes=0` |
| session-backups CLI gate | same driver | `session-backups-gate-absent PASS rc=3 dirs=5`; `...-gate-open PASS rc=0 dirs=2` |
| watermark alert + consumer | same driver (`bridge snapshot` built from `./cmd/bridge`) | `TRUE_LINE=ok ... count=1`; `watermark-true-line PASS ... state=critical source=lane-inbox`; `watermark-done-does-not-mask PASS` |

`go build ./cmd/bridge` alone is not counted as smoke; the snapshot consumer above is a
real invocation.

## Real production read-only queries (rc recorded)

Probed with `HOME=/tmp` in this sandbox, `STATE_DIR=${XDG_STATE_HOME:-$HOME/.local/state}/bridge`.
Absent state is **UNKNOWN**, not PASS; no production path was written.

| Query | Command | rc | Observed |
|---|---|---|---|
| disk | `df -B1 /` | 0 | 115658190848 total, ~113.0 GB available (3%) |
| heartbeat stat | `stat -c 'size=%s mtime=%Y path=%n' $STATE_DIR/disk-retention-heartbeat.json` | 1 | absent |
| heartbeat parse | `python3 -c '...json...' $STATE_DIR/disk-retention-heartbeat.json` | 1 | absent |
| systemd active | `systemctl is-active bridge-disk-retention.timer` | 1 | not active |
| systemd enabled | `systemctl is-enabled bridge-disk-retention.timer` | 4 | `not-found` |
| cron line | `crontab -l \| grep -c bridge-disk-retention` | 1 | count 0 |
| backups dry-run | `python3 deploy/session-backups-retention.py --root $BACKUP_ROOT --max-count 3 --max-age-hours 24 --max-total-bytes 1073741824` | 2 | root absent |
| snapshot | `bridge snapshot -state-dir $TMP/prod-snap-state -inbox $STATE_DIR/lane-inbox -disk-alert-status $STATE_DIR/disk-watermark-governor.json` | 0 | read-only snapshot produced; temp state only |

## Registration surfaces

- **Registry**: none. This lane does not change `deploy/disk-retention-policy.json`, the
  lifecycle registry, or any production enable registry; the acceptance driver is not a
  runtime entry.
- **Env**: none added. The driver reads existing `TMPDIR`, `HOME`, `XDG_STATE_HOME` and
  uses `BRIDGE_DISK_RETENTION_DISABLED` only to exercise the existing escape switch.
- **Dual-write surface**: none. No production writer is added; all fixture writes go to
  disposable temp roots.
- **Conflict surface**: none with 8067. Files touched are `internal/telemetry/rotation.go`,
  `internal/telemetry/rotation_test.go`, and the new acceptance directory.
- **Schema**: none. Telemetry JSONL shape is unchanged; only corrupt/unreadable segment
  handling changes from silent skip to an error.

## New issues

1. **FIXED in this branch**: `telemetry.ReadAllRecords` silently skipped a corrupt or
   unreadable retained segment (`continue`), returning a partial record set with a nil
   error. Evidence: fail-first harness corrupted `executor-telemetry.1.jsonl` and the old
   path returned no error. Impact: record loss without any signal. Fix: return
   `read telemetry segment <path>: <err>` (partial records plus error); unit test added.
2. **OPEN / UNKNOWN**: no production caller of `NewJSONLRotator` or `ReadAllRecords`
   exists in this repo (`rg` finds only `internal/telemetry/rotation.go` and tests).
   Impact: executor telemetry JSONL rotation may not actually be wired, so the file can
   grow unbounded. Suggest the owner wire the writer or confirm an external component;
   the enable gate should not treat the library's existence as rotation being active.
3. **Sandbox limitation, not a bug**: production heartbeat/systemd/cron/backup state is
   absent here, so production enable status stays UNKNOWN. Do not read the rc=0 snapshot
   probe as a production alert PASS.

`DISK-RETENTION-ENABLE-GATE-DONE`
