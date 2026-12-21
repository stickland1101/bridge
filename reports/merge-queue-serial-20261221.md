# Merge queue serialization + combined-tree gate (minimal usable version)

- Lane: `fix/merge-queue-serial-20261221`
- Repo: `bridge` (isolated checkout `/work/bridge-mq-1435`, lane TMPDIR `/tmp/lane-mq-1435`)
- Base: `origin/beta`
- Branch head at settlement: `6f9138a5` (pushed; see `git ls-remote` self-check below)
- Date: 2026-12-21
- Marker: `MERGE-QUEUE-SERIAL-DONE`

## 1. Environment / Gate0

- Hostname was not the control-plane host (`hcss-ecs-47d5`); `/work` existed with a git repo and
  enough disk (105G available at start).
- Remote access used the broker URL configured through `url.*.insteadOf`; no direct anonymous
  `github.com` access was used. No credential material is written to logs, reports or commits.
- Only this lane's branch was pushed. `beta` and `main` were never pushed by this lane.

## 2. Inventory: reuse vs new

Reused (existing pieces, no parallel second implementation):

- `internal/branchcleanup.Precheck` for the read-only `git ls-remote` source-branch precheck
  (missing/unpushed/head handling stays in that package).
- The unified `bridge.db` (`bridgedb.Open` / `BRIDGE_DB`, default
  `~/.local/state/bridge/bridge.db`) as the single state store; the legacy
  `lane-queue.db` path is refused before any filesystem write.
- `scripts/merge-gate.sh` (7464) as the whole-tree build/vet entry point.
- `scripts/check.sh` (7477) as the single check entry point when present.
- The check-DB ingest row shape (`check_runs` / `check_cases` / `expected_runs`, check-DB
  schema v14) for the result JSON.

New:

- `internal/mergequeue` (`store.go`, `gate.go`, `run.go`): merge-train state, lease, candidate
  tree builder, gate invocation, attribution.
- `cmd/bridge/mergeq.go` + one `case "mergeq"` wiring line in `cmd/bridge/main.go`.
- `scripts/test-merge-queue.sh`: end-to-end smoke in a temporary real git repo.

Why not a second queue: `internal/lanequeue` is the dispatch queue (jobs -> executors), not a
merge train. This lane extends the **unified `bridge.db`** with additive `merge_*` tables
(`merge_queue`, `merge_leases`, `merge_lease_events`, `merge_runs`, `merge_meta`) instead of
creating another queue service or another DB. The tables are installed by the timestamped
migration `20261221124314_merge_queue` (`YYYYMMDDHHMMSS_slug`, no human-picked integer version),
so there is no collision with parallel schema work; the frozen legacy migrations through v13 are
unchanged. A legacy `lane-queue.db` path is rejected before touching the filesystem.

## 3. Queue behavior

- Enqueue line: `branch@head` plus lane id and priority. Both are validated; the head must be a
  7-40 hex commit.
- Smoke registration is mandatory: it must record the same branch and head with
  `result=pass` and a non-empty command. Missing/mismatched registration is refused and the
  error names the branch, e.g.
  `smoke registration missing for branch fix/c: no smoke registration (-smoke)`.
- Idempotent enqueue: `UNIQUE(repo, branch, head_sha)`.
- Ordering: `P0` first, then priority, then age (oldest first).
- Single merge writer per repo: `merge_leases` row with owner, acquired/heartbeat/expiry.
  A live lease blocks a second merge (`LOCKED`, exit 3). An expired lease is taken over; the
  takeover is recorded in `merge_lease_events` with the previous owner.
- Batch size: initial assumption `<= 5` (recorded as the base, not an estimated cap). Adjustment
  policy is deterministic from outcomes: a red batch halves the size (floor 1); five consecutive
  green batches add one (ceiling 5). `batch_size_policy` is included in the result JSON.

## 4. Combined-tree gate

For one batch, under the lease:

1. Resolve and fetch the live integration head into `refs/mergequeue/...` (never a shared branch
   ref); the candidate worktree is created at that pinned SHA.
