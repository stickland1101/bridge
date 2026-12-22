# Audit 7880: train_changes rootfix (independent read-only deep check)

Marker: `AUDIT-7880-DONE`
Audit branch: `fix/audit-train-changes-7880-20261222`
Target commit: `db85440127cb0a18b064564a987a782762af132a`
Target ref actually found: `origin/fix/train-changes-rootfix-20261222`
Main baseline: `29099487750ef0d69c7efeda069aac0d6dd2f1ac`
Mode: read-only audit. This branch is a pure report: no product code changes
were made, because the lane is an audit/sampling lane and the target's code is
inspected, not repaired. Only this audit branch was pushed; main/beta were not
merged and nothing was deployed.

## Gate0 (this run)

- `hostname` = `ef1f981e39ce`; control plane is `hcss-ecs-47d5`; not the control
  plane. A 12-hex hostname alone is not treated as sandbox proof.
- `/work` exists and `/work/bridge` plus the audit worktrees are real git work
  trees.
- `git remote -v` origin is the broker spelling
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`;
  `insteadOf` rewrites both `https://github.com/` and `git@github.com:`.
- `df -h /work`: 108G total, 105G available (PASS).
- No anonymous direct github.com access. No credential value was read, logged,
  copied into this report, or committed.

## Target identity (new problem)

`db854401` exists on origin as `refs/heads/fix/train-changes-rootfix-20261222`.
No `fix/train-changes-rootfix2-20261222` ref exists in this repo. Since the
commit sha matches the task exactly, this audit covers `db854401`, but the
task's branch spelling `rootfix2` does not match the pushed ref
`rootfix`. This is recorded rather than silently equated.

## What was verified

The target is 3 commits above main (`1ec9c19c` fail-first checkpoint,
`cdc29222` rootfix, `db854401` docs) with no merge commits:
`git log --oneline --merges 29099487..db854401` is empty. Diff is 16 files,
+842/-85.

### 1. Fail-first RED (real, independent)

The repro script is byte-identical between the pre-fix checkpoint and the final
head (`git diff --stat 1ec9c19c..db854401 -- scripts/train-changes-rootfix-repro-20261222.sh`
empty), so running it at `1ec9c19c` is a true red test, not a re-written one.

Command: `cd /work/audit-7880-red && bash scripts/train-changes-rootfix-repro-20261222.sh`

Raw result: `RED_SCRIPT_RC=1`

```
empty_train_changes_table_count=0
FAIL[empty]: train_changes table missing
```

This directly confirms the reported `train_changes MISSING` defect: the
pre-fix binary cold-starts but never creates the table.

### 2. GREEN on db854401 (real binary, empty DB + v14 production shape)

Command: `cd /work/audit-7880 && bash scripts/train-changes-rootfix-repro-20261222.sh`

Raw result: `REPRO_SCRIPT_RC=0`, `REPRO_RESULT=PASS`

```
=== case A: empty DB ===
owner_empty_rc=0
reconciler-owner shadow tick: ... lanes=1 lane_events=1 changes=1 trains=1 train_changes=1 pipeline_events=2 ... errors=0 mode=shadow
empty_train_changes_table_count=1
empty_train_changes_rows=1 real=1 linked=1 orphan=0
empty_status_rc=0
empty_status_train_changes_count=1
PASS[empty]: train_changes table+real linked row+status reader
=== case B: production-shaped v14 DB (existing pipeline rows, no train_changes) ===
owner_prodshape-seed_rc=0
owner_prodshape-upgrade_rc=0
prodshape_train_changes_table_count=1
prodshape_train_changes_rows=1 real=1 linked=1 orphan=0
prodshape_status_rc=0
prodshape_status_train_changes_count=1
PASS[prodshape]: train_changes table+real linked row+status reader
```

Case B really drops `train_changes` and its ledger row from a migrated DB,
then re-runs the real entrypoint: the migration repairs the table and the
writer/status reader produce and observe a linked row.

### 3. Acceptance script

Command: `python3 scripts/acceptance-next-train-20261222.py --self-test`

Raw result: `SELFTEST_RC=0`,
`SELFTEST=PASS acceptance_first_rc=1 real_rows_rc=0 orphan_relation_rc=1`.

The real-row child shows `PASS pipeline.train_changes rows=1 real=1`; the
orphan child shows
`FAIL pipeline.relations orphans trains.change_id=1 train_changes=1 empty_payload=0 pipeline_events.change_id/train_id=0`.
The old "no separate train_changes table" acceptance criterion is gone.

### 4. Targeted and package tests

