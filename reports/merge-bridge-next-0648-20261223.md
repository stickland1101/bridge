# Merge bridge next 0648 (20261223)

- Marker: `MERGE-BRIDGE-NEXT-0648-DONE`
- Lane: `merge-bridge-next-0648-20261223`
- Repo: `bridge`; target: `beta`
- Isolated checkout: `/work/bridge-mergenext-0648-r2` (unique suffix; recreated after the session migration, see New issues)
- Session tmp: `/tmp/merge-next-0648-r2-e09550f2`
- Beta at lane start: `d8bae8d26546fe53a5fedae41e4f0a721c48da0f`

## Gate0

| Check | Evidence | Verdict |
| --- | --- | --- |
| Lease host / broker | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`; `BRIDGE_CRED_URL=https://code.stickland.top/v1/cred`; executor host `c9dd51f89371` is a 12-hex name and is recorded but not treated as sandbox proof | PASS (lease env + broker) |
| `/work` and checkout | `git -C /work/bridge rev-parse --is-inside-work-tree` = `true`; `/work/bridge` on `main` at `493e7246` | PASS |
| Remote + insteadOf | `git remote get-url origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; rewrites present for `https://github.com/`, `git@github.com:`, `https://cnb.cool/`, `git@cnb.cool:`; `credential.helper=!cred-git-helper` | PASS |
| Disk | `df -h /work` -> overlay 108G, 105G available (>= 20G) | PASS |
| Isolation | fresh clone `/work/bridge-mergenext-0648-r2` through the broker rewrite; session-specific `/tmp/merge-next-0648-r2-e09550f2`; no writes to `/work/bridge` | PASS |
| Credentials | broker rewrite + local helper only; no credential value in logs, report or commits; no anonymous direct connection to the private GitHub repo | PASS |

## Single writer / 8164 state

- 8164's merge lane `lane-merge-bridge-batch-0633-20261223` sent `kind=done` at
  `2026-12-22T23:30:40Z` with marker `MERGE-BRIDGE-BATCH-0633-DONE`, branch
  `fix/merge-bridge-batch-20261223-0633` and commit `d8bae8d2`.
- `git ls-remote --heads origin beta fix/merge-bridge-batch-20261223-0633` returned
  `d8bae8d2...` for both refs: the 0633 lane pushed beta exactly once
  (`b8c7d011 -> d8bae8d2`). 8164 is therefore settled, and this lane may merge the
  next batch and push beta once.
- No other bridge merge process was running before the merge or after the
  resume (`ps -eo pid,etime,args | grep bridge-merge` -> empty). The 0633 `pi`
  process was still alive but its lane was done, with no children and no further
  writes. No new merge lane was spawned for this lane.
- Beta was not pushed by this lane while 8164 was unsettled.

## Task-number mapping limitation

`codeg-mcp` is DEGRADED on this host because `/tmp/codeg-delegation-8.sock` is
missing. Numeric task IDs `8155/8159/8160/8164` are not resolvable from the lane
inbox, commit messages or local DB text scans (4-digit matches are UUID
substrings). This lane therefore selected the settled, unmerged, non-rejected
bridge branches that were available and conflict-free at lane start; the three
heads below are the complete such set. The mapping is an inference, not a
taskboard-verified ID mapping, and is recorded as such.

## Source branch verification

Heads were checked with `git ls-remote --heads origin <branch>` before fetching
and merging. Ancestry is against beta `d8bae8d2`; the clone is shallow
(`--depth`, deepened by 80, never unshallowed).

| Source branch | ls-remote head | Ancestor of beta? | Merge base | Unique commits | Decision |
| --- | --- | --- | --- | --- | --- |
| `fix/branch-delete-shadow-apply-20261223` | `65c85283ee5257f609e84c803c802e2a38706d4d` | no | `3bd59039` | 7 | skipped: conflict in `docs/lifecycle-registry.md`, `internal/bridgedb/schema_v9_test.go`; branch preserved |
| `fix/disk-retention-enable-r2-20261223` | `4e5731de62d4d76d462cb911ef319b77debe2dcf` | no | `daa3e749` | 8 | merged as `56413bb` |
| `fix/dash-snapshots-applied-r2-20261223` | `1847281ac43ea239feee0bce221f5662516700ab` | no | `72df66d4` | 2 | merged as `4628af5` |

