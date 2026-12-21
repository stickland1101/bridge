# BRANCH-CLEANUP-BATCH8-DONE

- lane: `fix/branch-cleanup-batch8-20261219`
- repo: bridge
- isolated clone: `/tmp/bcb8-01a28d17/bridge.git` (unique suffix `01a28d17`)
- session tmp: `/tmp/bcb8-01a28d17`
- marker: `BRANCH-CLEANUP-BATCH8-DONE`
- date: 2026-12-19
- integration target: `beta` (`main`/`beta` are never deleted)
- report branch: `origin/fix/branch-cleanup-batch8-20261219`

## Gate0

| check | result |
|---|---|
| hostname | `30fde9a6bf81` (12-hex; **not** used alone as sandbox proof; not `hcss-ecs-47d5`) |
| /work/<repo> checkout | PASS: `/work/bridge` is a git worktree (`git rev-parse --is-inside-work-tree` -> `true`) |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` (broker, not anonymous github) |
| insteadOf rewrite | PASS (global `/tmp/.gitconfig`): `https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`, `git@github.com:`; cnb same shape |
| credential helper | `!cred-git-helper` (broker capability) |
| disk | overlay 108G, Avail 104G >= 20G |
| isolation | clone dir has a unique suffix; session-specific `/tmp` subdir |

Conclusion: Gate0 PASS (has `/work`, target is a git checkout at the broker remote, rewrite present, disk sufficient).

## Snapshot

- first `git ls-remote --heads origin`: **113 heads**.
- `main=ea5115e09b2ee8792a777b5d189e8d25200c766b`
- `beta=fb5553d471bdf09e2ac280662033ba4334b24b71`
- PR heads: `git ls-remote origin 'refs/pull/*/head'` = 36 refs; 1 surviving branch tip matches a PR head (`fix/capability-binding-live-20261216`).
- final snapshot before this report: **113 heads**, sorted `ls-remote` output sha256 `ddc7184e59a64c42ed7162e6c07e40a8dfa744523c725bd3fb3ce13833b84d7c`; `main`/`beta` unchanged. Mirror heads matched the final `ls-remote` 113/113, so no concurrent movement was observed during this run.

## Method

1. Isolated mirror clone from the broker remote through the existing `insteadOf` rewrite: `git clone --mirror https://github.com/stickland1101/bridge.git /tmp/bcb8-01a28d17/bridge.git`. No anonymous direct GitHub access, no force.
2. Every remote head was checked locally against the live-tip objects already present in the clone: `git merge-base --is-ancestor <tip> refs/heads/beta` and separately `... refs/heads/main`. No lazy fetch from the control plane was used for ancestry; rc=0 proves ancestry, anything else is kept as unproven.
3. Protected and never deleted: `main`/`beta`/`master`, `backup*`/`*-backup*`, `live*`/`*-live-*`, the 20261219 in-flight window, PR head SHAs (`refs/pull/*/head`), report/audit/cleanup evidence (`fix/branch-*`), and branches checked out in `/work` worktrees.
4. Only a branch that was both **proven ancestor** and **unprotected** would be deleted, cap 60, through `bridge branch cleanup` / `git push <remote> --delete` (never `--force`), followed by a per-branch `ls-remote` re-check.
5. A broker 403/denial would be listed once and not retried.

## Result

- **deleted: 0** (cap 60; **0 x 403**; no `push --delete` was issued because no branch qualified)
- final heads before report push: **113**; after this report branch push: **114** (this report branch itself)
- **proven: 2**, both protected by the 20261219 in-flight window -> **0 deleted**
- **unproven / kept: 109**
- merged-but-not-deleted remaining: **2** (the two proven protected branches below)
- protected among non-main/beta: 11 branches dated 20261219 (includes the 2 proven), 4 names matching backup/live patterns, 1 PR head
- no push to `main` or `beta`; live heads after: `main=ea5115e`, `beta=fb5553d` (unchanged by this lane)

### Deleted

None.

### Left proven ancestors (protected, not deleted)

| branch | tip | ancestor of | reason |
|---|---|---|---|
| `fix/canary-ea5115e-bridge-20261219` | `ea5115e09b2ee8792a777b5d189e8d25200c766b` | `main` | tip == main; 20261219 in-flight window |
| `fix/relay-detach-semantic-merge-20261219` | `f70b834256d8fb2a0598be60cba97a1012c9f4ef` | `beta` | 20261219 in-flight lane branch |