| Command | Raw rc |
|---|---|
| `go test ./internal/bridgedb -run 'TestPipeline\|TestTrainChanges' -count=1` | `BRIDGEDB_TEST_RC=0` (`ok ... 5.060s`) |
| `go test ./internal/lanelledger -count=1` | `LANELLEDGER_TEST_RC=0` (`ok ... 17.132s`) |
| `go test ./cmd/bridge -run 'TestReconcilerOwner' -count=1` | `CMDBRIDGE_OWNER_TEST_RC=0` (`ok ... 198.564s`) |
| `go test ./internal/bridgedb -run 'TestPipelineSchemaHasTrainChangesJoinTable\|TestTrainChangesMigrationRepairsMissingV14Table' -v -count=1` | `NEWTESTS_RC=0`; both `--- PASS` |

### 5. Whole-tree gates and registry

| Command | Raw rc |
|---|---|
| `go build ./...` | `BUILD_RC=0` |
| `go vet ./...` | `VET_RC=0` |
| `python3 scripts/validate-lifecycle-registry.py` | `REGISTRY_VALIDATE_RC=0` (`GREEN ... rows=105`) |
| `bash scripts/pipeline-tables-realrows-coldstart-smoke.sh` | `PIPETABLES_SMOKE_RC=0` (`RESULT=PASS pipeline_tables_realrows_coldstart`) |
| `git diff --check 29099487..db854401` | rc=0 |

The pipeline-tables smoke passes and prints
`read_status_counts={... 'train_changes': 1 ...}`, but none of its assertions
require `train_changes`; it is one of the blind surfaces listed below.

## Code review of the mechanism

- **Migration**: additive timestamp migration
  `20261222072121_train_changes` creates `train_changes` with PK
  `(train_id, change_id)`, 3 indexes, IF NOT EXISTS DDL, no trigger/FK/second
  writer. `CurrentSchemaVersion=15`; timestamp version allocation is
  `MAX(version)+1` with a legacy floor, so a v14 DB gets 15.
- **Writer**: `writePipelineTrainChangeTx` runs inside the existing
  `RecordPipelineObservation` transaction (same single-writer path). It upserts
  on the pair key, never regresses `updated_at_ms`, preserves created time with
  `minPositive64`, and keeps non-empty old fields. Escape
  `BRIDGE_OWNER_PIPELINE=0` skips the whole pipeline group; the owner test
  asserts `train_changes=0` in that case.
- **Reader**: `Get/ListPipelineTrainChanges`, snapshot `train_changes` and
  `counts.train_changes`, owner status/tick counts. `limit <= 0` remains
  unlimited.
- **Reconcile**: counts `train_changes`, detects
  `missing_train_changes` and `orphan_train_changes`, and `OK` includes both.
  The lane-ledger error summary includes the new counts.
- No duplicated writer module was introduced; the existing pipeline/store path
  was extended.

Residual design edge (not reproduced, low likelihood): because the pair is the
PK, if a train's `change_id` ever changes, the old pair row becomes an orphan
that reconcile will report forever. In the current owner mapping
(`train_id="train:"+lane_id`, `change_id=lane_id`) the pair is stable, so this
is a note, not a demonstrated defect.

## Registration-surface checklist (cross-check)

Legend: OK = present and consistent; GAP = surface exists but was not updated.

