# BRANCH-CLEANUP-BATCH11-DONE

- lane: `fix/branch-cleanup-batch11-20261219`
- repo: bridge
- isolated clone: `/tmp/bc11-01a28d94/bridge.git` (unique suffix `01a28d94`)
- session tmp: `/tmp/bc11-01a28d94`
- marker: `BRANCH-CLEANUP-BATCH11-DONE`
- date: 2026-12-19
- integration target: `beta` (`main`/`beta` are never deleted)
- report branch: `origin/fix/branch-cleanup-batch11-20261219`
- input: batch10 report `reports/branch-cleanup-batch10-20261219.md` at `e1127cb`, read from the isolated clone
- nature: pure verification/report. No code module changed, no push to `main`/`beta`, no remote branch deleted.

## Gate0

| check | result |
|---|---|
| hostname | `9087d0d07a55` (12-hex; **not** used alone as sandbox proof; not `hcss-ecs-47d5`) |
| /work/<repo> checkout | PASS: `/work` exists; `/work/bridge` is a git worktree (`git rev-parse --is-inside-work-tree` -> `true`) |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` (broker, not anonymous github) |
| insteadOf rewrite | PASS: `https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`, `git@github.com:`; cnb same shape (credential values not printed) |
| credential helper | `!cred-git-helper` (broker capability; no real key read) |
| disk | overlay 108G, Avail 106G >= 20G |
| isolation | clone path has a unique suffix; session-specific `/tmp` subdir `/tmp/bc11-01a28d94` |

Conclusion: Gate0 PASS (`/work` exists and the target is positively verified as a git checkout at the broker remote; rewrite and credential helper present; disk sufficient).

## Snapshot

- initial `git ls-remote --heads origin` (at clone time): **118 heads**, sorted output sha256 `9e406ab4b37c44ba2b82dd1264adb28cc7292687319156d665e6bc265a8b0e66`.
- final snapshot used for all counts and ancestry in this report: **117 heads**, sorted output sha256 `f43b28050fe418b96c6513b56ad97c5d1fbf320f93cf96b80b02e18236a5fe65`; the mirror refs matched this live snapshot 117/117 (`CLONE-MATCHES-LIVE`).
- final tips: `main=789062b8c4bab20326b2780af2f9f9cbf5a97ffd`, `beta=e2e808c8badb0ab56d7e6fa2767ea824d221df8c`.
- PR heads: `git ls-remote origin 'refs/pull/*/head'` = 38 refs, sha256 `eb10e7193d06e4f3ccc671557c55258a896b5666ee8e9c0f761d013079419645`; 1 surviving branch tip matches a PR head (`fix/capability-binding-live-20261216`).
- concurrent movement during the run: `main` advanced `b4596fc` -> `789062b` (PR #43 merge of `fix/bridge-beta-promote-integrate5-20261219`), that branch was then deleted; `fix/no-self-imposed-limits-20261219` advanced `f22bdc1` -> `1a71507`; PR ref #43 appeared. All counts below use the final snapshot.
- `main`/`beta` relation: merge-base is the `beta` tip `e2e808c` (`beta` is contained in `main`; `main` is 9 commits ahead, `beta` 0 ahead).

## Method

1. Isolated full mirror clone from `https://github.com/stickland1101/bridge.git` (rewritten to the broker): `git clone --mirror <url> /tmp/bc11-01a28d94/bridge.git`. No anonymous private access, no force.
2. Every head tip was checked locally against the live-tip objects already present in the mirror: `git merge-base --is-ancestor <tip> refs/heads/beta` and separately `... refs/heads/main`. No lazy fetch was used for ancestry; rc=0 proves ancestry, rc=1 or anything else is kept as unproven.
3. Supersede evidence at commit level only: containment by `merge-base --is-ancestor` between tips (no content/patch comparison). A is superseded-by B only if A's tip is contained in B's tip.
4. Conflict test against `beta` used the already-complete mirror objects (no fetch): `git merge-tree --write-tree refs/heads/beta <tip>`; rc=0 clean, rc=1 conflict, anything else is UNKNOWN, never guessed.
5. Protected and never deleted: `main`/`beta`/`master`; `backup*`/`*-backup*`; `live*`/`*-live-*`; the 20261219 in-flight window; PR head SHAs (`refs/pull/*/head`); report/audit/cleanup evidence (`fix/branch-*`); integration/merge branches (`fix/merge-bridge-*`); branches checked out in worktrees. The dispatch ids `6558`/`6482`/`6542` do not map to branch names in this repo; their protection is covered by the in-flight window, PR-head and merge-branch rules.
6. A branch would be deleted only if **proven ancestor AND unprotected**, cap 60, via `git push origin --delete <b>` (never force), followed by a per-branch `ls-remote` re-check. No branch qualified, so no delete command was issued.

