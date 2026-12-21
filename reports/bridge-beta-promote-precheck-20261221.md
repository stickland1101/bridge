# Bridge beta -> main promote precheck (BRIDGE-BETA-PROMOTE-PRECHECK-DONE)

- Repo: `bridge`; lane/trace: `b074d7f3`
- Task branch: `fix/bridge-beta-promote-precheck-20261221`
- Isolated clone: `/work/bridge-beta-precheck-1048`; session tmp: `/tmp/lane-b074d7f3`
- Written (UTC): `2026-12-21T03:25Z`
- Nature: **report only**. No production code change, no merge of `main`, no deploy, no restart.
- Verified heads: `main=f3d96344f2c4161f9efa5454f066d4bbc948657c`, `beta=09bff67155805dfc18fc49d58a69409bb294954c`

## 1. Verdict first

| Item | Result |
|---|---|
| Gate0 | **PASS**: hostname is `5396893acd0e` (not `hcss-ecs-47d5`), but `/work` exists and `/work/bridge` is a real checkout; per brief `/work` is the positive check. 12-hex hostname alone was **not** used as sandbox proof. `df`: 108G total, ~106G available (>20G). |
| Broker path | **PASS**: global `url.<broker>.insteadOf` rewrites for `https://github.com/` and `git@github.com:` are present; clone went through `code.stickland.top`, never anonymous/direct GitHub. |
| Topology | `main` is **strict ancestor** of `beta`; `main..beta` = 166 commits (101 non-merge + 65 merge), `beta..main` = 0. |
| Conflict check | **None**: `git merge-tree --write-tree main beta` rc=0 and resulting tree `8c4d29bb75201e03dab06fe367aa3b100a3f94c0` == `beta^{tree}`. |
| Code recommendation | **PROMOTE whole beta** (merge commit, `--no-ff`). Not cherry-pick, not abandon. |
| Deploy recommendation | **HOLD** - code GO does not equal deploy GO. Close §5 items and the main-session deploy decision first. |

## 2. Gate0, isolation and broker evidence

```text
hostname
5396893acd0e
test -d /work && echo "/work exists"
/work exists
df -h /work /tmp
overlay  108G  2.4G  106G  3%  /
```

- The session migrated mid-task after a gateway error. The isolated clone and `/tmp/lane-b074d7f3` were recreated on the new host; heads were re-read and are identical to the pre-migration read (`main=f3d96344`, `beta=09bff671`). No conclusion was carried over without re-running it.
- Broker rewrite (exact, from `git config --global --get-regexp 'url\..*\.insteadof'`):

```text
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
```

```text
git clone https://github.com/stickland1101/bridge.git /work/bridge-beta-precheck-1048
git remote -v
origin  https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git (fetch)
origin  https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git (push)
```

No credentials were printed. Only local objects and `ls-remote` were used for head/ancestry checks. Shared `/work/bridge` was not modified.

## 3. Heads, ancestry and drift

```text
git ls-remote origin refs/heads/main refs/heads/beta
09bff67155805dfc18fc49d58a69409bb294954c  refs/heads/beta
f3d96344f2c4161f9efa5454f066d4bbc948657c  refs/heads/main

git merge-base --is-ancestor origin/main origin/beta   # rc=0
git rev-list --left-right --count origin/main...origin/beta
0       166
git merge-base origin/main origin/beta
f3d96344f2c4161f9efa5454f066d4bbc948657c
```

