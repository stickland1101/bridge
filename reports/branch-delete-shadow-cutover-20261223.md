# branch-delete shadow cutover (20261223)

- Task: `fix/branch-delete-shadow-cutover-20261223`
- Marker: `BRANCH-DELETE-SHADOW-CUTOVER-DONE`
- Repo: `bridge`
- Base: `fix/branch-delete-shadow-r2-20261223` @ `70607a5`
- Context checked first: the r2 settlement
  `reports/branch-delete-shadow-r2-20261223.md` says settled, **pending merge**
  (the branch is pushed; nothing was merged). Its head was re-read at
  `70607a5` before this lane started.
- Status: settled, **pending merge** (branch pushed; nothing merged by this
  lane).

## Slice and non-goals

One slice only: the **shadow cutover readiness conditions**, reported as
exactly three checklist items.

1. `six-gate-checklist` -- the fixed six gates
   (`shadow-reconcile`, `ancestry`, `protected-list`, `denied-403-list`,
   `rollback`, `audit-true-rows`) must each be present exactly once and pass.
   A short, duplicated or unknown gate list fails closed even if every listed
   gate is green.
2. `merged-not-deleted-count` -- the live merged-not-deleted count must be
   non-zero, must equal the manifest's tier-B merged candidate count, and,
   when the settled inventory count is supplied, must equal that too.
3. `shadow-exit-within-24h` -- the shadow exit deadline (explicit
   `shadow_exit_at`, otherwise `manifest.expires_at`) must not be expired and
   must be at most 24h away. A caller cannot widen the hard window past 24h;
   it may only ask for a stricter one.

Non-goals: no branch deletion, no true-switch flip, no push or force-update,
no remote branch deletion, no DB/metrics/manifest/event/audit write, no schema
migration, no inventory rewrite. `execute` is always `false`.

## Implementation

- `internal/branchdelete/cutover.go`: `EvaluateShadowCutover(
  ShadowCutoverInput) ShadowCutoverDecision`. It reuses the shared
  `evaluateSixGates` list, reconciles the merged count through
  `mergedSelection`, and bounds the shadow exit. `ShadowCutoverInput` embeds
  `GateInput` and adds `merged_not_deleted`,
  `inventory_merged_not_deleted` (optional), `shadow_exit_at` (optional) and
  `max_shadow_exit_hours` (optional, clamped to 24).
- `cmd/bridge/branch_shadow_cutover.go`: new read-only CLI
  `bridge branch shadow-cutover -input CUTOVER_INPUT.json [-json]`.
  `BRANCH_DELETE_ENABLED` gates it (default OFF, rc4 before reading input).
  `BRANCH_DELETE_TRUE_SWITCH` is recorded but never required.
- `cmd/bridge/branch.go`: dispatch and usage text.
- Tests: `internal/branchdelete/cutover_test.go` (all three conditions,
  malformed gate lists, merged/inventory drift, missing/expired/too-far exit,
  exact 24h boundary, manifest-expiry default) and
  `cmd/bridge/branch_shadow_cutover_test.go` (switch off, ready rc0, drift rc3,
  trailing JSON rc2).

## Verification

Run in the isolated checkout `/work/bridge-branchdelcut`:

```
$ go vet ./internal/branchdelete ./cmd/bridge
(no output; rc=0)

$ go test ./internal/branchdelete ./cmd/bridge -count=1 -timeout 600s
ok  github.com/stickland1101/bridge/internal/branchdelete  0.203s
ok  github.com/stickland1101/bridge/cmd/bridge             65.122s
```

Focused runs:

```
$ go test ./internal/branchdelete -run Cutover -count=1
ok  github.com/stickland1101/bridge/internal/branchdelete  0.019s

$ go test ./cmd/bridge -run BranchShadowCutover -count=1
ok  github.com/stickland1101/bridge/cmd/bridge  0.021s
```

## Smoke (real binary, disposable input)

- Module: `bridge branch shadow-cutover` (binary built from this checkout).
- Fixture: a disposable manifest generated in the session-only
  `/tmp/bridge-branchdelcut-adf6fa47` directory; no production remote and no
  shared checkout. The input has one tier-B merged candidate, matching shadow
  rows and ancestry proof, and a shadow exit one hour after the fixed clock.

```
$ go build -o $SMOKE/bridge ./cmd/bridge
$ BRANCH_DELETE_ENABLED=1 BRANCH_DELETE_TRUE_SWITCH=1 \
    $SMOKE/bridge branch shadow-cutover -input $SMOKE/cutover-ready.json
shadow=true execute=false true_switch=true ready=true manifest=bdm_ceaea593ab936dabb6964f56 target=refs/heads/main@target1 gates=6/6 merged_not_deleted=1 manifest_merged=1 inventory_merged=1 shadow_exit=2026-12-23T13:00:00Z remaining=3600s max_exit_h=24
  six-gate-checklist               ok=true  code=ok                     all six gates present once and passing
  merged-not-deleted-count         ok=true  code=ok                     merged-not-deleted=1 matches manifest and inventory
  shadow-exit-within-24h           ok=true  code=ok                     exit in 1h0m0s (<=24h) source=input
reason: all three shadow cutover conditions passed; execute remains unavailable
rc=0

$ BRANCH_DELETE_ENABLED=1 BRANCH_DELETE_TRUE_SWITCH=1 \
    $SMOKE/bridge branch shadow-cutover -input $SMOKE/cutover-drift.json
shadow=true execute=false true_switch=true ready=false manifest=bdm_ceaea593ab936dabb6964f56 target=refs/heads/main@target1 gates=6/6 merged_not_deleted=2 manifest_merged=1 inventory_merged=1 shadow_exit=2026-12-23T13:00:00Z remaining=3600s max_exit_h=24
  six-gate-checklist               ok=true  code=ok                     all six gates present once and passing
  merged-not-deleted-count         ok=false code=merged-count-drift     live=2 manifest=1
  shadow-exit-within-24h           ok=true  code=ok                     exit in 1h0m0s (<=24h) source=input
reason: blocked by cutover conditions: merged-not-deleted-count
rc=3

$ BRANCH_DELETE_ENABLED= $SMOKE/bridge branch shadow-cutover -input $SMOKE/cutover-ready.json
branch shadow-cutover: BRANCH_DELETE_ENABLED is off (default); nothing evaluated or written
rc=4
```

The true switch was ON in the first two runs and `execute` stayed `false`; no
ref, row or audit entry was written.

## Registration surface

| Surface | Change | Reason |
|---|---|---|
| registry | none new | reuses the existing branch-delete shadow lifecycle row and kill switch; a read-only CLI condition is not a new lifecycle state or consumer |
| env | none new | reuses `BRANCH_DELETE_ENABLED`; `BRANCH_DELETE_TRUE_SWITCH` is recorded only and never required |
| dual-write | none | no DB, metrics, manifest, event or audit write; JSON/human output goes to stdout only |
| conflict surface | `cmd/bridge/branch.go` dispatch/usage | shared hot spot with the sibling branch-delete lanes; stacked base is r2 `70607a5`, so merge the shadow -> true-switch -> merged-gate -> shadow-apply -> shadow-r2 batch first if split |
| schema | none | no DB, migration, table, index or column change |

## New issues

None found in this slice. No `lane_notify` blocked/milestone event was needed.

## Self-check

Checkpoint `ea53541` was pushed before this report. The final pushed head is
re-read with `git ls-remote` immediately before `lane_notify done`, and that
head is the one passed to the event.

BRANCH-DELETE-SHADOW-CUTOVER-DONE
