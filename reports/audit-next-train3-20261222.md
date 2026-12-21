# Independent audit: next-train3 payloads (7734 / 7725 / 7736)

- Auditor lane: `fix/audit-next-train3-7734-7725-7736-20261222`
- Marker: `AUDIT-NEXT-TRAIN3-DONE`
- Repo: `bridge` (only this audit branch is pushed; `main`/`beta` untouched)
- Payload baselines: 7734 = `9d76a0f` (its parent lane), 7725 = `beta 176a35c`, 7736 = `main 2fc3e39`
- Auditor is independent of the three payload authors. Read-only deep check; settlement prose was not trusted.

## Gate0 (positive checks before any write)

```text
$ hostname
cb7081a1a437
$ ls -ld /work
drwxr-xr-x 13 root root 4096 Dec 21 22:33 /work
$ git -C /work/bridge rev-parse --is-inside-work-tree
true
$ git -C /work/bridge remote -v
origin  https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git (fetch)
origin  https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git (push)
$ git -C /work/bridge config --get-regexp 'url\..*\.insteadof'
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
$ df -h /work | tail -1
overlay  108G  1.8G  106G   2% /
```

Host is not the control plane `hcss-ecs-47d5`; `/work` exists and `/work/bridge` is a real
git checkout; origin is rewritten to the `code.stickland.top` broker; disk is ample.
The 12-hex hostname is only a hint, not sandbox proof. **GATE0-OK.** No credential value
was read, copied or written into this report.

## Payload head check (`ls-remote`, independent)

```text
70ed882753f881b798e2f06961becde01a316a22  refs/heads/fix/disk-alert-recovery-20261222
83607f943533c54d0c86635a13fe4647b465aa02  refs/heads/fix/pool-watermark-stale-20261222
114a04bbb0ca7a5bc84042dcba2f9005e6d9cc19  refs/heads/fix/unicom-canary-next-20261222
```

All three heads match the task shas. `unique2` for 7734 is reproduced against its own
parent baseline `9d76a0f` (2 commits); against `beta` it is 8 because the parent lane is
included. 7725 is 6 commits over `beta`; 7736 is 1 commit over `main`.

## Verdicts

| Lane | Payload | Verdict | One-line reason |
|---|---|---|---|
| 7734 | disk-alert-recovery | **退回 (REJECT)** | Status-file `done` can still close another writer's open critical; the multi-writer bug the lane claims to fix is reintroduced by reconciliation. |
| 7725 | pool-watermark-stale | **B-** | Core fix is real and smoke passes; hold is measured from open not recovery, inbox-write failure still reports OK, env knobs undocumented, production `install.sh --check` UNKNOWN. |
| 7736 | unicom-canary-next | **B-** | Convergent ensure logic and 47-check fixture pass; real nginx/reload UNKNOWN, test not wired, declared marker absent from report body. |

No lane is PASS: all three have at least one UNKNOWN or confirmed gap, and UNKNOWN is not PASS.

---

## 7734 - disk-alert-recovery - 退回

### Verified positives

- Head matches `ls-remote`; 2 unique commits over `9d76a0f` (`8a4d2e4`, `70ed882`).
- `go test -count=1 ./internal/diskalert ./internal/keepersnap ./internal/laneinbox ./internal/dash` -> rc=0.
- `python3 deploy/test_disk_watermark_governor.py`, `test_disk_retention.py`,
  `test_disk_retention_wiring.py`, `test_disk_retention_cron_install.py` -> all rc=0.
- Real governor smoke in `/tmp/audit-disk-smoke.aqq9pd`: critical write -> snapshot
  `critical/lane-inbox`; recovery -> `ok/lane-inbox` with `DISK-WATERMARK-RECOVERED`;
  unwritable lane -> `critical/status-file-fallback`; recovery fallback -> `ok/status-file-recovery`.
  All assertion rc=0.
- Real retention entrypoint in `/tmp/audit-retention.rWtIe1` (dry-run, injected free GiB):
  low disk wrote `1-blocked-...json`, normal disk wrote `2-done-...json`; both rc=0.

### Defect (blocking): status `done` overrides a different writer's open lane alert

