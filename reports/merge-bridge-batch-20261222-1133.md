# merge bridge batch 2026-12-22 11:33: 7784 + 7788 -> beta

Marker: `MERGE-BRIDGE-BATCH-1133-DONE`
Task branch: `fix/merge-bridge-batch-20261222-1133`
Frozen beta head: `9b9a9b96732606662017731c29099b5b43fe1ffd`
Beta baseline at start / rollback point: `8c340b969a0c7e6d42dacdfe2ceabefc408f2f32`
Main baseline (not pushed): `af26006a53dcc0b2cd74ab1ff2c472c0f399f224`

Sources merged:
- 7784 `fix/pipeline-wiring-20261222` @ `6e9b91e539c495acb17aaef510c16ad8465a997c`
- 7788 `fix/lane-queue-rows-20261222` @ `48d65e0bb4f410d966487bf555192d2fe135fe6d`

Verdict: merge/build/vet/real smokes **PASS**; beta was fast-forwarded and pushed
exactly once. `scripts/validate-lifecycle-registry.py` is **RED rc=1 on a pre-existing
beta baseline defect** (7783 row `disk-retention-dryrun-owner` expires 2026-12-29,
8d after 2026-12-21, shadow cap 7d); this merge did not touch that row. Docker is
absent on this host: Docker-specific checks are **UNKNOWN**, not PASS.

## 1. Gate0 positive checks

```text
control-plane mapping: hcss-ecs-47d5 <-> /work/bridge (workspace_info)
executor hostname: 20efa752682d ; /work exists (git worktree)
df -h /work /: 108G size, 105G available (4% used) -> >= 20G gate PASS
origin: https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
credential.helper=!cred-git-helper; insteadOf github.com -> code.stickland.top broker
isolated worktree: /work/bridge-merge1133-180d81c1 (unique suffix 180d81c1)
session tmp: /tmp/merge-bridge-1133-180d81c1/{logs,tmp,smoke}
```

No credential value was read/logged/committed. No `--no-filter`, `--unshallow`,
`--find-object`, or bulk blob comparison was used. Branch fetch used explicit
refspecs with `--filter=tree:0`.

## 2. Pre-merge verification and conflict pre-check

Remote heads checked with `git ls-remote origin` before merge (all matched task):

```text
8c340b969a0c7e6d42dacdfe2ceabefc408f2f32  refs/heads/beta
af26006a53dcc0b2cd74ab1ff2c472c0f399f224  refs/heads/main
6e9b91e539c495acb17aaef510c16ad8465a997c  refs/heads/fix/pipeline-wiring-20261222
48d65e0bb4f410d966487bf555192d2fe135fe6d  refs/heads/fix/lane-queue-rows-20261222
```

Unique work commits on each source (non-zero):
- 7784: 2 commits above `af26006a` (`f0f588e0`, `6e9b91e5`).
- 7788: 1 commit above `af26006a` (`48d65e0b`).
- `git rev-list beta..branch` prints 3 / 2 because the shared `.git/shallow`
  boundary is `af26006a` (grafted); this is a shallow traversal artifact, not an
  extra source change. `33067f60` (previous beta) and `af26006a` have identical trees
  (`git diff --name-only 33067f60 af26006a` = 0 files), and `33067f60` is an ancestor
  of beta, so merges were computed with explicit `--merge-base=af26006a` via
  `git merge-tree --write-tree`.

Smoke sections reviewed before merge:
- 7784 `reports/pipeline-wiring-20261222.md` has smoke section with installer,
  `PIPELINE_ENABLED` serve --once two-state, promote/delete-merged, deploy dry-run,
  cold-start, Docker UNKNOWN.
- 7788 `reports/lane-queue-rows-20261222.md` has smoke section with executable
  `scripts/lane-queue-no-dispatch-growth-smoke.sh`.

