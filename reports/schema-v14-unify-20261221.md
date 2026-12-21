# Schema v14 unify: merge-queue + lane-outcomes (ticket 7619)

Branch: `fix/schema-v14-unify-20261221`
Repo: `bridge`
Marker: `SCHEMA-V14-UNIFY-DONE`

## Gate0

| Check | Evidence | Result |
|---|---|---|
| Host is not control plane `hcss-ecs-47d5` | `hostname` = `446d0ea5206f` (12 hex, not the control-plane name) | PASS |
| `/work` exists and target repo is a git repo | `/work/bridge/.git` present, `git -C /work/bridge rev-parse HEAD` = `6e16c99` | PASS |
| Remote goes through `insteadOf` to broker | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; global `insteadOf` rewrites for `github.com`, `git@github.com`, `cnb.cool`, `git@cnb.cool` | PASS |
| Disk | `df -h /tmp` = 108G total, 104G available | PASS |

No credential values are recorded in this report.

## Defect and first reproduction

Two parallel branches each registered a timestamp migration in `init()` but both
landed in the same integer compatibility slot 14:

- `20261221124314_merge_queue` (merge queue payload tables)
- `20261221124500_lane_outcomes_quality_audits` (lane outcome/quality payload tables)

Each binary treated the other's applied row as unknown, degraded read-only with
`schema_newer`, then failed its own payload write because the table was absent.

Failing fixture was committed first (`01f9680`, `internal/bridgedb/schema_v14_unify_test.go`).
The first run failed with `migration 20261221124314_merge_queue is not registered`;
`TestSchemaV14OldBinaryCrossOpenReproducesRC1` now pins the old-binary behavior
(`schema_newer`, missing table, write fails) as the documented defect.

Raw CLI reproduction with the two real branch binaries:

```
=== 4. reproduce mutual-open rc=1 with old binaries ===
bridge mergeq lease acquire: bridgedb: degraded: schema_newer
merge-on-lane rc=1
lane-ledger register: bridgedb: degraded: schema_newer
lane-on-merge rc=1
```

## Fix

- Both timestamp migrations are kept. Identity is the full timestamp id
  (`YYYYMMDDHHMMSS_slug`); the integer compatibility version is a shared
  high-water allocated at apply time, not an identity.
- `schema_verify` now verifies the checksum of every applied timestamp row the
  binary knows, and gates table/index requirements by the applied set
  (`MigrationID`) instead of the shared integer.
- Merge queue writer/reader (`internal/mergequeue`, `cmd/bridge/mergeq.go`) and
  lane outcome/quality writer/reader (`internal/lanelledger/outcome.go`,
  `quality.go`, `cmd/bridge/lanelledger.go`, `cmd/bridge/laneq.go`) are in the
  same registry/batch.
- Legacy v1..v13 migrations and their checksums are unchanged (immutable
  history). `CurrentSchemaVersion` stays 13 as the legacy ceiling;
  `Health.SchemaVersion` is the on-disk high-water (15 on a fresh DB) and
  `Health.BinarySchemaVersion` is the binary ceiling (13).

## Verification

Targeted module tests (raw):

```
$ go test ./internal/dashcollect ./internal/bridgedb -count=1
ok  github.com/stickland1101/bridge/internal/dashcollect 12.456s
ok  github.com/stickland1101/bridge/internal/bridgedb   27.951s

$ go test ./internal/lanelledger ./internal/mergequeue ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/internal/lanelledger 8.527s
ok  github.com/stickland1101/bridge/internal/mergequeue  65.093s
ok  github.com/stickland1101/bridge/cmd/bridge           68.121s

$ go vet ./...
vet rc=0
```

Whole-tree note: the earlier `go test ./...` run had every package green except
`internal/dashcollect` (hard-coded disk schema 13; fixed in `2bbb34b`, retested
green above) and `cmd/acp-remote` (environment leakage: this harness exports
`TMPDIR`/`BRIDGE_SESSION_TMP`. `TestEnvPairsForSessionTmpFallback` passes with a
neutral env: `ok ... 0.149s`; the full package later showed a pre-existing
`TempDir RemoveAll cleanup` flake, and the isolated failing test passed 5/5).
No file in `cmd/acp-remote` is touched by this branch.

## Module smoke (real CLI, exact commands + raw rc)

Empty DB replay, idempotent second pass:

```
$ bridge db -db empty.db migrate -json
{"health":{"status":"ok","schema_version":15,"binary_schema_version":13,...},"ok":true}
empty-first rc=0
$ bridge db -db empty.db migrate -json
{"health":{"status":"ok","schema_version":15,"binary_schema_version":13,...},"ok":true}
empty-second rc=0
```

Old v13 DB upgraded in place; seeded lane preserved:

```
v13-create rc=0
keep-me running 运行中
v13-seed rc=0
$ bridge db -db v13.db migrate -json
{"health":{"status":"ok","schema_version":15,"binary_schema_version":13,...},"ok":true}
upgrade rc=0
  "lane_id": "keep-me",
  "state": "running",
  "branch": "fix/keep-me",
show rc=0
```

Unified mutual-open: each half DB (created by the parallel binaries) is opened
by the unified binary and both payload writers are exercised for real:

```
=== 5. unified mutual-open rc=0 (both writers on each DB) ===
cross-lane queued 排队中
unified-register-on-merge rc=0
lane=cross-lane outcome=unpushed ... mode=shadow
unified-outcome-on-merge rc=0
acquired owner=unified expires_at_ms=... taken_over=false prev_owner=
unified-mergeq-on-merge rc=0
acquired owner=unified expires_at_ms=... taken_over=false prev_owner=
unified-mergeq-on-lane rc=0
cross-merge queued 排队中
unified-register-on-lane rc=0
quality-audit: lane=cross-merge ... gate=SHADOW/shadow ... rating=D ...
unified-quality-on-lane rc=0
```

This is a forward fix: binaries already released from the two parallel branches
still see the unified DB as `schema_newer`; they cannot be fixed retroactively.

## New problems

1. Session migration/gateway error interrupted this lane mid-turn and removed
   `/tmp/schema-v14-unify`. Recovered by re-cloning the pushed branch at
   `0ec9d7d`; the only uncommitted change (dashcollect test) was reapplied and
   committed as `2bbb34b`. No code was lost.
2. `cmd/acp-remote` has a pre-existing TempDir cleanup flake under load; it is
   unrelated to this branch and is recorded as a debt.
3. Old parallel binaries cannot open the unified DB (expected one-way
   compatibility); forward-only.

## Full process (resources, missing-resource behavior, PLAN debts)

Resources touched:

- `internal/bridgedb/`: two timestamp migration files, `schema_verify.go`,
  `schema_v14_unify_test.go`, `test_schema_version_test.go`, and version-aware
  updates to existing tests.
- `internal/mergequeue/` (new), `cmd/bridge/mergeq.go` + test,
  `scripts/test-merge-queue.sh`.
- `internal/lanelledger/` (`analyze.go`, `outcome.go`, `quality.go` + tests),
  `cmd/bridge/lanelledger.go`, `cmd/bridge/laneq.go`,
  `cmd/bridge/laneq_enqueue_head_test.go`.
- `internal/branchcleanup/precheck_head.go`, `internal/credbroker/capability.go`.
- `internal/dashcollect/collect_test.go`.
- Git branch `fix/schema-v14-unify-20261221` on the broker; ephemeral
  `/tmp/v14-*` worktrees/binaries/DBs.

If a resource is missing:

- `/work` or broker remote missing: Gate0 blocks (lane_notify blocked, zero writes).
- Old branch refs/binaries unavailable: old-binary smoke is UNKNOWN, not PASS;
  the in-process cross-open fixture still covers the registry behavior.
- DB file missing: `bridge db migrate` creates it; smoke always starts from a
  fresh path.
- `merge_queue`/`lane_outcomes`/`lane_quality_audits` table missing: schema
  verification fails closed (`ErrSchemaIncomplete`), never a silent pass.
- Marker or pushed head missing: not DONE.

PLAN debts (repo has no central PLAN file, so recorded here):

- Fix the pre-existing `cmd/acp-remote` TempDir cleanup flake.
- Track that `Health.SchemaVersion` is now a dynamic high-water; consumers must
  use `BinarySchemaVersion` for binary semantics.
- Old parallel binaries remain incompatible with the unified DB by design.

## Settlement

- Branch pushed to `origin/fix/schema-v14-unify-20261221`; not merged into beta
  or main; no deploy.
- Backpressure / canary: UNKNOWN (not claimed as PASS).
- Marker: `SCHEMA-V14-UNIFY-DONE`