Code path: `internal/diskalert/diskalert.go:208-212` applies a newer status-file `done`
whenever `out.State == critical`, without knowing which writer the open lane alert
belongs to. `laneVerdict` (`internal/diskalert/diskalert.go:222-265`) correctly keeps a
per-writer view, but that information is discarded before reconciliation.

Independent probe (detached worktree `/tmp/probe-7734`, file
`internal/diskalert/zz_audit_probe_test.go`):

```text
lane: 1-blocked governor, 2-blocked disk-retention, 3-done governor
status: alert_event_kind=done, alert_event_at newer than the retention blocked
result: state=ok source=status-file-recovery reconciled=true
want:   state=critical (disk-retention is still open)
PROBE_RC=1
```

This is exactly the cross-writer masking named as root cause #3 in the lane report: the
lane side is fixed, the status-file side reopens it. Because the governor's last `done`
persists in its status file, an older still-open retention `blocked` can stay masked on
every later snapshot until retention writes a newer event.

**Named fix path:** in `ReadConfig`'s `done` branch, do not apply status `done` while any
lane writer remains open; or carry the writer id (`external_id`) in the status evidence and
only close the matching writer. Add a regression test:
`multi-writer lane blocked(retention) + newer governor status done -> critical`.
If the status `done` is a recovery fallback and another writer is open, it must not clear
that other writer either.

---

## 7725 - pool-watermark-stale - B-

### Verified positives

- Head matches `ls-remote`; 6 unique commits over `beta 176a35c`.
- Red-first independently reproduced at `ecb23701` in `/tmp/probe-7725-red`:
  `go test ./internal/bridgedb -run TestSupplyStaleGapOpensAlert -count=1` ->
  `stale gap did not open watermark_stale alert: []`, rc=1.
- At head: `go test ./internal/bridgedb ./internal/dashcollect ./internal/supplyread ./internal/keepersnap -count=1` -> rc=0.
- Real CLI smoke `bash scripts/acceptance/pool-watermark-stale-20261222/smoke.sh` -> `SMOKE_RC=0`:
  cold start samples colab/kaggle/resident, backdated copy reads stale/UNKNOWN with counts
  omitted, `db supply -max-age 5m` rc=1, resumed collect opens `watermark_stale:supply`.
- `bash -n deploy/collect-dash-cron/install.sh` rc=0; `--help` rc=0.
- No new table/schema: no `schema.go`/migration change; `watermark_stale` reuses
  `supply_alerts` (partial unique open dedupe index) and has a reader in keeper snapshot.

### Findings (non-blocking, B-)

1. **Hold is measured from alert open, not recovery.** `internal/bridgedb/supply_watermark.go:839`
   uses `nowMS-openedAtMS < StaleHoldMS`, while the lane report says the alert is held for
   `StaleHoldMS` after recovery. Probe `/tmp/probe-7725-hold` (repeated >15m samples keep the
   alert open past the hold, then the first healthy sample closes immediately):
   `BUG: alert closed immediately on recovery; hold is measured from open, not recovery`.
   Fix: anchor the hold on `last_seen_at_ms`/a recovery timestamp (or reset the hold anchor
   when the gap clears) and add a long-stale-then-recovery test.
2. **Inbox write failure still reports OK.** `internal/dashcollect/collect.go:406-408`
   appends `supply-inbox:` to `Skipped` but leaves `res.OK=true`; only the DB `SupplyError`
   sets it false. The DB is authoritative, but a lost wake/alert edge should at least be
   visible to the caller. Fix: set `res.OK=false` (or return an error) on inbox failure, or
   document why it is intentionally best-effort.
3. **Escape-hatch knobs are undocumented outside code/report.** `BRIDGE_SUPPLY_WATCH_DISABLED`
   and `BRIDGE_SUPPLY_STALE_HOLD_MS` appear only in code/tests. Add them to the supply docs.
4. **Production deployment check is UNKNOWN.** `install.sh --check` needs real docker and the
   dash container; docker is absent here. The installer wiring exists (`Makefile:59`,
   `deploy/docker/run-control-compose.sh:137`) but was not executed. UNKNOWN, not PASS.

---

## 7736 - unicom-canary-next - B-

### Verified positives

