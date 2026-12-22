# branch-delete shadow-r2 (20261223)

- Task: `fix/branch-delete-shadow-r2-20261223`
- Marker: `BRANCH-DELETE-SHADOW-R2-DONE`
- Repo: `bridge`
- Base: `fix/branch-delete-shadow-apply-20261223` @ `65c85283`
  (settled stack: shadow -> true-switch gate -> merged-gate -> shadow-apply)
- Context checked first: `8160` shadow-apply is settled (report says
  settled-pending-merge). Its known `LatestEvents` masking issue is recorded,
  not touched here. This lane changes no six-gate semantics.
- Status: settled, **pending merge** (branch pushed; nothing merged by this lane).

## Slice and non-goals

One slice only: the **merged-not-deleted list** decided on two facets,
`ancestry` and `protected-list`.

- The list is the input (`branch`, `expected_head`, `live_head`).
- Ancestry is recomputed locally for each candidate (`git rev-list
  --left-right --count target...candidate`, `ahead == 0` required); a caller
  assertion is never trusted and a missing object is an error, never a lazy
  fetch.
- Protection combines the built-in patterns, the explicit policy list and the
  target ref itself.
- The true delete switch is recorded but never required or able to change an
  action. `execute` is a literal `false` in every decision.

Non-goals: no 403/rollback/audit-true gate in this slice, no true-switch flip,
no deletion, no push/force-update, no remote branch deletion, no DB or metrics
write, no schema migration, no inventory rewrite.

## Implementation

- `internal/branchdelete/shadow_r2.go`: `EvaluateMergedListShadow(R2Input,
  R2Options) R2Decision`. Per candidate it fails closed on head-lock mismatch,
  missing head, unavailable target, nil/failed/negative ancestry, or
  protection. It emits `would-delete-shadow` only for a verified ancestor that
  is unprotected; everything else is `hold` with `blocked_by`. The effective
  protected list is sorted and de-duplicated; `Eligible` requires a non-empty
  list with zero holds.
- `cmd/bridge/branch_shadow_r2.go`: new read-only CLI
  `bridge branch shadow-r2 -input R2_INPUT.json [-dir GIT_DIR] [-target REF]
  [-protected NAMES] [-json]`. `BRANCH_DELETE_ENABLED` gates it (default OFF,
  rc4 before reading input or running git). It resolves the target ref and
  refuses a caller target head that drifted from it. No `-apply` flag exists.
- `cmd/bridge/branch.go`: dispatch and usage text.
- Tests: `internal/branchdelete/shadow_r2_test.go`,
  `cmd/bridge/branch_shadow_r2_test.go` (real disposable git repo for
  ancestry, protected holds, true-switch-on still `execute=false`, switch-off
  zero work, bad input).

## Verification

Run in the isolated checkout `/work/bridge-branchdel2`:

```
$ go vet ./internal/branchdelete ./cmd/bridge
(no output; rc=0)

$ go test ./internal/branchdelete ./cmd/bridge -count=1 -timeout 600s
ok  github.com/stickland1101/bridge/internal/branchdelete  0.219s
ok  github.com/stickland1101/bridge/cmd/bridge             84.469s
```

## Smoke (real binary, disposable repo)

- Module: `bridge branch shadow-r2` (binary built from this checkout).
- Fixture: disposable bare remote plus working clone under
  `/tmp/branchdel2-bd7cb453/smoke`; `main` advanced after the merged branch
  was created, `fix/unmerged` is ahead, `live/prod` matches a built-in
  protected pattern. No production remote and no shared checkout.

```
$ git init -q --bare $SMOKE/remote.git
$ git clone -q $SMOKE/remote.git $SMOKE/work && cd $SMOKE/work
$ git checkout -q -b main
$ git commit -q --allow-empty -m base && git push -q origin HEAD:main
$ git branch fix/merged HEAD && git branch live/prod HEAD
$ git commit -q --allow-empty -m advance && git push -q origin main
$ git checkout -q -b fix/unmerged
$ git commit -q --allow-empty -m unmerged && git push -q origin fix/unmerged
$ git checkout -q main
$ git show-ref | sort > refs-before.txt
$ BRANCH_DELETE_ENABLED=1 BRANCH_DELETE_TRUE_SWITCH=1 \
    $BIN branch shadow-r2 -input $SMOKE/r2-input.json -dir $SMOKE/work -json > $SMOKE/r2-out.json
rc=3
$ git show-ref | sort > refs-after.txt
$ diff refs-before.txt refs-after.txt
(no output: REFS=UNCHANGED)
```

Raw result lines (sanitized; no credentials involved):

```
RC=3 REFS=UNCHANGED EXECUTE=False TRUE_SWITCH=True ELIGIBLE=False WOULD=1 HELD=2
ITEM fix/merged action=would-delete-shadow ahead=0 behind=1 blocked_by= protected_by=
ITEM fix/unmerged action=hold ahead=1 behind=0 blocked_by=ancestry protected_by=
ITEM live/prod action=hold ahead=0 behind=0 blocked_by=protected-list protected_by=built-in-pattern
PROTECTED live/prod,main
```

The true switch was ON and the plan still had `execute=false`; the merged
candidate was planned in shadow only and no ref changed.

## Real merged-not-deleted list run (read-only)

Live heads were read with the broker remote (`git ls-remote --heads origin`,
379 heads) and the target `main` was `493e724`. All live branches were fed as
candidates with `expected_head == live_head`, so the would-delete set is the
merged-not-deleted list by construction.

```
$ BRANCH_DELETE_ENABLED=1 BRANCH_DELETE_TRUE_SWITCH=1 \
    bridge branch shadow-r2 -input real-input.json -dir /work/bridge-branchdel2 -json
rc=3

execute=False true_switch=True eligible=False candidates=379 merged=48
would_delete=48 held=331
holds: ancestry=329, protected-list=2
protected: [beta, main]
```

Reconciliation with the settled inventory snapshot (`8121`):

```
inventory=48 live=48 same_set=True only_inventory=[] only_live=[]
```

The live head count moved from the inventory snapshot (356 -> 379), but the
48-branch merged-not-deleted set is exactly the same. This run only executed
git read commands and wrote stdout; it made no ref, DB or audit write.

## Registration surface

| Surface | Change | Reason |
|---|---|---|
| registry | none new | reuses the existing branch-delete shadow lifecycle row and kill switch; a CLI subcommand is not a new lifecycle state or consumer |
| env | none new | reuses `BRANCH_DELETE_ENABLED`; `BRANCH_DELETE_TRUE_SWITCH` is recorded only and never required |
| dual-write | none | no DB, metrics, manifest, event or audit write; JSON goes to stdout only |
| conflict surface | `cmd/bridge/branch.go` dispatch/usage | shared hot spot with the sibling branch-delete lanes; stacked base is shadow-apply `65c85283`, so merge the shadow -> true-switch -> merged-gate -> shadow-apply batch first if split |
| schema | none | no DB, migration, table, index or column change |

## New issues

None found in this slice. No `lane_notify` blocked/milestone event was needed.

## Self-check

Checkpoint `f12fa7c5` was pushed before this report. The final pushed head is
re-read with `git ls-remote` immediately before `lane_notify done`, and that
head is the one passed to the event.

BRANCH-DELETE-SHADOW-R2-DONE