Conflict pre-check (file-name intersection vs beta):
- 7784 overlaps beta only on `docs/lifecycle-registry.md` (beta changed the existing
  `disk-retention-dryrun-owner` row; 7784 appends env table + kill-switch rows +
  workaround row). Semantic union = keep beta retention row + add all 23 env rows
  and both kill-switch rows; clean auto-union, validated by inspection.
- 7788 overlaps beta on **0 files**; 7784 vs 7788 overlap **0 files**.
- `git merge-tree --write-tree --merge-base=af26006a` for both merges returned rc=0.

Beta was rechecked via `ls-remote` immediately before push: still
`8c340b969a0c7e6d42dacdfe2ceabefc408f2f32` (no movement).

## 3. Merge, push, rollback

```text
git merge-tree --write-tree --merge-base=af26006a refs/merge1133/beta fix/pipeline-wiring-20261222
# rc=0 tree=cb6e1a52a15968c7fe300c3d32555638c3d21afc
# merge commit C1=d38ee38e5c500669174e8533322796083556dee9
#   "merge(beta): fix/pipeline-wiring-20261222 (7784)"

git merge-tree --write-tree --merge-base=af26006a C1 refs/merge1133/lane-queue
# rc=0 tree=042fb185c8983991407e894565ffd82a38c0b2d7
# merge commit C2=9b9a9b96732606662017731c29099b5b43fe1ffd
#   "merge(beta): fix/lane-queue-rows-20261222 (7788)"

git push origin HEAD:refs/heads/beta
# 8c340b96..9b9a9b96  HEAD -> beta
PUSH_BETA_RC=0
```

Post-push remote verification:

```text
git ls-remote origin refs/heads/beta
9b9a9b96732606662017731c29099b5b43fe1ffd  refs/heads/beta
git merge-base --is-ancestor 8c340b969a0c7e6d42dacdfe2ceabefc408f2f32 HEAD -> rc=0
git merge-base --is-ancestor 6e9b91e539c495acb17aaef510c16ad8465a997c HEAD -> rc=0
git merge-base --is-ancestor 48d65e0bb4f410d966487bf555192d2fe135fe6d HEAD -> rc=0
```

Frozen beta payload ancestry in `9b9a9b96` (all `anc_rc=0`):

| Payload | Ref / commit | In frozen beta |
|---|---|---|
| 7779 disk-state-retention-gap | `d060c3086d62815e9873c67be7f46f7f9e6bc777` | yes |
| 7781 schema-verify-v14 | `63610e48d28805ef444c7a712e13bdac4ca6fc2e` | yes |
| 7783 disk-retention root fix | `bc15837c8fb5ba3995c4b1a2d9a943719715fea5` | yes |
| 7789 pi-acp usage_update | `8c340b969a0c7e6d42dacdfe2ceabefc408f2f32` | yes |
| 7784 pipeline-wiring | `6e9b91e539c495acb17aaef510c16ad8465a997c` | yes |
| 7788 lane-queue-rows | `48d65e0bb4f410d966487bf555192d2fe135fe6d` | yes |

Rollback target for keeper: `af26006a53dcc0b2cd74ab1ff2c472c0f399f224` (main,
untouched) / pre-merge beta `8c340b969a0c7e6d42dacdfe2ceabefc408f2f32`.
`main` was not pushed.

## 4. 登记面清单 (registry / env / dual-write / conflict / schema)