| Surface | Evidence | Verdict |
|---|---|---|
| Timestamp migration registry + `CurrentSchemaVersion` | `migration_20261222072121_train_changes.go`, `schema.go:894-898`, `store.go:41` | OK |
| Schema verify table/index requirements | `schema_verify.go` v15 table + 3 indexes | OK |
| Owner writer/reader/reconcile/snapshot/status | `pipeline.go`, `cmd/bridge/reconciler_owner.go:104,152,319,351` | OK |
| Lane-ledger reconcile summary | `internal/lanelledger/pipeline.go` | OK |
| Acceptance script `PIPELINE_TABLES` + relations | `scripts/acceptance-next-train-20261222.py:88,258-308` | OK, but stale comment at line 566 still says it "must never demand a separate train_changes table" (P3) |
| Lifecycle registry rows | `docs/lifecycle-registry.md:66,187` | OK text; line refs stale (`reconciler_owner.go:103` vs actual 104, `healthcheck:22` vs 34/78, `entrypoint:43` vs 45, `compose:544` vs 546) (P3) |
| DB design truth doc | `docs/bridge-unified-db-design.md:28` still says "There is no separate `train_changes` table" and lists only v13/v14 | GAP (P1) |
| Owner healthcheck table gate | `deploy/docker/healthcheck-reconciler-owner.sh:78` requires `changes,trains,pipeline_events` only | GAP (P2; writer transaction atomicity bounds the impact, but a partial relation state can still be healthy) |
| Pipeline-tables cold-start smoke | `scripts/pipeline-tables-realrows-coldstart-smoke.sh:88,131,158,179,201,260` omit `train_changes` | GAP (P1: this acceptance surface cannot catch the very MISSING bug) |
| Reconciler-owner cold-start smoke | `scripts/reconciler-owner-coldstart-smoke.sh:101` | GAP (P2) |
| Deploy healthcheck fixture | `deploy/test_reconciler_owner_deploy.py:425-426,445-446,458` | GAP (P2) |
| Lane-queue no-dispatch growth smoke | `scripts/lane-queue-no-dispatch-growth-smoke.sh:93` | GAP (P2) |
| v12 rollback verification fixture | `scripts/verify-schema-v12-rollback-20261221.sh:57,221`: strips pipeline tables for target<14 but not `train_changes`; omits it from `cur>=14` table assertion | GAP (P2; it claims to drop every layer above target) |
| Entrypoint/systemd/compose/env comments | `entrypoint...:4`, `bridge-reconciler-owner.service:2`, `compose.control.yml:530`, `control.env.example:40-41,59` | GAP (P3, comments only) |
| Ledger comment | `internal/lanelledger/reconcile.go:64` still says changes/trains/pipeline_events | GAP (P3) |
| Dual-write / shadow exit | no new shadow or dual-write entry; `BRIDGE_OWNER_PIPELINE` remains the explicit escape | OK |
| New env var | none introduced | OK |
| Second writer / trigger | none; same owner transaction only | OK |

## New problems

1. **Branch identity mismatch**: task says `rootfix2`, origin has `rootfix` at
   the same `db854401`. Need the keeper to confirm the intended ref/alias.
2. **Design doc contradicts the shipped schema**:
   `docs/bridge-unified-db-design.md:28` explicitly says there is no
   `train_changes` table. A/PLAN close should not accept that.
3. **Acceptance/smoke surfaces remain blind**: pipeline-tables smoke,
   reconciler-owner smoke, healthcheck, deploy fixture, lane-queue smoke and
   the v12 rollback fixture were not extended for `train_changes`. The new
   repro script covers the gap, but the older gates can still pass a MISSING
   relation.
4. **Stale references/comments**: acceptance script line 566, lifecycle
   registry line numbers, entrypoint/systemd/compose/env comments, ledger
   comment.
5. **Environment-only**: no `sqlite3` CLI in this sandbox; Python `sqlite3` was
   used for all DB probes. Not a repo defect.

## Verdict

- Core mechanism: **PASS**. RED is real (`rc=1`, table missing) and GREEN is
  real on both an absent DB and a damaged v14 DB (`rc=0`, table + linked
  non-empty payload row + status reader); tests/build/vet are green.
- Registration surface: **INCOMPLETE** (items above). This does not block
  launch per the lane's rule, but it blocks a clean A rating / PLAN
  cancellation until the P1 doc and smoke-surface gaps are fixed.
- Production live-DB canary: **UNKNOWN, not PASS**. Nothing was deployed in
  this lane; after keeper merge/deploy the production migration and acceptance
  must be re-run.

## Full-flow

- **Resources touched**: git object store of `/work/bridge` (fetch only),
  isolated worktrees `/work/audit-7880`, `/work/audit-7880-red`,
  `/work/audit-7880-out`, temporary logs under `/tmp`, and one lane-inbox
  milestone notification. No production DB, no deploy target, no beta/main
  branch.
- **What if absent**: no `/work` or control-plane hostname would be BLOCKED
  (both passed); missing checkout would first use the `insteadOf` broker
  rewrite (not needed); missing `db854401` would block the target audit (it was
  present); migration absent reproduces the RED above; writer/reader/reconcile
  absent is covered by the failing fixtures/tests; production DB is absent from
  this lane by design, hence UNKNOWN.
- **Debts into PLAN** (no PLAN file exists in this checkout):
  1. Correct/alias the target branch name (`rootfix` vs `rootfix2`).
  2. Update `docs/bridge-unified-db-design.md` to v15 and the explicit
     `train_changes` relation.
  3. Add `train_changes` to healthcheck, pipeline/owner cold-start smokes,
     deploy fixture, lane-queue smoke and v12 rollback fixture (or record an
     explicit reason each is intentionally frozen).
  4. Keeper merge sequencing, deploy, production migration/backfill, then
     re-run acceptance and record `pipeline.train_changes` real rows,
     `pipeline.relations` PASS, and `counts.train_changes>=1` fresh status.

`AUDIT-7880-DONE`
