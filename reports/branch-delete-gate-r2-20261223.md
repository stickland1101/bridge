BRANCH-DELETE-GATE-R2-DONE

# Six-gate branch-delete decision (shadow -> real), r2

Lane task: `BRANCH-DELETE-GATE-R2-DONE`, repo `bridge`, workdir `/work/bridge`.
Successor of cancelled lane 8361 (disk P0 TERM, not a model failure); the
predecessor branch was checked first and did not exist, so this is fresh work
from `origin/main`.

- Branch: `feat/branch-delete-gate-r2-20261223`
- Base: `origin/main` = `880dd982` (Merge PR #70 from beta)
- Code checkpoint: `e0899ed7` (pushed before this report)
- Worktree: `/work/bridge-bdg-r2-20261223` (isolated suffix, main checkout untouched)

## What changed

The trusted `/v1/delete-merged` execute path already proved ancestry and
protected integration refs. It now also evaluates the six use gates below
before the existing ancestry deny/allow path, writes the verdict as a real
`use.branch-delete-gate` audit row, and only turns that verdict into a denial
when the rollout flag is explicitly on.

| File | Change |
|---|---|
| `internal/credbroker/delete_gate.go` (new, 396 lines) | mode parsing, six-gate evaluation, PR/in-flight DB lookups, unique-commit count, gate audit row + enforce decision |
| `internal/credbroker/delete_merged.go` | wires `branchDeleteGate` into `serve` (execute only, after ancestry proof, before ancestry deny); adds lookup fields; gate detail carried into later rows |
| `internal/credbroker/audit.go` | `AuditLog.Writable()` for the audit gate (mirrors `Write`: a destination must actually be on and reachable) |
| `internal/credbroker/delete_gate_test.go` (new) | 10 acceptance tests (red first, then green) |
| `docs/lifecycle-registry.md` | env row + shadow lifecycle row; refreshed delete-merged line references |

No new route, no new table, no DDL, no parallel system: this is integrated into
the existing delete-merged handler.

## The six gates

Order is stable in the audit detail and in `Reason()`.

| Gate | Pass | Deny | Unknown |
|---|---|---|---|
| protected | `protectedDelete(ref)` false | ref matches a protected pattern | - |
| ancestry | merge-base proof against live main/beta | proof completed, not an ancestor | fetch/graph failure |
| pr | no non-terminal `changes` row for repo+branch | an open change row exists | `BRIDGE_DB`/table/read unavailable |
| inflight | no active `lanes` row | queued/dispatching/running/stalled/blocked/active | `BRIDGE_DB`/table/read unavailable |
| unique-content | 0 commits reachable from tip but not from fetched targets | >0 unique commits | target graph unavailable |
| audit | at least one audit destination writable | - | no writable destination |

Overall: any `deny` -> deny, else any `unknown` -> unknown, else pass.
`unknown` is never a pass. In enforce, deny and unknown both block.

The PR gate reads the bridge pipeline `changes` table (the bridge
PR-equivalent record; there is no GitHub PR table in this system). In-flight
reads the existing `lanes` table. Both are opened read-only
(`file:<BRIDGE_DB>?mode=ro`); the broker remains a reader, never a writer of
those tables. Unique content is a commit-graph count in the commit-only
verification mirror, not a blob diff: a proven ancestor is 0 by construction,
and an unmerged branch is measured with `rev-list --count <tip> --not <targets>`.

## Rollout flag

`BRIDGE_CRED_BRANCH_DELETE_GATE`:

- unset/empty/`shadow`/`0`/`off`/`false`/`no` -> **shadow** (default): evaluate
  and audit, never change the delete decision.
- `enforce`/`1`/`true`/`yes`/`on` -> enforce: deny or unknown blocks.
- `disabled`/`never`/`skip` -> no evaluation.
- any other value -> shadow (a typo can never silently enable enforcement or
  skip the gate).

## Registration surface

| Surface | Touched | Settlement |
|---|---|---|
| env | yes | `BRIDGE_CRED_BRANCH_DELETE_GATE` registered in `docs/lifecycle-registry.md` env table with default and file:line consumer; no deploy/systemd env file change (process env only, default shadow) |
| registry / lifecycle | yes | shadow row `branch-delete-six-gate-shadow`: owner `cred-broker`, exit = review 7 days then enforce or roll back, expiry `2026-12-28`; `python3 scripts/validate-lifecycle-registry.py` -> `GREEN ... rows=118 ... shadow=17`, rc=0 |
| schema / migration | no | reads existing `changes`/`lanes`; no DDL, no new table, no migration ledger entry |
| API surface | no new route | same admin-socket `/v1/delete-merged`; gate row is a new audit event, not a new endpoint |
| docs | yes | code comments + lifecycle registry row |

## Acceptance: fail first, then green

Red acceptance was written before the implementation (endpoint-level only, so
the failure was behavioural, not a compile error):

```
$ go test ./internal/credbroker -run 'TestBranchDeleteGate' -count=1
--- FAIL: TestBranchDeleteGateShadowIsDefaultAndRecordsRealRow
    no six-gate shadow audit row was written
--- FAIL: TestBranchDeleteGateShadowOpenPRWouldDenyButStillDeletes
    gate row = <nil>, want shadow
--- FAIL: TestBranchDeleteGateEnforceOpenPRDenies
    enforce open PR: status=200 body=map[deleted:true ...]
--- FAIL: TestBranchDeleteGateEnforceInFlightDenies
    enforce in-flight: status=200 body=map[deleted:true ...]
--- FAIL: TestBranchDeleteGateEnforceUnknownDenies
    enforce unknown: status=200 body=map[deleted:true ...]
--- FAIL: TestBranchDeleteGateEnforceAllPassDeletes
    gate row = <nil>, want allow/pass
--- FAIL: TestBranchDeleteGateUniqueContentShadow
    gate row = <nil>, want shadow
FAIL
```

The red script was never loosened. After implementation:

```
$ go test ./internal/credbroker -run 'TestBranchDeleteGate|TestDeleteGate|TestEvaluateDeleteGate|TestDefaultBranchDeleteLookups' -count=1
ok  	github.com/stickland1101/bridge/internal/credbroker	2.174s
```

New tests: shadow default + real row, protected beta, shadow open-PR verdict
without enforcement, enforce open-PR, enforce in-flight, enforce unknown,
enforce all-pass, unique-content on an unmerged branch, shadow merged-clean
pass, mode parsing, evaluator unknown-is-not-pass, default DB lookups
(repo `.git`/branch `refs/heads` variants, terminal states, missing DB).

## Whole-tree gate

```
$ go test ./internal/credbroker -count=1 -timeout 20m
ok  	github.com/stickland1101/bridge/internal/credbroker	41.077s

$ go test ./internal/branchcleanup ./internal/branchpolicy ./internal/branchlifecycle ./internal/branchsla -count=1
ok  	.../internal/branchcleanup	2.051s
ok  	.../internal/branchpolicy	0.006s
?   	.../internal/branchlifecycle	[no test files]
ok  	.../internal/branchsla	0.009s

$ go build ./...
build_rc=0

$ go vet ./...
vet_rc=0
```

## Real smoke (real binary, real admin socket)

Command: `/tmp/branch-delete-gate-r2-20261223/smoke/run.sh` (`smoke_rc=0`).
The harness is a fixture bare repo behind git smart HTTP (`git http-backend`
over CGI); the module under test is the real `cmd/cred-broker` binary built
from this branch, driven through its real 0600 admin unix socket with curl.
The upstream fixture is local; no real branch was touched. Full log:
`reports/branch-delete-gate-r2-20261223-smoke.log`.

Fixture: `main=67819143`, `beta=bed85ba1`, four merged branches at main,
`changes` has open rows for `fix/merged` and `fix/merged2`.

**A. shadow (default), open change on a merged branch**

```
$ curl -sS --unix-socket .../admin.sock -X POST .../v1/delete-merged \
    -d '{"mode":"manual","repo":"stickland1101/bridge","branch":"fix/merged","expected_head":"67819143..."}'
{"ok":true,"deleted":true,...}
fix/merged after shadow: '' (want empty)
{"event":"use.branch-delete-gate","decision":"shadow","result":"deny",
 "detail":"... gate=mode=shadow protected=pass ancestry=pass pr=deny inflight=pass
           unique-content=pass audit=pass overall=deny reason=pr unique_commits=0"}
```

The verdict is real and recorded, and the shadow still deletes.

**B. enforce**

```
fix/merged2 (open change):
{"code":"delete-denied","hint":"branch-delete gate denied: pr=deny",...}
fix/merged2 after enforce: '67819143...' (want 67819143...)

beta (protected):
{"code":"delete-denied","hint":"ref deletion is limited to merged fix/feat source branches; protected refs are never deletable",...}
beta after enforce: 'bed85ba1...' (want bed85ba1...)

fix/merged3 (clean):
{"ok":true,"deleted":true,...}
fix/merged3 after enforce: '' (want empty)
gate row: decision=allow ... overall=pass
```

**C. enforce with the fact source missing, then recovered**

```
fix/merged4 with BRIDGE_DB hidden:
{"code":"delete-denied","hint":"branch-delete gate denied: pr=unknown inflight=unknown",...}
fix/merged4 after unknown: '67819143...' (want 67819143...)

after restoring the DB:
{"ok":true,"deleted":true,...}
fix/merged4 after recovery: '' (want empty)
gate row: decision=allow ... overall=pass
```

Unknown fails closed and the same request succeeds once the source is back.

## New issues

None blocking. One maintenance note: the in-flight gate whitelists the current
active lane states (`queued/dispatching/running/stalled/blocked/active`). If
`lanelledger` ever adds a new active state, this list must grow with it,
otherwise a branch in that new state would grade as not in flight. The list is
covered by `TestDefaultBranchDeleteLookups`; there is no automatic enum
coupling today.

## Self-check

```
$ git ls-remote origin 'refs/heads/feat/branch-delete-gate-r2-20261223'
e0899ed7b7f3e3ceb92da2ffcfd89689c0f74e16	refs/heads/feat/branch-delete-gate-r2-20261223
```

Branch pushed; the code checkpoint is `e0899ed7` plus this report commit over `880dd982`.
Task branch only; no push to main. Marker is on line 1.