| Item | Result | Evidence / reason |
|---|---|---|
| registry rows | merged, preserved both sides | `docs/lifecycle-registry.md`: 23 env rows + `deploy-agent-escape-hatch` + `cred-promote-off` added; beta `disk-retention-dryrun-owner` row preserved unchanged. Diff vs beta = 35 insertions / 1 modification (the 7784 workaround line only). |
| registry validator | **pre-existing baseline RED** | `python3 scripts/validate-lifecycle-registry.py` -> rc=1: `RED disk-retention-dryrun-owner: Expires 2026-12-29 is 8d after 2026-12-21, max for shadow is 7d`. Beta baseline `refs/merge1133/beta` (8c340b96) run alone gives the identical rc=1 error; merged diff does not touch that row. `--self-test` rc=0 (`GREEN positive fixture`, RED fixtures rejected). |
| env | 23 env rows present, no new unregistered env | All 23 rows matched in merged registry; cited files exist. `PIPELINE_ENABLED` / `BRIDGE_DEPLOY_AGENT_AUTO_CLAIM` / `BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH` rows from 7784 preserved; beta retention/pi-acp files unchanged. |
| dual-write / shadow | none added by merge | 7784 does not write `changes/trains/train_changes/pipeline_events`; 7788 uses single-writer `bridge.db`/`lane_queue` only. Beta 7783 shadow exit row (`disk-retention-dryrun-owner`, exit 2026-12-29 owner keeper/main-session) preserved. 7789 pi-acp usage is pinned artifact/docker/tests only. No new temporary/shadow resource left in repo. |
| conflict surface | clean union | Only `docs/lifecycle-registry.md` overlapped; beta row + 7784 env/kill-switch/workaround rows all retained. 7788 `materialize.go`/`queue.go` changes are disjoint from beta 7783/7789 files. |
| schema | no schema change in this batch | 7784 credbroker reads `trains` read-only; 7788 writes existing `lane_queue`/`lane_bindings`; no migration/schema version bump; beta v14/schema verify state from 7781 preserved. |
| lane-notify | milestone sent; done sent after report push | lane_id `merge-bridge-batch-20261222-1133`; no credential values. |

## 5. 全流程 (resource lifecycle coverage / N/A / debts)

| Resource / surface | Coverage | Lifecycle / debt |
|---|---|---|
| isolated worktree `/work/bridge-merge1133-180d81c1` | created for task | local only; not a git-tracked resource; can be removed after keeper consumes report |
| session `/tmp/merge-bridge-1133-180d81c1` | logs/tmp/smoke only | local only; no persistent repo/remote state |
| `origin/beta` | pushed once `8c340b96..9b9a9b96` | no force; rollback = 8c340b96 / main af26006a |
| report branch `fix/merge-bridge-batch-20261222-1133` | pushed with this report commit | separate from frozen beta; safe for keeper to cherry-pick/read |
| source branches 7784/7788 | deletion attempted; both `rc=0` deleted (no 403) | remote now has neither branch; objects remain reachable in frozen beta |
| `docs/lifecycle-registry.md` | semantic union preserved | **existing debt**: 7783 shadow row `Expires 2026-12-29` violates validator 7d cap (baseline RED); requires 7783/keeper decision, not silently rewritten here |
| Docker/compose/deploy runtime | not applicable on this host | no `docker` binary -> Docker smokes **UNKNOWN**; control-plane deploy/restart not performed |
| production DB / reconciler-owner restart | not applicable in executor | production `lane_queue` row count after deploy remains **UNKNOWN** until control-plane restart/verification |

## 6. 冒烟 (real processes / CLI / DB; exact commands + raw rc)

All commands executed in `/work/bridge-merge1133-180d81c1` with
`TMPDIR=/tmp/merge-bridge-1133-180d81c1/tmp` (logs under
`/tmp/merge-bridge-1133-180d81c1/logs/`). Build/vet/unit tests below are NOT counted
as smoke.

### 6.1 7788 lane-queue growth + resident owner (real entrypoint, real SQLite, real ticks)

Command:

```text
$ bash scripts/lane-queue-no-dispatch-growth-smoke.sh
fixture_work=/tmp/merge-bridge-1133-180d81c1/tmp/lane-queue-no-dispatch.3jMH87
binary=/tmp/merge-bridge-1133-180d81c1/tmp/lane-queue-no-dispatch.3jMH87/bridge
counts_after_lane1={'lanes': 1, 'lane_events': 1, 'lane_queue': 1, 'lane_bindings': 1, 'dynconc_ticks': 0, 'dynconc_state': 0, 'changes': 1, 'trains': 1, 'pipeline_events': 2}
rows_queue_after_lane1=[('lane-prodshape-1', 'lane-snapshot:lane-prodshape-1', 'lane-snapshot:lane-prodshape-1', 'legacy_mirror', 'dispatched')]
healthcheck[lane1]_rc=0 stderr=
counts_after_lane2={'lanes': 2, 'lane_events': 2, 'lane_queue': 2, 'lane_bindings': 2, 'dynconc_ticks': 3, 'dynconc_state': 1, 'changes': 2, 'trains': 2, 'pipeline_events': 4}
rows_queue_after_lane2=[('lane-prodshape-1', 'lane-snapshot:lane-prodshape-1', 'lane-snapshot:lane-prodshape-1', 'legacy_mirror', 'dispatched'), ('lane-prodshape-2', 'lane-snapshot:lane-prodshape-2', 'lane-snapshot:lane-prodshape-2', 'legacy_mirror', 'dispatched')]
healthcheck[lane2]_rc=0 stderr=
counts_after_idle_tick={'lanes': 2, 'lane_events': 2, 'lane_queue': 2, 'lane_bindings': 2, 'dynconc_ticks': 4, 'dynconc_state': 1, 'changes': 2, 'trains': 2, 'pipeline_events': 4}
owner_sigterm_rc=0
reconciler-owner shadow tick: ... lanes=1 ... errors=0 mode=shadow
reconciler-owner shadow tick: ... lanes=1 ... errors=0 mode=shadow
reconciler-owner shadow tick: ... lanes=2 ... errors=0 mode=shadow
reconciler-owner shadow tick: ... lanes=2 ... errors=0 mode=shadow
RESULT=PASS lane_queue_no_dispatch_growth ticks=4
LANE_QUEUE_GROWTH_RC=0
```

### 6.2 owner cold-start (real entrypoint default resident loop + real DB/healthcheck)

Command:

```text
$ bash scripts/reconciler-owner-coldstart-smoke.sh
fixture_work=/tmp/merge-bridge-1133-180d81c1/tmp/reconciler-owner-coldstart.2BTkwt
db_before=ABSENT
entrypoint_default_resident_pid=78360
resident_alive_after_tick=YES
healthcheck_rc=0
entrypoint_terminated_rc=0
... lanes=1 lane_events=1 changes=1 trains=1 pipeline_events=2 ... errors=0 mode=shadow
count lanes=1
count lane_events=1
count lane_queue=1
count lane_bindings=1
count dynconc_ticks=1
count dynconc_state=1
count dynconc_metrics=4
count changes=1
count trains=1
count pipeline_events=2
OWNER_COLDSTART_RC=0
```

### 6.3 7784 pipeline `serve --once` two-state (real CLI + real SQLite)

Test command (runs real `deploy/deploy_agent.py serve --once` OFF/ON):

```text
$ python3 deploy/test_pipeline_enabled_wiring.py -v
test_auto_claim_alias_and_unset_policy ... ok
test_env_registered_in_lifecycle_registry ... ok
test_off_state_claims_nothing_and_preserves_request ... ok
test_on_state_claims_deploy_ready_through_real_cli ... ok
----------------------------------------------------------------------
Ran 4 tests in 2.891s
OK
PIPELINE_TWO_STATE_RC=0
```

Direct real `serve --once` raw state evidence (same test helpers, fresh SQLite):

```text
=== OFF PIPELINE_ENABLED=0 AUTO_CLAIM=1
rc=0
{"pipeline_enabled": false, "auto_claim": false, "claimed": null, "deploy_rc": null, "deploy": null}
db_state_after=DEPLOY_READY
=== ON PIPELINE_ENABLED=1 AUTO_CLAIM=unset
rc=2
{"pipeline_enabled": true, "auto_claim": true, "claimed": {"sha": "dddddddddddddddddddddddddddddddddddddddd", "state": "DEPLOY_READY"}, "deploy_rc": 2, "deploy": {"error": "docker unavailable: [Errno 2] No such file or directory: '.../no-such-docker'", "stage": "pre_switch_inspect", "status": "UNKNOWN"}}
db_state_after=CLAIMED
TWO_STATE_DIRECT_RC=0
```

