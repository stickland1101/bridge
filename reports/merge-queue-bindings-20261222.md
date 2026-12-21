# MERGE-QUEUE-BINDINGS-20261222

Task: merge batch into `beta` only (no `main`, no deploy).
Primary source: `fix/queue-bindings-realrows-20261222@8562fc3c6704e8993d36f97e82ac0f8c4c0e5b0a` (7702, unique 2).
Optional source: `fix/mem-admit-cgroup-psi-20261221@d5811b90dffb2e5e6b3cf7b346be4eaedf10e6a3` (7502, unique 2).
Baseline remote `beta`: `9ac2112455ae60b1da8d15db8310f7d35cc045ec`.
Baseline remote `main`: `2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21` (unchanged, not merged/deployed).

## Checkpoint 1 — Gate0 + pre-merge verification

### Gate0 (positive checks)
- `hostname` = `9e8255c7ea1b`, not control plane `hcss-ecs-47d5` -> pass.
- `/work` exists; `/work/bridge` is a git work tree (`true`) -> pass.
- `remote.origin.url` = broker `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; global `url.*.insteadOf` has GitHub https/ssh + cnb https/ssh rewrites to broker -> pass.
- `df -h /work`: overlay 108G size, 104G avail, 4% used -> pass.
- No credential values were read, printed, or copied; no anonymous direct github.com access.
- Decision: proceed (not BLOCKED).

### ls-remote heads (pre-merge, `git ls-remote origin ...`)
- `refs/heads/beta` = `9ac2112455ae60b1da8d15db8310f7d35cc045ec`
- `refs/heads/main` = `2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21`
- `refs/heads/fix/queue-bindings-realrows-20261222` = `8562fc3c6704e8993d36f97e82ac0f8c4c0e5b0a`
- `refs/heads/fix/mem-admit-cgroup-psi-20261221` = `d5811b90dffb2e5e6b3cf7b346be4eaedf10e6a3`

### Per-source pre-merge checks
- 7702: unique vs beta = 2 (`7d6fe700`, `8562fc3c`; merge-base `2fc3e39c`), marker `QUEUE-BINDINGS-REALROWS-DONE` present in `reports/queue-bindings-realrows-20261222.md`.
  - Built from source worktree: `(cd /tmp/wt-mqb-7702 && go build -o /tmp/bridge-mqb-7702-bin ./cmd/bridge)` rc=`0`.
  - Real entrypoint cold-start smoke: `BRIDGE_BIN=/tmp/bridge-mqb-7702-bin bash scripts/queue-bindings-realrows-coldstart-smoke.sh` rc=`0`; raw key lines: `count lane_queue=1`, `count lane_bindings=1`, `row lane_queue=('disp-queue-realrows-20261222', 'disp-queue-realrows-20261222', 'lane-queue-realrows-20261222', 'dispatched')`, `row lane_bindings=('lane-queue-realrows-20261222', 'reconciler-owner:lane-queue-realrows-20261222', 1, '')`, `row lane_bindings_after_restart=('lane-queue-realrows-20261222', 'reconciler-owner:lane-queue-realrows-20261222', 1, '')`, `RESULT=PASS queue_bindings_realrows_coldstart`.
  - Conflict prediction in isolated worktree `/tmp/wt-mqb-predict` at beta: `git merge --no-commit --no-ff origin/fix/queue-bindings-realrows-20261222` -> rc=`0` (`Automatic merge went well; stopped before committing as requested`); 10 files, no conflicts. Aborted + reset to beta.
- 7502: unique vs beta = 2, marker `MEM-ADMIT-CGROUP-PSI-DONE` in report, but **SKIPPED from batch**:
  - Required four-item review cannot pass: branch is the mem-admit/cgroup-PSI change; searching its tree found zero matches for `waiting_token`, `wait-exec`, `nested env`, `加权MB`, `CPU核预算`, `XL独占`, `P0队首` (and its own report documents cgroup/memframe/dedupe, not those items), so required review items are UNKNOWN/absent, not PASS.
  - Additionally conflict prediction against beta failed rc=`1`: `CONFLICT (content): Merge conflict in internal/sched/colab_pool.go` (leftover conflict markers at lines 909/917/921). Per rule, conflict skipped without semantic force-resolution.
  - Therefore not merged in this batch; does not block 7702.
- Checkpoint branch `fix/merge-queue-bindings-20261222` created from beta baseline; this checkpoint pushed to origin.

## Session migration recovery (new issue)

- Mid-run gateway/session migration occurred at ~2026-12-21T18:58Z; executor hostname changed from `9e8255c7ea1b` to `2b169011ec74`, `/work/bridge` working tree was reset to `main`, and local worktrees/temp outputs vanished.
- Recovery used the already-pushed task checkpoint `fix/merge-queue-bindings-20261222@f21ea64967e7a7bd0bc5f1ffd27c7347615e9e92` (not redone from scratch). Fresh Gate0 re-check on host `2b169011ec74`: not `hcss-ecs-47d5`; `/work` exists; `/work/bridge` git work tree; broker `insteadOf` rewrites intact; df overlay 108G/107G free -> pass. Note: 12-hex hostname alone is not treated as sandbox proof; path/broker/df were explicitly checked.
- Re-fetched `origin/beta` (`9ac21124`), `main` (`2fc3e39c`), both source branches; recomputed isolated merge worktree `/tmp/wt-mqb-beta`; local beta merge commit `176a35c2306f5471f85a649a5bd854db14a2e241`; all post-merge gates rerun below after migration.

## Checkpoint 2 — settlement: merge to beta only, whole-tree gates, module real smoke

### 2.1 Beta head and push (exactly once)
- Pre-merge remote beta rechecked via `git ls-remote origin refs/heads/beta`: `9ac2112455ae60b1da8d15db8310f7d35cc045ec`; main remained `2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21`.
- Clean merge of 7702 into `beta` in isolated worktree: `git merge --no-ff origin/fix/queue-bindings-realrows-20261222 -m "merge(beta): owner real lane_queue/lane_bindings materialization (7702)"` -> rc=`0`, `Merge made by the 'ort' strategy`, 10 files changed, no conflicts.
- Local beta merge commit: `176a35c2306f5471f85a649a5bd854db14a2e241` (parents `9ac21124`, `8562fc3c`).
- One beta push: `git push origin beta:beta` -> rc=`0`; raw: `9ac21124..176a35c2  beta -> beta`.
- Post-push `git ls-remote origin refs/heads/beta` = `176a35c2306f5471f85a649a5bd854db14a2e241`. New beta head for keeper freeze pending deploy: **`176a35c2306f5471f85a649a5bd854db14a2e241`**.
- `main` unchanged `2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21`; no main merge, no deploy.

### 2.2 Source branch deletion attempt (truthful result)
- `git push origin --delete fix/queue-bindings-realrows-20261222` -> rc=`0`; raw: `- [deleted] fix/queue-bindings-realrows-20261222`.
- Follow-up `git ls-remote origin refs/heads/fix/queue-bindings-realrows-20261222` returned empty (actually deleted, rc=0, not 403).
- 7502 `fix/mem-admit-cgroup-psi-20261221` was NOT merged and remains at `d5811b90dffb2e5e6b3cf7b346be4eaedf10e6a3`; not deleted.

### 2.3 Post-merge whole-tree gates (merged beta tree `/tmp/wt-mqb-beta`, rc raw)
Environment: `cd /tmp/wt-mqb-beta && export GOCACHE=/tmp/.cache/go-build GOPATH=/tmp/go GOMODCACHE=/tmp/go/pkg/mod TMPDIR=/tmp BRIDGE_SESSION_TMP=`
- `go build ./...` -> `BUILD_RC=0` (no build errors; only module download lines).
- `go vet ./...` -> `VET_RC=0` (no output).
- `go test ./internal/lanelledger ./internal/mailbox -count=1` -> `MOD_TESTS_RC=0`; raw: `ok github.com/stickland1101/bridge/internal/lanelledger 2.152s`, `ok github.com/stickland1101/bridge/internal/mailbox 1.672s`.
- `go test ./cmd/bridge -run 'TestReconcilerOwner|TestLaneq' -count=1` -> `CMD_OWNER_TESTS_RC=0`; raw: `ok github.com/stickland1101/bridge/cmd/bridge 15.646s`.
- `go test ./cmd/bridge -run 'TestReconcilerOwner.*Materiali|TestOwner.*Materiali' -count=1 -v` -> `MAT_TESTS_RC=0`; raw: `--- PASS: TestReconcilerOwnerMaterializesQueueBindingsDefaultOnAndIdempotent`, `--- PASS: TestReconcilerOwnerMaterializeEscapeSwitch`, `PASS`.

### 2.4 Affected-module real smoke (module + exact command + rc raw)
Module: `cmd/bridge` reconciler-owner + `internal/lanelledger` + `internal/mailbox` + `deploy/docker/entrypoint-reconciler-owner.sh` (real Docker-form entrypoint, real bridge binary, real SQLite DB cold start, real dispatch ledger; not just unit/build).
- Exact command: `cd /tmp/wt-mqb-beta && BRIDGE_BIN=/tmp/bridge-mqb-merged-bin bash scripts/queue-bindings-realrows-coldstart-smoke.sh` (binary built via `go build -o /tmp/bridge-mqb-merged-bin ./cmd/bridge` -> rc=0) -> `SMOKE_RC=0`; raw key lines:
  - `db_before=ABSENT`, `owner_round_1_rc=0`
  - `reconciler-owner shadow tick: ... lanes=1 lane_events=1 ... desired=9 clamped=9 errors=0 mode=shadow`
  - `count lanes=1`, `count lane_events=1`, `count dynconc_ticks=1`, `count lane_queue=1`, `count lane_bindings=1`
  - `row lane_queue=('disp-queue-realrows-20261222', 'disp-queue-realrows-20261222', 'lane-queue-realrows-20261222', 'dispatched')`
  - `row lane_bindings=('lane-queue-realrows-20261222', 'reconciler-owner:lane-queue-realrows-20261222', 1, '')`
  - `owner_round_2_rc=0`, `count lane_queue=1`, `count lane_bindings=1`, `row lane_bindings_after_restart=('lane-queue-realrows-20261222', 'reconciler-owner:lane-queue-realrows-20261222', 1, '')`
  - `RESULT=PASS queue_bindings_realrows_coldstart`
- Exact command: `cd /tmp/wt-mqb-beta && BRIDGE_BIN=/tmp/bridge-mqb-merged-bin bash scripts/owner-entrypoint-race-a-smoke.sh` -> `RACEA_SMOKE_RC=0`; raw key lines: `second_owner_once_rc=1` with `single-writer lock busy`, `seeded_sessions_leases_events=1,1,1_lane_queue_lane_bindings=1,1`, `restart_idempotent=PASS`, `disabled_once_rc=0`, `disabled_healthcheck_rc=0`, `SMOKE_PASS`.

### 2.5 Production / deploy state (honest UNKNOWN, not PASS)
- No deploy was performed (task explicitly forbids deploy and main merge). Production owner/canary `lane_queue`/`lane_bindings` real rows and deployed SHA remain **UNKNOWN** until keeper deploys `176a35c2`; merged-tree real smoke proves code path only.

### 2.6 New issues (separate section)
1. **Session migration mid-run**: gateway/session migration reset `/work/bridge` to main and removed worktrees; recovered from remote checkpoint `f21ea649` and reran Gate0 + gates. No work lost; merge/push done post-recovery.
2. **7502 skipped, not merged**: required four-item verification could not pass — branch contains mem-admit/cgroup-PSI work and tree search had zero matches for `waiting_token`, `wait-exec`, `nested env`, `加权MB`, `CPU核预算`, `XL独占`, `P0队首` (required items UNKNOWN/absent, not PASS). Conflict prediction into beta also failed `MERGE_PRED_7502_RC=1` with `CONFLICT (content): internal/sched/colab_pool.go` (conflict markers; skipped without semantic force-resolve). Branch kept intact for its lane.
3. **Source deletion allowed (rc=0, no 403)**: `fix/queue-bindings-realrows-20261222` actually deleted; commit remains reachable from beta merge `176a35c2`.
4. **New beta head pending keeper freeze/deploy**: `176a35c2306f5471f85a649a5bd854db14a2e241`; production deployment/canary verification is UNKNOWN/not done by this lane.
5. **Lane branch checkpoint**: task branch `fix/merge-queue-bindings-20261222` pushed checkpoint `f21ea649` early and settlement commit afterward; only task branch and beta were pushed.

### 2.7 Full process — resources, what-if-missing, PLAN debts

| Resource | Touched how | If missing/abnormal |
|---|---|---|
| `/work/bridge` git repo | Gate0, fetch, merge worktrees, reports | `/work` missing or host `hcss-ecs-47d5` -> BLOCKED + lane_notify blocked + zero-write stop. Checkout missing -> inspect/fix GitHub->broker insteadOf then isolated clone verify; still blocked stop. Actual Gate0 passed before and after migration. |
| `origin` broker remote | `ls-remote`, fetch, one beta push, task branch pushes, source delete | Missing rewrite -> add GitHub->broker rewrite, verify isolated clone; no anonymous private GitHub access; credential values never printed/copied. Actual rc=0. |
| `fix/queue-bindings-realrows-20261222@8562fc3c` | Verified head/unique2/marker/smoke/conflict, merged into beta, deleted rc0 | Missing/unreachable -> record blocked for branch, never fabricate; actual existed and merged. |
| `fix/mem-admit-cgroup-psi-20261221@d5811b90` | Verified head/unique2/marker; four-item criteria absent + conflict -> skipped, branch kept | If criteria fail -> skip with reason, do not block 7702; actual skipped and not deleted. |
| `beta` remote | One push `9ac21124..176a35c2` rc=0 | Non-fast-forward/conflict -> stop/skip no force push; actual clean fast-forward. |
| `/tmp/wt-mqb-beta`, `/tmp/wt-mqb-lane`, `/tmp/wt-mqb-predict` (pre-migration `/tmp/wt-mqb-7702`) | Isolated worktrees for merge/gates/prediction; migration removed first set, recreated | Missing -> recreate from fetched refs; cleaned/kept only as needed; no production paths touched. |
| `/tmp/bridge-mqb-merged-bin`, `/tmp/queue-bindings-realrows.*`, `/tmp/owner-race-a-smoke.*` | Real binary + real SQLite cold-start/restart smoke artifacts | Missing -> rebuild/re-run in /tmp; no production writes. |
| Go caches under `/tmp` | Build/test acceleration | Missing -> re-download/rebuild allowed; no repo write. |
| `lane_notify` inbox | start/milestone/done lifecycle | Missing tool/path -> report truthfully; actual start+milestone accepted. |
| `PLAN` source | Not present in repo (`PLAN.md` absent or not referenced) | Debts recorded in this report for keeper PLAN sync. |

PLAN debts (sync into unified PLAN): (a) keeper freeze and deploy `176a35c2306f5471f85a649a5bd854db14a2e241` then verify production `lane_queue`/`lane_bindings` real rows/canary; (b) 7502 `fix/mem-admit-cgroup-psi-20261221` still awaits its own lane because four required review items are absent/mismatched and it conflicts with beta in `internal/sched/colab_pool.go`; (c) owner materialization debt from 7702 report (future native `EnqueueLane` cutover, real lease metadata, laneq compatibility bridge removal) to carry into deploy/wiring plan; (d) production state remains UNKNOWN until deploy.

### 2.8 Settlement declaration
- Merged only 7702 into `beta`; beta pushed exactly once to `176a35c2306f5471f85a649a5bd854db14a2e241`; did not merge main, did not deploy.
- 7502 skipped with reason and not merged; source branch 7702 delete attempted rc=0.
- Whole-tree build/vet and real owner cold-start real-row smoke/module tests rc=0 as listed; production/deploy state honestly UNKNOWN (not PASS).
- Lane branch final head self-check after push: `git ls-remote` head equals pushed head, differs from baseline `f21ea649`/beta baseline `9ac21124`, and unique commits vs beta > 0.

`MERGE-QUEUE-BINDINGS-DONE`
