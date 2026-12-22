# branch-delete shadow 分档 (2026-12-23 lane)

Marker: `BRANCH-DELETE-SHADOW-DONE`

Branch: `fix/branch-delete-shadow-20261223` (isolated clone off main `3bd5903`).
Scope: shadow-only branch-delete proposal: manifest + expected_head lock +
ancestor self-verification + default-OFF kill switch + dash metrics persisted
to DB + zero real deletions. No real deletion/execution path is implemented.

## What changed

- `internal/branchdelete/`: A–H tiering (`TierProtected`…`TierInFlight`),
  `BuildManifest` with `expected_head` lock, per-head compare cache and
  `Restore` plan (recorded only, never executed), default-OFF
  `BRANCH_DELETE_ENABLED`, SQL store for `branch_delete_manifests`,
  `branch_delete_events`, and 12 `metrics_samples` metrics per manifest under
  `source=branch-delete-shadow` (`candidates/deletable/held/unknown` +
  `tier_a..tier_h`). Recreate normalization invalidates active manifests;
  TTL expiry marks rows expired; replay is idempotent.
- `internal/credbroker/propose.go`: admin-socket-only
  `POST /v1/branch-delete/propose` (data plane 404). Default OFF returns
  403 `delete-denied` before any upstream read; upstream/store failures fail
  closed 502 with zero persisted rows; success records audit
  `use.branch-delete-propose` result `shadow` and never records
  `use.delete-merged`. Existing `delete-merged` endpoint untouched.
- `cmd/bridge/branch.go` + `branch_shadow.go`: `bridge branch shadow` CLI
  (`-dir -remote -repo -target -db -json -keep`); OFF exits 4 with stderr
  naming `BRANCH_DELETE_ENABLED` and no stdout; ON uses ls-remote + temp
  bare-mirror filtered fetch + local rev-list ancestry proof, saves manifest
  and prints JSON/summary. No push/delete/force-update commands exist.
- `internal/bridgedb/migration_20261222182017_branch_delete_shadow.go`:
  tool-generated timestamp migration ID (not hand-picked) for the two new
  tables + indexes; registered in `schema_verify.go`; updated
  `schema_v9_test.go` rollback list for the new additive migration.
- `docs/lifecycle-registry.md`: env row for `BRANCH_DELETE_ENABLED`, 7-day
  shadow review row (2026-12-28), permanent kill-switch row with monthly
  drill checkpoint (下次 2027-01-21). Registry validator passes.

## Failing fixtures first

Tests were authored before implementation and failed red (`no non-test Go
files` / undefined symbols, logged `$SESS/failing-fixtures.log`), then turned
green:

- `internal/branchdelete/shadow_test.go` (tiers/head lock/restore/zero
  delete, missing target head fail-closed, default-OFF switch values, SQL
  store manifests/events/metrics/idempotence/recreate invalidation/TTL expiry)
- `internal/credbroker/propose_branch_delete_test.go` (kill switch 403 before
  upstream, tiers/metrics/head lock/audit/zero deletion via bare refs, store
  and upstream fail-closed 502, data plane 404)
- `cmd/bridge/branch_shadow_test.go` (default OFF rc 4, local bare remote real
  CLI run persists manifest + metrics without touching bare refs)

## Verification

- `go build ./...` → rc 0
- `go vet ./...` → rc 0
- `go test ./internal/branchdelete -count=1` → ok
- `go test ./internal/credbroker -run 'TestBranchDeleteShadow|TestDeleteMerged|TestProposeDelete' -count=1` → ok
- `go test ./cmd/bridge -run 'TestBranchShadow' -count=1` → ok
- `go test ./internal/bridgedb -run 'TestSchemaV13|TestCurrentSchemaVersionDerivedFromRegistry|TestSchemaVerify|TestSchemaV9MigrationAndRollbackOrder' -count=1` → ok
- `python3 scripts/validate-lifecycle-registry.py docs/lifecycle-registry.md` → GREEN rc 0 (rows=111)

## Smoke (real CLI start, key path)

Built real binary: `go build -o $SESS/bridge-smoke-bin ./cmd/bridge`.
Fixture: local bare remote + work clone with `beta`, `fix/merged` merged into
`beta`, `fix/unmerged` unmerged, `main`.

Commands (cwd isolated clone; DB and mirror under session `/tmp`):

```
env -u BRANCH_DELETE_ENABLED $SESS/bridge-smoke-bin branch shadow \
  -dir $SESS/smoke/work -remote origin -repo owner/demo.git \
  -target beta -db $SESS/smoke/bridge.db -json
# rc=4, stdout empty,
# stderr: branch shadow: BRANCH_DELETE_ENABLED is off (default); no classification written

BRANCH_DELETE_ENABLED=1 $SESS/bridge-smoke-bin branch shadow \
  -dir $SESS/smoke/work -remote origin -repo owner/demo.git \
  -target beta -db $SESS/smoke/bridge2.db -json
# rc=0
```

On-path result (desensitized): manifest `execute=false`, `shadow=true`,
`kill_switch_default_off=true`, `ttl_seconds=86400`, tiers
`A:2 B:1 D:1` (`beta`/`main` protected, `fix/merged` merged-eligible B,
`fix/unmerged` unmerged D), `deletable=1`, `head_lock` 4 entries, DB rows:
manifests=4, propose events=4, metrics_samples=12 distinct metrics under
`source=branch-delete-shadow`. Bare remote refs hash before/after identical
(`65cb86cb…`), confirming zero deletion/push.

Broker key path smoke is covered by the real git+SQLite+HTTP admin handler e2e
test `TestBranchDeleteShadowProposeTiersMetricsAndZeroDelete` and fail-closed
`TestBranchDeleteShadowProposeFailClosed` (both rc 0 in `relevant-tests.log`).

## New issues

无 (no new blocking issues). Transient broker 502/520 during git operations was
retried successfully; no repo defect filed.

## Conflict surface

- Parallel lanes `fix/merge-lane-delete-branch-20261222` (7879) touches
  `internal/branchcleanup/`, `cmd/bridge/branch.go`,
  `internal/credbroker/capability.go`; this lane only adds the `shadow` case
  and usage block in `cmd/bridge/branch.go`, no overlap with branchcleanup or
  capability.
- Propose2 lane (7880) checkpoint only: this lane leaves `DeleteMerged`
  `/v1/delete-merged*` behavior and audit unchanged, and adds a distinct
  `/v1/branch-delete/propose` route + distinct `branch_delete_*` tables and
  `branch-delete-shadow` metric source.