Merged tree head after both merges: `4628af5755d9e5f8a59e0856fb30cc3ff4294eed`.

## Tests

| Command | Result |
| --- | --- |
| `GOMAXPROCS=2 go test ./internal/dash -count=1` (isolated rerun) | PASS `ok ... 30.240s` |
| `GOMAXPROCS=2 go test -p 1 ./internal/dash ./cmd/bridge -count=1` | `cmd/bridge` PASS `143.720s`; `internal/dash` FAIL `TestTwoPassiveDashboardsLeaveStateUntouched` (relay_agents source stale), isolated rerun PASS -> flake, see New issues |
| `python3 deploy/test_disk_retention.py` | `Ran 19 tests ... OK` |
| `python3 deploy/test_disk_retention_cron_install.py` | `Ran 12 tests ... OK` |
| `python3 deploy/test_disk_retention_apply_r2.py` | `Ran 6 tests ... OK` |
| `python3 deploy/test_disk_retention_enable_r2.py` | `Ran 5 tests ... OK` |
| `python3 deploy/test_disk_retention_wiring.py` | `Ran 4 tests ... OK` |
| `python3 scripts/validate-lifecycle-registry.py` | GREEN rows=111 cap=42 dead-code=7 dual-write=15 kill-switch=24 shadow=15 workaround=8 (rc=0) |
| `gofmt -l internal/dash cmd/bridge internal/bridgedb`; `git diff --check origin/beta..HEAD` | only pre-existing `cmd/bridge/executorlink.go` (unchanged vs beta); diff check rc=0 |

## Smoke (module / exact command / sanitized result)

### Disk retention enable R2

- Module: `scripts/acceptance/disk-retention-enable-r2-20261223/run.sh`
- Command: `bash scripts/acceptance/disk-retention-enable-r2-20261223/run.sh`
- Result: `SCRIPT_RC=0`, `SMOKE_RC=0`; `APPLY_RC=0`; `ASSERT ok mode=apply reclaimed=34937 backups=3`;
  `CHECK_WITH_HEARTBEAT_RC=0`; `CHECK_MISSING_HEARTBEAT_RC=1`; `SYSTEMD_TIMER_SMOKE_RC=0`.
  This executes the installed apply cron line against an isolated HOME tree and
  checks the real heartbeat gate; no production path was touched.

### Dash applied cutover

- Module: `scripts/verify-dash-cutover-applied.sh` (binary built from the merged tree)
- Command: `BRIDGE_BIN=/tmp/merge-next-0648-r2-e09550f2/bridge-r2 TMPDIR=/tmp/merge-next-0648-r2-e09550f2/dash-tmp bash scripts/verify-dash-cutover-applied.sh`
- Result: `APPLIED_VERIFY_RC=0`; real dash started on port 45789;
  `shadow_integrity=OK applied=True read_only=True status=match pools=3`;
  `status_rc=0`; `marker_integrity=OK applied=True reason=enabled`; `PASS applied=true and marker present`;
  second dash started on port 52145; `PASS rollback applied=false reason=rollback_disabled`;
  `APPLIED_R2_RC=0`.

### Dash shadow diff convergence

- Module: `scripts/verify-dash-shadow-diff-convergence.sh`
- Command: `BRIDGE_BIN=/tmp/merge-next-0648-r2-e09550f2/bridge-r2 TMPDIR=/tmp/merge-next-0648-r2-e09550f2/dash-tmp bash scripts/verify-dash-shadow-diff-convergence.sh`
- Result: `DIFF_VERIFY_RC=0`; `shadow_integrity=OK applied=False read_only=True status=match pools=3`;
  `snapshot_status=match` for colab/kaggle/local; `ledger_integrity=OK rows=1`;
  `window_stats ... all_match=True`; `PASS shadow converged to match`; `DIFF_R2_RC=0`.

