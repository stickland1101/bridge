# BRANCH-CLEANUP-BATCH10-DONE

- lane: `fix/branch-cleanup-batch10-20261219`
- repo: bridge
- isolated clone: `/tmp/bcb10-10-20261219-081332-9a6fd77a/repo` (unique suffix `10-20261219-081332-9a6fd77a`)
- session tmp: `/tmp/bcb10-10-20261219-081332-9a6fd77a`
- marker: `BRANCH-CLEANUP-BATCH10-DONE`
- date: 2026-12-19
- integration target: `beta` (`main`/`beta` are never deleted)
- report branch: `origin/fix/branch-cleanup-batch10-20261219`
- nature: pure verification/report. No code module changed, no push to `main`/`beta`, no remote branch deleted.

## Gate0

| check | result |
|---|---|
| hostname | `dca96ee289c7` (12-hex; **not** used alone as sandbox proof; not `hcss-ecs-47d5`) |
| /work/<repo> checkout | PASS: `/work` exists; `/work/bridge` is a git worktree (`git rev-parse --is-inside-work-tree` -> `true`, toplevel `/work/bridge`) |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` (broker, not anonymous github) |
| insteadOf rewrite | PASS: `https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`, `git@github.com:`; cnb same shape (credential values not printed) |
| credential helper | `!cred-git-helper` (broker capability; no real key read) |
| disk | overlay 108G, Avail 105G >= 20G |
| isolation | clone path has a unique suffix; session-specific `/tmp` subdir `/tmp/bcb10-10-20261219-081332-9a6fd77a` |

Conclusion: Gate0 PASS (`/work` exists and the target is positively verified as a git checkout at the broker remote; rewrite and credential helper present; disk sufficient).

## Snapshot

- first `git ls-remote --heads origin`: **115 heads**, sorted output sha256 `0b67b4b6a8acdad57e38fa7b99bac2b22bac7e9ccda27f3644c9417b51d634cd`.
- final snapshot used for all counts: **114 heads**, sorted output sha256 `c841eb8e0cd5bdfee03edf6dca94223d3d301ebd8421fe2436ef1cbff7f3ebb5`.
- final tips: `main=b4596fcd935e416636e3f4930126cec51765e151`, `beta=e2e808c8badb0ab56d7e6fa2767ea824d221df8c`.
- PR heads: `git ls-remote origin 'refs/pull/*/head'` = 37 refs (unchanged during the run); 1 surviving branch tip matches a PR head (`fix/capability-binding-live-20261216`).
- concurrent movement during the run (touched by this lane: **none**): `beta` advanced `1754564` -> `e2e808c`; `fix/bridge-beta-promote-integrate5-20261219` appeared; `fix/deploy-manifest-evidence-20261219` and `fix/merge-bridge-batch-br-20261219` disappeared (`merge-br` had been a proven ancestor of the old `beta`, i.e. another lane merged and deleted it).
- clone is **not shallow** (`git rev-parse --is-shallow-repository` -> `false`), `git replace -l` is empty, no grafts; all 114 tips exist locally.

## Method

1. Isolated filtered clone from `https://github.com/stickland1101/bridge.git` (rewritten to the broker): `git clone --filter=tree:0 --no-checkout --no-tags --single-branch --branch main <url> /tmp/bcb10-.../repo`. No anonymous private access.
2. `beta` plus every head fetched with explicit refspecs and `--filter=tree:0` (`refs/heads/beta:...`, `+refs/heads/*:refs/remotes/origin/*`). Commit objects only (in-pack 2282 objects, ~794 KB); no trees/blobs, no lazy fetch, no `--no-filter`/`--unshallow`/`--find-object`, no bulk blob comparison.
3. Ancestry per head (tip must exist first): `git merge-base --is-ancestor <tip> refs/remotes/origin/beta` and separately `... refs/remotes/origin/main`. rc distribution over 114 heads: beta rc0=4 rc1=110 other=0; main rc0=4 rc1=110 other=0. rc=0 proves ancestry; rc=1 or anything else is kept, never guessed.
4. Supersede evidence at commit level only: `git rev-list <tip>` sets; A is superseded-by B only if A's tip is contained in B's tip (no content/patch comparison, no tree materialization).
5. Protected and never deleted: `main`/`beta`/`master`; `backup*`/`*-backup*`; `live*`/`*-live-*`; the 20261219 in-flight window; PR head SHAs (`refs/pull/*/head`); report/audit/cleanup evidence (`fix/branch-*`); integration/merge branches (`fix/merge-bridge-*`); branches checked out in worktrees. The dispatch's `6525/6535` integration branches do not exist in this repo (PR refs are #6-#42); the PR-head and merge-branch protections cover that rule.
6. A branch would be deleted only if **proven ancestor AND unprotected**, cap 60, via `git push origin --delete <b>` (never force), followed by a per-branch `ls-remote` re-check. No branch qualified, so no delete command was issued.