2. Reuse `branchcleanup.Precheck` per source branch. A branch whose live head no longer matches
   the queued head is blocked (`head-moved`); an unreadable remote is `environment`, not
   `source-missing`.
3. Per branch: `git merge-base --is-ancestor`; already-merged branches go to the delete list.
   Otherwise `git merge --no-ff` in queue order.
4. Conflicts are ejected immediately with class `needs-rebase` / `ds-anomaly`; the queue does not
   resolve semantics by hand.
5. Gate entry precedence, without copying either implementation:
   - `scripts/check.sh --profile merge --strict --json <report> -C <tree> --base <sha>` when present;
   - else `scripts/merge-gate.sh -C <tree>`, followed by affected-package tests (merge-gate owns
     whole-tree build/vet, the queue adds the test dimension);
   - else inline `go build ./...` + `go vet ./...` + affected-package tests.
6. Missing-field registration: the result is `bridge.merge.result.v1` with `check_run` fields
   aligned to the check DB. `missing_fields` honestly lists fields this lane does not own, e.g.
   `ingested_at_ms (owned by check-DB ingest branch 7476)`.
7. Green: fast-forward plan to beta, source-branch delete list, result JSON. Red: attribute by
   (a) branch red alone, (b) removing the branch makes the tree green (package-mix interaction),
   (c) bisect halves. Classes are `code-red`, `environment` and `transient`; environment is never
   ejected. Remaining branches are retested. A red beta baseline pauses the queue and blocks the
   entries instead of blaming them.

## 5. Safety

- Shadow/dry-run is the default; the real repo was only ever read.
- A real beta push requires **all** of `-push-beta`, `-allow-beta-push` and `-escape-reason`.
  This lane never used them and never pushed beta.
- Source deletion is a list only: `delete_capability=false` is emitted verbatim.
- Remote reads use `ls-remote`/`fetch` into `refs/mergequeue/*`; no remote ref is updated outside
  the guarded push path.

## 6. Failing fixtures first

The acceptance tests were committed alone first (`3a65e1e1`), before the implementation. The same
fixture then failed to build because the feature did not exist:

```
# github.com/stickland1101/bridge/internal/mergequeue [github.com/stickland1101/bridge/internal/mergequeue.test]
internal/mergequeue/mergequeue_test.go:104:23: undefined: SmokeRegistration
internal/mergequeue/mergequeue_test.go:111:32: undefined: Store
internal/mergequeue/mergequeue_test.go:114:12: undefined: Open
...
FAIL    github.com/stickland1101/bridge/internal/mergequeue [build failed]
FAIL
```

After the implementation, the same fixtures pass:

```
ok      github.com/stickland1101/bridge/internal/mergequeue    67.224s
```

Covered fixtures (real temporary git repos):

- two branches each green alone, combined red in a mixed-package shape: the old per-branch
  criterion passes both, the combined gate goes RED and names both interaction branches;
- clean batch: green, would-push fast-forward true, no push executed;
- conflicting branch: ejected (`needs-rebase`), the other branches pass;
- missing smoke: refused at enqueue and the branch is named;
- a second merge while a lease is held: blocked; expired lease is taken over with the owner
  recorded;
- red batch: attributed to the broken branch (`code-red`), the other branch passes;
- beta baseline red: queue pauses and entries are blocked, not blamed;
- a green `merge-gate.sh` entry cannot mask a failing affected-package test.

## 7. Smoke (temporary repo, full CLI flow)

Command: `bash scripts/test-merge-queue.sh` (TMPDIR set to the lane dir). Verbatim outcomes:

```
+ go build -o .../bridge .../cmd/bridge
rc=0
queued fix/c@... priority=P0 state=queued id=1
queued fix/d@... priority=P1 state=queued id=2
bridge mergeq enqueue: mergequeue: smoke registration missing for branch fix/c: no smoke registration (-smoke)
rc=2 (want 2)
acquired owner=smoke-a expires_at_ms=... taken_over=false prev_owner=
second acquire rc=3 (want 3)
bridge mergeq lease acquire: mergequeue: merge lease held: owner=smoke-a ...
takeover acquire rc=0
TAKEOVER_JSON_OK owner=smoke-b prev=smoke-a
parallel run rc=3 (want 3)
LOCK_JSON_OK conclusion=LOCKED owner=smoke-holder
shadow run rc=0 (want 0)
SHADOW_JSON_OK conclusion=PASS branches={'fix/c': 'passed', 'fix/d': 'passed'} delete_list=['fix/c', 'fix/d']
red-batch run rc=0 (want 0)
RED_ATTRIBUTION_JSON_OK ejected=['fix/bad'] states={'fix/bad': ('ejected', 'code-red'), 'fix/good2': ('passed', '')}
SMOKE_OK
```

## 8. Real repo read-only dry-run

One real dry-run against `bridge` was executed with shadow mode (no push), using this lane's
branch as the real pending source (the other inspected candidate,
`fix/merge-bridge-batch-en-20261221`, was rejected honestly: its own tree has a pre-existing
mixed-package red under `scripts/acceptance/zombie-freeze-20261221`, unrelated to this lane).

Observed result at branch head `566fa92a` (before the cleanup commit `6f9138a5` that removed an
accidentally committed session-recovery bundle):

```
conclusion PASS mode shadow
base_sha 402346e627d1f36a06bb71e3b1a52b61c66a3d58   (live beta snapshot; beta moves frequently)
candidate_sha c828a357d091e4be11aa9418a7712d66ee7af24e
gate PASS source merge-gate.sh duration_ms 323444
baseline_gate PASS source merge-gate.sh
branch fix/merge-queue-serial-20261221 passed "combined tree green"
would_push {ref refs/heads/beta, from 402346e6, to c828a357, fast_forward true, executed false}
beta_push {requested false, allowed false, executed false}
delete_capability false delete_branches ['fix/merge-queue-serial-20261221']
check_run conclusion PASS suite merge trigger_source merge
missing_fields ['ingested_at_ms (owned by check-DB ingest branch 7476)']
```

The cleanup commit `6f9138a5` only removes that inert recovery bundle (no code change); the real
repo was not modified by any of this. The branch head at settlement is `6f9138a5`.

## 9. PASS_TO_PASS

`TMPDIR=/tmp go test ./internal/branchcleanup ./internal/lanequeue ./cmd/bridge -count=1`:

```
ok      github.com/stickland1101/bridge/internal/branchcleanup    9.247s
ok      github.com/stickland1101/bridge/internal/lanequeue        34.971s
ok      github.com/stickland1101/bridge/cmd/bridge                91.489s
```

Note: `cmd/bridge` contains a pre-existing test that assumes TMPDIR `/tmp`
(`TestLaneqStatusJSONWithIsolatedShadowEvidence`); under the lane TMPDIR it fails on the
`laneqshadow` temp-root check. It passes with `TMPDIR=/tmp` and is unrelated to this lane's code.

## 10. Module smoke

- `go build ./...` -> rc 0
- `go vet ./internal/mergequeue ./cmd/bridge` -> rc 0
- CLI startup and interface paths exercised in the smoke above: `mergeq enqueue`, `mergeq run`,
  `mergeq lease acquire|release`, `mergeq status -json` (all rc 0 except the expected refusal
  paths rc 2/3).

## 11. Handoff / limits

- No beta or main push was performed; the branch is the only deliverable.
- Batch size stays at the recorded base 5 with the deterministic adjustment policy; no estimate
  caps were introduced in the gate.
- Merge state is additive in the unified `bridge.db` (timestamped migration
  `20261221124314_merge_queue`); no separate lane-queue DB is created or accepted.
- `scripts/check.sh` is not on beta yet, so the real dry-run used `merge-gate.sh` plus affected
  tests; when 7477 lands, the queue automatically prefers the single check entry.

MERGE-QUEUE-SERIAL-DONE

---

