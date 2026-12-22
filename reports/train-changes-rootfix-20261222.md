# Train Changes Rootfix (P0 item 7872)

Marker: `TRAIN-CHANGES-ROOTFIX-DONE`
Branch: `fix/train-changes-rootfix-20261222`
Resumed baseline (remote checkpoint): `1ec9c19cfc37bbc78b56a63cfde68c571e8a0eef`
Fix head before settlement commit: `cdc29222a3205d5843afa26eb26c13f82d619c60`
Follow-up fix head: `6eb0165ef6ad937929f8df4c5359aad81eb58a94`
Main baseline (read-only reference): `29099487750ef0d69c7efeda069aac0d6dd2f1ac`

## Gate0

- hostname: `96519fc85868` at first run; resumed container `1312d8818b3c`
  re-checked Gate0 (`hostname=1312d8818b3c`, `free=100.90GiB >= 9.50GiB`);
  control plane is `hcss-ecs-47d5`; not control plane (PASS).
- `/work` exists and `/work/bridge` / lane worktree are git work trees (PASS).
- origin via broker `insteadOf` resolves to
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` (PASS).
- disk `/work`: 108G total, >100G free at run time (PASS).
- No direct `github.com` access, no credential values read/logged, no unshallow/no-filter/bulk blob comparisons.

## Resume point

The remote branch already had checkpoint `1ec9c19c` adding
`scripts/train-changes-rootfix-repro-20261222.sh`. Work resumed from that
checkpoint instead of restarting.

Fail-first fixture (clean checkpoint, migration absent):
`RED_RC=1`, output included `FAIL[empty]: train_changes table missing`.

## Root cause and minimal single-mechanism fix

Root cause was split across the exact surfaces that must agree:

1. Schema registry had no `train_changes` timestamp migration (schema high-water
   was only 14 with `changes`/`trains`/`pipeline_events`), so an owner cold
   start against an empty or v14 production-shaped DB could never create the
   table.
2. The owner pipeline writer/reader/reconcile path had no `train_changes` row
   projection or count, even after DDL existed; old tests/docs/acceptance script
   encoded the obsolete "no separate train_changes table" assertion.

Single mechanism: register `train_changes` as an additive timestamp migration
and write/reconcile its row inside the existing `RecordPipelineObservation`
transaction (same owner single-writer path, same idempotency rules), then read
it through the existing snapshot/status reader. No trigger, no second writer;
the only dual-write surface is the registered legacy `trains.change_id`
compatibility mirror with exit date 2027-01-04.

## Code changes

- `internal/bridgedb/migration_20261222072121_train_changes.go`: creates
  `train_changes(train_id, change_id, repo, branch, lane_id, head_sha, marker,
  state, phase, source, payload_json, created_at_ms, updated_at_ms)` with
  PK `(train_id, change_id)` and indexes `idx_train_changes_change`,
  `idx_train_changes_lane`, `idx_train_changes_updated`.
- `internal/bridgedb/schema.go`, `store.go`, `schema_verify.go`: new
  `trainChangesSchemaVersion = 15`, `CurrentSchemaVersion = 15`, table/columns/
  indexes required by verify; frozen legacy migrations and
  `20261221214736_pipeline_tables` untouched.
- `internal/bridgedb/pipeline.go`: `PipelineTrainChange` type, idempotent
  same-transaction upsert, `Get/ListPipelineTrainChanges`, snapshot
  `train_changes` + `counts.train_changes`, reconcile
  `train_changes`/`missing_train_changes`/`orphan_train_changes` and payload
  non-empty relation (`train_id`/`change_id`).
- `internal/lanelledger/pipeline.go`: reconcile error summary includes
  train_changes and missing/orphan relation counts.
- `cmd/bridge/reconciler_owner.go`: owner tick and status count/log
  `train_changes`; existing `BRIDGE_OWNER_PIPELINE=0` escape skips all pipeline
  tables including train_changes.
- Tests: `pipeline_test.go` now asserts the join table + relation + migration
  repair fixture; `schema_v9_test.go` rollback order includes train_changes;
  `schema_v13_test.go`/`infra2_acceptance_test.go` high-water/table checks;
  owner pipeline tests assert train_changes idempotency and escape behavior.
- `scripts/acceptance-next-train-20261222.py`: `PIPELINE_TABLES` includes
  `train_changes`; relations check requires linked non-empty payload rows and
  zero orphans; self-test fixture seeds a linked relation. Follow-up
  `6eb0165e` tightened relation SQL to 8 fields, orphan/missing/mismatch and
  payload checks, and added Shape D (missing `train_changes` table must fail
  with rc=1).
- `docs/lifecycle-registry.md`: owner shadow row and `owner-pipeline-off` row
  now document train_changes schema/evidence/escape behavior; follow-up added
  `pipeline-train-changes-dualwrite` with exit date 2027-01-04.
- Follow-up `6eb0165e`: reconcile now detects `train_changes` drift and prunes
  stale relation rows when a retrain changes `change_id`
  (`train_change_mismatches=0` required for `OK`); healthcheck/deploy tests,
  both cold-start smoke scripts, `control.env.example` / compose / systemd /
  entrypoint docs and `docs/bridge-unified-db-design.md` (v15) all include
  `train_changes`.

## Registry surface (受影响面清单)

- **schema**: one new timestamp migration `20261222072121_train_changes`
  (`train_changes` table + 3 indexes), schema version 15; `schema_verify`
  requires all 13 columns/indexes and the migration ledger path. Existing
  tables/migrations unchanged.
- **迁移**: additive forward-only migration `20261222072121_train_changes`,
  idempotent (`CREATE TABLE IF NOT EXISTS` / indexes), applied automatically by
  owner startup on empty and v14 production-shaped DBs; schema replay rc=0
  (`applied=15 schema=15 binary=15 status=ok` both runs).
- **flag**: no new feature flag; `BRIDGE_OWNER_PIPELINE` unset/1/on writes all
  four pipeline tables including `train_changes`; `0` is the escape switch and
  keeps `train_changes=0`. `BRIDGE_RECONCILER_ENABLED=0` stops the owner loop.
  `PIPELINE_ENABLED` / `BRIDGE_DEPLOY_AGENT_AUTO_CLAIM` wiring unchanged
  (`deploy/test_pipeline_enabled_wiring.py` rc=0).
- **env**: no new env var; existing `BRIDGE_OWNER_PIPELINE` default ON, `0`
  escape governs `train_changes` with the other pipeline tables.
- **owner 接线**: `cmd/bridge/reconciler_owner.go` tick/status/snapshot/log
  include `train_changes`; writer uses the existing
  `RecordPipelineObservation` single transaction for all four tables; reconcile
  fails `OK` on missing/orphan/mismatch/payload-bad rows and prunes stale
  relation rows on retrain; `BRIDGE_OWNER_PIPELINE=0` still skips the whole
  pipeline projection. Deploy entrypoint/healthcheck/systemd/compose all
  enumerate `train_changes` (`counts.train_changes>=1`).
- **canary 读侧**: `scripts/acceptance-next-train-20261222.py` reads
  `pipeline.train_changes` real rows and `pipeline.relations` via join to
  `changes`/`trains`; Shape A/B real rows pass, Shape C orphan relation fails,
  Shape D missing table fails.
- **registry**: `docs/lifecycle-registry.md` owner shadow row and
  `owner-pipeline-off` kill-switch row updated; new
  `pipeline-train-changes-dualwrite` row records the explicit join projection
  vs legacy `trains.change_id` compatibility mirror with exit date
  `2027-01-04`. `scripts/validate-lifecycle-registry.py` rc=0
  (`rows=106 cap=42 dead-code=7 dual-write=14 kill-switch=21 shadow=14
  workaround=8`).
- **dual-write / exit date**: only reconciler-owner writes via
  `RecordPipelineObservation` in the same SQLite transaction; readers are
  read-only status/snapshot/reconcile. The explicit `train_changes` join and
  legacy `trains.change_id` mirror are registered dual-write surfaces with exit
  date `2027-01-04`: cut readers over to the explicit join, keep reconcile
  `train_change_mismatches=0`, then retire the legacy mirror/readers. No
  trigger, no second writer, no shadow path added (shadow surface: none new).

## Conflict surface (7866/7867/7878/7879)

- Remote heads and local commit subjects searched for `7866/7867/7878/7879`:
  no matching branch or commit found.
- Existing pipeline-related branches found (`267525bf`
  audit-pipeline-queue-union-7764, `c1abaee1` merge-pipeline-batch0,
  `ea0321c4` pipeline-tables-owner, `1db40fb3` pipeline-tables-owner-b,
  `b55f923b` pipeline-precursor-c) are all ancestors of this branch
  (`merge-base --is-ancestor` rc=0), so no live file conflict on visible refs.
  This is a repo-surface check; unpushed work in other workspaces is not
  visible from git (UNKNOWN if any exists).
- Only `fix/train-changes-rootfix-20261222` was pushed. Did not merge main,
  beta, or deploy.

## Verification (raw rc)

- Fail-first red (migration temporarily removed):
  `bash scripts/train-changes-rootfix-repro-20261222.sh` → `RED_RC=1`
  (`FAIL[empty]: train_changes table missing`).
- Post-fix repro/smoke (real binary cold start, empty DB + v14 prod-shaped DB):
  `bash scripts/train-changes-rootfix-repro-20261222.sh` → `GREEN_RC=0`
  (`REPRO_RESULT=PASS`, both cases `train_changes table+real linked row+status reader`).
- Targeted owner/pipeline/ledger tests:
  `go test ./internal/lanelledger ./cmd/bridge -run 'TestReconcilerOwner|TestPipeline|TestMaterialize' -count=1`
  → rc=0 (`cmd/bridge` ok 197.439s, `internal/lanelledger` ok 2.720s).
- Full bridgedb+lanelledger tests:
  `go test ./internal/bridgedb ./internal/lanelledger -count=1` → rc=0
  (bridgedb ok 41.097s, lanelledger ok 10.042s).
- Whole-tree build: `go build ./...` → `BUILD_RC=0` (106.863s).
- Whole-tree vet: `go vet ./...` → `VET_RC=0` (73.621s).
- Acceptance self-test (four shapes, raw output in `/tmp/selftest.log`):
  `python3 scripts/acceptance-next-train-20261222.py --self-test` →
  `SELFTEST_RC=0`;
  `SELFTEST=PASS acceptance_first_rc=1 real_rows_rc=0 orphan_relation_rc=1 missing_train_changes_rc=1`;
  `SHAPE_B_REAL_ROWS_RC=0`, `SHAPE_C_ORPHAN_RELATION_RC=1`,
  `SHAPE_D_MISSING_TRAIN_CHANGES_RC=1`.
- Post-fix repro (raw output `/tmp/repro-postfix.log`):
  `BRIDGE_BIN=/tmp/repro-bridge-postfix bash scripts/train-changes-rootfix-repro-20261222.sh`
  → `REPRO_RC=0`;
  `owner_empty_rc=0`, `empty_status_rc=0`,
  `PASS[empty]: train_changes table+real linked row+status reader`,
  `owner_prodshape-seed_rc=0`, `owner_prodshape-upgrade_rc=0`,
  `prodshape_status_rc=0`,
  `PASS[prodshape]: train_changes table+real linked row+status reader`,
  `REPRO_RESULT=PASS`.
- Follow-up cold-start smoke `pipeline-tables-realrows` (raw output
  `/tmp/smoke-pipeline.log`): `PIPELINE_SMOKE_RC=0`; `owner_round1_rc=0`,
  `round1_count_train_changes=1`, `owner_round2_rc=0`,
  `round2_count_train_changes=1`, `owner_round3_rc=0`,
  `owner_round4_rc=0`, `escape_count_train_changes=0`,
  `escape_switch=PASS`, `RESULT=PASS pipeline_tables_realrows_coldstart`.
- Follow-up cold-start smoke `reconciler-owner-coldstart` (raw output
  `/tmp/smoke-coldstart.log`): `COLDSTART_SMOKE_RC=0`; `healthcheck_rc=0`,
  `entrypoint_terminated_rc=0`, `count train_changes=1`,
  `row train_changes=('train:lane-coldstart-smoke-20261221',
  'lane-coldstart-smoke-20261221', 'lane-coldstart-smoke-20261221',
  'dispatching', 'observed', 'reconciler-owner', ...)`.
- Schema replay: `bash scripts/schema-replay.sh` → `SCHEMA_REPLAY_RC=0`
  (`replay run 1/2: applied=15 schema=15 binary=15 status=ok`).
- Deploy suite: `python3 deploy/test_reconciler_owner_deploy.py` →
  `DEPLOY_TEST_RC=0` (`Ran 17 tests ... OK`);
  `python3 deploy/test_pipeline_enabled_wiring.py` → `WIRING_TEST_RC=0`
  (`Ran 4 tests ... OK`).
- Full package tests: `GOPROXY=off go test ./internal/bridgedb
  ./internal/lanelledger ./cmd/bridge -count=1` → `GO_TEST_RC=0`
  (`bridgedb 15.368s`, `lanelledger 5.410s`, `cmd/bridge 113.241s`).
- Whole-tree build/vet: `GOPROXY=off go build ./...` → `BUILD_RC=0`;
  `GOPROXY=off go vet ./...` → `VET_RC=0`.
- Registry validation: `python3 scripts/validate-lifecycle-registry.py` →
  `REGISTRY_RC=0` (`GREEN registry=docs/lifecycle-registry.md rows=106 ...
  dual-write=14 ...`).

### Explicit real-binary cold-start smoke

Commands (raw rc captured separately; smoke dir preserved at
`/tmp/train-changes-rootfix-smoke-20261222`):

```bash
cd /work/bridge-train-changes-rootfix-20261222
SMOKE=/tmp/train-changes-rootfix-smoke-20261222
rm -rf "$SMOKE"
mkdir -p "$SMOKE/inbox/lane-train-changes-smoke-20261222" "$SMOKE/transcripts" "$SMOKE/state"
printf '%s\n' '{"event_id":"evt-tc-smoke-1","external_id":"ext-tc-smoke-1","summary":"train_changes realrows smoke","branch":"fix/train-changes-rootfix-20261222","commit":"6eb0165ef6ad937929f8df4c5359aad81eb58a94","marker":"TRAIN-CHANGES-ROOTFIX-DONE","model":"pi"}' > "$SMOKE/inbox/lane-train-changes-smoke-20261222/0001-done-20261222T000000Z.json"
go build -o "$SMOKE/bridge" ./cmd/bridge
"$SMOKE/bridge" reconciler-owner serve -once -db "$SMOKE/state/bridge.db" -transcript-root "$SMOKE/transcripts" -inbox-root "$SMOKE/inbox" -dispatch-ledger "$SMOKE/missing-dispatches.jsonl" -tasks "$SMOKE/missing-tasks.jsonl" -codeg-db "$SMOKE/missing-codeg.db" -legacy-db "" -plan ""
"$SMOKE/bridge" reconciler-owner status -db "$SMOKE/state/bridge.db" -max-age 5m -json
python3 - "$SMOKE/state/bridge.db" <<'PY'
import sqlite3,sys
con=sqlite3.connect(sys.argv[1])
print(con.execute("SELECT name FROM sqlite_master WHERE type='table' AND name='train_changes'").fetchone()[0])
print(con.execute("SELECT COUNT(*) FROM train_changes tc JOIN changes c ON c.change_id=tc.change_id JOIN trains t ON t.train_id=tc.train_id AND t.change_id=tc.change_id WHERE tc.payload_json <> '{}'").fetchone()[0])
print(con.execute("SELECT tc.train_id,tc.change_id,tc.state,tc.phase,tc.source,length(tc.payload_json),tc.created_at_ms,tc.updated_at_ms FROM train_changes tc").fetchone())
PY
```

Raw rc/results:

- build: `BUILD_RC=0`
- owner serve cold start: `OWNER_RC=0`;
  `reconciler-owner shadow tick: ... lanes=1 lane_events=1 changes=1 trains=1 train_changes=1 pipeline_events=2 ... desired=13 clamped=13 errors=0 mode=shadow`
- status text: `STATUS_RC=0`, `status=ok ... changes=1 trains=1 train_changes=1 pipeline_events=2 ... fresh=true age=0s`
- status JSON: `STATUS_JSON_RC=0`,
  `STATUS_COUNTS={"changes":1,...,"pipeline_events":2,"train_changes":1,"trains":1}`, `STATUS_FRESH=True`
- Python sqlite3 table probe: `TABLE_RC=0 TABLE=train_changes`
- Python sqlite3 linked-row probe: `ROWS_RC=0 ROWS=1`
- Python sqlite3 row probe: `ROW_RC=0 ROW=('train:lane-train-changes-smoke-20261222', 'lane-train-changes-smoke-20261222', 'running', 'observed', 'reconciler-owner', 380, 1797925783174, 1797925783174)`

Note: `sqlite3` CLI is absent in this sandbox (`sqlite3 ...` rc=127), so
queries were run with the existing Python `sqlite3` module (rc=0 above).

## New problems

- No new repo/design blocker found. Environment-only finding: no `sqlite3`
  CLI in the sandbox; Python `sqlite3` was used for DB probes.
- Follow-up audit found `docs/lifecycle-registry.md` lacked the
  `pipeline-train-changes-dualwrite` row and `docs/bridge-unified-db-design.md`
  still said "no separate train_changes table"; both are updated in this
  settlement commit, and the historical criterion report now carries a dated
  correction note instead of rewriting history.
- Production live-DB verdict remains out of this lane's scope (no deploy
  allowed): after keeper merge/deploy, production acceptance must re-run and
  confirm the migration applied to the real 2573-row DB. Until then live
  production canary is UNKNOWN, not PASS.

## Full-flow

- **材料清单 (resources touched)**: schema migration
  `20261222072121_train_changes` + version/verify registry; owner pipeline
  writer/reader/reconcile/snapshot; owner tick/status counts; lanelledger
  reconcile error summary; repo tests; acceptance script (four shapes); two
  cold-start smoke scripts; deploy healthcheck/entrypoint/compose/systemd/env
  docs; `docs/lifecycle-registry.md` and `docs/bridge-unified-db-design.md`;
  local smoke artifacts under `/tmp/train-changes-rootfix-smoke-20261222` and
  `/tmp/smoke-*.log` (no production resources touched).
- **What if absent / handling**:
  - migration absent → `train_changes` table missing (red fixture rc=1;
    acceptance Shape D rc=1); automatic startup migration is the recovery path;
  - writer absent → table exists but 0 real linked rows and status
    `counts.train_changes=0`; owner startup/replay writes the row;
  - reader/status absent → canary/status cannot observe `train_changes` rows;
    healthcheck/status fail closed;
  - reconcile absent → missing/orphan/mismatch `train_changes` relations go
    undetected; replaying the observation repairs and prunes stale rows;
  - acceptance script update absent → canary keeps accepting old shape without
    `train_changes` (or fails Shape D);
  - registry/docs update absent → schema/registry drift vs actual tables;
    kept synchronized with exit date 2027-01-04;
  - missing material during merge/deploy → stop at gate and record in PLAN
    debts below rather than hand-editing DB or disabling criteria.
- **Debts into PLAN**:
  1. Keeper merges this branch on the approved chain (single-writer `7879`
     merge sequencing remains with keeper; this lane did not merge beta/main).
  2. Deploy new binary and cold-start/migrate the production DB; verify
     existing rows preserved and migration ledger checksum clean.
  3. Re-run production acceptance and record `pipeline.train_changes` real rows
     plus `pipeline.relations` PASS, and `bridge reconciler-owner status -json`
     with `counts.train_changes>=1` and `fresh=true`.
  4. No PLAN file exists in this checkout; debts are recorded here for keeper /
     PLAN ingestion.

`TRAIN-CHANGES-ROOTFIX-DONE`
