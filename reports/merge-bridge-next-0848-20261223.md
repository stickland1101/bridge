# Merge bridge next 0848 (20261223)

- Marker: `MERGE-BRIDGE-NEXT-0848-DONE`
- Lane: `fix/merge-bridge-next-0848-20261223`
- Repo: `bridge`; target: `beta`
- Isolated checkout: `/work/bridge-merge-bridge-next-0848-0848` (fresh broker clone; re-created after the session migration, see New issues)
- Session tmp: `/tmp/merge-bridge-next-0848-0848`
- Beta at lane start: `b30a096e78295dfa1208caa0b090438dedebb6a2` (`ls-remote` authoritative; prompt's d8bae8d was stale)

## Gate0

| Check | Evidence | Verdict |
| --- | --- | --- |
| Lease host / broker | Initial host `ca56b1c46ba0`; after session migration `b7ee6bd610a4`. Neither is `hcss-ecs-47d5`; hostname is recorded but not treated as sole sandbox proof. Credentials come from the capability broker. | PASS |
| `/work` and checkout | `/work` exists; isolated clone at `/work/bridge-merge-bridge-next-0848-0848`; shared `/work/bridge` was not used for writes. | PASS |
| Remote + insteadOf | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; rewrites present for `https://github.com/`, `git@github.com:`, `https://cnb.cool/`, `git@cnb.cool:`. No manual rewrite was needed. | PASS |
| Disk | `df -h /work` at start: overlay 108G, 105G available; after migration: 106G available (both >= 20G). | PASS |
| Isolation | Fresh clone through the broker remote, unique lane suffix, session-specific `/tmp`; no shared checkout writes. | PASS |
| Credentials | Broker rewrite + local credential helper only; no credential value in logs, report or commits; no anonymous direct GitHub access. | PASS |

## Source branch verification

Heads checked with `git ls-remote --heads origin <branch>` before fetching/merging.
All five heads were non-ancestors of beta and had unique commits > 0. The clone is
full (not shallow); no `--no-filter`, `--unshallow` or `--find-object` was used.

| Source branch (task id) | ls-remote head | Ancestor of beta? | Merge base | Unique commits | Marker / smoke in settlement | Decision |
| --- | --- | --- | --- | --- | --- | --- |
| `fix/channel-health-wiring-0803-20261223` (8199) | `c155d7a62f93f271e8138f446596bf28f344fe42` | no | `493e7246` | 6 (beta side 43) | `CHANNEL-HEALTH-WIRING-0803-DONE`; report has real router/channel-health smoke commands and rc | **SKIP (conflict)** in `internal/bridgedb/migration_ledger.go`; branch preserved |
| `fix/task-tracking-s0-wire-0803-20261223` (8200) | `6fa2922891ab7052261ee8cde47e139b315e021d` | no | `493e7246` | 3 (beta side 43) | `TASK-TRACKING-S0-WIRE-0803-DONE`; report has real SQLite rates acceptance | **SKIP (conflict)** in `cmd/bridge/main.go`; branch preserved |
| `fix/dash-cutover-solidify-r2-0803-20261223` (8202) | `1bb93a4e583b325c841b86f1ba5661f77802c796` | no | `1847281a` | 5 (beta side 38) | `DASH-CUTOVER-SOLIDIFY-R2-0803-DONE`; report has real dash/HTTP/registry smoke | **PASS**, merged as `5b8d8652` |
| `fix/task-tracking-s1-shadow-diff-r2-0803-20261223` (8203) | `af64008fe8f37ae4bf8e33607a6fa714e793b7f2` | no | `493e7246` | 2 (beta side 43) | `TASK-TRACKING-S1-SHADOW-DIFF-R2-0803-DONE`; acceptance script included | **PASS**, merged as `62204ee1` |
| `fix/relay-supply-r6-0818-20261223` (8205) | **UNKNOWN for this exact name: not advertised.** Equivalent branch `fix/relay-supply-r6-20261223` = `3989951d7283b93d028359391a34ce19fc3e58fe` | no | `493e7246` | 2 (beta side 43) | `RELAY-SUPPLY-R6-0818-DONE`; report and `smoke.sh` included | **PASS by marker-matched branch**, merged as `3898d918`; exact task-name mapping is not taskboard-verified |

Merged tree head after the three merges: `3898d918b09f40e6449d6d3d3bc47fe3e3e10751`.
Ancestry re-check from the re-cloned tree: `git merge-base --is-ancestor <head> HEAD`
returned rc=0 for `1bb93a4e`, `af64008f`, `3989951d`.

## Merge results

Started from `origin/beta@b30a096e`, sequential `--no-ff` merges:

```text
# channel-health
CONFLICT (content): Merge conflict in internal/bridgedb/migration_ledger.go
merge_rc=1 -> git merge --abort

# task-tracking-s0
CONFLICT (content): Merge conflict in cmd/bridge/main.go
merge_rc=1 -> git merge --abort

# dash-cutover-solidify-r2
merge_rc=0 head=5b8d8652

# task-tracking-s1-shadow-diff-r2
merge_rc=0 head=62204ee1

# relay-supply-r6
merge_rc=0 head=3898d918
```

After the three merges, `git merge-tree --write-tree HEAD <skipped-head>` still
returned rc=1 for both skipped branches with the same conflicted files
(`migration_ledger.go`, `cmd/bridge/main.go`). No conflict was force-resolved.

## Build / vet / tests

All run in the isolated checkout at `3898d918` before the migration:

| Module | Exact command | Result |
| --- | --- | --- |
| Whole tree build | `go build ./...` | `build_rc=0` |
| Whole tree vet | `go vet ./...` | `vet_rc=0` |
| Affected Go packages | `go test ./internal/dash ./internal/bridgedb ./cmd/bridge -count=1 -timeout 900s` | rc=0; `ok internal/dash 24.824s`, `ok internal/bridgedb 15.676s`, `ok cmd/bridge 79.798s` |

## Smoke (module + exact command + result)

Each merged module was exercised with a real startup/critical path, not only unit tests:

| Module | Exact command | Result excerpt | Verdict |
| --- | --- | --- | --- |
| dash shadow-diff (real dash fixture, HTTP `/api/state`, JSONL ledger) | `TMPDIR=/tmp/merge-bridge-next-0848-0848/tmp bash scripts/verify-dash-shadow-diff-convergence.sh` | `BUILD_RC=0`; `snapshot_wait_status=match`; `shadow_integrity=OK applied=False read_only=True status=match pools=3`; `ledger_integrity=OK rows=1`; `PASS shadow converged to match`; `DIFF_VERIFY_RC=0`; script rc=0 | **PASS** |
| task-tracking S1 shadow diff (real SQLite fixtures; fail-first) | `TMPDIR=/tmp/merge-bridge-next-0848-0848/tmp bash scripts/acceptance/task-tracking-s1-shadow-diff-20261223/run.sh --self-test` | `SUMMARY[current] pass=0 fail=5 skip=1 overall=FAIL`; `SUMMARY[target] pass=6 fail=0 skip=0 overall=PASS`; `SELF-TEST current_fail=5 target_fail=0 RESULT=PASS`; rc=0 | **PASS** |
| relay supply (real `collect-dash` write + real `bridge db supply` CLI) | `TMPDIR=/tmp/merge-bridge-next-0848-0848/tmp bash scripts/acceptance/relay-supply-r6-20261223/smoke.sh` | `build_rc=0`; `collect_rc=0`; fresh `colab=3 kaggle=3 resident=3`; `fresh_max_age_rc=0`; unobserved -> `kaggle=UNKNOWN`, `unobserved_max_age_rc=1`; missing row -> `kaggle=UNKNOWN`, `missing_max_age_rc=1`; `SMOKE_RC=0`; script rc=0 | **PASS** |

The skipped branches' own modules were not merged, so they are not smoked in
this tree; their settlement reports contain their own smoke evidence.

## Registration surface

| Branch | Registry / env | Dual-write | Schema / table | Conflict surface |
| --- | --- | --- | --- | --- |
| dash-cutover-solidify-r2 | `docs/lifecycle-registry.md` updated with `BRIDGE_DASH_DB_READ_ENABLE` / `BRIDGE_DASH_DB_READ_DISABLED` and shadow/kill-switch rows. Both env switches are passed through compose, `run-control-docker.sh`, systemd, keepalive and `control.env.example`. | Read-only dash shadow ledger; no authority/task dual write. | No DDL, migration, table or column change; only deploy wiring and verification script. | None in this merge. Touches registry, deploy forms, dash verification script and a dash deploy test. |
| task-tracking-s1-shadow-diff-r2 | **None**: no lifecycle row, env or flag; script + report only. | **None**: the acceptance asserts plan/diff/exit are views and no trigger writes between authority and observations. | **None in production**: target shape exists only in the self-test fixture; no production DDL applied. | Authority `tasks` vs `task_observations`; PLAN export vs diff criteria; UNKNOWN vs inner-join drops. No conflict in this merge. |
| relay-supply-r6 | **None**: no new pool/zone/provider, CLI command or registry row; `RequiredSupplyPools` is a single source of truth over existing pools. | **None**: read/gate path only; collection write semantics unchanged. | **Unchanged**: no new table/column/migration; `pool_watermark` and `supply_alerts` definitions untouched. | Supply watermark read/gate vs collection writer. No conflict in this merge. |
| channel-health-wiring (skipped) | Not merged; its settlement touched schema verification/ledger surfaces. | Not merged. | Not merged: conflict was in the migration ledger. | **Settled-unmerged conflict** with current beta. |
| task-tracking-s0-wire (skipped) | Not merged; its settlement adds task-rate CLI/package surfaces. | Not merged. | Not merged. | **Settled-unmerged conflict** with current beta in `cmd/bridge/main.go`. |

Task-name mapping debt: `fix/relay-supply-r6-0818-20261223` is not a remote ref;
the marker-matched branch is `fix/relay-supply-r6-20261223`. No taskboard was
available to verify the numeric id, so this mapping is inferred from the marker,
not asserted as authoritative.

## READINESS light table

| Resource | Present / shape | Behaviour when absent, empty or old | Debt |
| --- | --- | --- | --- |
| Broker remote | Present; GitHub/cnb rewrites complete | Would retry with existing rewrite; never anonymous direct access | none |
| `/work` + isolated clone | Present at start; clone was lost during session migration | Re-cloned the already-pushed lane head `3898d918`; no work was redone beyond restoring the checkout | migration durability |
| Beta | `b30a096e`; older than task prompt's d8bae8d | `ls-remote` treated as truth; task prompt value was not used | prompt staleness |
| Five source branches | Four exact names present; relay exact name absent | Relay matched by settlement marker; reported as inferred, not silently substituted | taskboard mapping UNKNOWN |
| Go toolchain | `go1.27.5`; build/vet passed | n/a | none |
| SQLite / dash fixtures | Scripts create disposable DB/fixture | Empty or missing tables are explicit UNKNOWN/FAIL, never zero | none |
| Production systemd / dash DB / port 8090 | Not readable in this lease | Production active state and deployment are **UNKNOWN**, not PASS | P0 deployment evidence UNKNOWN |
| Branch deletion capability | Reachable but denied | HTTP 403 `delete-denied`; branches remain; hand off to control-plane cleanup | PENDING |

No new P0 was introduced by this merge. P0-class production deploy/active
evidence remains UNKNOWN because the lease has no production scheduler, DB or
dash endpoint; no cold-start or live-shape claim is made.

## New issues

1. **Session migration lost the isolated checkout.** `/work/bridge-merge-bridge-next-0848-0848` disappeared after the gateway/session migration. It was re-cloned from the broker at the already-pushed lane head `3898d918`; build, vet, tests and smokes were recorded before the migration at exactly that head. Suggestion: preserve lane `/work` directories across migrations.
2. **Source branch deletion is denied.** All three merged source branches returned `pending-delete-denied`, HTTP 403, `denial_code=delete-denied`, rc=4. They remain at their pre-delete tips and are handed to control-plane cleanup.
3. **Relay branch name mismatch.** The task named `fix/relay-supply-r6-0818-20261223`, but only `fix/relay-supply-r6-20261223` exists; it carries marker `RELAY-SUPPLY-R6-0818-DONE`. Mapping is marker-based and not taskboard-verified.
4. **Two settled branches remain unmerged.** channel-health-wiring and task-tracking-s0-wire still conflict after the other merges; they need rebase lanes.
5. **Dash smoke wording is stale, not a failure.** `verify-dash-shadow-diff-convergence.sh` printed `unexpected: ledger flag accepted` because the flag is now wired (the fail-first expectation is outdated), but ledger integrity and convergence both passed with rc=0.

## Branch deletion attempt

Attempted with the supported tool from the isolated checkout, using the pushed
lane branch as the integration ref:

```text
bridge branch cleanup -dir . -source refs/heads/<source> \
  -merged-into refs/heads/fix/merge-bridge-next-0848-20261223 -json
```

| Source branch | merged | Result | Tip before/after |
| --- | --- | --- | --- |
| `fix/dash-cutover-solidify-r2-0803-20261223` | true | `pending-delete-denied`, HTTP 403, branch remains (rc=4) | `1bb93a4e` / `1bb93a4e` |
| `fix/task-tracking-s1-shadow-diff-r2-0803-20261223` | true | `pending-delete-denied`, HTTP 403, branch remains (rc=4) | `af64008f` / `af64008f` |
| `fix/relay-supply-r6-20261223` | true | `pending-delete-denied`, HTTP 403, branch remains (rc=4) | `3989951d` / `3989951d` |

Integration tip for all three checks: `3898d918`. Error text:
`error: RPC failed; HTTP 403 ... send-pack: unexpected disconnect ...
Everything up-to-date`. Markers handed off:
`BRANCH-DELETE-PENDING refs/heads/<branch> code=delete-denied`.

## Beta push

This settlement commit is pushed exactly once to `beta` as a fast-forward from
`b30a096e`, on top of merge head `3898d918`. The pushed head is verified with
`git ls-remote --heads origin beta` and reported in the lane `done` notification.

MERGE-BRIDGE-NEXT-0848-DONE