ON `rc=2` is the expected honest UNKNOWN/hold because this host has no Docker binary;
the claim `DEPLOY_READY -> CLAIMED` is proven.

### 6.4 registry validator (real repo check; pre-existing RED)

```text
$ python3 scripts/validate-lifecycle-registry.py
RED disk-retention-dryrun-owner: Expires 2026-12-29 is 8d after 2026-12-21, max for shadow is 7d
VALIDATOR_RC=1

$ # baseline evidence: same script + docs/lifecycle-registry.md from refs/merge1133/beta (8c340b96)
BETA_BASELINE_VALIDATOR_RC=1
RED disk-retention-dryrun-owner: Expires 2026-12-29 is 8d after 2026-12-21, max for shadow is 7d

$ python3 scripts/validate-lifecycle-registry.py --self-test
RED  missing-field: line 4: expected 9 fields, got 8
RED  expired-over-14d: mini-cap: Expires 2027-01-05 is 15d after 2026-12-21, max for cap is 14d
RED  no-owner: mini-cap: missing Owner (use keeper when unowned)
RED  cap-no-source: mini-cap: cap Evidence missing source=<estimate|external|measured|none|taskbook|user>
GREEN positive fixture: 3 rows valid
VALIDATOR_SELFTEST_RC=0
```

### 6.5 supporting checks (not counted as smoke)

```text
$ go build ./...                    # BUILD_RC=0
$ go vet ./...                      # VET_RC=0
$ go test ./internal/lanelledger ./internal/credbroker -count=1
ok github.com/stickland1101/bridge/internal/lanelledger  # GO_TEST_CORE_RC=0
ok github.com/stickland1101/bridge/internal/credbroker
$ go test ./cmd/bridge -run 'Materialize|ReconcilerOwner' -count=1
ok github.com/stickland1101/bridge/cmd/bridge            # GO_TEST_CMD_BRIDGE_RC=0
$ python3 deploy/test_install_deploy_agent.py -v          # 4 tests OK; PY_INSTALL_AGENT_RC=0
$ python3 deploy/test_deploy_bridge_script.py -v          # 6 tests OK; PY_DEPLOY_BRIDGE_RC=0
$ command -v docker                                       # DOCKER_ABSENT -> Docker UNKNOWN
```

## 7. Source branch deletion attempt (truthful result)

```text
$ git push origin --delete refs/heads/fix/pipeline-wiring-20261222
 - [deleted]           fix/pipeline-wiring-20261222
DELETE_RC_fix/pipeline-wiring-20261222=0

$ git push origin --delete refs/heads/fix/lane-queue-rows-20261222
 - [deleted]           fix/lane-queue-rows-20261222
DELETE_RC_fix/lane-queue-rows-20261222=0
```

Both source branches were deleted successfully (`rc=0`); there was no 403 list.

## 8. 新问题

1. **Existing baseline registry RED (not introduced by 7784/7788)**:
   beta 8c340b96 (from 7783 retention) registers `disk-retention-dryrun-owner` with
   `Expires 2026-12-29`, but validator enforces shadow <= 7d from 2026-12-21
   (max 2026-12-28). Baseline reproducer gives identical `rc=1` and merged diff does
   not modify that row. Left unchanged to preserve beta 7783 retention semantics;
   reported via lane_notify milestone and requires owner/keeper decision.
2. **Docker absent**: no Docker binary on this host; Docker/compose deploy smoke is
   honest **UNKNOWN** (not PASS), and pipeline ON state correctly holds at
   `pre_switch_inspect` with `deploy_rc=2`.
3. **Production verification UNKNOWN**: executor cannot verify production
   `lane_queue` rows or deploy/restart `reconciler-owner`; keeper must check after
   rollout.