## Result

- **deleted: 0** (cap 60; **0 x 403**; no `push --delete` was run, therefore no deletion rc to quote).
- final heads: **117**; after this report branch push: **118** (this report branch itself).
- **proven ancestor: 6** (`main`, `beta`, `fix/canary-b4596fc-bridge-20261219`, `fix/canary-ea5115e-bridge-20261219`, `fix/merge-bridge-batch-bp-20261219`, `fix/relay-detach-semantic-merge-20261219`); all except `main`/`beta` are protected -> **0 deleted**.
- **merged but not deleted** (excluding `main`/`beta`): **4**, all protected.
- **unproven / kept: 111** = 90 unprotected (46 conflict + 38 clean-merge valuable + 5 superseded + 1 conflict-unknown) + 21 protected.
- **protected: 27** (2 permanent `main`/`beta` + 25 others).
- **superseded (kept): 8** (3 protected, 5 unprotected).
- **conflict test** over 113 non-beta-ancestor heads: rc0=53, rc1=59, rc128=1 (`fix/cred-canary-v11-20261215`: unrelated history) -> conflict UNKNOWN where not rc0/rc1; 4 beta-ancestor heads were not tested (already merged).
- no push to `main` or `beta`; this lane changed **no** remote ref.

### Deleted

None. No branch was both proven ancestor and unprotected, so no `push --delete` was issued and there is no deletion rc to report.

### Merged but not deleted (all protected)

| branch | tip | ancestor of | protection |
|---|---|---|---|
| `fix/canary-b4596fc-bridge-20261219` | `b4596fc` | `main` (old tip) | 20261219 in-flight |
| `fix/canary-ea5115e-bridge-20261219` | `ea5115e` | `main`, `beta` | 20261219 in-flight |
| `fix/merge-bridge-batch-bp-20261219` | `201184f` | `beta` | 20261219 in-flight; integration |
| `fix/relay-detach-semantic-merge-20261219` | `f70b834` | `main`, `beta` | 20261219 in-flight |

### Protected (never deleted)

- permanent: `main`, `beta`
- 20261219 in-flight window (19 names in the final snapshot): `fix/branch-cleanup-batch7-20261219`, `fix/branch-cleanup-batch9-20261219`, `fix/branch-cleanup-batch10-20261219`, `fix/canary-b4596fc-bridge-20261219`, `fix/canary-ea5115e-bridge-20261219`, `fix/disk-retention-verify-20261219`, `fix/disk-rootcause-20261219b`, `fix/laneq-auto-settle-20261219`, `fix/laneq-dispatch-sink-20261219`, `fix/laneq-inflight-ledger-20261219`, `fix/merge-bridge-batch-bp-20261219`, `fix/merge-bridge-batch-bq-20261219`, `fix/merge-bridge-batch-bt-20261219`, `fix/merge-bridge-batch-bu-20261219`, `fix/no-self-imposed-limits-20261219`, `fix/relay-detach-backend-stream-20261219`, `fix/relay-detach-semantic-merge-20261219`, `fix/retention-delete-to-main-20261219`, `fix/transcript-archive-disk-20261219`
- live: `feat/lane-queue-live-20261217`, `fix/capability-binding-live-20261216` (also PR head), `fix/cred-derive-live-debug-20261215`
- backup: `fix/session-backups-retention-20261217`
- integration/merge: `fix/merge-bridge-batch-z-20261218`, `fix/merge-bridge-batch54-20261217` (+ the 20261219 merge branches above)
- cleanup report branches already accounted: `fix/branch-cleanup-batch7-20261219`, `fix/branch-cleanup-batch9-20261219`, `fix/branch-cleanup-batch10-20261219`
- worktree checkout: `main` (this checkout); a local worktree `/work/brcleanup-colab-b4-20261219090123-11654` is on `fix/branch-cleanup-colab-4-20261219`, which is not a remote head, so it does not affect the remote count.

