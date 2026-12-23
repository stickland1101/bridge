# Disk retention verify + smoke registration (0833)

- Lane/branch: `fix/disk-retention-verify-0833-20261223`
- Marker: `DISK-RETENTION-VERIFY-0833-DONE`
- Repo: `bridge`
- Isolation checkout: `/work/bridge-diskret0833` (unique suffix; not the shared `/work/bridge` checkout)
- Session tmp: `/tmp/diskret0833`; smoke fixtures use separate `mktemp -d` trees and are removed by trap
- Baseline: `origin/fix/disk-retention-apply-0733-20261223 @ 7ecac4e0` (contains `origin/main @ 493e7246` plus merged beta history)
- Implementation: `8a5cfec9` (smoke driver) + this settlement report
- Settlement: **SETTLED-PENDING-MERGE**; production apply/disk state remains **UNKNOWN** (not claimed)

## 0. Gate0

| Condition | Observed | Result |
|---|---|---|
| Lease host | `BRIDGE_CRED_LEASE` present in env (value never printed). Hostname `ca56b1c46ba0`; a 12-hex hostname alone is not treated as sandbox proof - work ran in the unique isolated clone. | recorded |
| `/work/bridge` is a git repo | `git -C /work/bridge rev-parse --show-toplevel` -> `/work/bridge`; `HEAD` -> `493e724` | PASS |
| Remote routed via broker | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; `url.https://code.stickland.top/...insteadOf https://github.com/` and `git@github.com:` present | PASS |
| Disk free | `df -h /work` -> `overlay 108G total, 3.7G used, 105G avail, 4%` (>=20G) | PASS |

The task brief's `5.7G/86%` is not the current executor observation; the production
control-plane disk is not observable from here and stays UNKNOWN, not PASS.

## 1. Branch head check (unique commits > 0 / marker)

| Check | Evidence |
|---|---|
| Remote head | `git ls-remote origin refs/heads/fix/disk-retention-apply-0733-20261223` -> `7ecac4e04fa30ea2a4cdab70e79b763b8d621524` (matches the fetched ref and the 0733 settlement) |
| Unique commits | `git rev-list --count origin/prev-apply ^origin/main` -> `2725` (>0; the branch carries merged beta history, merge-base `493e7246`) |
| Marker | `DISK-RETENTION-APPLY-0733-DONE` present at `reports/disk-retention-apply-0733-20261223.md` lines 4 and 116 |
| Base of this fix | `git merge-base --is-ancestor origin/prev-apply HEAD` -> yes; this branch only adds commits on top |

## 2. Scope and gap closed

The 0733 lane was settled at grade C with the smoke-registration tail missing: its
smoke exercised the rollback wrapper/installer, but not the core
`deploy/disk-retention.py` tier criteria. This lane:

1. re-verified the 0733 branch head, marker and remote head;
2. really ran the retention module (dry-run at normal/low/critical, blocked apply
   gate, acknowledged apply, escape switch, measured statvfs) against a
   disposable tree;
3. registered the reproducible smoke driver as
   `scripts/acceptance/disk-retention-verify-0833/smoke.sh`.

No policy, production configuration or production data was changed. Only the fix
branch is pushed.

## 3. Acceptance tests (isolated clone; disposable state only)

| Command | Result text | rc |
|---|---|---|
| `python3 deploy/test_disk_retention.py` | `Ran 19 tests in 65.124s` / `OK` | 0 |
| `python3 deploy/test_retention_apply_prod.py` | `Ran 15 tests in 14.964s` / `OK` | 0 |
| `python3 deploy/test_disk_retention_apply_gate.py` | `Ran 5 tests in 1.311s` / `OK` | 0 |
| `python3 deploy/test_disk_retention_wiring.py` | `Ran 4 tests in 3.383s` / `OK` | 0 |
| `python3 deploy/test_disk_retention_cron_install.py` | `Ran 12 tests in 13.124s` / `OK` | 0 |

## 4. Smoke section (real CLI, disposable target)

