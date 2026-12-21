# BRANCH-CLEANUP-BATCH4-DONE

- lane: `fix/branch-cleanup-batch4-20261219`
- repo: bridge
- isolated clone: `/work/bridge-clean4-1103` (unique suffix `1103`)
- session tmp: `/tmp/lane-branch-cleanup-batch4-20261219`
- marker: `BRANCH-CLEANUP-BATCH4-DONE`
- date: 2026-12-19
- integration target: `beta` (main/beta are never deleted)
- report branch pushed: `origin/fix/branch-cleanup-batch4-20261219`

## Gate0

| check | result |
|---|---|
| hostname | `786cf766b2f5` (12-hex; **not** used alone as sandbox proof) |
| /work/<repo> checkout | PASS: `/work/bridge` is a git worktree, `git -C /work/bridge rev-parse --is-inside-work-tree` -> `true` |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` (broker, not anonymous github) |
| insteadOf rewrite | PASS: `https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`, `git@github.com:` (cnb same shape) |
| credential helper | `!cred-git-helper` (broker capability) |
| disk | overlay 108G, Avail 103G >= 20G |

Conclusion: Gate0 PASS (has `/work`, target is a git checkout, broker rewrite injected, disk sufficient).

## Snapshot

- `git ls-remote --heads origin` at start: 157 heads.
- `main=9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06`
- `beta=be16c1d2f7cc2d7681a24d00024dac6116f22d2c`
- Pull-request heads: `git ls-remote origin 'refs/pull/*/head'` = 35 refs.

## Method

1. Isolated clone from the broker remote; only `main` and `beta` refs were fetched (normal fetch; no `--no-filter`, `--unshallow`, `--find-object`, no bulk blob comparison).
2. For every remote head: tip object must exist locally, then `git merge-base --is-ancestor <tip> origin/beta` (and separately `origin/main`). Unproven tips are kept, never guessed.
3. Protected and never deleted: `main`, `beta`, `master`, `backup*`, `*-backup*`, `live*`, PR head SHAs from `refs/pull/*/head`, report/audit/cleanup evidence branches (`fix/branch-*`), and branches checked out in `/work` worktrees.
4. Known in-flight names from the previous audit are kept even when now provable (e.g. `fix/bridge-beta-promote-refresh-20261219`).
5. Branches dated 20261219 are left as the in-flight window, matching batch3's explicit policy (batch3 left 21 proven ancestors, all dated 20261219). This batch deletes only proven ancestors dated before 20261219.
6. Every deletion goes through `bridge branch cleanup` (`git push --delete`, never force), followed by an `ls-remote` re-check.

## Result

- **deleted: 9** (cap 60; **0 x 403**; all post-delete `ls-remote` re-checks ABSENT)
- post-delete heads: **150** (start 157 - 9 deleted + 2 concurrently appeared: this report branch and `fix/bridge-beta-promote-final-20261219`)
- no push to `main` or `beta`; live heads after: `main=9351369`, `beta=be16c1d` (unchanged)
- protected/left proven ancestors: 25 (all dated 20261219 or PR/backup/archive-protected); unproven/kept: 114; report/protected refs: unchanged

### Deleted (tip -> verified absent)

| branch | pre-delete tip |
|---|---|
| `feat/deploy-canary-gate-20261217` | `a1be662bf6bcaf5bb04229fe020ff3f5a84f3f4b` |
| `feat/deploy-manifest-schema-20261217` | `8ff66dba62afe09132eea931578132f79cf190ba` |
| `feat/deploy-manifest-split-a-20261218` | `2f8c7127c6ba64217a15fac43b28e85a4fd01d6c` |
| `feat/deploy-manifest-split-b-20261218` | `7d0829531a13b04d02c8d78b9949a537622e826e` |
| `feat/epoch-fencing-gpt62sol-20261216` | `86fdfce34380e9726292a2d6b7deb12ab4e16bd5` |
| `feat/executor-telemetry-20261217` | `49d8eff5f961c812a7606a28d692444b60d5d838` |
| `feat/executor-tier-grading-20261218` | `f92baa81dbd5daf59995896d5a91e4fa12cb5ddf` |
| `feat/lane-ledger-20261217` | `00cf10f58be0f50c1fceff91e7649a1c5827aade` |
| `fix/stale-investigate-cleanup-20261218` | `87086c568b682552ac209014bff50f0093425396` |

### Left provable ancestors (25, not deleted)

| reason | count |
|---|---:|
| PR head SHA (`refs/pull/*/head`) | 2 |
| known in-flight name | 1 |
| `fix/merge-bridge-batch-*` merge lanes | 5 |
| `fix/bridge-beta-main-reconcile-*` | 1 |
| 20261219 canary (possible live) | 4 |
| backup/archive name protection | 2 |
| other 20261219 in-flight window | 10 |

## Smoke

- No code changed (pure branch cleanup), so there is **no module smoke**.
- Deletion path exercised (module: branch deletion through broker remote), exact command:
  `bridge branch cleanup -dir /work/bridge-clean4-1103 -source feat/deploy-canary-gate-20261217 -merged-into origin/beta -json`
- Result (desensitized, no credentials), rc=0:
```json
{
  "status": "deleted",
  "ok": true,
  "remote": "origin",
  "source_branch": "feat/deploy-canary-gate-20261217",
  "source_ref": "refs/heads/feat/deploy-canary-gate-20261217",
  "integration_ref": "refs/remotes/origin/beta",
  "merged": true,
  "pre_delete_tip": "a1be662bf6bcaf5bb04229fe020ff3f5a84f3f4b",
  "deleted": true,
  "verified_absent": true,
  "report_marker": "BRANCH-DELETE-VERIFIED refs/heads/feat/deploy-canary-gate-20261217"
}
```
- The other 8 planned deletions returned the same `status=deleted`, `deleted=true`, `verified_absent=true`, rc=0.
- Post-delete re-check command and raw output:
```
$ git ls-remote --heads origin refs/heads/<each-deleted-branch>
ABSENT feat/deploy-canary-gate-20261217
ABSENT feat/deploy-manifest-schema-20261217
ABSENT feat/deploy-manifest-split-a-20261218
ABSENT feat/deploy-manifest-split-b-20261218
ABSENT feat/epoch-fencing-gpt62sol-20261216
ABSENT feat/executor-telemetry-20261217
ABSENT feat/executor-tier-grading-20261218
ABSENT feat/lane-ledger-20261217
ABSENT fix/stale-investigate-cleanup-20261218
```
- 403 list: **none**.

## New issues

- Concurrent lane activity observed: `fix/bridge-beta-promote-final-20261219` appeared and `fix/laneq-status-shadow-evidence-20261219` changed tip during this batch; `fix/branch-cleanup-batch2-20261219` disappeared between the first two snapshots. This lane did not touch them; the new promote branch is treated as in-flight and protected.
- The installed `bridge` binary is `4c29f40`; it needs `-merged-into origin/beta` because no local `refs/heads/beta` exists in the isolated clone. The `origin/beta` tip was live-checked against `git ls-remote` (`be16c1d`) before deletion.
- `gh` is unauthenticated, so PR heads were read with `git ls-remote origin 'refs/pull/*/head'` (no API, no token).