- Head matches `ls-remote`; 1 unique commit over `main 2fc3e39`.
- `bash test/codeg_ui_nginx_patch_test.sh` -> rc=0, `通过 47 / 失败 0`. This is a real
  subprocess fixture: actual apply script + python parsing/atomic writes + stub
  nginx/systemctl; covers cold start, no-op, partial, stale, duplicate, check, dry-run,
  `nginx -t` rollback, revert, symlink/owner/mode, bad arg, zero targets.
- `bash -n deploy/apply-codeg-ui-nginx-patch.sh` rc=0; `bash -n test/codeg_ui_nginx_patch_test.sh` rc=0.
- The diff genuinely fixes the old behavior: old code skipped on any marker
  (`if any(mark in l for l in lines): 补丁已存在，跳过`), new code recomputes the desired
  canonical state and only writes/reloads on change.

### Findings (non-blocking, B-)

1. **Real nginx parse/reload is UNKNOWN.** `nginx` is not installed here, so the smoke uses
   stubs. The script's real target (`/etc/nginx/sites-enabled/code.stickland.top`) and real
   `nginx -t`/reload were not exercised. Do not read this as PASS.
2. **The new fixture is not wired into Makefile/CI.** Only the report and the test itself
   reference `test/codeg_ui_nginx_patch_test.sh`. Add a Makefile target or CI step so the
   convergence test runs.
3. **Declared marker is absent from the report body.** The report header declares
   `UNICOM-CANARY-NEXT-DONE`, but the file ends with PLAN debts and no marker line
   (`reports/unicom-canary-next-20261222.md:4`, end of file). Either append the marker or
   state that it exists only in the lane done event.

---

## Cross-cutting checks

- **Shadow / dual-write exits:** 7734 has a real dual channel (lane-inbox + status-file
  fallback) and a dual-writer lane; the status fallback has explicit `alert_fallback` /
  `alert_recovery_fallback` fields and docs, but its reconciliation has the blocking defect
  above. 7725 retains the known dual caller (cron + dash loop) and registers it as debt;
  the escape hatch exists. 7736 introduces no shadow/dual write.
- **Single source of truth:** no new table or schema version in any payload. 7734's lane is
  documented as the source of truth, but status-file `done` currently overrides it across
  writers. 7725's new rule has writer (`bridgedb`) and reader (keeper/inbox). 7736 reuses
  the checked-in nginx snippet.
- **Full-process sections:** all three reports contain a resources/missing/PLAN section.
  7736's report has it under "Full process"; 7734 section 6; 7725 section 8.

## New issues / PLAN debts (for keeper sync)

1. **7734 P1:** status-file `done` must not clear another writer's open alert; add writer
   correlation and a regression test (fix path above).
2. **7725 P2/low:** stale hold measured from open instead of recovery; anchor on recovery.
3. **7725 low:** supply-inbox write failure leaves `OK=true`; decide and encode the contract.
4. **7725 low:** document `BRIDGE_SUPPLY_WATCH_DISABLED` / `BRIDGE_SUPPLY_STALE_HOLD_MS`.
5. **7736 low:** wire the nginx fixture into Makefile/CI; append the declared marker.
6. **7725 UNKNOWN:** production `install.sh --check` (docker/dash container) not runnable here.
7. **7736 UNKNOWN:** real nginx `-t`/reload and live codeg site not reachable here.

## Resources touched / missing behavior

- Git: `/work/bridge` metadata + fetched payload objects; isolated worktrees under
  `/work/audit/{report,7734,7725,7736}` and `/tmp/probe-*`. Only
  `fix/audit-next-train3-7734-7725-7736-20261222` is pushed. No merge to `main`/`beta`,
  no deploy, no production DB/lane write.
- Smoke writes only under `/tmp` (`/tmp/audit-disk-smoke.*`, `/tmp/audit-retention.*`,
  `/tmp/pool-watermark-smoke.*` from the payload script, `/tmp/codeg-nginx-fixture.*`).
- Missing tooling (nginx, docker) -> UNKNOWN and recorded, never PASS.
- No credential values were read into the report or commits.

## Self-check

Baseline `main` = `2fc3e39`. This audit branch is pushed and its head is not the baseline
with unique commits > 0 (verified with `ls-remote` after the final push; see lane done event).

`AUDIT-NEXT-TRAIN3-DONE`