- Module: `deploy/disk-retention.py` (real CLI; repo policy read-only input).
- Driver: `scripts/acceptance/disk-retention-verify-0833/smoke.sh`.
- Exact command: `bash scripts/acceptance/disk-retention-verify-0833/smoke.sh`
- Fixture: one `mktemp -d` tree containing a settled old transcript, five old
  session-backups plus migration gate, and a settled done lane directory.
  `--root` points every class root inside the fixture; `--index/--lock/--state/
  --shadow-records` are also inside it; `--no-alert`; no production path is read
  or written.

Raw result lines (fixture paths only; no credentials):

```text
DRYRUN normal RC=0 tier=normal mode=dry-run actions_log=tier=normal archive=True trim_backups=False reclaim_session_git=False delete_expired_archives=False lane_inbox_cleanup=False bridge_db_maintenance=False escape=off
DRYRUN low RC=0 tier=low mode=dry-run actions_log=tier=low archive=True trim_backups=True reclaim_session_git=True delete_expired_archives=False lane_inbox_cleanup=True bridge_db_maintenance=True escape=off
DRYRUN critical RC=0 tier=critical mode=dry-run actions_log=tier=critical archive=True trim_backups=True reclaim_session_git=True delete_expired_archives=True lane_inbox_cleanup=True bridge_db_maintenance=True escape=off
PLANNED critical lane_inbox=1 session_backups=4 shadow_would_delete=6 reclaimed_bytes=17304
APPLY_GATE_BLOCKED RC=2 apply_gate=blocked reason=missing-ack mode=dry-run halted=True
APPLY RC=0 mode=apply apply_gate=passed actions=6 skipped=1 reclaimed_bytes=17304 backups_left=1
ESCAPE RC=0 escape=on halted=True mode=dry-run reclaimed_bytes=0
REAL_DF RC=0 tier=normal free_source=statvfs:/tmp/.pi/agent/sessions/tmp/diskret0833-smoke.MJm8c1 free_bytes=111680057344 mode=dry-run
SMOKE_RESULT=PASS
```

Driver rc: **0**. Asserted results: each dry-run is zero-write on data files; the
blocked apply writes no lock/state/heartbeat; the acknowledged apply archives the
transcript, removes the planned 4 backups (5-4=1 left), deletes the settled lane
directory and writes state/index; escape is halted with `reclaimed_bytes=0`.

## 5. Registration surfaces

- **Registry**: none added. Reason: no new operator surface or lifecycle row; the
  existing `disk-retention-dryrun-owner` and `disk-retention-disabled` registry
  entries already cover the module and its escape switch. This lane adds only a
  smoke driver and a report.
- **Env**: none added. Reason: the smoke reuses existing
  `BRIDGE_DISK_RETENTION_DISABLED` and the existing `--apply-ack` policy gate; no
  new environment variable or default.
- **Dual-write surface**: none added. Reason: `deploy/disk-retention.py` remains
  the sole destructive writer; the smoke runs with `--no-alert` on a disposable
  tree, so it does not write the watermark lane or a recovery event.
- **Conflict surface**: none. Reason: based on `7ecac4e0`; adds only
  `scripts/acceptance/disk-retention-verify-0833/smoke.sh` and this report, with
  no overlap with `deploy/` policy, cron/systemd or docs.
- **Schema**: none changed. Reason: reuses the existing
  `bridge-disk-retention/v1` summary and policy schema; no new evidence schema.

## 6. New issues

None new in this lane. Carry-over (not new): production control-plane
cron/systemd/heartbeat/disk state is not visible from this executor, so
production retention apply remains UNKNOWN and needs keeper on-site
verification. No `lane_notify` blocked/milestone was emitted because no new
issue was found.

## 7. Settlement

- Pushed only `fix/disk-retention-verify-0833-20261223`; checkpoint
  `8a5cfec9` was self-checked with `git ls-remote` (remote head matched local).
  The settlement head is the branch head after this report commit.
- No push to main/beta and no branch deletion.
- Production changes: none. All fixtures were disposable `mktemp` trees.
- Status: **已结算待合 (SETTLED-PENDING-MERGE)**; completion requires merge.

DISK-RETENTION-VERIFY-0833-DONE