### Superseded (kept; commit containment only, no content comparison)

| branch | contained in | protected |
|---|---|---|
| `fix/branch-cleanup-batch10-20261219` | `fix/merge-bridge-batch-bt-20261219`, `...-bu-...` | yes (report; in-flight) |
| `fix/merge-bridge-batch-bt-20261219` | `fix/merge-bridge-batch-bu-20261219` | yes (integration; in-flight) |
| `fix/disk-rootcause-20261219b` | `fix/merge-bridge-batch-bu-20261219` | yes (in-flight) |
| `fix/bridge-beta-promote-preflight-20261218` | `fix/bridge-beta-promote-preflight2-20261218` | no |
| `fix/cred-install-rewrite-20261218-rebased-beta` | `fix/cred-relay-rebase-beta-20261218` | no |
| `fix/double-heartbeat-v4-20261216` | `fix/double-heartbeat-v5-20261216` | no |
| `fix/lane-hibernate-wake-v2-20261216` | `fix/lane-hibernate-wake-v3-20261216`, `...-v4-...` | no |
| `fix/lane-hibernate-wake-v3-20261216` | `fix/lane-hibernate-wake-v4-20261216` | no |

None of the unprotected ones is merged into `main`/`beta`, so none is deletable under this task's rule.

## New issues / observations

