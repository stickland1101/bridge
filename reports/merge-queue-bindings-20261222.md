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

## Checkpoint 2 — pending settlement (will be replaced/extended after beta merge and whole-tree gates)