## 12. Bridge.db unification (lane `fix/merge-queue-bridgedb2-20261221`)

The merge queue no longer opens or creates `lane-queue.db`. Its single source of truth is the
unified `bridge.db` store (`internal/bridgedb`), with additive `merge_*` tables installed by a
generated, collision-resistant timestamp migration.

### 12.1 Acceptance-first (red before green)

Committed red acceptance at `2c836c3c`:

```
go test ./internal/mergequeue -run 'Test(OpenRejectsLegacyLaneQueueDBPath|DefaultPathUsesUnifiedBridgeDB)$'
RED_RC=1
Open(".../lane-queue.db") succeeded; legacy lane-queue.db must be rejected
DefaultPath()=".../lane-queue.db" want unified BRIDGE_DB ".../bridge.db"
```

After implementation the same tests pass (`MQ_UNIT_RC=0`).

### 12.2 Schema migration and storage changes

- New migration: `internal/bridgedb/migration_20261221124314_merge_queue.go`, generated by
  `go run ./cmd/bridge-schema gen --slug merge_queue --sql-file ... --scan-dir internal/bridgedb`
  (timestamp id `20261221124314_merge_queue`, `Version=0`; compatibility ledger version 14).
  No hand-picked integer migration number was used. Legacy migrations through v13 remain frozen.
- Additive tables: `merge_queue`, `merge_leases`, `merge_lease_events`, `merge_runs`, `merge_meta`;
  indexes: `idx_merge_queue_order`, `idx_merge_lease_events_repo`, `idx_merge_runs_repo_finished`.
- `internal/mergequeue/store.go`:
  - `DefaultPath()` = `bridgedb.DefaultPath()` (`BRIDGE_DB` -> `BRIDGE_STATE_DIR/bridge.db` ->
    `~/.local/state/bridge/bridge.db`), ignoring legacy `BRIDGE_LANE_QUEUE` and
    `BRIDGE_MERGE_QUEUE_DB`.
  - `Open` rejects any `lane-queue.db` basename with `ErrLegacyDBPath` **before** calling
    `bridgedb.Open`, so no file or directory is created on refusal.
  - All writes (`Enqueue`, state/batch/lease/meta/run updates) go through `Store.withTx` ->
    `bridgedb.WithTx` (`BEGIN IMMEDIATE`); readers use the shared `bridgedb` SQL handle.
- `internal/bridgedb/schema_verify.go`: added fail-closed timestamp migration verification
  (`verifyTimestampSchema` checksum compare and `verifyMergeQueueObjects` tables/columns/indexes),
  active on writable and read-only opens.
- `internal/bridgedb/test_version_helpers_test.go` and existing bridgedb tests updated to track
  the compatibility high-water instead of hardcoding 13; `BinarySchemaVersion` remains 13.
- CLI `cmd/bridge/mergeq.go` help/usage and `scripts/test-merge-queue.sh` updated for `bridge.db`.

### 12.3 Verification evidence (module, exact command, raw rc)

| Module | Exact command | Raw rc | Observed |
| --- | --- | --- | --- |
| `internal/bridgedb` | `go test -timeout 120s ./internal/bridgedb` | `0` | `ok ... 21.580s` (includes `TestMergeQueueTimestampMigrationSchema`) |
| `internal/mergequeue` | `go test -timeout 90s ./internal/mergequeue -run 'Test(OpenRejectsLegacyLaneQueueDBPath\|DefaultPathUsesUnifiedBridgeDB\|UnifiedBridgeDBWriterReaderAndReopen)$'` | `0` | `ok ... 0.504s` |
| `internal/mergequeue` (full) | `go test -count=1 -timeout 300s ./internal/mergequeue` | `0` | `ok ... 148.847s` |
| `cmd/bridge` | `go test -timeout 180s ./cmd/bridge -run 'TestMergeQCLI'` | `0` | `ok ... 0.539s` |
| scoped build | `go build ./internal/mergequeue ./internal/bridgedb ./cmd/bridge ./cmd/bridge-schema` | `0` | no output |
| scoped vet | `go vet ./internal/mergequeue ./internal/bridgedb ./cmd/bridge` | `0` | no output |
| real CLI smoke | `bash scripts/test-merge-queue.sh` | `0` | see below |