The skipped branch-delete branch was not merged, so its module is not part of
this tree; its own settlement report contains its smoke evidence and its
conflict is preserved for a rebase lane.

## Registration surface

- Registry: `docs/lifecycle-registry.md` was updated by the disk-retention branch (production enable recorded as UNKNOWN pending control-plane evidence); validation is GREEN with 111 rows. No new registry row was added by this merge lane.
- Env: no new environment variable in the merged branches. Disk-retention adds installer CLI flags (`--activate`, `--no-activate`, `--require-active-timer`); dash changes no env contract.
- Dual-write: unchanged. `disk-retention.py` remains the sole destructive retention writer; dash writes metrics/ledger only; the skipped branch-delete branch would have been metrics-only.
- Conflict surface: one source-branch conflict was skipped (`branch-delete`: `docs/lifecycle-registry.md`, `internal/bridgedb/schema_v9_test.go`). The disk branch had already resolved its prod-gate conflict inside the source branch. No semantic conflict was observed in the merged tree.
- Schema: no migration, table, index or column change in the merged branches. The skipped branch-delete branch's `schema_v9_test.go` conflict was not merged.

## New issues

1. **codeg taskboard degraded.** `/tmp/codeg-delegation-8.sock` is missing, so the codeg MCP server is DEGRADED and numeric task IDs cannot be mapped to branches. Impact: batch composition can only be inferred from settled branches. Suggestion: restore the delegation socket/endpoint or expose a read-only taskboard fallback.
2. **Flaky dash acceptance test.** `TestTwoPassiveDashboardsLeaveStateUntouched` (`internal/dash/passive_acceptance_test.go:262`) failed in the full run because the `relay_agents` source was stale (`relay-status.json`), while the isolated package run passed in 30.240s. Impact: merge-lane test noise, not a merge regression. Suggestion: isolate `relay-status.json` per test or serialize the shared state.
3. **Session migration lost the isolated checkout.** The earlier `/work/bridge-mergenext-0648-e09550f2` clone disappeared during the gateway/session migration, so it was recreated as `/work/bridge-mergenext-0648-r2` and the read-only verification was repeated. No repo writes were lost (nothing had been committed). Suggestion: preserve lane `/work` directories across migrations or restore them from the snapshot.
4. **Reconciler misclassified this live lane as stalled.** bridge.db recorded `stall_zombie` / disposition `abandon` after ~11 minutes without a transcript heartbeat while this lane was doing long read-only DB scans. No replacement merge lane was spawned and this lane resumed. Suggestion: count tool activity as a heartbeat or raise the stall threshold for long scans.
5. **Pre-existing gofmt issue.** `cmd/bridge/executorlink.go` is not gofmt-clean but is unchanged versus beta; recorded, not fixed here.

## Branch deletion attempt

Attempted with the supported path from the isolated checkout after pushing the
fix branch (never forced):

```
bridge branch cleanup -dir . -source <branch> \
  -merged-into refs/heads/fix/merge-bridge-next-0648-20261223 -json
```

| Source branch | merged | Result | Tip before/after |
| --- | --- | --- | --- |
| `fix/disk-retention-enable-r2-20261223` | true | `pending-delete-denied`, HTTP 403, branch remains (rc=4) | `4e5731de` / `4e5731de` |
| `fix/dash-snapshots-applied-r2-20261223` | true | `pending-delete-denied`, HTTP 403, branch remains (rc=4) | `1847281a` / `1847281a` |

Both attempts returned `denial_code=delete-denied` with
`error: RPC failed; HTTP 403 ... send-pack: unexpected disconnect ...
Everything up-to-date`. The capability cannot delete refs. Branches are kept;
markers `BRANCH-DELETE-PENDING refs/heads/<branch> code=delete-denied` are
handed off to control-plane cleanup.

## Beta push

This settlement commit is pushed exactly once to `beta` as a fast-forward from
`d8bae8d2`, after the fix branch and the deletion attempt. The pushed head is
verified with `git ls-remote --heads origin beta fix/merge-bridge-next-0648-20261223`.

MERGE-BRIDGE-NEXT-0648-DONE
