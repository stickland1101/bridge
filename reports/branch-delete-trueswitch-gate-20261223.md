# branch-delete true switch 六门 fail-first (2026-12-23 lane)

Marker: `BRANCH-DELETE-TRUESWITCH-GATE-DONE`

Branch: `fix/branch-delete-trueswitch-gate-20261223` (isolated clone off
shadow head `8db81ff3`; shadow settlement `6a51e5a` is an ancestor).
Repo: `bridge`. Status: settled, **pending merge** (not complete until merged).

Scope: write the true-switch fail-first gate only. The true switch stays
default OFF, no real branch is deleted, and the 759 uncleaned branches are
untouched. This lane adds no execution path: an allowed decision still says
`execute=false`.

## What changed

- `internal/branchdelete/gate.go`: `BRANCH_DELETE_TRUE_SWITCH` (default OFF)
  plus `EvaluateTrueSwitch`, which runs six independent fail-closed gates:
  `shadow-reconcile`, `ancestry`, `protected-list`, `denied-403-list`,
  `rollback`, `audit-true-rows`. A truthy switch alone is never sufficient.
  Nil evidence slices (protected/denied/audit/rollback) mean "unavailable" and
  block; an explicitly empty slice means "checked and empty". The decision
  type has `Execute=false` with no code path that can set it true.
- `internal/branchdelete/gate_test.go`: fail-first table tests; each gate is
  individually mutated to prove it blocks on its own.
- `cmd/bridge/branch_gate.go` + `cmd/bridge/branch.go`: read-only
  `bridge branch gate -input GATE_INPUT.json [-json]`. Switch OFF exits 4
  before reading input. Exit 0 is only an eligibility proof, 3 means a gate
  blocked, 2 bad input, 1 read failure.
- `cmd/bridge/branch_gate_test.go`: real CLI function path for OFF, all-six
  allow, and denied-403 block.
- `docs/lifecycle-registry.md`: env row for `BRANCH_DELETE_TRUE_SWITCH` and a
  permanent kill-switch row; validator GREEN `rows=112`.

## Failing fixtures first

`gate_test.go` was written before `gate.go`. The first run was red:

```
internal/branchdelete/gate_test.go:11:32: undefined: GateInput
internal/branchdelete/gate_test.go:49:9: undefined: GateInput
internal/branchdelete/gate_test.go:59:24: undefined: AncestryProof
internal/branchdelete/gate_test.go:64:16: undefined: DeniedRef
internal/branchdelete/gate_test.go:66:16: undefined: AuditRow
FAIL github.com/stickland1101/bridge/internal/branchdelete [build failed]
```

After implementing the gate (and fixing one fixture timestamp that correctly
failed `audit-true-rows`), the same tests are green. No deletion code exists.

## Verification

- `go test ./internal/branchdelete -count=1` → ok rc=0
- `go test ./cmd/bridge -run 'TestBranchShadow|TestBranchGate' -count=1` → ok rc=0
- `go test ./internal/credbroker -run 'TestBranchDeleteShadow|TestDeleteMerged|TestProposeDelete' -count=1` → ok rc=0
- `go vet ./internal/branchdelete ./cmd/bridge` → rc=0
- `python3 scripts/validate-lifecycle-registry.py docs/lifecycle-registry.md`
  → GREEN rc=0 rows=112

## Smoke (real binary, real git, real shadow manifest)

Module: `cmd/bridge` branch gate + `internal/branchdelete` six-gate path.

Fixture: local bare remote with `beta`, `fix/merged` merged into `beta`,
`fix/unmerged` unmerged. The gate input was built from the **real** shadow CLI
manifest, the **real** `branch_delete_manifests` SQLite rows, live
`git for-each-ref` heads, manifest ancestry counts, and a real gate audit row.
No production remote, no credentials, no branch deleted.

Commands (session dir `$S=/tmp/branchgate-68a46c4c`, fixture `$D=$S/smoke`):

```
go build -o $S/bridge-smoke-bin ./cmd/bridge
BRANCH_DELETE_ENABLED=1 $S/bridge-smoke-bin branch shadow \
  -dir $D/work -remote origin -repo owner/demo.git -target beta \
  -db $D/bridge.db -json > $D/manifest.json
env -u BRANCH_DELETE_TRUE_SWITCH $S/bridge-smoke-bin branch gate \
  -input $D/gate-input.json -json
BRANCH_DELETE_TRUE_SWITCH=1 $S/bridge-smoke-bin branch gate \
  -input $D/gate-input.json -json
BRANCH_DELETE_TRUE_SWITCH=1 $S/bridge-smoke-bin branch gate \
  -input $D/gate-input-denied.json -json
```

Result (desensitized):

```
shadow_rows=3 live=3 deletable=1
off_rc=4 stderr_names_switch=True
on_rc=0 allowed=True execute=False gates=6 all_ok=True
denied_rc=3 allowed=False execute=False blocked_gate=['denied-403-list']
bare_refs_unchanged=True
```

`bare_refs_unchanged=True` is the sha256 of `git for-each-ref` on the bare
remote before/after all gate runs: zero deletion or ref movement.

## Registration surface

- registry: `docs/lifecycle-registry.md` gained the
  `BRANCH_DELETE_TRUE_SWITCH` env row and `branch-delete-true-switch-off`
  kill-switch row; validator GREEN rows=112.
- env: new `BRANCH_DELETE_TRUE_SWITCH`, default OFF, accepted truthy values
  `1/true/yes/on/execute`; it only unlocks evaluation, never a delete.
- 双写面: 无. The gate is pure read-only; it writes no DB rows, no audit rows
  and no metrics. `TrueGateAuditRows` only constructs rows for a future caller.
- 冲突面: see below.
- schema: 无. No migration, table, index or column change.

## Conflict surface

- `internal/branchdelete/`: based on the pending shadow branch
  (`8db81ff3`); merge the shadow batch first or this branch will conflict.
- `cmd/bridge/branch.go`: the shadow lane and this lane both touch the
  dispatch/usage block; the merge-lane-delete-branch lane also touches
  `branch.go` per the shadow settlement.
- `docs/lifecycle-registry.md`: hot shared registry file; rows are appended
  next to the existing branch-delete rows.
- No overlap with `internal/branchcleanup`, `internal/credbroker` or DB
  migrations.

## New issues

无.