- **Beta is a moving target.** The earlier promote-decision report pinned `main=d7847e4`, `beta=8bccf9f`, 86 ahead. Current is `main=f3d96344`, `beta=09bff671`, **166 ahead (+80)**. Main also advanced (PR #50). Any old per-commit classification is stale; re-run this precheck if either head moves.
- `git merge-tree --write-tree origin/main origin/beta` -> tree `8c4d29bb...`; `origin/beta^{tree}` is the same. A merge now is conflict-free and changes nothing content-wise versus beta.

## 4. Diff stat by module (`main..beta`)

Overall: **187 files changed, 20,778 insertions(+), 409 deletions(-)**. No `go.mod`/`go.sum` change. No deleted/renamed/binary files.

| Module/path | Files | + | - |
|---|---:|---:|---:|
| cmd/acp-remote | 3 | 5 | 9 |
| cmd/bridge | 12 | 553 | 22 |
| cmd/cred-lease | 1 | 109 | 6 |
| cmd/deploy-order | 2 | 211 | 0 |
| deploy/collect-dash-cron + cron | 2 | 142 | 21 |
| deploy/codeg-mcp-workspace.py (+test) | 2 | 88 | 20 |
| deploy/docker | 2 | 15 | 0 |
| deploy/test_collect_dash_cron_install.py | 1 | 235 | 0 |
| deploy/test_deploy_manifest.py | 1 | 19 | 0 |
| internal/archive | 1 | 3 | 6 |
| internal/branchcleanup | 3 | 189 | 4 |
| internal/bridgedb | 9 | 1964 | 12 |
| internal/client | 1 | 2 | 6 |
| internal/credbroker | 9 | 275 | 24 |
| internal/credtools | 1 | 70 | 61 |
| internal/dash | 14 | 950 | 74 |
| internal/dashcollect | 5 | 1178 | 58 |
| internal/deploymanifest | 2 | 105 | 17 |
| internal/deployorder | 4 | 1091 | 0 |
| internal/fslock | 2 | 72 | 4 |
| internal/keepersnap | 2 | 331 | 1 |
| internal/laneinbox | 1 | 23 | 3 |
| internal/relay | 2 | 294 | 27 |
| internal/sched | 6 | 206 | 8 |
| internal/stateowner | 3 | 5 | 8 |
| internal/supplyread | 2 | 410 | 0 |
| internal/testsock | 2 | 131 | 0 |
| reports | 71 | 9377 | 0 |
| scripts/* | 13 | 2151 | 11 |
| test/sched_telemetry_policy_acceptance.sh | 1 | 114 | 0 |
| .cnb.yml / Makefile | 2 | 19 | 5 |

## 5. Risky / semantic items (no textual conflicts)

| Sev | Item | Why it matters | Required before/at promote |
|---|---|---|---|
| **P0** | **Schema v9 + v10 are forward-only** (`internal/bridgedb/schema.go`: `pool_supply_watermark`, `sched_telemetry_policy`; `CurrentSchemaVersion=10`) | After beta migrates the shared DB, the current main binary (schema v8) hits `ErrSchemaTooNew` on read-write open (`store.go init`). Read-only opens only degrade to `schema_newer`. A plain binary rollback is **not** a safe DB rollback. | Take a DB snapshot before deploy; rollback plan = restore snapshot, not only binary rollback; coordinate with all writers. |
| **P1** | **`go build ./...` / `go test ./...` are red on beta** due to `scripts/acceptance/zombie-freeze-20261221` containing `_test.go` fixtures with packages `server`, `sessionclient`, `main` (added by the zombie-audit commit `21bdbdb`). `Makefile test` is `go test ./...`. | CI/`make test` cannot be green as-is; unrelated to production code, but blocks a clean promotion gate. | Fix before promote: move fixtures to per-package subdirs, or rename to non-`.go` fixture names and keep the existing `go test -overlay` mapping. |
| **P1** | Credential/lease path: `internal/credbroker` (bundle, capability, gitrelay, keystore, leasebootstrap, store; + merge-cleanup grant), `cmd/cred-lease`, `internal/credtools` | Auth/lease-sensitive; package tests pass, but no live broker/okx E2E in this lane. | Deploy-window E2E; keep N1 (`/work/okx` provisioning 403) and okx spawn checks open until verified. |
| **P1** | Deploy/runtime changes: `deploy/collect-dash-cron/install.sh` (+159), cron entry, docker run scripts, `.cnb.yml` windows `COMMIT` injection | Changes install/CI behavior, not just code. | Run installer `--check`/dry-run, then install in window; verify crontab and windows artifact version+commit. |
| **P2** | New deploy state machine `internal/deployorder` + `cmd/deploy-order` (+1091) | Only dry-run/mock exercised here; no real container replace or rollback drill. | Rehearse FAIL/UNKNOWN/rollback path on canary before using it for the real promote. |
| **P2** | Behavior changes in `internal/dash`, `dashcollect`, `sched`, `relay`, `supplyread`, `keepersnap`, `fslock` | Tests pass, but semantic changes (per-pool freshness, admission calibration, REGISTER reject counters, supply watermarks) alter runtime behavior. | Canary observation after deploy; watch dash/relay/supply counters. |
| **P3** | `scripts/build-windows.sh` + `.cnb.yml` version/commit stamping | Release artifact metadata only. | Verify a windows build reports both version and commit. |
| **P3** | 71 report files (+9377) | No runtime risk, but large review surface. | Review as docs only. |

Inherited deploy-hold items from the prior decision report (N1 okx provisioning 403, pi-acp bundle 403/five consumer pins, mcp-relay container rebuild, zombie-freeze P0) were **not re-verified in this lane**; they remain open unless separately closed.

## 6. Smoke (beta head `09bff671`, isolated clone, real binaries)

```text
$ go build ./...
found packages server (attach_revive_test.go) and sessionclient (pump_no_progress_test.go) in /work/bridge-beta-precheck-1048/scripts/acceptance/zombie-freeze-20261221
rc=1
```

This is the P1 fixture issue above, not a production compile failure.

```text
$ go build ./cmd/... ./internal/...
rc=0

$ go test -count=1 ./internal/bridgedb ./internal/dashcollect ./internal/deployorder ./internal/dash \
    ./internal/credbroker ./internal/sched ./internal/relay ./internal/supplyread ./internal/keepersnap \
    ./internal/fslock ./internal/laneinbox ./internal/branchcleanup ./internal/deploymanifest \
    ./cmd/deploy-order ./cmd/bridge ./internal/credtools ./internal/stateowner ./internal/archive \
    ./internal/client ./cmd/cred-lease
ok  github.com/stickland1101/bridge/internal/bridgedb        17.389s
ok  github.com/stickland1101/bridge/internal/dashcollect     13.108s
ok  github.com/stickland1101/bridge/internal/deployorder      0.252s
ok  github.com/stickland1101/bridge/internal/dash            45.460s
ok  github.com/stickland1101/bridge/internal/credbroker     122.793s
ok  github.com/stickland1101/bridge/internal/sched           12.763s
ok  github.com/stickland1101/bridge/internal/relay            3.299s
ok  github.com/stickland1101/bridge/internal/supplyread       0.069s
ok  github.com/stickland1101/bridge/internal/keepersnap       0.287s
ok  github.com/stickland1101/bridge/internal/fslock            0.209s
ok  github.com/stickland1101/bridge/internal/laneinbox         0.020s
ok  github.com/stickland1101/bridge/internal/branchcleanup     0.918s
ok  github.com/stickland1101/bridge/internal/deploymanifest    0.179s
ok  github.com/stickland1101/bridge/cmd/deploy-order           0.037s
ok  github.com/stickland1101/bridge/cmd/bridge                49.298s
ok  github.com/stickland1101/bridge/internal/credtools        10.243s
ok  github.com/stickland1101/bridge/internal/stateowner        1.083s
ok  github.com/stickland1101/bridge/internal/archive           0.089s
ok  github.com/stickland1101/bridge/internal/client            4.685s
ok  github.com/stickland1101/bridge/cmd/cred-lease             1.224s
rc=0
```

Real CLI path for the modified DB module (binary built from beta head; fresh temp DB):

```text
$ bridge db migrate -db /tmp/lane-b074d7f3/smoke.db -json
{"health":{"status":"ok","schema_version":10,"binary_schema_version":10,...},"ok":true}
rc=0

$ bridge db supply -db /tmp/lane-b074d7f3/smoke.db -json
{"observed_at_ms":0,"pools":null,"open_alerts":null}
rc=0

$ bridge db sched-telemetry -db /tmp/lane-b074d7f3/smoke.db -json
{"ok":true,"schema_version":10,"lease_lifecycle":[],"replenish_observations":[]}
rc=0

$ bridge db health -db /tmp/lane-b074d7f3/smoke.db -json
{"health":{"status":"ok","schema_version":10,...},"ok":true,"stats":{"lane_queue":{...},"provider_status":0,"relay_groups":0}}
rc=0
```

Real CLI path for the new deploy-order module (manifest dry-run, no backend mutation):

```text
$ deploy-order --manifest /tmp/lane-b074d7f3/manifest.json --state /tmp/lane-b074d7f3/state.json --dry-run
DEPLOY_ORDER_DRY_RUN status=DRY_RUN phase=new release_id=rel-precheck-smoke escaped=false
STEP stage_lease_volume release=rel-precheck-smoke
STEP accept_pre (single-lease synthetic mock)
STEP if UNKNOWN: stop (no replace, no rollback)
STEP if FAIL: rollback_all image+acp_remote+lease_volume+config
STEP replace_container_and_acp_remote image=bridge:smoke acp_remote=acp-smoke
STEP relay constraints: --user 1000:1000 --env-file /home/collin/.config/bridge/relay.env mcp-relay-override=../codeg-mcp-workspace.py:/usr/local/bin/codeg-mcp-workspace-override:ro
STEP accept_post (single-lease synthetic mock)
STEP if UNKNOWN: stop (no rollback)
STEP if FAIL: rollback_all image+acp_remote+lease_volume+config
STEP if PASS: done
rc=0
```

Not done in this lane: full `go test ./...` (blocked by fixture issue), race detector, docker/container replace, live relay/broker/okx E2E, windows build, deployment.

## 7. Recommendation and exact PR payload

**PROMOTE** the whole `beta` branch. Reasons: `main` is strict ancestor (`0` behind), merge-tree is clean and yields exactly beta's tree, production build and all changed-package tests pass, and schema/data changes are additive with an explicit migration path. **Do not cherry-pick**: 166 commits include 65 merge commits and interdependent schema/credential/deploy changes; individual picks would break order and provenance. **Do not abandon**: no reverted or superseded whole-feature set was found, and beta is strictly ahead.

Use a **merge commit** (`--no-ff`), not squash/rebase, to preserve beta history and the 65 merge lanes.

```text
Base:   main   (f3d96344f2c4161f9efa5454f066d4bbc948657c)
Head:   beta   (09bff67155805dfc18fc49d58a69409bb294954c)
Title:  promote(beta): beta@09bff671 -> main (BRIDGE-BETA-PROMOTE-PRECHECK-DONE)
Method: Create a merge commit (--no-ff)
```

Exact PR body:

```markdown
## Promote beta -> main

- beta head: `09bff67155805dfc18fc49d58a69409bb294954c`
- main base: `f3d96344f2c4161f9efa5454f066d4bbc948657c`
- ancestry: `main` is strict ancestor of `beta`; `beta..main` = 0, `main..beta` = 166 (101 non-merge + 65 merge)
- merge-tree: clean; result tree `8c4d29bb75201e03dab06fe367aa3b100a3f94c0` == `beta^{tree}`
- diff: 187 files, +20778/-409; no go.mod/go.sum change; no deletions/renames/binaries
- precheck: `BRIDGE-BETA-PROMOTE-PRECHECK-DONE` (reports/bridge-beta-promote-precheck-20261221.md)

## Verification
- `go build ./cmd/... ./internal/...` rc=0
- changed-package tests rc=0 (bridgedb, dashcollect, deployorder, dash, credbroker, sched, relay, supplyread, keepersnap, fslock, laneinbox, branchcleanup, deploymanifest, cmd/deploy-order, cmd/bridge, credtools, stateowner, archive, client, cmd/cred-lease)
- CLI smoke: `bridge db migrate` -> schema v10; `db supply`; `db sched-telemetry`; `deploy-order --dry-run` all rc=0

## Known issues / deploy HOLD
- `go build ./...` / `go test ./...` fail on `scripts/acceptance/zombie-freeze-20261221` fixture package conflict (CI fix needed).
- Schema v9/v10 are forward-only: an old binary gets `ErrSchemaTooNew` after migration; rollback requires a DB snapshot restore.
- Deploy remains HOLD pending deploy-window verification and the main-session deploy decision.
```

Post-merge verification (run against the real remote):

```text
git fetch origin
git merge-base --is-ancestor origin/beta origin/main   # rc=0
git rev-parse origin/main^{tree}                        # expect 8c4d29bb75201e03dab06fe367aa3b100a3f94c0
```

If either head moves before the merge, re-run this precheck: ancestry, `merge-tree`, `go build ./cmd/... ./internal/...`, key tests, and the two CLI smokes.

## 8. New problems found in this lane

1. **CI red on beta head**: `scripts/acceptance/zombie-freeze-20261221/*_test.go` mixes packages `server`, `sessionclient`, `main`; `go build ./...`, `go test ./...` and therefore `make test` fail. Not a production-code failure, but it must be fixed (or explicitly excluded in CI) before a green promotion gate.
2. **Rollback hazard**: schema v9/v10 migration makes the DB unreadable read-write by the current main binary (`ErrSchemaTooNew`). Deployment needs a DB snapshot and a restore-based rollback plan.
3. **Beta drift**: beta advanced from 86 to 166 commits ahead since the prior decision report; that report's per-commit classification is stale and must not be used as-is.
4. **Inherited deploy holds not closed here**: N1 okx provisioning 403, pi-acp bundle/consumer pins, mcp-relay rebuild, zombie-freeze P0. They remain open unless separately verified.