### Unproven kept (109)

Each tip is not an ancestor of either `main` or `beta` (or its objects could not prove it), so it was listed and not deleted. Format: `branch  tip12  tip_date`.

```text
feat/deploy-chain-gpt62sol-20261216	1858e234e47d	2026-12-16
feat/deploy-manifest-order-20261217	55637e9b7b2f	2026-12-17
feat/deploy-version-handshake-20261217	f0ed77c849a3	2026-12-17
feat/infra-perf-gpt62sol-20261216	670bbd9ba0f1	2026-12-16
feat/lane-queue-live-20261217	6bd50c2d0016	2026-12-17
feat/second-deploy-gpt62sol-20261216	88911d249419	2026-12-16
feat/unicom-win-probe-20261217	3793c114b8a9	2026-12-17
fix/acp-sync-limit-20261217	94cdcfb96b3c	2026-12-17
fix/audit-true-verify-20261218	d35e67a62d90	2026-12-18
fix/backtest-check-gate-post-20261216	b3b9a229f05b	2026-12-16
fix/backtest-env-separation-v2-20261216	3a79ee61ed3c	2026-12-16
fix/backtest-env-separation-v3-20261216	62741b82f929	2026-12-16
fix/branch-cleanup-batch7-20261219	272dd5a5a96a	2026-12-19
fix/bridge-beta-promote-preflight-20261218	292d7a5f4002	2026-12-18
fix/bridge-beta-promote-preflight2-20261218	69cdf68d6c51	2026-12-18
fix/bridge-beta-promote-rehearsal-20261218	3f68e18fc173	2026-12-18
fix/bridge-beta-promote-verify2-20261219	9f122b413ab2	2026-12-19
fix/bridge-lane-queue-internal-20261216	0cbf0ab38448	2026-12-15
fix/broker-entry-investigate-widen-v2-20261216	f69df4708f53	2026-12-16
fix/broker-ref-policy-sync-20261216	e71d3b73f47b	2026-12-16
fix/canary-merge-4c29f40-20261217	4523e6a40096	2026-12-17
fix/canary-pool-20261218-1600	75bb9f54cf3c	2026-12-18
fix/capability-binding-live-20261216	eba7d64ec776	2026-12-16
fix/capmint-placement-v2-20261217	04af980c5ac5	2026-12-17
fix/check-user-feedback-clean-20261215	2bfbd2dc46fa	2026-12-15
fix/checkout-tmp-gate-v3-20261217	c0e3fa65fc88	2026-12-17
fix/cooldown-reprobe-deadlock-20261218	d92ede169a69	2026-12-18
fix/cred-beta-push-retest-20261216	ed46bc702b87	2026-12-15
fix/cred-beta-push-retest-probe-20261218	a24d8279e921	2026-12-17
fix/cred-beta-push-retest2-20261216	1ef71721f297	2026-12-16
fix/cred-broker-secret-import-20261214	a04f61b8bf92	2026-12-14
fix/cred-canary-v11-20261215	25b5c86e11ce	2026-12-15
fix/cred-delete-stale-comments-20261218	e8057ccfc86f	2026-12-18
fix/cred-delete-stale-comments-rebase-20261218	4cacd036f5a3	2026-12-18
fix/cred-delete-stale-comments-rebase3-20261218	f325944ab461	2026-12-18
fix/cred-deploy-retest-20261217	0cd704050381	2026-12-17
fix/cred-derive-live-debug-20261215	bb78d9a78ec9	2026-12-15
fix/cred-install-rewrite-20261218-rebased-beta	63ce06c1d0ad	2026-12-18
fix/cred-lease-exact-repo-v2-20261216	e7b2bf107a1d	2026-12-16
fix/cred-multirepo-v2-20261217	887013088eab	2026-12-17
fix/cred-relay-rebase-beta-20261218	e69675f65849	2026-12-18
fix/cred-resign-refresh-e2e-20261218	4dd6028e19c1	2026-12-17
fix/dash-envelope-missing-pool-20261218	7429fd45d7f4	2026-12-18
fix/dash-execqueue-readonly-20261217	4da7f24d5168	2026-12-17
fix/dash-firstbuild-backtest-20261216	6e308e806a48	2026-12-16
fix/dash-overview-backtest-harness-20261216	1c78c0e13666	2026-12-16
fix/dash-provider-envelope-pool-20261218	aaa79b797619	2026-12-18
fix/dash-reconcile-bypool-20261219	372bb45ead7c	2026-12-19
fix/dash-session-count-20261216	9b02b369080e	2026-12-15
fix/dash-session-count-recheck-20261218	2de57dcbe929	2026-12-18
fix/deploy-acpbin-sync-20261217	2547eb6003f4	2026-12-17
fix/disk-memory-governance-20261216	04be93433b27	2026-12-15
fix/disk-retention-verify-20261219	d81b2dcbd54f	2026-12-19
fix/dispatch-capability-repo-binding-20261218	228772b51dfd	2026-12-18
fix/double-heartbeat-20261216	227ee6a52cb4	2026-12-16
fix/double-heartbeat-v2-20261216	f05e7d36d110	2026-12-16
fix/double-heartbeat-v4-20261216	984a87cdc9a8	2026-12-16
fix/double-heartbeat-v5-20261216	99d3877fe61b	2026-12-16
fix/empty-workspace-regress-20261218	c6152b97365e	2026-12-17
fix/emptyws-writecheck-20261218	a0376d27ee3f	2026-12-17
fix/keeper-inbox-wake-integration-v2-20261216	ddb06e3ec375	2026-12-16
fix/lane-hibernate-wake-20261216	ef9253434603	2026-12-16
fix/lane-hibernate-wake-v2-20261216	c34df563591d	2026-12-16
fix/lane-hibernate-wake-v3-20261216	6be4569ed71a	2026-12-16
fix/lane-hibernate-wake-v4-20261216	9865c971e541	2026-12-16
fix/lane-notify-done-gate-20261216	4c367cadc84c	2026-12-16
fix/lane-notify-migration-verify-20261216	20ebd0621eae	2026-12-15
fix/lane-notify-migration-verify-v2-20261216	149e8b4df1a2	2026-12-16
fix/lane-queue-depends-on-20261216	8062c1b0d93c	2026-12-16
fix/laneq-auto-settle-20261219	cf9fd87f927a	2026-12-18
fix/laneq-dispatch-sink-20261219	58bfdbfb6c57	2026-12-18
fix/laneq-inflight-ledger-20261219	9aadab954c47	2026-12-18
fix/lanequeue-mvp-backtest-20261216	34569fbaf097	2026-12-16
fix/mcp-relay-conn-limit-20261217	5756a4cc1780	2026-12-17
fix/mcp-tunnel-failopen-20261215	561f174911ea	2026-12-15
fix/merge-bridge-batch-bo-20261219	5cbb4310697f	2026-12-19
fix/merge-bridge-batch-z-20261218	df6c159799c3	2026-12-18
fix/merge-bridge-batch54-20261217	152abbdcbac4	2026-12-16
fix/migrate-cred-coords-20261217	f20504194f6e	2026-12-17
fix/migration-exhausted-cooldown-20261216	cdb6e6a74377	2026-12-16
fix/no-self-imposed-limits-20261219	c57cf1ff58ea	2026-12-19
fix/path-selfcheck-g-20261218	9db12e98a097	2026-12-18
fix/pi-acp-dist-sync-20261218	6c18f47b38b2	2026-12-18
fix/pool-recovery-probe-20261215-1355	d47babf1e5c7	2026-12-15
fix/quarantine-pr-preflight-20261218	e2739dafed7a	2026-12-18
fix/relay-backends-hotreload-20261216	8b25d2fefe7b	2026-12-16
fix/relay-closefin-retest-20261218	03e48dad1597	2026-12-18
fix/relay-detach-backend-stream-20261219	28865652552a	2026-12-18
fix/relay-entrypoint-perm-test-20261218	1849a41c79ef	2026-12-18
fix/relay-entrypoint-perm-test-20261218-rebased-beta	5287380ac7f8	2026-12-18
fix/relay-lease-register-reject-verify-20261218	21669141ece9	2026-12-18
fix/relay-stream-drop-20261218b	e3ddf6686396	2026-12-18
fix/retention-delete-to-main-20261219	97ad6c843714	2026-12-18
fix/session-backups-retention-20261217	19eb31c1d9d8	2026-12-17
fix/stale-investigate-comments-20261218	37a57b8bcaad	2026-12-17
fix/transcript-archive-disk-20261219	bf9845ca35ae	2026-12-18
fix/windows-exe-self-uninstall-20261216	8acda9fbbb26	2026-12-16
fix/windows-exe-self-uninstall-v2-20261216	d1979e080292	2026-12-16
fix/windows-exe-vet-20261217	2a28dec134cf	2026-12-17
fix/windows-native-lane-20261219	3ac0fc3860dd	2026-12-19
fix/zombie-close-verify-20261218	289d7be19433	2026-12-18
fix/zombie-session-audit-20261218	4d86ff5a10fc	2026-12-18
fix/zombie-session-close-20261218b	d56395c60905	2026-12-18
investigate/bridge-beta-ready-9cb3104-20261215	4f7abbb68756	2026-12-15
investigate/bridge-beta-ready-dba1e135-20261215	969491bf1dee	2026-12-15
investigate/bridge-control-image-49b66bb-20261215	402d1ff5dd97	2026-12-15
investigate/bridge-deploy-ready-2f7a154-20261215	1794a73717e5	2026-12-15
investigate/bridge-deploy-ready-49b66bb-20261215	b90b46ba53e0	2026-12-15
investigate/bridge-image-ready-49b66bb-20261215	a7d82ec42c69	2026-12-15
```

