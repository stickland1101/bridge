# branch-delete merged-gate shadow (20261223)

- Task: `fix/branch-delete-merged-gate-20261223`
- Marker: `BRANCH-DELETE-MERGED-GATE-DONE`
- Repo: `bridge`
- Base for this slice: `fix/branch-delete-trueswitch-gate-20261223` @ `b7adf837`
  (which contains `fix/branch-delete-shadow-20261223` @ `8db81ff3`)
- Inventory context: `8121` @ `3e8ef18` was read as the settled classification
  inventory; this slice does not modify or re-run it.
- Status: settled, pending merge (the branch is pushed; nothing was merged by
  this lane).

## Slice and non-goals

One slice only: the already-merged source-branch delete gate, as a
machine-readable **shadow** determination. It combines:

- the existing ancestor proof (`ancestry` gate: candidate head must be an
  ancestor of the live target head, `ahead == 0`),
- the protected-branch list (`protected-list` gate),
- the same six fail-closed gates as the true-switch proof:
  `shadow-reconcile`, `ancestry`, `protected-list`, `denied-403-list`,
  `rollback`, `audit-true-rows`,
- an additional merged-only selection check: every tier-B candidate must be
  `deletable`, and no non-tier-B candidate may claim `deletable`.

Non-goals: no true-switch change, no deletion, no push/force-update of any ref,
no remote-branch deletion, no schema/DB migration, no inventory rewrite.

## Implementation

- `internal/branchdelete/gate.go`: extracted the fixed six-gate list into
  `evaluateSixGates` and the pass/fail summary into `summarizeGates`, so the
  true-switch proof and the merged shadow cannot drift apart. Behavior of
  `EvaluateTrueSwitch` is unchanged (existing tests pass).
- `internal/branchdelete/merged_gate.go`: new `EvaluateMergedGate(GateInput)`.
  It always returns `shadow=true`, `execute=false`; records the true-switch
  value but never requires it. `eligible` requires all six gates green plus a
  consistent tier-B-only selection. `would_delete` is the number of eligible
  merged candidates, not an execution count.
- `cmd/bridge/branch_merged_gate.go`: new read-only CLI
  `bridge branch merged-gate -input GATE_INPUT.json [-json]`.
  Exit codes: `0` shadow-eligible, `3` blocked, `2` bad input, `1` read
  failure. It does not read or flip the true switch; it only records it.
- `cmd/bridge/branch.go`: dispatch and usage text for `merged-gate`.
- Tests: `internal/branchdelete/merged_gate_test.go`,
  `cmd/bridge/branch_merged_gate_test.go`.

## Verification

Targeted and package tests (all run in the isolated checkout):

```
go test ./internal/branchdelete -run 'TestMergedGate|TestTrueSwitch' -count=1 -timeout 120s
ok  github.com/stickland1101/bridge/internal/branchdelete

go test ./cmd/bridge -run 'TestBranchMergedGate|TestBranchGate' -count=1 -timeout 180s
ok  github.com/stickland1101/bridge/cmd/bridge

go test ./internal/branchdelete ./cmd/bridge -count=1 -timeout 300s
ok  github.com/stickland1101/bridge/internal/branchdelete  0.627s
ok  github.com/stickland1101/bridge/cmd/bridge             132.232s

go vet ./internal/branchdelete ./cmd/bridge
(no output)
```

## Smoke (real binary, disposable repo)

- Module: `bridge branch merged-gate` (built from this checkout).
- Fixture: `mktemp -d /tmp/branchmergedgate-20261223-XXXXXX`; disposable bare
  `remote.git` plus a working clone with `main`, `beta`, `fix/merged`
  (merged into `beta`) and `fix/unmerged` (not merged). No shared checkout and
  no production remote were used.
- Real upstream manifest: `BRANCH_DELETE_ENABLED=1 bridge branch shadow ...`
  produced manifest `bdm_a49899648c37e5bb1f8a1eb6` with tier `B fix/merged`
  (deletable), `D fix/unmerged` (not deletable), and `A` for `main`/`beta`.
- GateInput was assembled from that real manifest, the real shadow rows in the
  generated SQLite DB, real `git ls-remote` live heads, and real
  `git merge-base --is-ancestor` / `git rev-list --left-right --count` ancestry.
- Exact commands and raw results (paths abbreviated, no credentials):

```
env -u BRANCH_DELETE_TRUE_SWITCH bridge branch merged-gate -input gate-input.json -json
rc=0
{"shadow":true,"execute":false,"true_switch":false,"eligible":true,
 "would_delete":1,"merged_candidates":1,"merged_only":true,
 "reason":"all six gates passed for 1 merged candidate(s); execute remains unavailable",
 "gates":[all six ok=true]}

BRANCH_DELETE_TRUE_SWITCH=1 bridge branch merged-gate -input gate-input.json -json
rc=0
{"shadow":true,"execute":false,"true_switch":true,"eligible":true,
 "would_delete":1,"merged_candidates":1,"merged_only":true,
 "gates":[all six ok=true]}

BRANCH_DELETE_TRUE_SWITCH=1 bridge branch merged-gate -input gate-input-denied.json -json
rc=3
{"shadow":true,"execute":false,"true_switch":true,"eligible":false,
 "would_delete":0,"merged_candidates":1,"merged_only":true,
 "reason":"blocked by gates: denied-403-list",
 "gates":[...,{"gate":"denied-403-list","ok":false,"code":"denied-403","blocked":["fix/merged"]},...]}
```

- Ref safety: `remote.git` ref snapshot before and after was identical
  (`372004491fc66967d8eeb962f74e7cd33003584b6d5d40de6e08fed571059b08`);
  `diff` reported `REFS_UNCHANGED`. No branch was deleted or force-updated.

## Registration surface

- Registry: **none**. No new env var, switch, kill switch, or lifecycle row.
  The command reuses the existing branch-delete shadow/true-switch surfaces and
  only records `BRANCH_DELETE_TRUE_SWITCH`; no registry entry is required.
- Env: **none new**. `BRANCH_DELETE_TRUE_SWITCH` is read for reporting only and
  does not gate `merged-gate`.
- Dual-write: **none**. No DB write, no manifest/event/metric write; the smoke
  only reads the shadow DB produced by the existing `branch shadow` command.
- Conflict faces: the sibling branch-delete branches (`8db81ff3` shadow and
  `b7adf837` true-switch gate). This branch is based on `b7adf837` and touches
  `gate.go` only by extracting its existing six-gate list; `merged_gate.go`,
  `branch_merged_gate.go` and their tests are new files.
- Schema: **none**. No migration or table/column change.

## New problems

None found in this slice.