## Result

- **deleted: 0** (cap 60; **0 x 403**; no `push --delete` was run, therefore no deletion rc to quote).
- final heads: **114**; after this report branch push: **115**.
- **proven ancestor: 6** (`main`, `beta`, `fix/canary-b4596fc-bridge-20261219`, `fix/canary-ea5115e-bridge-20261219`, `fix/merge-bridge-batch-bp-20261219`, `fix/relay-detach-semantic-merge-20261219`), all protected -> **0 deleted**.
- **merged-but-not-deleted remaining** (excluding `main`/`beta`): **4**, all protected (see below).
- **unproven / kept: 108** = 85 unmerged/unique + 5 superseded (commit evidence only) + 18 protected-but-unproven.
- **protected: 24** (2 permanent `main`/`beta` + 22 others).
- **superseded (kept): 5**; **conflict test: not performed** (would need tree/blob materialization, which the no-lazy-fetch rule prohibits) -> conflict status UNKNOWN for the 108 unproven heads; none was deleted on a guess.
- no push to `main` or `beta`; this lane changed **no** remote ref.

### Deleted

None.

### Merged but not deleted (all protected)

| branch | tip | ancestor of | protection |
|---|---|---|---|
| `main` | `b4596fc` | - (itself) | permanent mainline; worktree |
| `beta` | `e2e808c` | - (itself) | permanent mainline |
| `fix/canary-b4596fc-bridge-20261219` | `b4596fc` | `main` | 20261219 in-flight |
| `fix/canary-ea5115e-bridge-20261219` | `ea5115e` | `main`, `beta` | 20261219 in-flight |
| `fix/merge-bridge-batch-bp-20261219` | `201184f` | `beta` | 20261219 in-flight; integration |
| `fix/relay-detach-semantic-merge-20261219` | `f70b834` | `main`, `beta` | 20261219 in-flight |

### Protected (never deleted)

- permanent: `main`, `beta`
- 20261219 in-flight window (16 names in the final snapshot): `fix/branch-cleanup-batch7-20261219`, `fix/branch-cleanup-batch9-20261219`, `fix/bridge-beta-promote-integrate5-20261219`, `fix/canary-b4596fc-bridge-20261219`, `fix/canary-ea5115e-bridge-20261219`, `fix/disk-retention-verify-20261219`, `fix/laneq-auto-settle-20261219`, `fix/laneq-dispatch-sink-20261219`, `fix/laneq-inflight-ledger-20261219`, `fix/merge-bridge-batch-bp-20261219`, `fix/merge-bridge-batch-bq-20261219`, `fix/no-self-imposed-limits-20261219`, `fix/relay-detach-backend-stream-20261219`, `fix/relay-detach-semantic-merge-20261219`, `fix/retention-delete-to-main-20261219`, `fix/transcript-archive-disk-20261219`
- live: `feat/lane-queue-live-20261217`, `fix/capability-binding-live-20261216` (also PR head), `fix/cred-derive-live-debug-20261215`
- backup: `fix/session-backups-retention-20261217`
- integration/merge: `fix/merge-bridge-batch-z-20261218`, `fix/merge-bridge-batch54-20261217` (+ the 20261219 merge branches above)
- cleanup report branches already accounted: `fix/branch-cleanup-batch7-20261219`, `fix/branch-cleanup-batch9-20261219`

Also protected in the initial snapshot but gone from the remote before the final snapshot (deleted by another lane; this lane did not delete them): `fix/deploy-manifest-evidence-20261219`, `fix/merge-bridge-batch-br-20261219`.

### Superseded (kept; commit containment only, no content comparison)

