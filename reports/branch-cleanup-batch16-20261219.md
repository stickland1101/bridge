# CLEANUP-BATCH16-DONE

- lane: `fix/branch-cleanup-batch16-20261219`
- repo: bridge
- isolated clone: `/work/bridge-cleanup16-2103` (unique suffix `2103`) (full mirror clone)
- session tmp: `/tmp/bc16-2103`
- marker: `CLEANUP-BATCH16-DONE`
- date: 2026-12-19
- integration target: `beta` (`main`/`beta` are never deleted)
- report branch: `origin/fix/branch-cleanup-batch16-20261219`

## Gate0
| check | result |
|---|---|
| lease host | `lease-cred-prod-20261214` (lease identifier, not a credential value) |
| hostname | `cc29d19d2091` (12-hex; **not** used alone as sandbox proof; not `hcss-ecs-47d5`) |
| disk | overlay Use%M, Avail >= 20G (>= 20480M) |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` (broker, not anonymous github) |
| insteadOf rewrite | PASS: broker redirect (https://github.com/ -> broker) |
| credential helper | `!cred-git-helper` (broker capability; no real key read) |
Conclusion: Gate0 PASS. No broker 522/5xx was seen in this run, so no retry was needed.

## Snapshot
- total heads (before report push): 122
- canonical sha256: 0d03d7434bb5b72a1c4b663f18f1cc6744050ee7bb9a22b8b071f994bbcb8e23  -
- canonical sha256 computation command: `awk '{print $2, $1}' heads.txt | sort | sha256sum`
- main tip: d8dbf4c3f18d; beta tip: effaaf97f718
- main/beta divergence: merge-base 41ea9afb2e5e; main 1 ahead of beta, beta 10 ahead of main

## Deleted
- 0 (no branch qualified: proven ancestor AND unprotected AND fix/*; all proven ancestors are protected per policy)

## Merged but not deleted (all protected)
- `beta` (tip effaaf97f718) ancestor of: beta   — protection: 永久:主线, 在飞:20261219, worktree检出
- `branch-cleanup-batch10-20261219` (tip e1127cb9370d) ancestor of: beta  main  — protection: 在飞:20261219
- `branch-cleanup-batch11-20261219` (tip 82ce85142f49) ancestor of: beta  main  — protection: 在飞:20261219
- `branch-cleanup-batch7-20261219` (tip 272dd5a5a96a) ancestor of: beta  main  — protection: 在飞:20261219
- `canary-2f16d16-bridge-20261219` (tip d8dbf4c3f18d) ancestor of:  main  — protection: 在飞:20261219
- `canary-789062b-bridge-20261219` (tip 789062b8c4ba) ancestor of: beta  main  — protection: 在飞:20261219
- `canary-b4596fc-bridge-20261219` (tip b4596fcd935e) ancestor of: beta  main  — protection: 在飞:20261219
- `canary-ea5115e-bridge-20261219` (tip ea5115e09b2e) ancestor of: beta  main  — protection: 在飞:20261219
- `canary-f26695a-bridge-20261219` (tip f26695a03eac) ancestor of: beta  main  — protection: 在飞:20261219
- `disk-rootcause-20261219b` (tip 23c49653d89d) ancestor of: beta  main  — protection: 在飞:20261219
- `main` (tip d8dbf4c3f18d) ancestor of:  main  — protection: 永久:主线, 在飞:20261219, worktree检出
- `merge-bridge-batch-bp-20261219` (tip 201184f97fea) ancestor of: beta  main  — protection: 在飞:20261219
- `merge-bridge-batch-bq-20261219` (tip ea8041fcba69) ancestor of: beta  main  — protection: 在飞:20261219
- `merge-bridge-batch-bt-20261219` (tip 3c1f4ef8e74e) ancestor of: beta  main  — protection: 在飞:20261219
- `merge-bridge-batch-bv-20261219` (tip c533cff76f0a) ancestor of: beta  main  — protection: 在飞:20261219
- `merge-bridge-batch-bw-20261219` (tip 7f67f30a7662) ancestor of: beta  main  — protection: 在飞:20261219
- `relay-detach-semantic-merge-20261219` (tip f70b834256d8) ancestor of: beta  main  — protection: 在飞:20261219

## Protected (never deleted)
- 在飞:20261219: 18
- 永久:主线: 2
- live: 2
- 供PR:tip=PRhead: 1
- 备份: 1

## 403 / unclear list
- empty (no delete attempted, no 403 received)

## New issues / observations
- main/beta merge-base: 41ea9afb2e5e
- main 1 ahead of beta, beta 10 ahead of main
- superseded branches count: 122
- 403/unretry: 0 (quota preserved)

## Smoke
- `git -C /work/bridge ls-remote --heads origin` -> rc=0, output: 123 lines (first 5 shown):
effaaf97f7183cb56fb7f36a2b78c36774350511	refs/heads/beta
1858e234e47d1bbe345fd783271149e12ba1ab51	refs/heads/feat/deploy-chain-gpt62sol-20261216
55637e9b7b2fbc1199bc17f5545f070d6082cd6c	refs/heads/feat/deploy-manifest-order-20261217
f0ed77c849a37cc9f54b5a944741fa84db87be61	refs/heads/feat/deploy-version-handshake-20261217
670bbd9ba0f1ab6174eb07d3d73c581497a6665a	refs/heads/feat/infra-perf-gpt62sol-20261216
- `git -C /work/bridge ls-remote origin refs/pull/*/head` -> rc=0, output: 40 lines (first 5 shown):
787335d8ce6e366cae41518eeb726a7957eaa7ce	refs/pull/10/head
bd32ccb59ed856a4d0912dee9e929db8c448f960	refs/pull/11/head
a311adda7f9241197f4376393b70a77094489814	refs/pull/12/head
3589113d38f5bb6eed30135bd2c237428046f91d	refs/pull/13/head
bcd94f7b6f995f46cdc82442e83217c864c85f38	refs/pull/14/head
- `git -C /work/bridge ls-remote origin refs/heads/fix/branch-cleanup-batch16-20261219` -> rc=0, output:
3a11b42dde5c5f9a23ac2d4f501bf65bc203eb6c	refs/heads/fix/branch-cleanup-batch16-20261219

## Settlement
- 已结算待合: this report and its marker are pushed on `fix/branch-cleanup-batch16-20261219`; this lane did not merge it into `beta` and does not claim completion beyond the marker.

## Appendix: full head classification
Format: branch	tip12	date	B	M	ub	conf	class	protection	superseded_by
branch	tip12	date	ancestor_beta	ancestor_main	unique_vs_beta	merge_tree_rc	class	protection	superseded_by
beta	effaaf97f718	2026-12-19	1	0	0	n/a	永久:主线	保护	fix/merge-bridge-batch-cc-20261219
deploy-chain-gpt62sol-20261216	1858e234e47d	2026-12-16	0	0	3	?	?	未保护	feat/deploy-chain-gpt62sol-20261216
deploy-manifest-order-20261217	55637e9b7b2f	2026-12-17	0	0	2	?	?	未保护	feat/deploy-manifest-order-20261217
deploy-version-handshake-20261217	f0ed77c849a3	2026-12-17	0	0	3	?	?	未保护	feat/deploy-version-handshake-20261217
infra-perf-gpt62sol-20261216	670bbd9ba0f1	2026-12-16	0	0	1	?	?	未保护	feat/infra-perf-gpt62sol-20261216
lane-queue-live-20261217	6bd50c2d0016	2026-12-17	0	0	2	?	live	保护	feat/lane-queue-live-20261217
second-deploy-gpt62sol-20261216	88911d249419	2026-12-16	0	0	3	?	?	未保护	feat/second-deploy-gpt62sol-20261216
unicom-win-probe-20261217	3793c114b8a9	2026-12-17	0	0	1	?	?	未保护	feat/unicom-win-probe-20261217
acp-sync-limit-20261217	94cdcfb96b3c	2026-12-17	0	0	1	?	?	未保护	fix/acp-sync-limit-20261217
audit-true-verify-20261218	d35e67a62d90	2026-12-18	0	0	2	?	?	未保护	fix/audit-true-verify-20261218
backtest-check-gate-post-20261216	b3b9a229f05b	2026-12-16	0	0	1	?	?	未保护	fix/backtest-check-gate-post-20261216
backtest-env-separation-v2-20261216	3a79ee61ed3c	2026-12-16	0	0	1	?	?	未保护	fix/backtest-env-separation-v2-20261216
backtest-env-separation-v3-20261216	62741b82f929	2026-12-16	0	0	1	?	?	未保护	fix/backtest-env-separation-v3-20261216
branch-cleanup-batch10-20261219	e1127cb9370d	2026-12-19	1	1	0	n/a	在飞:20261219	保护	beta,fix/branch-cleanup-batch10-20261219,fix/branch-cleanup-batch15-20261219,fix/canary-2f16d16-bridge-20261219,fix/canary-f26695a-bridge-20261219,fix/merge-bridge-batch-bt-20261219,fix/merge-bridge-b
branch-cleanup-batch11-20261219	82ce85142f49	2026-12-19	1	1	0	n/a	在飞:20261219	保护	beta,fix/branch-cleanup-batch11-20261219,fix/branch-cleanup-batch15-20261219,fix/canary-2f16d16-bridge-20261219,fix/canary-f26695a-bridge-20261219,fix/merge-bridge-batch-bw-20261219,fix/merge-bridge-b
branch-cleanup-batch15-20261219	b92df91d5573	2026-12-19	0	0	1	?	在飞:20261219	保护	fix/branch-cleanup-batch15-20261219
branch-cleanup-batch7-20261219	272dd5a5a96a	2026-12-19	1	1	0	n/a	在飞:20261219	保护	beta,fix/branch-cleanup-batch15-20261219,fix/branch-cleanup-batch7-20261219,fix/canary-2f16d16-bridge-20261219,fix/merge-bridge-batch-cc-20261219,fix/unicom-windows-lane-paths-20261219,* main
bridge-beta-promote-preflight-20261218	292d7a5f4002	2026-12-18	0	0	1	?	?	未保护	fix/bridge-beta-promote-preflight-20261218,fix/bridge-beta-promote-preflight2-20261218
bridge-beta-promote-preflight2-20261218	69cdf68d6c51	2026-12-18	0	0	2	?	?	未保护	fix/bridge-beta-promote-preflight2-20261218
bridge-beta-promote-rehearsal-20261218	3f68e18fc173	2026-12-18	0	0	1	?	?	未保护	fix/bridge-beta-promote-rehearsal-20261218
bridge-lane-queue-internal-20261216	0cbf0ab38448	2026-12-15	0	0	1	?	?	未保护	fix/bridge-lane-queue-internal-20261216
broker-entry-investigate-widen-v2-20261216	f69df4708f53	2026-12-16	0	0	1	?	?	未保护	fix/broker-entry-investigate-widen-v2-20261216
broker-ref-policy-sync-20261216	e71d3b73f47b	2026-12-16	0	0	1	?	?	未保护	fix/broker-ref-policy-sync-20261216
canary-2f16d16-bridge-20261219	d8dbf4c3f18d	2026-12-19	0	1	1	?	在飞:20261219	保护	fix/canary-2f16d16-bridge-20261219,* main
canary-789062b-bridge-20261219	789062b8c4ba	2026-12-19	1	1	0	n/a	在飞:20261219	保护	beta,fix/branch-cleanup-batch15-20261219,fix/canary-2f16d16-bridge-20261219,fix/canary-789062b-bridge-20261219,fix/canary-f26695a-bridge-20261219,fix/merge-bridge-batch-bw-20261219,fix/merge-bridge-ba
canary-b4596fc-bridge-20261219	b4596fcd935e	2026-12-19	1	1	0	n/a	在飞:20261219	保护	beta,fix/branch-cleanup-batch10-20261219,fix/branch-cleanup-batch11-20261219,fix/branch-cleanup-batch15-20261219,fix/canary-2f16d16-bridge-20261219,fix/canary-789062b-bridge-20261219,fix/canary-b4596f
canary-ea5115e-bridge-20261219	ea5115e09b2e	2026-12-19	1	1	0	n/a	在飞:20261219	保护	beta,fix/branch-cleanup-batch10-20261219,fix/branch-cleanup-batch11-20261219,fix/branch-cleanup-batch15-20261219,fix/branch-cleanup-batch7-20261219,fix/canary-2f16d16-bridge-20261219,fix/canary-789062
canary-f26695a-bridge-20261219	f26695a03eac	2026-12-19	1	1	0	n/a	在飞:20261219	保护	beta,fix/branch-cleanup-batch15-20261219,fix/canary-2f16d16-bridge-20261219,fix/canary-f26695a-bridge-20261219,fix/merge-bridge-batch-cc-20261219,* main
canary-merge-4c29f40-20261217	4523e6a40096	2026-12-17	0	0	5	?	?	未保护	fix/canary-merge-4c29f40-20261217
canary-pool-20261218-1600	75bb9f54cf3c	2026-12-18	0	0	1	?	?	未保护	fix/canary-pool-20261218-1600
capability-binding-live-20261216	eba7d64ec776	2026-12-16	0	0	1	?	供PR:tip=PRhead	保护	fix/capability-binding-live-20261216
capmint-placement-v2-20261217	04af980c5ac5	2026-12-17	0	0	12	?	?	未保护	fix/capmint-placement-v2-20261217
check-user-feedback-clean-20261215	2bfbd2dc46fa	2026-12-15	0	0	1	?	?	未保护	fix/check-user-feedback-clean-20261215
checkout-tmp-gate-v3-20261217	c0e3fa65fc88	2026-12-17	0	0	1	?	?	未保护	fix/checkout-tmp-gate-v3-20261217
cooldown-reprobe-deadlock-20261218	d92ede169a69	2026-12-18	0	0	1	?	?	未保护	fix/cooldown-reprobe-deadlock-20261218
cred-beta-push-retest-20261216	ed46bc702b87	2026-12-15	0	0	4	?	?	未保护	fix/cred-beta-push-retest-20261216
cred-beta-push-retest-probe-20261218	a24d8279e921	2026-12-17	0	0	1	?	?	未保护	fix/cred-beta-push-retest-probe-20261218
cred-beta-push-retest2-20261216	1ef71721f297	2026-12-16	0	0	2	?	?	未保护	fix/cred-beta-push-retest2-20261216
cred-broker-secret-import-20261214	a04f61b8bf92	2026-12-14	0	0	1	?	?	未保护	fix/cred-broker-secret-import-20261214
cred-canary-v11-20261215	25b5c86e11ce	2026-12-15	0	0	1	?	?	未保护	fix/cred-canary-v11-20261215
cred-delete-stale-comments-20261218	e8057ccfc86f	2026-12-18	0	0	1	?	?	未保护	fix/cred-delete-stale-comments-20261218
cred-delete-stale-comments-rebase-20261218	4cacd036f5a3	2026-12-18	0	0	1	?	?	未保护	fix/cred-delete-stale-comments-rebase-20261218
cred-delete-stale-comments-rebase3-20261218	f325944ab461	2026-12-18	0	0	1	?	?	未保护	fix/cred-delete-stale-comments-rebase3-20261218
cred-deploy-retest-20261217	0cd704050381	2026-12-17	0	0	1	?	?	未保护	fix/cred-deploy-retest-20261217
cred-derive-live-debug-20261215	bb78d9a78ec9	2026-12-15	0	0	1	?	live	保护	fix/cred-derive-live-debug-20261215
cred-install-rewrite-20261218-rebased-beta	63ce06c1d0ad	2026-12-18	0	0	4	?	?	未保护	fix/cred-install-rewrite-20261218-rebased-beta,fix/cred-relay-rebase-beta-20261218
cred-lease-exact-repo-v2-20261216	e7b2bf107a1d	2026-12-16	0	0	3	?	?	未保护	fix/cred-lease-exact-repo-v2-20261216
cred-multirepo-v2-20261217	887013088eab	2026-12-17	0	0	1	?	?	未保护	fix/cred-multirepo-v2-20261217
cred-relay-rebase-beta-20261218	e69675f65849	2026-12-18	0	0	6	?	?	未保护	fix/cred-relay-rebase-beta-20261218
cred-resign-refresh-e2e-20261218	4dd6028e19c1	2026-12-17	0	0	2	?	?	未保护	fix/cred-resign-refresh-e2e-20261218
dash-envelope-missing-pool-20261218	7429fd45d7f4	2026-12-18	0	0	1	?	?	未保护	fix/dash-envelope-missing-pool-20261218
dash-execqueue-readonly-20261217	4da7f24d5168	2026-12-17	0	0	2	?	?	未保护	fix/dash-execqueue-readonly-20261217
dash-firstbuild-backtest-20261216	6e308e806a48	2026-12-16	0	0	3	?	?	未保护	fix/dash-firstbuild-backtest-20261216
dash-overview-backtest-harness-20261216	1c78c0e13666	2026-12-16	0	0	2	?	?	未保护	fix/dash-overview-backtest-harness-20261216
dash-provider-envelope-pool-20261218	aaa79b797619	2026-12-18	0	0	1	?	?	未保护	fix/dash-provider-envelope-pool-20261218
dash-session-count-20261216	9b02b369080e	2026-12-15	0	0	3	?	?	未保护	fix/dash-session-count-20261216
dash-session-count-recheck-20261218	2de57dcbe929	2026-12-18	0	0	1	?	?	未保护	fix/dash-session-count-recheck-20261218
deploy-acpbin-sync-20261217	2547eb6003f4	2026-12-17	0	0	1	?	?	未保护	fix/deploy-acpbin-sync-20261217
disk-memory-governance-20261216	04be93433b27	2026-12-15	0	0	1	?	?	未保护	fix/disk-memory-governance-20261216
disk-rootcause-20261219b	23c49653d89d	2026-12-19	1	1	0	n/a	在飞:20261219	保护	beta,fix/branch-cleanup-batch15-20261219,fix/canary-2f16d16-bridge-20261219,fix/canary-f26695a-bridge-20261219,fix/disk-rootcause-20261219b,fix/merge-bridge-batch-bv-20261219,fix/merge-bridge-batch-bw
dispatch-capability-repo-binding-20261218	228772b51dfd	2026-12-18	0	0	2	?	?	未保护	fix/dispatch-capability-repo-binding-20261218
double-heartbeat-20261216	227ee6a52cb4	2026-12-16	0	0	1	?	?	未保护	fix/double-heartbeat-20261216
double-heartbeat-v2-20261216	f05e7d36d110	2026-12-16	0	0	4	?	?	未保护	fix/double-heartbeat-v2-20261216
double-heartbeat-v4-20261216	984a87cdc9a8	2026-12-16	0	0	2	?	?	未保护	fix/double-heartbeat-v4-20261216,fix/double-heartbeat-v5-20261216
double-heartbeat-v5-20261216	99d3877fe61b	2026-12-16	0	0	4	?	?	未保护	fix/double-heartbeat-v5-20261216
empty-workspace-regress-20261218	c6152b97365e	2026-12-17	0	0	2	?	?	未保护	fix/empty-workspace-regress-20261218
emptyws-writecheck-20261218	a0376d27ee3f	2026-12-17	0	0	1	?	?	未保护	fix/emptyws-writecheck-20261218
keeper-inbox-wake-integration-v2-20261216	ddb06e3ec375	2026-12-16	0	0	4	?	?	未保护	fix/keeper-inbox-wake-integration-v2-20261216
lane-hibernate-wake-20261216	ef9253434603	2026-12-16	0	0	1	?	?	未保护	fix/lane-hibernate-wake-20261216
lane-hibernate-wake-v2-20261216	c34df563591d	2026-12-16	0	0	2	?	?	未保护	fix/lane-hibernate-wake-v2-20261216,fix/lane-hibernate-wake-v3-20261216,fix/lane-hibernate-wake-v4-20261216
lane-hibernate-wake-v3-20261216	6be4569ed71a	2026-12-16	0	0	4	?	?	未保护	fix/lane-hibernate-wake-v3-20261216,fix/lane-hibernate-wake-v4-20261216
lane-hibernate-wake-v4-20261216	9865c971e541	2026-12-16	0	0	5	?	?	未保护	fix/lane-hibernate-wake-v4-20261216
lane-notify-done-gate-20261216	4c367cadc84c	2026-12-16	0	0	2	?	?	未保护	fix/lane-notify-done-gate-20261216
lane-notify-migration-verify-20261216	20ebd0621eae	2026-12-15	0	0	2	?	?	未保护	fix/lane-notify-migration-verify-20261216
lane-notify-migration-verify-v2-20261216	149e8b4df1a2	2026-12-16	0	0	2	?	?	未保护	fix/lane-notify-migration-verify-v2-20261216
lane-queue-depends-on-20261216	8062c1b0d93c	2026-12-16	0	0	2	?	?	未保护	fix/lane-queue-depends-on-20261216
laneq-auto-settle-20261219	cf9fd87f927a	2026-12-18	0	0	4	?	?	未保护	fix/laneq-auto-settle-20261219
laneq-dispatch-sink-20261219	58bfdbfb6c57	2026-12-18	0	0	2	?	?	未保护	fix/laneq-dispatch-sink-20261219
laneq-inflight-ledger-20261219	9aadab954c47	2026-12-18	0	0	2	?	?	未保护	fix/laneq-inflight-ledger-20261219
lanequeue-mvp-backtest-20261216	34569fbaf097	2026-12-16	0	0	4	?	?	未保护	fix/lanequeue-mvp-backtest-20261216
mcp-relay-conn-limit-20261217	5756a4cc1780	2026-12-17	0	0	1	?	?	未保护	fix/mcp-relay-conn-limit-20261217
mcp-tunnel-failopen-20261215	561f174911ea	2026-12-15	0	0	1	?	?	未保护	fix/mcp-tunnel-failopen-20261215
merge-bridge-batch-bp-20261219	201184f97fea	2026-12-19	1	1	0	n/a	在飞:20261219	保护	beta,fix/branch-cleanup-batch15-20261219,fix/canary-2f16d16-bridge-20261219,fix/canary-789062b-bridge-20261219,fix/canary-f26695a-bridge-20261219,fix/merge-bridge-batch-bp-20261219,fix/merge-bridge-ba
merge-bridge-batch-bq-20261219	ea8041fcba69	2026-12-19	1	1	0	n/a	在飞:20261219	保护	beta,fix/branch-cleanup-batch15-20261219,fix/canary-2f16d16-bridge-20261219,fix/merge-bridge-batch-bq-20261219,fix/merge-bridge-batch-cc-20261219,fix/unicom-windows-lane-paths-20261219,* main
merge-bridge-batch-bt-20261219	3c1f4ef8e74e	2026-12-19	1	1	0	n/a	在飞:20261219	保护	beta,fix/branch-cleanup-batch15-20261219,fix/canary-2f16d16-bridge-20261219,fix/canary-f26695a-bridge-20261219,fix/merge-bridge-batch-bt-20261219,fix/merge-bridge-batch-bv-20261219,fix/merge-bridge-ba
merge-bridge-batch-bv-20261219	c533cff76f0a	2026-12-19	1	1	0	n/a	在飞:20261219	保护	beta,fix/branch-cleanup-batch15-20261219,fix/canary-2f16d16-bridge-20261219,fix/canary-f26695a-bridge-20261219,fix/merge-bridge-batch-bv-20261219,fix/merge-bridge-batch-bw-20261219,fix/merge-bridge-ba
merge-bridge-batch-bw-20261219	7f67f30a7662	2026-12-19	1	1	0	n/a	在飞:20261219	保护	beta,fix/branch-cleanup-batch15-20261219,fix/canary-2f16d16-bridge-20261219,fix/merge-bridge-batch-bw-20261219,fix/merge-bridge-batch-cc-20261219,fix/unicom-windows-lane-paths-20261219,* main
merge-bridge-batch-cc-20261219	3a185b4b4890	2026-12-19	0	0	1	?	在飞:20261219	保护	fix/merge-bridge-batch-cc-20261219
merge-bridge-batch-z-20261218	df6c159799c3	2026-12-18	1	1	0	n/a	?	未保护	beta,fix/branch-cleanup-batch15-20261219,fix/canary-2f16d16-bridge-20261219,fix/merge-bridge-batch-cc-20261219,fix/merge-bridge-batch-z-20261218,fix/unicom-windows-lane-paths-20261219,* main
merge-bridge-batch54-20261217	152abbdcbac4	2026-12-16	1	1	0	n/a	?	未保护	beta,fix/branch-cleanup-batch15-20261219,fix/canary-2f16d16-bridge-20261219,fix/merge-bridge-batch-cc-20261219,fix/merge-bridge-batch54-20261217,fix/unicom-windows-lane-paths-20261219,* main
migrate-cred-coords-20261217	f20504194f6e	2026-12-17	0	0	1	?	?	未保护	fix/migrate-cred-coords-20261217
migration-exhausted-cooldown-20261216	cdb6e6a74377	2026-12-16	0	0	1	?	?	未保护	fix/migration-exhausted-cooldown-20261216
path-selfcheck-g-20261218	9db12e98a097	2026-12-18	0	0	1	?	?	未保护	fix/path-selfcheck-g-20261218
pi-acp-dist-sync-20261218	6c18f47b38b2	2026-12-18	0	0	1	?	?	未保护	fix/pi-acp-dist-sync-20261218
pool-recovery-probe-20261215-1355	d47babf1e5c7	2026-12-15	0	0	1	?	?	未保护	fix/pool-recovery-probe-20261215-1355
quarantine-pr-preflight-20261218	e2739dafed7a	2026-12-18	0	0	2	?	?	未保护	fix/quarantine-pr-preflight-20261218
relay-backends-hotreload-20261216	8b25d2fefe7b	2026-12-16	0	0	1	?	?	未保护	fix/relay-backends-hotreload-20261216
relay-closefin-retest-20261218	03e48dad1597	2026-12-18	0	0	1	?	?	未保护	fix/relay-closefin-retest-20261218
relay-detach-backend-stream-20261219	28865652552a	2026-12-18	0	0	1	?	?	未保护	fix/relay-detach-backend-stream-20261219
relay-detach-semantic-merge-20261219	f70b834256d8	2026-12-19	1	1	0	n/a	在飞:20261219	保护	beta,fix/branch-cleanup-batch10-20261219,fix/branch-cleanup-batch11-20261219,fix/branch-cleanup-batch15-20261219,fix/canary-2f16d16-bridge-20261219,fix/canary-789062b-bridge-20261219,fix/canary-b4596f
relay-entrypoint-perm-test-20261218	1849a41c79ef	2026-12-18	0	0	1	?	?	未保护	fix/relay-entrypoint-perm-test-20261218
relay-entrypoint-perm-test-20261218-rebased-beta	5287380ac7f8	2026-12-18	0	0	3	?	?	未保护	fix/relay-entrypoint-perm-test-20261218-rebased-beta
relay-lease-register-reject-verify-20261218	21669141ece9	2026-12-18	0	0	1	?	?	未保护	fix/relay-lease-register-reject-verify-20261218
relay-stream-drop-20261218b	e3ddf6686396	2026-12-18	0	0	1	?	?	未保护	fix/relay-stream-drop-20261218b
retention-delete-to-main-20261219	97ad6c843714	2026-12-18	0	0	4	?	?	未保护	fix/retention-delete-to-main-20261219
session-backups-retention-20261217	19eb31c1d9d8	2026-12-17	0	0	1	?	备份	保护	fix/session-backups-retention-20261217
stale-investigate-comments-20261218	37a57b8bcaad	2026-12-17	0	0	1	?	?	未保护	fix/stale-investigate-comments-20261218
transcript-archive-disk-20261219	bf9845ca35ae	2026-12-18	0	0	2	?	?	未保护	fix/transcript-archive-disk-20261219
unicom-windows-lane-paths-20261219	a4668cdc268e	2026-12-19	0	0	1	?	在飞:20261219	保护	fix/unicom-windows-lane-paths-20261219
windows-exe-self-uninstall-20261216	8acda9fbbb26	2026-12-16	0	0	1	?	?	未保护	fix/windows-exe-self-uninstall-20261216
windows-exe-self-uninstall-v2-20261216	d1979e080292	2026-12-16	0	0	2	?	?	未保护	fix/windows-exe-self-uninstall-v2-20261216
windows-exe-vet-20261217	2a28dec134cf	2026-12-17	0	0	1	?	?	未保护	fix/windows-exe-vet-20261217
zombie-close-verify-20261218	289d7be19433	2026-12-18	0	0	1	?	?	未保护	fix/zombie-close-verify-20261218
zombie-session-audit-20261218	4d86ff5a10fc	2026-12-18	0	0	2	?	?	未保护	fix/zombie-session-audit-20261218
zombie-session-close-20261218b	d56395c60905	2026-12-18	0	0	4	?	?	未保护	fix/zombie-session-close-20261218b
bridge-beta-ready-9cb3104-20261215	4f7abbb68756	2026-12-15	0	0	1	?	?	未保护	investigate/bridge-beta-ready-9cb3104-20261215
bridge-beta-ready-dba1e135-20261215	969491bf1dee	2026-12-15	0	0	1	?	?	未保护	investigate/bridge-beta-ready-dba1e135-20261215
bridge-control-image-49b66bb-20261215	402d1ff5dd97	2026-12-15	0	0	1	?	?	未保护	investigate/bridge-control-image-49b66bb-20261215
bridge-deploy-ready-2f7a154-20261215	1794a73717e5	2026-12-15	0	0	1	?	?	未保护	investigate/bridge-deploy-ready-2f7a154-20261215
bridge-deploy-ready-49b66bb-20261215	b90b46ba53e0	2026-12-15	0	0	2	?	?	未保护	investigate/bridge-deploy-ready-49b66bb-20261215
bridge-image-ready-49b66bb-20261215	a7d82ec42c69	2026-12-15	0	0	1	?	?	未保护	investigate/bridge-image-ready-49b66bb-20261215
main	d8dbf4c3f18d	2026-12-19	0	1	1	?	永久:主线	保护	fix/canary-2f16d16-bridge-20261219,* main
