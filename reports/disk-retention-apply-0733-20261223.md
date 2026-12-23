# Disk retention production enable gate: rollback slice (0733)

- Lane/branch: `fix/disk-retention-apply-0733-20261223`
- Marker: `DISK-RETENTION-APPLY-0733-DONE`
- Repo: `bridge`
- Isolation checkout: `/work/bridge-disk0733`
- Session tmp: `/tmp/disk0733.QriwFI` (smoke fixtures used separate `mktemp -d` dirs and removed them)
- Baseline: `origin/main @ 493e7246`, then merged `origin/fix/retention-apply-prod-20261223 @ 42a5ee71` (8067; clean merge, merge head `723b69a8`)
- Implementation head: `8cbdaa8b`
- Settlement: **SETTLED-PENDING-MERGE**; production enable remains **UNKNOWN** (not claimed)

## 0. Gate0

| Condition | Observed | Result |
|---|---|---|
| Lease host | Broker lease env was supplied (`BRIDGE_CRED_LEASE` present, token never printed). Hostname `e15f6b24aef5`; a 12-hex hostname alone is not treated as sandbox proof. Work ran in the unique isolated clone, not shared `/work/bridge`. | recorded |
| `/work/bridge` is a git repo | `git rev-parse --show-toplevel` -> `/work/bridge`; `main @ 493e7246` | PASS |
| Remote routed via broker | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; `url.https://code.stickland.top/...insteadOf https://github.com/` and `git@github.com:` present | PASS |
| Disk free | `df -h /work` -> overlay 108G total, 2.0G used, **106G avail, 2%** (>=20G) | PASS |

The 8162 disk-emergency branch report (`origin/fix/disk-emergency-41g-20261223:reports/disk-emergency-41g-20261223.md`) carries `DISK-EMERGENCY-41G-DONE` and records the same ~108G/106G-avail executor disk. The earlier `5.5G/86%` observation is not the current state. Production control-plane disk remains UNKNOWN/unobservable here and is not turned into PASS.

Clone used the broker URL above (no anonymous `github.com` access); credential values were never written to the repo or this report.

## 1. Scope and change

Exactly one slice of the retention production enable gate: the **rollback** leg. No retention policy/orchestrator rewrite, no production data deletion, no production configuration change; only the fix branch is pushed.

1. `deploy/retention-apply-prod.py`
   - New `--rollback` (and `--rollback-to-dry-run`, `--no-systemctl`) on top of the 8067 apply/enable wrapper.
   - Refuses `--rollback` combined with `--apply`, `--install-schedule`, `--converge` or `--image-inventory`: rc=2, zero writes, no evidence file.
   - Stops the managed schedule through `install.sh --disable` (cron target or systemd owner units).
   - When systemd units were present, also runs `systemctl --user disable --now bridge-disk-retention.timer` and `daemon-reload`; any nonzero systemctl step is loud, not claimed as success.
   - Verifies: no non-comment active `--apply` line remains, the apply flock is not held, and the heartbeat identity (mtime/size) did not change. It returns **rc=3** when the schedule was stopped but quiescence could not be proven.
   - Writes 0600 atomic evidence (`retention-rollback-evidence/v1`) with disable/systemctl rcs, active apply lines, lock state, heartbeat before/after, and `quiescent`. It never starts `disk-retention.py`/`image-retention.py`, never writes retained data, and reports `writes=0/reclaimed_bytes=0`.
   - `--rollback-to-dry-run` reinstalls only the safe preview line (no `--apply`) after stopping the writer.
   - It deliberately leaves the `disk-watermark-alerts` lane alone: rollback must not write a false `done`/recovery event while the disk condition is still open.
2. `deploy/test_retention_apply_prod.py`: 7 rollback tests (cron stop + idempotence + alert preservation, dry-run restore, conflict refusal, held-lock non-quiescence, installer failure, systemd success, systemd disable failure).
3. `docs/disk-retention.md`: documents the rollback command, rc=3 meaning, dry-run restore, systemd handling and alert-preservation rule.

## 2. Fail-first evidence

Base archive was the pre-change `HEAD` (`723b69a8`, i.e. 8067 merged onto main) with only the final test module copied in:

```console
$ git archive HEAD | tar -x -C /tmp/disk0733-red-base
$ cp deploy/test_retention_apply_prod.py /tmp/disk0733-red-base/deploy/
$ cd /tmp/disk0733-red-base && python3 deploy/test_retention_apply_prod.py -v -k rollback
...
Ran 7 tests in 1.662s
FAILED (failures=5, errors=2)
```