| branch | contained in |
|---|---|
| `fix/bridge-beta-promote-preflight-20261218` | `fix/bridge-beta-promote-preflight2-20261218` |
| `fix/cred-install-rewrite-20261218-rebased-beta` | `fix/cred-relay-rebase-beta-20261218` |
| `fix/double-heartbeat-v4-20261216` | `fix/double-heartbeat-v5-20261216` |
| `fix/lane-hibernate-wake-v2-20261216` | `fix/lane-hibernate-wake-v3-20261216`, `...-v4-...` |
| `fix/lane-hibernate-wake-v3-20261216` | `fix/lane-hibernate-wake-v4-20261216` |

None of these is merged into `main`/`beta`, so none is deletable under this task's rule.

## New issues / observations

1. `main` and `beta` have diverged: merge-base `aea6bbf` (2026-12-19), `main` has 3 commits not in `beta`, `beta` has 4 not in `main`. Both are protected; this lane did nothing.
2. Active concurrent movement: `beta` advanced and 2 branches were deleted / 1 added while this run was in progress. All counts use the final snapshot `c841eb8e...`.
3. `fix/branch-cleanup-batch9-20261219` exists on the remote, but no batch9 report is in this `/work/bridge` checkout; batch9 evidence may be pending merge. Kept (protected).
4. A local worktree `/tmp/bs-5846919ac7/bridge` is on `fix/merge-bridge-batch-bs-20261219`, which is not among the remote heads at snapshot time; it is a local in-flight branch and was protected by the worktree rule.
5. No branch named `6525`/`6535` exists in this repo (PR refs are #6-#42); the corresponding integration-branch protection is covered by PR-head/merge-branch rules.

No blocking issue; `lane_notify blocked` is not needed.

## Smoke

Pure report / verification: **no code module was changed**, so there is no startup/path/interface smoke test. Only read-only git plumbing was run (`ls-remote`, filtered `clone`/`fetch`, `rev-list`, `merge-base --is-ancestor`, `for-each-ref`). No unit/build result is claimed as smoke.

## Settlement

已结算待合 (settled, pending merge): this report and its marker are pushed on `fix/branch-cleanup-batch10-20261219`; this lane did not merge it into `beta` and does not claim completion beyond the marker.

## Appendix: full `ls-remote` head classification (114 heads, final snapshot)

Format: `branch<TAB>tip12<TAB>tip_date<TAB>B=ancestor_of_beta M=ancestor_of_main<TAB>ub=unique_commits_vs_beta<TAB>class<TAB>protection<TAB>superseded_by`. `ub=0` means ancestor of `beta`.

```text
beta	e2e808c8badb	2026-12-19	B=1 M=0	ub=0	保护	永久:主线	sup=-
feat/deploy-chain-gpt62sol-20261216	1858e234e47d	2026-12-16	B=0 M=0	ub=3	未合/待确认	-	sup=-
feat/deploy-manifest-order-20261217	55637e9b7b2f	2026-12-17	B=0 M=0	ub=2	未合/待确认	-	sup=-
feat/deploy-version-handshake-20261217	f0ed77c849a3	2026-12-17	B=0 M=0	ub=3	未合/待确认	-	sup=-
feat/infra-perf-gpt62sol-20261216	670bbd9ba0f1	2026-12-16	B=0 M=0	ub=1	未合/待确认	-	sup=-
feat/lane-queue-live-20261217	6bd50c2d0016	2026-12-17	B=0 M=0	ub=2	保护	live	sup=-
feat/second-deploy-gpt62sol-20261216	88911d249419	2026-12-16	B=0 M=0	ub=3	未合/待确认	-	sup=-
feat/unicom-win-probe-20261217	3793c114b8a9	2026-12-17	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/acp-sync-limit-20261217	94cdcfb96b3c	2026-12-17	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/audit-true-verify-20261218	d35e67a62d90	2026-12-18	B=0 M=0	ub=2	未合/待确认	-	sup=-
fix/backtest-check-gate-post-20261216	b3b9a229f05b	2026-12-16	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/backtest-env-separation-v2-20261216	3a79ee61ed3c	2026-12-16	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/backtest-env-separation-v3-20261216	62741b82f929	2026-12-16	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/branch-cleanup-batch7-20261219	272dd5a5a96a	2026-12-19	B=0 M=0	ub=1	保护	在飞:20261219;清理报告支	sup=-
fix/branch-cleanup-batch9-20261219	5d3e6947136c	2026-12-19	B=0 M=0	ub=1	保护	在飞:20261219;清理报告支	sup=-
fix/bridge-beta-promote-integrate5-20261219	8ab81f4d5638	2026-12-19	B=0 M=0	ub=8	保护	在飞:20261219	sup=-
fix/bridge-beta-promote-preflight-20261218	292d7a5f4002	2026-12-18	B=0 M=0	ub=1	被取代(祖先证据)	-	sup=fix/bridge-beta-promote-preflight2-20261218
fix/bridge-beta-promote-preflight2-20261218	69cdf68d6c51	2026-12-18	B=0 M=0	ub=2	未合/待确认	-	sup=-
fix/bridge-beta-promote-rehearsal-20261218	3f68e18fc173	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/bridge-lane-queue-internal-20261216	0cbf0ab38448	2026-12-15	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/broker-entry-investigate-widen-v2-20261216	f69df4708f53	2026-12-16	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/broker-ref-policy-sync-20261216	e71d3b73f47b	2026-12-16	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/canary-b4596fc-bridge-20261219	b4596fcd935e	2026-12-19	B=0 M=1	ub=3	保护	在飞:20261219	sup=-
fix/canary-ea5115e-bridge-20261219	ea5115e09b2e	2026-12-19	B=1 M=1	ub=0	保护	在飞:20261219	sup=-
fix/canary-merge-4c29f40-20261217	4523e6a40096	2026-12-17	B=0 M=0	ub=5	未合/待确认	-	sup=-
fix/canary-pool-20261218-1600	75bb9f54cf3c	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/capability-binding-live-20261216	eba7d64ec776	2026-12-16	B=0 M=0	ub=1	保护	live;供PR:tip为PR head	sup=-
fix/capmint-placement-v2-20261217	04af980c5ac5	2026-12-17	B=0 M=0	ub=12	未合/待确认	-	sup=-
fix/check-user-feedback-clean-20261215	2bfbd2dc46fa	2026-12-15	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/checkout-tmp-gate-v3-20261217	c0e3fa65fc88	2026-12-17	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/cooldown-reprobe-deadlock-20261218	d92ede169a69	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/cred-beta-push-retest-20261216	ed46bc702b87	2026-12-15	B=0 M=0	ub=4	未合/待确认	-	sup=-
fix/cred-beta-push-retest-probe-20261218	a24d8279e921	2026-12-17	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/cred-beta-push-retest2-20261216	1ef71721f297	2026-12-16	B=0 M=0	ub=2	未合/待确认	-	sup=-
fix/cred-broker-secret-import-20261214	a04f61b8bf92	2026-12-14	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/cred-canary-v11-20261215	25b5c86e11ce	2026-12-15	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/cred-delete-stale-comments-20261218	e8057ccfc86f	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/cred-delete-stale-comments-rebase-20261218	4cacd036f5a3	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/cred-delete-stale-comments-rebase3-20261218	f325944ab461	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/cred-deploy-retest-20261217	0cd704050381	2026-12-17	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/cred-derive-live-debug-20261215	bb78d9a78ec9	2026-12-15	B=0 M=0	ub=1	保护	live	sup=-
fix/cred-install-rewrite-20261218-rebased-beta	63ce06c1d0ad	2026-12-18	B=0 M=0	ub=4	被取代(祖先证据)	-	sup=fix/cred-relay-rebase-beta-20261218
fix/cred-lease-exact-repo-v2-20261216	e7b2bf107a1d	2026-12-16	B=0 M=0	ub=3	未合/待确认	-	sup=-
fix/cred-multirepo-v2-20261217	887013088eab	2026-12-17	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/cred-relay-rebase-beta-20261218	e69675f65849	2026-12-18	B=0 M=0	ub=6	未合/待确认	-	sup=-
fix/cred-resign-refresh-e2e-20261218	4dd6028e19c1	2026-12-17	B=0 M=0	ub=2	未合/待确认	-	sup=-
fix/dash-envelope-missing-pool-20261218	7429fd45d7f4	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/dash-execqueue-readonly-20261217	4da7f24d5168	2026-12-17	B=0 M=0	ub=2	未合/待确认	-	sup=-
fix/dash-firstbuild-backtest-20261216	6e308e806a48	2026-12-16	B=0 M=0	ub=3	未合/待确认	-	sup=-
fix/dash-overview-backtest-harness-20261216	1c78c0e13666	2026-12-16	B=0 M=0	ub=2	未合/待确认	-	sup=-
fix/dash-provider-envelope-pool-20261218	aaa79b797619	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/dash-session-count-20261216	9b02b369080e	2026-12-15	B=0 M=0	ub=3	未合/待确认	-	sup=-
fix/dash-session-count-recheck-20261218	2de57dcbe929	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/deploy-acpbin-sync-20261217	2547eb6003f4	2026-12-17	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/disk-memory-governance-20261216	04be93433b27	2026-12-15	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/disk-retention-verify-20261219	d81b2dcbd54f	2026-12-19	B=0 M=0	ub=1	保护	在飞:20261219	sup=-
fix/dispatch-capability-repo-binding-20261218	228772b51dfd	2026-12-18	B=0 M=0	ub=2	未合/待确认	-	sup=-
fix/double-heartbeat-20261216	227ee6a52cb4	2026-12-16	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/double-heartbeat-v2-20261216	f05e7d36d110	2026-12-16	B=0 M=0	ub=4	未合/待确认	-	sup=-
fix/double-heartbeat-v4-20261216	984a87cdc9a8	2026-12-16	B=0 M=0	ub=2	被取代(祖先证据)	-	sup=fix/double-heartbeat-v5-20261216
fix/double-heartbeat-v5-20261216	99d3877fe61b	2026-12-16	B=0 M=0	ub=4	未合/待确认	-	sup=-
fix/empty-workspace-regress-20261218	c6152b97365e	2026-12-17	B=0 M=0	ub=2	未合/待确认	-	sup=-
fix/emptyws-writecheck-20261218	a0376d27ee3f	2026-12-17	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/keeper-inbox-wake-integration-v2-20261216	ddb06e3ec375	2026-12-16	B=0 M=0	ub=4	未合/待确认	-	sup=-
fix/lane-hibernate-wake-20261216	ef9253434603	2026-12-16	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/lane-hibernate-wake-v2-20261216	c34df563591d	2026-12-16	B=0 M=0	ub=2	被取代(祖先证据)	-	sup=fix/lane-hibernate-wake-v3-20261216,fix/lane-hibernate-wake-v4-20261216
fix/lane-hibernate-wake-v3-20261216	6be4569ed71a	2026-12-16	B=0 M=0	ub=4	被取代(祖先证据)	-	sup=fix/lane-hibernate-wake-v4-20261216
fix/lane-hibernate-wake-v4-20261216	9865c971e541	2026-12-16	B=0 M=0	ub=5	未合/待确认	-	sup=-
fix/lane-notify-done-gate-20261216	4c367cadc84c	2026-12-16	B=0 M=0	ub=2	未合/待确认	-	sup=-
fix/lane-notify-migration-verify-20261216	20ebd0621eae	2026-12-15	B=0 M=0	ub=2	未合/待确认	-	sup=-
fix/lane-notify-migration-verify-v2-20261216	149e8b4df1a2	2026-12-16	B=0 M=0	ub=2	未合/待确认	-	sup=-
fix/lane-queue-depends-on-20261216	8062c1b0d93c	2026-12-16	B=0 M=0	ub=2	未合/待确认	-	sup=-
fix/laneq-auto-settle-20261219	cf9fd87f927a	2026-12-18	B=0 M=0	ub=4	保护	在飞:20261219	sup=-
fix/laneq-dispatch-sink-20261219	58bfdbfb6c57	2026-12-18	B=0 M=0	ub=2	保护	在飞:20261219	sup=-
fix/laneq-inflight-ledger-20261219	9aadab954c47	2026-12-18	B=0 M=0	ub=2	保护	在飞:20261219	sup=-
fix/lanequeue-mvp-backtest-20261216	34569fbaf097	2026-12-16	B=0 M=0	ub=4	未合/待确认	-	sup=-
fix/mcp-relay-conn-limit-20261217	5756a4cc1780	2026-12-17	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/mcp-tunnel-failopen-20261215	561f174911ea	2026-12-15	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/merge-bridge-batch-bp-20261219	201184f97fea	2026-12-19	B=1 M=0	ub=0	保护	在飞:20261219;集成/合并支	sup=-
fix/merge-bridge-batch-bq-20261219	ea8041fcba69	2026-12-19	B=0 M=0	ub=1	保护	在飞:20261219;集成/合并支	sup=-
fix/merge-bridge-batch-z-20261218	df6c159799c3	2026-12-18	B=0 M=0	ub=1	保护	集成/合并支	sup=-
fix/merge-bridge-batch54-20261217	152abbdcbac4	2026-12-16	B=0 M=0	ub=1	保护	集成/合并支	sup=-
fix/migrate-cred-coords-20261217	f20504194f6e	2026-12-17	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/migration-exhausted-cooldown-20261216	cdb6e6a74377	2026-12-16	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/no-self-imposed-limits-20261219	1df98b9fd643	2026-12-19	B=0 M=0	ub=5	保护	在飞:20261219	sup=-
fix/path-selfcheck-g-20261218	9db12e98a097	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/pi-acp-dist-sync-20261218	6c18f47b38b2	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/pool-recovery-probe-20261215-1355	d47babf1e5c7	2026-12-15	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/quarantine-pr-preflight-20261218	e2739dafed7a	2026-12-18	B=0 M=0	ub=2	未合/待确认	-	sup=-
fix/relay-backends-hotreload-20261216	8b25d2fefe7b	2026-12-16	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/relay-closefin-retest-20261218	03e48dad1597	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/relay-detach-backend-stream-20261219	28865652552a	2026-12-18	B=0 M=0	ub=1	保护	在飞:20261219	sup=-
fix/relay-detach-semantic-merge-20261219	f70b834256d8	2026-12-19	B=1 M=1	ub=0	保护	在飞:20261219	sup=-
fix/relay-entrypoint-perm-test-20261218	1849a41c79ef	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/relay-entrypoint-perm-test-20261218-rebased-beta	5287380ac7f8	2026-12-18	B=0 M=0	ub=3	未合/待确认	-	sup=-
fix/relay-lease-register-reject-verify-20261218	21669141ece9	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/relay-stream-drop-20261218b	e3ddf6686396	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/retention-delete-to-main-20261219	97ad6c843714	2026-12-18	B=0 M=0	ub=4	保护	在飞:20261219	sup=-
fix/session-backups-retention-20261217	19eb31c1d9d8	2026-12-17	B=0 M=0	ub=1	保护	备份	sup=-
fix/stale-investigate-comments-20261218	37a57b8bcaad	2026-12-17	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/transcript-archive-disk-20261219	bf9845ca35ae	2026-12-18	B=0 M=0	ub=2	保护	在飞:20261219	sup=-
fix/windows-exe-self-uninstall-20261216	8acda9fbbb26	2026-12-16	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/windows-exe-self-uninstall-v2-20261216	d1979e080292	2026-12-16	B=0 M=0	ub=2	未合/待确认	-	sup=-
fix/windows-exe-vet-20261217	2a28dec134cf	2026-12-17	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/zombie-close-verify-20261218	289d7be19433	2026-12-18	B=0 M=0	ub=1	未合/待确认	-	sup=-
fix/zombie-session-audit-20261218	4d86ff5a10fc	2026-12-18	B=0 M=0	ub=2	未合/待确认	-	sup=-
fix/zombie-session-close-20261218b	d56395c60905	2026-12-18	B=0 M=0	ub=4	未合/待确认	-	sup=-
investigate/bridge-beta-ready-9cb3104-20261215	4f7abbb68756	2026-12-15	B=0 M=0	ub=1	未合/待确认	-	sup=-
investigate/bridge-beta-ready-dba1e135-20261215	969491bf1dee	2026-12-15	B=0 M=0	ub=1	未合/待确认	-	sup=-
investigate/bridge-control-image-49b66bb-20261215	402d1ff5dd97	2026-12-15	B=0 M=0	ub=1	未合/待确认	-	sup=-
investigate/bridge-deploy-ready-2f7a154-20261215	1794a73717e5	2026-12-15	B=0 M=0	ub=1	未合/待确认	-	sup=-
investigate/bridge-deploy-ready-49b66bb-20261215	b90b46ba53e0	2026-12-15	B=0 M=0	ub=2	未合/待确认	-	sup=-
investigate/bridge-image-ready-49b66bb-20261215	a7d82ec42c69	2026-12-15	B=0 M=0	ub=1	未合/待确认	-	sup=-
main	b4596fcd935e	2026-12-19	B=0 M=1	ub=3	保护	永久:主线;worktree检出	sup=-
```