1. Concurrent movement: `main` advanced to `789062b` during the run (PR #43), `fix/bridge-beta-promote-integrate5-20261219` was merged and deleted, `fix/no-self-imposed-limits-20261219` advanced. All counts use the final snapshot `f43b2805...`.
2. `main` now contains `beta` (merge-base = `beta` tip `e2e808c`; `main` 9 ahead). No divergence remains at the final snapshot; both protected, this lane did nothing.
3. Batch9 and batch10 reports are on their own branches and not in this `/work/bridge` checkout; kept as report evidence.
4. New integration branches `fix/merge-bridge-batch-bt-20261219` and `...-bu-...` appeared since batch10; `bu` contains `bt`, `disk-rootcause-20261219b` and the batch10 report commit. Protected.
5. `fix/cred-canary-v11-20261215` has unrelated history to `beta` (`merge-tree` rc=128), so its conflict status is UNKNOWN; kept.
6. No branch named `6558`/`6482`/`6542` exists in this repo; no blind deletion was done for unmapped ids.

No blocking issue; `lane_notify blocked` is not needed.

## Smoke

Pure report / verification: **no code module was changed**, so there is no startup/path/interface smoke test. Only read-only git plumbing was run (`ls-remote`, mirror `clone`/`fetch`, `rev-list`, `merge-base --is-ancestor`, `merge-tree`, `for-each-ref`). No unit/build result is claimed as smoke.

## Settlement

已结算待合 (settled, pending merge): this report and its marker are pushed on `fix/branch-cleanup-batch11-20261219`; this lane did not merge it into `beta` and does not claim completion beyond the marker.

## Appendix: full head classification (117 heads, final snapshot)

Format: `branch<TAB>tip12<TAB>tip_date<TAB>B=ancestor_of_beta M=ancestor_of_main<TAB>ub=unique_commits_vs_beta<TAB>conflict=rc of merge-tree into beta (n/a=already ancestor)<TAB>class<TAB>protection<TAB>superseded_by`. `ub=0` means ancestor of `beta`.

```text
branch	tip12	date	B	M	ub	conflict	rc	class	protection	superseded_by
beta	e2e808c8badb	2026-12-19	0	0	0	n/a	保护	永久:主线;worktree检出	-
feat/deploy-chain-gpt62sol-20261216	1858e234e47d	2026-12-16	1	1	3	0	未合有价值	-	-
feat/deploy-manifest-order-20261217	55637e9b7b2f	2026-12-17	1	1	2	0	未合有价值	-	-
feat/deploy-version-handshake-20261217	f0ed77c849a3	2026-12-17	1	1	3	1	冲突	-	-
feat/infra-perf-gpt62sol-20261216	670bbd9ba0f1	2026-12-16	1	1	1	0	未合有价值	-	-
feat/lane-queue-live-20261217	6bd50c2d0016	2026-12-17	1	1	2	0	保护	live	-
feat/second-deploy-gpt62sol-20261216	88911d249419	2026-12-16	1	1	3	1	冲突	-	-
feat/unicom-win-probe-20261217	3793c114b8a9	2026-12-17	1	1	1	0	未合有价值	-	-
fix/acp-sync-limit-20261217	94cdcfb96b3c	2026-12-17	1	1	1	1	冲突	-	-
fix/audit-true-verify-20261218	d35e67a62d90	2026-12-18	1	1	2	1	冲突	-	-
fix/backtest-check-gate-post-20261216	b3b9a229f05b	2026-12-16	1	1	1	1	冲突	-	-
fix/backtest-env-separation-v2-20261216	3a79ee61ed3c	2026-12-16	1	1	1	1	冲突	-	-
fix/backtest-env-separation-v3-20261216	62741b82f929	2026-12-16	1	1	1	1	冲突	-	-
fix/branch-cleanup-batch10-20261219	e1127cb9370d	2026-12-19	1	1	4	0	保护	在飞:20261219;报告已入账	fix/merge-bridge-batch-bt-20261219,fix/merge-bridge-batch-bu-20261219
fix/branch-cleanup-batch7-20261219	272dd5a5a96a	2026-12-19	1	1	1	0	保护	在飞:20261219;报告已入账	-
fix/branch-cleanup-batch9-20261219	5d3e6947136c	2026-12-19	1	1	1	0	保护	在飞:20261219;报告已入账	-
fix/bridge-beta-promote-preflight-20261218	292d7a5f4002	2026-12-18	1	1	1	0	被取代	-	fix/bridge-beta-promote-preflight2-20261218
fix/bridge-beta-promote-preflight2-20261218	69cdf68d6c51	2026-12-18	1	1	2	0	未合有价值	-	-
fix/bridge-beta-promote-rehearsal-20261218	3f68e18fc173	2026-12-18	1	1	1	0	未合有价值	-	-
fix/bridge-lane-queue-internal-20261216	0cbf0ab38448	2026-12-15	1	1	1	0	未合有价值	-	-
fix/broker-entry-investigate-widen-v2-20261216	f69df4708f53	2026-12-16	1	1	1	1	冲突	-	-
fix/broker-ref-policy-sync-20261216	e71d3b73f47b	2026-12-16	1	1	1	1	冲突	-	-
fix/canary-b4596fc-bridge-20261219	b4596fcd935e	2026-12-19	1	0	3	0	保护	在飞:20261219	-
fix/canary-ea5115e-bridge-20261219	ea5115e09b2e	2026-12-19	0	0	0	n/a	保护	在飞:20261219	-
fix/canary-merge-4c29f40-20261217	4523e6a40096	2026-12-17	1	1	5	0	未合有价值	-	-
fix/canary-pool-20261218-1600	75bb9f54cf3c	2026-12-18	1	1	1	0	未合有价值	-	-
fix/capability-binding-live-20261216	eba7d64ec776	2026-12-16	1	1	1	1	保护	live;供PR:tip=PRhead	-
fix/capmint-placement-v2-20261217	04af980c5ac5	2026-12-17	1	1	12	1	冲突	-	-
fix/check-user-feedback-clean-20261215	2bfbd2dc46fa	2026-12-15	1	1	1	1	冲突	-	-
fix/checkout-tmp-gate-v3-20261217	c0e3fa65fc88	2026-12-17	1	1	1	1	冲突	-	-
fix/cooldown-reprobe-deadlock-20261218	d92ede169a69	2026-12-18	1	1	1	1	冲突	-	-
fix/cred-beta-push-retest-20261216	ed46bc702b87	2026-12-15	1	1	4	0	未合有价值	-	-
fix/cred-beta-push-retest-probe-20261218	a24d8279e921	2026-12-17	1	1	1	0	未合有价值	-	-
fix/cred-beta-push-retest2-20261216	1ef71721f297	2026-12-16	1	1	2	0	未合有价值	-	-
fix/cred-broker-secret-import-20261214	a04f61b8bf92	2026-12-14	1	1	1	1	冲突	-	-
fix/cred-canary-v11-20261215	25b5c86e11ce	2026-12-15	1	1	1	128	未合/待确认(冲突未知)	-	-
fix/cred-delete-stale-comments-20261218	e8057ccfc86f	2026-12-18	1	1	1	1	冲突	-	-
fix/cred-delete-stale-comments-rebase-20261218	4cacd036f5a3	2026-12-18	1	1	1	0	未合有价值	-	-
fix/cred-delete-stale-comments-rebase3-20261218	f325944ab461	2026-12-18	1	1	1	0	未合有价值	-	-
fix/cred-deploy-retest-20261217	0cd704050381	2026-12-17	1	1	1	0	未合有价值	-	-
fix/cred-derive-live-debug-20261215	bb78d9a78ec9	2026-12-15	1	1	1	0	保护	live	-
fix/cred-install-rewrite-20261218-rebased-beta	63ce06c1d0ad	2026-12-18	1	1	4	1	被取代	-	fix/cred-relay-rebase-beta-20261218
fix/cred-lease-exact-repo-v2-20261216	e7b2bf107a1d	2026-12-16	1	1	3	1	冲突	-	-
fix/cred-multirepo-v2-20261217	887013088eab	2026-12-17	1	1	1	0	未合有价值	-	-
fix/cred-relay-rebase-beta-20261218	e69675f65849	2026-12-18	1	1	6	1	冲突	-	-
fix/cred-resign-refresh-e2e-20261218	4dd6028e19c1	2026-12-17	1	1	2	0	未合有价值	-	-
fix/dash-envelope-missing-pool-20261218	7429fd45d7f4	2026-12-18	1	1	1	0	未合有价值	-	-
fix/dash-execqueue-readonly-20261217	4da7f24d5168	2026-12-17	1	1	2	1	冲突	-	-
fix/dash-firstbuild-backtest-20261216	6e308e806a48	2026-12-16	1	1	3	0	未合有价值	-	-
fix/dash-overview-backtest-harness-20261216	1c78c0e13666	2026-12-16	1	1	2	1	冲突	-	-
fix/dash-provider-envelope-pool-20261218	aaa79b797619	2026-12-18	1	1	1	1	冲突	-	-
fix/dash-session-count-20261216	9b02b369080e	2026-12-15	1	1	3	1	冲突	-	-
fix/dash-session-count-recheck-20261218	2de57dcbe929	2026-12-18	1	1	1	0	未合有价值	-	-
fix/deploy-acpbin-sync-20261217	2547eb6003f4	2026-12-17	1	1	1	1	冲突	-	-
fix/disk-memory-governance-20261216	04be93433b27	2026-12-15	1	1	1	1	冲突	-	-
fix/disk-retention-verify-20261219	d81b2dcbd54f	2026-12-19	1	1	1	0	保护	在飞:20261219	-
fix/disk-rootcause-20261219b	23c49653d89d	2026-12-19	1	1	4	0	保护	在飞:20261219	fix/merge-bridge-batch-bu-20261219
fix/dispatch-capability-repo-binding-20261218	228772b51dfd	2026-12-18	1	1	2	1	冲突	-	-
fix/double-heartbeat-20261216	227ee6a52cb4	2026-12-16	1	1	1	1	冲突	-	-
fix/double-heartbeat-v2-20261216	f05e7d36d110	2026-12-16	1	1	4	1	冲突	-	-
fix/double-heartbeat-v4-20261216	984a87cdc9a8	2026-12-16	1	1	2	1	被取代	-	fix/double-heartbeat-v5-20261216
fix/double-heartbeat-v5-20261216	99d3877fe61b	2026-12-16	1	1	4	1	冲突	-	-
fix/empty-workspace-regress-20261218	c6152b97365e	2026-12-17	1	1	2	0	未合有价值	-	-
fix/emptyws-writecheck-20261218	a0376d27ee3f	2026-12-17	1	1	1	0	未合有价值	-	-
fix/keeper-inbox-wake-integration-v2-20261216	ddb06e3ec375	2026-12-16	1	1	4	1	冲突	-	-
fix/lane-hibernate-wake-20261216	ef9253434603	2026-12-16	1	1	1	1	冲突	-	-
fix/lane-hibernate-wake-v2-20261216	c34df563591d	2026-12-16	1	1	2	1	被取代	-	fix/lane-hibernate-wake-v3-20261216,fix/lane-hibernate-wake-v4-20261216
fix/lane-hibernate-wake-v3-20261216	6be4569ed71a	2026-12-16	1	1	4	1	被取代	-	fix/lane-hibernate-wake-v4-20261216
fix/lane-hibernate-wake-v4-20261216	9865c971e541	2026-12-16	1	1	5	1	冲突	-	-
fix/lane-notify-done-gate-20261216	4c367cadc84c	2026-12-16	1	1	2	0	未合有价值	-	-
fix/lane-notify-migration-verify-20261216	20ebd0621eae	2026-12-15	1	1	2	1	冲突	-	-
fix/lane-notify-migration-verify-v2-20261216	149e8b4df1a2	2026-12-16	1	1	2	1	冲突	-	-
fix/lane-queue-depends-on-20261216	8062c1b0d93c	2026-12-16	1	1	2	1	冲突	-	-
fix/laneq-auto-settle-20261219	cf9fd87f927a	2026-12-18	1	1	4	1	保护	在飞:20261219	-
fix/laneq-dispatch-sink-20261219	58bfdbfb6c57	2026-12-18	1	1	2	1	保护	在飞:20261219	-
fix/laneq-inflight-ledger-20261219	9aadab954c47	2026-12-18	1	1	2	1	保护	在飞:20261219	-
fix/lanequeue-mvp-backtest-20261216	34569fbaf097	2026-12-16	1	1	4	1	冲突	-	-
fix/mcp-relay-conn-limit-20261217	5756a4cc1780	2026-12-17	1	1	1	1	冲突	-	-
fix/mcp-tunnel-failopen-20261215	561f174911ea	2026-12-15	1	1	1	1	冲突	-	-
fix/merge-bridge-batch-bp-20261219	201184f97fea	2026-12-19	0	0	0	n/a	保护	在飞:20261219;集成/合并支	-
fix/merge-bridge-batch-bq-20261219	ea8041fcba69	2026-12-19	1	1	1	0	保护	在飞:20261219;集成/合并支	-
fix/merge-bridge-batch-bt-20261219	3c1f4ef8e74e	2026-12-19	1	1	6	0	保护	在飞:20261219;集成/合并支	fix/merge-bridge-batch-bu-20261219
fix/merge-bridge-batch-bu-20261219	a4033dcd0d07	2026-12-19	1	1	10	0	保护	在飞:20261219;集成/合并支	-
fix/merge-bridge-batch-z-20261218	df6c159799c3	2026-12-18	1	1	1	0	保护	集成/合并支	-
fix/merge-bridge-batch54-20261217	152abbdcbac4	2026-12-16	1	1	1	0	保护	集成/合并支	-
fix/migrate-cred-coords-20261217	f20504194f6e	2026-12-17	1	1	1	1	冲突	-	-
fix/migration-exhausted-cooldown-20261216	cdb6e6a74377	2026-12-16	1	1	1	1	冲突	-	-
fix/no-self-imposed-limits-20261219	1a7150766496	2026-12-19	1	1	8	1	保护	在飞:20261219	-
fix/path-selfcheck-g-20261218	9db12e98a097	2026-12-18	1	1	1	0	未合有价值	-	-
fix/pi-acp-dist-sync-20261218	6c18f47b38b2	2026-12-18	1	1	1	1	冲突	-	-
fix/pool-recovery-probe-20261215-1355	d47babf1e5c7	2026-12-15	1	1	1	0	未合有价值	-	-
fix/quarantine-pr-preflight-20261218	e2739dafed7a	2026-12-18	1	1	2	0	未合有价值	-	-
fix/relay-backends-hotreload-20261216	8b25d2fefe7b	2026-12-16	1	1	1	1	冲突	-	-
fix/relay-closefin-retest-20261218	03e48dad1597	2026-12-18	1	1	1	0	未合有价值	-	-
fix/relay-detach-backend-stream-20261219	28865652552a	2026-12-18	1	1	1	1	保护	在飞:20261219	-
fix/relay-detach-semantic-merge-20261219	f70b834256d8	2026-12-19	0	0	0	n/a	保护	在飞:20261219	-
fix/relay-entrypoint-perm-test-20261218	1849a41c79ef	2026-12-18	1	1	1	1	冲突	-	-
fix/relay-entrypoint-perm-test-20261218-rebased-beta	5287380ac7f8	2026-12-18	1	1	3	1	冲突	-	-
fix/relay-lease-register-reject-verify-20261218	21669141ece9	2026-12-18	1	1	1	0	未合有价值	-	-
fix/relay-stream-drop-20261218b	e3ddf6686396	2026-12-18	1	1	1	0	未合有价值	-	-
fix/retention-delete-to-main-20261219	97ad6c843714	2026-12-18	1	1	4	1	保护	在飞:20261219	-
fix/session-backups-retention-20261217	19eb31c1d9d8	2026-12-17	1	1	1	1	保护	备份	-
fix/stale-investigate-comments-20261218	37a57b8bcaad	2026-12-17	1	1	1	1	冲突	-	-
fix/transcript-archive-disk-20261219	bf9845ca35ae	2026-12-18	1	1	2	1	保护	在飞:20261219	-
fix/windows-exe-self-uninstall-20261216	8acda9fbbb26	2026-12-16	1	1	1	1	冲突	-	-
fix/windows-exe-self-uninstall-v2-20261216	d1979e080292	2026-12-16	1	1	2	1	冲突	-	-
fix/windows-exe-vet-20261217	2a28dec134cf	2026-12-17	1	1	1	0	未合有价值	-	-
fix/zombie-close-verify-20261218	289d7be19433	2026-12-18	1	1	1	0	未合有价值	-	-
fix/zombie-session-audit-20261218	4d86ff5a10fc	2026-12-18	1	1	2	0	未合有价值	-	-
fix/zombie-session-close-20261218b	d56395c60905	2026-12-18	1	1	4	1	冲突	-	-
investigate/bridge-beta-ready-9cb3104-20261215	4f7abbb68756	2026-12-15	1	1	1	0	未合有价值	-	-
investigate/bridge-beta-ready-dba1e135-20261215	969491bf1dee	2026-12-15	1	1	1	0	未合有价值	-	-
investigate/bridge-control-image-49b66bb-20261215	402d1ff5dd97	2026-12-15	1	1	1	0	未合有价值	-	-
investigate/bridge-deploy-ready-2f7a154-20261215	1794a73717e5	2026-12-15	1	1	1	0	未合有价值	-	-
investigate/bridge-deploy-ready-49b66bb-20261215	b90b46ba53e0	2026-12-15	1	1	2	0	未合有价值	-	-
investigate/bridge-image-ready-49b66bb-20261215	a7d82ec42c69	2026-12-15	1	1	1	0	未合有价值	-	-
main	789062b8c4ba	2026-12-19	1	0	9	0	保护	永久:主线;worktree检出	-
```