All 7 were non-green for the intended reasons: `unrecognized arguments: --rollback` / `--rollback --rollback-to-dry-run`, no rollback summary, and no evidence JSON. After implementation the same selection is:

```console
$ python3 deploy/test_retention_apply_prod.py -v -k rollback
Ran 7 tests in 1.945s
OK
```

## 3. Acceptance tests (isolated clone; no production paths)

| Command | Result text | rc |
|---|---|---|
| `python3 deploy/test_retention_apply_prod.py` | `Ran 15 tests in 10.006s` / `OK` | 0 |
| `python3 deploy/test_disk_retention_cron_install.py` | `Ran 12 tests in 2.914s` / `OK` | 0 |
| `python3 deploy/test_disk_retention.py` | `Ran 19 tests in 144.553s` / `OK` | 0 |
| `python3 deploy/test_disk_retention_wiring.py` | `Ran 4 tests in 1.850s` / `OK` | 0 |
| `python3 deploy/test_disk_retention_apply_gate.py` | `Ran 5 tests in 0.381s` / `OK` | 0 |
| `python3 -m py_compile deploy/retention-apply-prod.py deploy/test_retention_apply_prod.py` | no output | 0 |

## 4. Smoke section (real CLI, disposable target)

Module: `deploy/retention-apply-prod.py` rollback + `deploy/disk-retention-cron/install.sh`, in a disposable `$D=$(mktemp -d /tmp/disk0733-smoke2.XXXXXX)` (removed afterwards). A real apply cron line was installed, an open watermark alert file was placed in `$D/lane-inbox/disk-watermark-alerts/`, then rollback was invoked for real.

Exact commands (abridged only by `$D`):

```console
$ bash deploy/disk-retention-cron/install.sh --enable --apply --apply-ack keeper-reviewed-dryrun --cron-file $D/cron --log $D/disk.log --no-smoke
$ python3 deploy/retention-apply-prod.py --rollback --cron-file $D/cron --log $D/disk.log --heartbeat $D/hb.json --lock $D/lock --state $D/state.json --evidence $D/evidence.json
```

Raw result lines:

```text
{"active_apply_lines": 0, "event": "summary", "evidence": "$D/evidence.json", "halted": false, "mode": "rollback", "quiescent": true, "reclaimed_bytes": 0, "rollback": "ok", "target": "$D/cron", "target_kind": "cron", "wrapper": "retention-apply-prod", "writes": 0}
ROLLBACK_RC=0
CRON_REMOVED_RC=0
ALERT_PRESERVED_RC=0
EVIDENCE status=ok rc=0 active=[] quiescent=True lock_held=False
ROLLBACK_DRYRUN_RC=0
CHECK_DRYRUN_RC=0
```

The last two lines are a second real cycle: apply line installed, `--rollback --rollback-to-dry-run` run, then `install.sh --check` (dry-run mode) rc=0. No production path was read or written.

## 5. Registration surfaces

- **Registry**: no new row. This extends the existing `disk-retention-dryrun-owner` / `disk-retention-disabled` operator surfaces; `docs/disk-retention.md` is updated. Production rollback-drill evidence stays UNKNOWN (no control-plane access here), not marked PASS.
- **Env**: no new environment variable. New CLI flags only (`--rollback`, `--rollback-to-dry-run`, `--no-systemctl`); existing escape/ack envs are unchanged.
- **Dual-write surface**: no new writer. Rollback stops/removes the managed writer; it does not write the watermark lane or a recovery event. `--rollback-to-dry-run` reuses the same installer. `disk-retention.py` remains the sole destructive retention writer.
- **Conflict surface**: merged 8067 cleanly. Touched `deploy/retention-apply-prod.py`, its test module and `docs/disk-retention.md`; no overlap with `deploy/disk-retention.py`/policy. `install.sh` was not modified in this slice. Possible textual overlap with pending enable-r2 documentation only.
- **Schema**: new evidence schema `retention-rollback-evidence/v1` (operator evidence only). No change to the retention policy schema, `bridge-disk-retention-heartbeat/v1`, or watermark alert v1 event schema.

## 6. New issues

None new in this slice. Existing gap remains: production control-plane cron/systemd/heartbeat state is not visible from this executor, so the rollback was exercised only against disposable targets. A keeper should run the same command on the control plane with the real target and review the 0600 evidence before relying on it for a production rollback.

## 7. Settlement

- Pushed only `fix/disk-retention-apply-0733-20261223`; no main/beta push and no branch deletion.
- Production changes: none. All fixtures were disposable `/tmp` trees.
- Status: **已结算待合（SETTLED-PENDING-MERGE）**; completion requires merge.

DISK-RETENTION-APPLY-0733-DONE