### 403 list

None. No deletion was attempted, so there is no 403/denial to list and nothing was retried.

## Smoke

- No code changed (pure branch cleanup), so there is **no module smoke**.
- No branch was deleted, so there is no per-branch post-delete re-check. The equivalent post-run re-check is the full remote head snapshot, taken after all ancestry decisions:
```text
$ git ls-remote --heads origin | sort -k2 | sha256sum
ddc7184e59a64c42ed7162e6c07e40a8dfa744523c725bd3fb3ce13833b84d7c  -
$ git ls-remote --heads origin | wc -l
113
$ git ls-remote --heads origin refs/heads/main refs/heads/beta
ea5115e09b2ee8792a777b5d189e8d25200c766b	refs/heads/main
fb5553d471bdf09e2ac280662033ba4334b24b71	refs/heads/beta
```
- Before/after head diff: empty (113/113 identical). Raw `ls-remote` output is in the appendix.

## New issues

无。

## Appendix: raw `git ls-remote --heads origin` (113 heads, before report push)

```text
fb5553d471bdf09e2ac280662033ba4334b24b71	refs/heads/beta
1858e234e47d1bbe345fd783271149e12ba1ab51	refs/heads/feat/deploy-chain-gpt62sol-20261216
55637e9b7b2fbc1199bc17f5545f070d6082cd6c	refs/heads/feat/deploy-manifest-order-20261217
f0ed77c849a37cc9f54b5a944741fa84db87be61	refs/heads/feat/deploy-version-handshake-20261217
670bbd9ba0f1ab6174eb07d3d73c581497a6665a	refs/heads/feat/infra-perf-gpt62sol-20261216
6bd50c2d0016892634d29a7e08f609ff5a2611c3	refs/heads/feat/lane-queue-live-20261217
88911d2494197e1b6704afccdff498a033449e8b	refs/heads/feat/second-deploy-gpt62sol-20261216
3793c114b8a932dcef07f33e262ccb6eb2623caa	refs/heads/feat/unicom-win-probe-20261217
94cdcfb96b3c738023c09a524ab0ffba3d398a58	refs/heads/fix/acp-sync-limit-20261217
d35e67a62d90522b66be75e847713750e9e33b13	refs/heads/fix/audit-true-verify-20261218
b3b9a229f05b45bd54595d661244f834201da75f	refs/heads/fix/backtest-check-gate-post-20261216
3a79ee61ed3c51d0e12b0d4e29dc8a5896dc92ac	refs/heads/fix/backtest-env-separation-v2-20261216
62741b82f92935a9afaafd4b8341015fc2008cdf	refs/heads/fix/backtest-env-separation-v3-20261216
272dd5a5a96a5f8d9c6df7c00736f14a0876cc12	refs/heads/fix/branch-cleanup-batch7-20261219
292d7a5f40025fbe65c2dbcc4c86e491e34e0941	refs/heads/fix/bridge-beta-promote-preflight-20261218
69cdf68d6c51749590a184cac20e72e5d2e59a2b	refs/heads/fix/bridge-beta-promote-preflight2-20261218
3f68e18fc173ef182111633bd0dbc1e365e60dad	refs/heads/fix/bridge-beta-promote-rehearsal-20261218
9f122b413ab2021b0a2820c0457db57d1dec9a2a	refs/heads/fix/bridge-beta-promote-verify2-20261219
0cbf0ab384480aaf54bfb5242c40e35979b766b6	refs/heads/fix/bridge-lane-queue-internal-20261216
f69df4708f53bc093d85ee2da3d7940f03cfbcd1	refs/heads/fix/broker-entry-investigate-widen-v2-20261216
e71d3b73f47b00a4284310c79d08ac7a813f5963	refs/heads/fix/broker-ref-policy-sync-20261216
ea5115e09b2ee8792a777b5d189e8d25200c766b	refs/heads/fix/canary-ea5115e-bridge-20261219
4523e6a40096e1b47cb1f3cd55a1f04aed721848	refs/heads/fix/canary-merge-4c29f40-20261217
75bb9f54cf3ceae1643054a1db480150e3a1400d	refs/heads/fix/canary-pool-20261218-1600
eba7d64ec776f9c16eff25f841e46e0a33a46613	refs/heads/fix/capability-binding-live-20261216
04af980c5ac5f70799780be040465f7ac3bf6f45	refs/heads/fix/capmint-placement-v2-20261217
2bfbd2dc46fadb6434e71825d36546c734f25c21	refs/heads/fix/check-user-feedback-clean-20261215
c0e3fa65fc8888b364dd02971ff2955c47f4c5ac	refs/heads/fix/checkout-tmp-gate-v3-20261217
d92ede169a69033501c5eed1471aa666e6904a9a	refs/heads/fix/cooldown-reprobe-deadlock-20261218
ed46bc702b873b5fbc4b252030f6afe869f6666d	refs/heads/fix/cred-beta-push-retest-20261216
a24d8279e9212119efff428c23e1c48ef28d6c60	refs/heads/fix/cred-beta-push-retest-probe-20261218
1ef71721f297924d5619c49e8badec015396e0fc	refs/heads/fix/cred-beta-push-retest2-20261216
a04f61b8bf9287f6b23c8b550b7666cf6b2ffc18	refs/heads/fix/cred-broker-secret-import-20261214
25b5c86e11ce7759d3c78702c059607da69ca443	refs/heads/fix/cred-canary-v11-20261215
e8057ccfc86f8e818b1ed4aabfb89585d4745099	refs/heads/fix/cred-delete-stale-comments-20261218
4cacd036f5a313284805ab920ee7ff048cf91ace	refs/heads/fix/cred-delete-stale-comments-rebase-20261218
f325944ab46127dab46dea78f3393f406f432443	refs/heads/fix/cred-delete-stale-comments-rebase3-20261218
0cd704050381fe6fe0053eecf6d52e72d78dd869	refs/heads/fix/cred-deploy-retest-20261217
bb78d9a78ec9c584add3a79127673635ccfa1544	refs/heads/fix/cred-derive-live-debug-20261215
63ce06c1d0ad9c8840d0f237233ed4bbaea205a5	refs/heads/fix/cred-install-rewrite-20261218-rebased-beta
e7b2bf107a1dbd7434e4959767340f22d75aa036	refs/heads/fix/cred-lease-exact-repo-v2-20261216
887013088eab30692696fce09401395ddd3329e8	refs/heads/fix/cred-multirepo-v2-20261217
e69675f6584938627fb86b49dfea71762c1311fd	refs/heads/fix/cred-relay-rebase-beta-20261218
4dd6028e19c161d4b88de4cf08d57e41e93d68f4	refs/heads/fix/cred-resign-refresh-e2e-20261218
7429fd45d7f41884bc82a3ca1f129284ac294ed1	refs/heads/fix/dash-envelope-missing-pool-20261218
4da7f24d5168c5ba9d7414aac68702634868056c	refs/heads/fix/dash-execqueue-readonly-20261217
6e308e806a48e4f61db80fae0e3956fca966fe31	refs/heads/fix/dash-firstbuild-backtest-20261216
1c78c0e13666718244e5f3e8da1b593ec81acf88	refs/heads/fix/dash-overview-backtest-harness-20261216
aaa79b7976191bf6c419fbbe14488cbf6d1f1373	refs/heads/fix/dash-provider-envelope-pool-20261218
372bb45ead7c041d1adf64e8f1582d69ab34e6bd	refs/heads/fix/dash-reconcile-bypool-20261219
9b02b369080e17715cd220167c2439a721b24573	refs/heads/fix/dash-session-count-20261216
2de57dcbe929917ee5c83a6e7b5b99ff2612ed70	refs/heads/fix/dash-session-count-recheck-20261218
2547eb6003f4374d3237c8366c4033016ce673ae	refs/heads/fix/deploy-acpbin-sync-20261217
04be93433b2736703f77b2c0b22f14a1aff48c1a	refs/heads/fix/disk-memory-governance-20261216
d81b2dcbd54fa6b1cb907154292a9ffa49ffc53d	refs/heads/fix/disk-retention-verify-20261219
228772b51dfd9d992f956a7329b47daad0569854	refs/heads/fix/dispatch-capability-repo-binding-20261218
227ee6a52cb44d637adffe1e43e02f7cc45e36fc	refs/heads/fix/double-heartbeat-20261216
f05e7d36d110f35d01223a22d3f70b6bb1e6f63d	refs/heads/fix/double-heartbeat-v2-20261216
984a87cdc9a8a4129daa852ac629c19a04a04353	refs/heads/fix/double-heartbeat-v4-20261216
99d3877fe61b2cbb6aef0e853f021a821b2669f9	refs/heads/fix/double-heartbeat-v5-20261216
c6152b97365e7873eebf1db2183b426075970ccc	refs/heads/fix/empty-workspace-regress-20261218
a0376d27ee3f973512f3eae9db74f182ea1e24fd	refs/heads/fix/emptyws-writecheck-20261218
ddb06e3ec375c45d65da409936bf8a8185e3ddb2	refs/heads/fix/keeper-inbox-wake-integration-v2-20261216
ef9253434603134c2443a961b78f2548b9d917e0	refs/heads/fix/lane-hibernate-wake-20261216
c34df563591d6faf6f678277a88d9227347d8fa5	refs/heads/fix/lane-hibernate-wake-v2-20261216
6be4569ed71a11c3bdc9510b5900fbd8ee838e02	refs/heads/fix/lane-hibernate-wake-v3-20261216
9865c971e54179f0c4ced4a1eaa3a3a3ad59bcf6	refs/heads/fix/lane-hibernate-wake-v4-20261216
4c367cadc84ce7a99c0173e1a4f0a8bc0a219c10	refs/heads/fix/lane-notify-done-gate-20261216
20ebd0621eaebb92210dc078fa3d477afa615a95	refs/heads/fix/lane-notify-migration-verify-20261216
149e8b4df1a2f8df110e7739afb9131150a655a7	refs/heads/fix/lane-notify-migration-verify-v2-20261216
8062c1b0d93c7036940929ae2d9117e3504a0ccd	refs/heads/fix/lane-queue-depends-on-20261216
cf9fd87f927a37c4c00394d0f926d4deade31e57	refs/heads/fix/laneq-auto-settle-20261219
58bfdbfb6c5738a6762640677684a61f92bdc0ac	refs/heads/fix/laneq-dispatch-sink-20261219
9aadab954c47c0cf42403ec9f7440119a1b87689	refs/heads/fix/laneq-inflight-ledger-20261219
34569fbaf0972fbaa9f22f685f977f0f723aa710	refs/heads/fix/lanequeue-mvp-backtest-20261216
5756a4cc178031959f9c6c53d6608f3ee564f298	refs/heads/fix/mcp-relay-conn-limit-20261217
561f174911ea25fb9e2178680d6a86e9d7385972	refs/heads/fix/mcp-tunnel-failopen-20261215
5cbb4310697fe1ccba424621039ac0feb2f59552	refs/heads/fix/merge-bridge-batch-bo-20261219
df6c159799c3d261aefef67b0d0896fbda80abb5	refs/heads/fix/merge-bridge-batch-z-20261218
152abbdcbac483243fd090b09519aa2cc9b9206a	refs/heads/fix/merge-bridge-batch54-20261217
f20504194f6e6895d5955725bf9b36d44ba123f9	refs/heads/fix/migrate-cred-coords-20261217
cdb6e6a74377b6596d8e903f68896ccdf1c2dad6	refs/heads/fix/migration-exhausted-cooldown-20261216
c57cf1ff58ea14fdcddddccc1fc5a618133c9dc2	refs/heads/fix/no-self-imposed-limits-20261219
9db12e98a097252cad5341d65dfa6a230e709d09	refs/heads/fix/path-selfcheck-g-20261218
6c18f47b38b2c228a89d4f0545d7198305d01f9d	refs/heads/fix/pi-acp-dist-sync-20261218
d47babf1e5c73a56042f2ba1983018290633ce24	refs/heads/fix/pool-recovery-probe-20261215-1355
e2739dafed7a31b1d1054e3cb03d0e2a96b4efc2	refs/heads/fix/quarantine-pr-preflight-20261218
8b25d2fefe7b5aa9dc7019d82efc0a34d7b20c0a	refs/heads/fix/relay-backends-hotreload-20261216
03e48dad15973138990c62ad08bed4593d92aa79	refs/heads/fix/relay-closefin-retest-20261218
28865652552a8a7a9d128b2aede4da7967abd740	refs/heads/fix/relay-detach-backend-stream-20261219
f70b834256d8fb2a0598be60cba97a1012c9f4ef	refs/heads/fix/relay-detach-semantic-merge-20261219
1849a41c79efbf044290d749ae122c7a3d438933	refs/heads/fix/relay-entrypoint-perm-test-20261218
5287380ac7f8b1e2c51e4110edbe1f84b3b7c993	refs/heads/fix/relay-entrypoint-perm-test-20261218-rebased-beta
21669141ece9c3131101b9d3f1322264fb743435	refs/heads/fix/relay-lease-register-reject-verify-20261218
e3ddf6686396e3b0de1a480b07bba37cb3e95c1e	refs/heads/fix/relay-stream-drop-20261218b
97ad6c843714751cb8969bfc05c5d58f8a441939	refs/heads/fix/retention-delete-to-main-20261219
19eb31c1d9d896474c403f1dd2719442520b1927	refs/heads/fix/session-backups-retention-20261217
37a57b8bcaad52f163c03774b7b26cb9c5abcae4	refs/heads/fix/stale-investigate-comments-20261218
bf9845ca35aea9016d206a9f020245302864bb5f	refs/heads/fix/transcript-archive-disk-20261219
8acda9fbbb2670371f1efd7b6b41f2e3ca1706d7	refs/heads/fix/windows-exe-self-uninstall-20261216
d1979e08029208478e91f640a72edb0aa25e9287	refs/heads/fix/windows-exe-self-uninstall-v2-20261216
2a28dec134cf9ef7e87478bdfe94889005a2cead	refs/heads/fix/windows-exe-vet-20261217
3ac0fc3860ddf9f47d708bdf1ec2b61ebf886cec	refs/heads/fix/windows-native-lane-20261219
289d7be19433366620e0e8e60ec3e4919760cef3	refs/heads/fix/zombie-close-verify-20261218
4d86ff5a10fce5dc6e8d709ba33853fd9bca04d3	refs/heads/fix/zombie-session-audit-20261218
d56395c609053f6aeb8e4b0dca3d3a8e7a8cf5c9	refs/heads/fix/zombie-session-close-20261218b
4f7abbb687562f51dada19a7a642d6527e9d5188	refs/heads/investigate/bridge-beta-ready-9cb3104-20261215
969491bf1deedfe60aebd0e1aa1faeb3e2782906	refs/heads/investigate/bridge-beta-ready-dba1e135-20261215
402d1ff5dd9772caa69c62ac029926999005daad	refs/heads/investigate/bridge-control-image-49b66bb-20261215
1794a73717e5f5c4ccbf1e86c0eba6a3bc8feb80	refs/heads/investigate/bridge-deploy-ready-2f7a154-20261215
b90b46ba53e0fc5ee3ebece01b367b067e42881d	refs/heads/investigate/bridge-deploy-ready-49b66bb-20261215
a7d82ec42c69c0e2166d690b3a95de7141049fff	refs/heads/investigate/bridge-image-ready-49b66bb-20261215
ea5115e09b2ee8792a777b5d189e8d25200c766b	refs/heads/main
```