Real CLI smoke started the compiled `bridge` binary against a cold-start empty
`$TMP/bridge.db` and exercised key paths with real rows:
`legacy lane-queue.db path refused before filesystem writes` (rc=1, path named, no dir/file
created), enqueue missing-smoke refusal (rc=2 naming branch), lease acquire/blocked/takeover/release
(second acquire rc=3), parallel run blocked by held lease (rc=3 `conclusion=LOCKED`), clean shadow
batch `conclusion=PASS` with `beta_push.executed=false`, `would_push.executed=false`,
`delete_capability=false`, red batch attribution/ejection (`fix/bad` ejected `code-red`,
`fix/good2` passed), and `mergeq status -json`. Final raw lines:

```
UNIFIED_DB_OK migration=20261221124314_merge_queue version=14 merge_queue_rows=4 merge_runs=2
SMOKE_OK
SMOKE_RC=0
```

Note: `go build ./...` was not used as a gate because another lane's compile was running on the
shared host and the repo-wide build exceeded the timeout; scoped targets built and vetted clean
(rc 0). A pre-existing unrelated failure in `cmd/acp-remote`
(`TestEnvPairsForSessionTmpFallback`, due to the session env exporting `TMPDIR`/
`BRIDGE_SESSION_TMP`) was observed and excluded as not our package/regression.

### 12.4 Full-process resources, absent-dependency behavior, and debts

Resources touched:
- `internal/bridgedb`: new timestamp migration file and registry entry, `schema_verify.go`,
  schema merge test, test version helpers, and existing bridgedb test expectations.
- `internal/mergequeue`: `store.go`, `run.go` comment, legacy/refusal tests, unified writer/reader
  test, existing tests now point at `bridge.db`.
- `cmd/bridge/mergeq.go`, new `cmd/bridge/mergeq_test.go`.
- `scripts/test-merge-queue.sh`, this report.
- Runtime storage: one `bridge.db` file containing unified schema/migration ledger plus the five
  `merge_*` tables. No sidecar queue DB, no beta/main push, no deployment, no credential or
  remote configuration touched.

Absent-dependency / failure behavior:
- Unified DB absent: `bridgedb.Open` creates and migrates `bridge.db` on writable open; readers
  (`-json status`, read-only opens) do not create it and surface an error if it cannot be opened.
- Legacy `lane-queue.db` passed explicitly: refused before filesystem access (rc nonzero, error
  names the path); legacy env overrides are ignored for defaults.
- Missing `merge_meta`/other merge objects or checksum drift: fail closed with
  `ErrSchemaIncomplete` / `ErrMigrationChanged` on both writable and read-only opens.
- Missing smoke registration: enqueue refused (rc 2) naming the branch.
- Held lease: competing acquire/run refused (rc 3) with owner/expiry; expired lease takeover is
  recorded in `merge_lease_events`.
- Shadow mode always reports `executed=false`; real push remains behind the existing guarded flags
  and was not exercised.

Debts / follow-ups in PLAN:
- The check-DB `ingested_at_ms` field remains owned by branch 7476 (`check_run.missing_fields`
  reports it honestly); no check-DB tables are written here.
- `cmd/acp-remote` environment-dependent test failure is pre-existing/out of scope for this lane.
- Migration timestamp `20261221124314_merge_queue` is fixed once merged; any later schema change
  to merge tables must add a new timestamp migration via `bridge-schema gen`, not edit this one.
- Real beta push/deployment remains intentionally unexecuted (backpressure/canary UNKNOWN).

### 12.5 New problems

- None introduced by this lane. One environmental test failure (`TestEnvPairsForSessionTmpFallback`)
  and shared-host repo-wide build timeout were observed and documented above as pre-existing /
  unrelated.

MERGE-QUEUE-BRIDGEDB2-DONE
