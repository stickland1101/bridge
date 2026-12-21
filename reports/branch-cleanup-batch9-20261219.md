# BRANCH-CLEANUP-BATCH9-DONE

- lane: `fix/branch-cleanup-batch9-20261219`
- repo: bridge
- marker: `BRANCH-CLEANUP-BATCH9-DONE`
- date: 2026-12-19
- integration target: `beta`（`main`/`beta` 永不删）
- 隔离目录（唯一后缀）: `/work/bridge-branch-cleanup-batch9-20261219-25988`（worktree）；只读比对克隆 `/tmp/branch-cleanup-batch9-20261219-19031/iso-repo`
- 会话专属临时目录: `/tmp/branch-cleanup-batch9-20261219-19031`

## 1. 结论摘要

| 项目 | 结果 |
| --- | --- |
| 远端 heads（开始/最终 ls-remote） | **112 / 112**（无并发变动，sha256 相同） |
| `main` 头 | `ea5115e09b2ee8792a777b5d189e8d25200c766b` |
| `beta` 头 | `aea6bbfaeecba436593a4c13fc362d2204969925` |
| 可证为 `beta`/`main` 祖先 | **4**（`main`、`beta`、`fix/canary-ea5115e-bridge-20261219`、`fix/relay-detach-semantic-merge-20261219`） |
| 非祖先/未证 | **108**（95 未保护 + 13 受保护） |
| 已合未删且不受保护（删除候选） | **0** |
| 本批删除 | **0**（未发起任何 `push --delete`） |
| 403/拒绝 | **0** |
| 已合未删但受保护（保留） | **2**（另加 `main`/`beta` 永久保护） |
| 删后 `ls-remote` 复核 | 无删除；最终 112 支与开始逐行一致 |

结论：以批8基线 `@dc558b6` 对账后，当前 112 支中只有 2 个非 `main`/`beta` 分支可证已合，且都落在 20261219 在飞快照/保护范围；没有“已合未删且不受保护”的分支，因此本批删除 0 支，不盲删任何未证分支。

## 2. Gate0

| 检查 | 结果 |
| --- | --- |
| hostname | `af5daafb8da4`（12 位 hex，不作为沙箱单独证据；不是控制面 `hcss-ecs-47d5`） |
| /work 存在 | PASS（本条件未触发 BLOCKED） |
| 目标仓正面核验 | PASS：`/work/bridge` 为 git 工作树（`git rev-parse --show-toplevel` -> `/work/bridge`） |
| remote.origin.url | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker，非匿名 github） |
| url.*.insteadOf | PASS：`/tmp/.gitconfig` 已有 `https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`、`git@github.com:`；cnb 同形（未打印凭据） |
| credential.helper | `!cred-git-helper`（broker capability；未读取/打印真实密钥） |
| 磁盘 | overlay 108G，Avail **106G** >= 20G |
| 隔离 | worktree 与 /tmp 子目录均带本次唯一后缀 |

结论：Gate0 PASS。

## 3. 与批8基线对账（`@dc558b6`）

批8报告取自 `dc558b6:reports/branch-cleanup-batch8-20261219.md`（该提交现包含于 `beta`、`fix/bridge-beta-promote-integrate4-20261219`、`fix/merge-bridge-batch-bq-20261219`）。只定点读取该报告文件，未做全量树/blob 比对。

| 项目 | 批8 | 本批（批9） | 变化 |
| --- | --- | --- | --- |
| heads | 113 | 112 | **-1** |
| `main` | `ea5115e` | `ea5115e` | 不变 |
| `beta` | `fb5553d` | `aea6bbf` | 前移 |
| 已证祖先（非 main/beta） | 2（canary、relay-detach） | 2（同左） | 不变 |
| 未证/保留 | 109 | 108 | **-1** |
| 本批删除 | 0 | 0 | 0 |

- 批8后**已消失 4 支**（当前均已被 `beta` 包含，属已合后清理）：`fix/bridge-beta-promote-verify2-20261219`、`fix/dash-reconcile-bypool-20261219`、`fix/merge-bridge-batch-bo-20261219`、`fix/windows-native-lane-20261219`。
- **新增 3 支**（均为在飞集成支，未证、受保护）：`fix/bridge-beta-promote-integrate4-20261219`、`fix/merge-bridge-batch-bp-20261219`、`fix/merge-bridge-batch-bq-20261219`。
- **tip 变化 2 支**：`beta` `fb5553d` -> `aea6bbf`；`fix/no-self-imposed-limits-20261219` `c57cf1f` -> `39d8853`。
- 计数对账：`113 - 4 + 3 = 112`；未证 `109 - 4 + 3 = 108`，逐数吻合。

## 4. 方法（祖先判定只用本地对象 / 显式 refspec tree:0 fetch）

1. `git ls-remote --heads origin` 取全清单 112 支；报告定稿前复跑仍为 112 支且逐行相同（sha256 `a65044b9e34aeddddb7e9b815216b5ff195538d76eaf1aa5eb2ba04d0c76778d`）。
2. 在隔离目录 `git init` 后执行**显式 refspec** `git fetch --filter=tree:0 --no-tags origin '+refs/heads/*:refs/remotes/origin/*'`（rc=0）。只取 commit 图，不取 tree/blob；`remote.origin.promisor=true`、`partialclonefilter=tree:0`。
3. 112/112 个 tip 均能在本地对象库 `cat-file -e <tip>^{commit}`（missing=0）。逐支执行 `git merge-base --is-ancestor <tip> origin/beta` 与 `... origin/main`：

```text
ancestor beta: rc0=4  rc1=108  other=0
ancestor main: rc0=2  rc1=110  other=0
```

4. 对非祖先逐支 `git rev-list --count origin/beta..<tip>`（只走 commit）：108 支独有提交数分布 `1x62, 2x24, 3x7, 4x11, 5x2, 6x1, 12x1`，全部 >=1，故均不能证明已合。
5. 祖先判定期间未做懒取回、未 `--unshallow`、未做批量 blob 比对。
6. 保护口径：`main`/`beta`/`master` 永久；`backup*`/`live*` 模式；PR head（`refs/pull/*/head`，本次 36 个，命中 1 支）；`/work` 中已 checkout 的分支；20261219 在飞快照（按分支名或 tip 日期）；报告证据 `fix/branch-*`；以及任务点名的 `fix/bridge-beta-promote-integrate4-20261219`、`fix/merge-bridge-batch-bq-20261219`。

## 5. 结果与删除路径

- **删除：0 支**。没有同时满足“已证祖先”且“不受保护”的分支，因此**未执行** `git push origin --delete`；删除路径本次未触发，rc 不适用（不是失败，也不是 403）。
- 403 清单：无（0 次删支请求）。
- 已合未删但保留（受保护，不删）：

| branch | tip | 祖先于 | 保护原因 |
| --- | --- | --- | --- |
| `fix/canary-ea5115e-bridge-20261219` | `ea5115e09b2e` | `main`/`beta` | 20261219 在飞快照 |
| `fix/relay-detach-semantic-merge-20261219` | `f70b834256d8` | `beta` | 20261219 在飞快照 |

- 删支阶段后复核：`git ls-remote --heads origin` rc=0，112 支，与开始时逐行一致（无删除、无 tip 变动）。
- 未推送 `main`/`beta`；最终头见 §1。

## 6. 受保护未证清单（13）

格式：`branch  tip12  tip_date  reason`。

```text
fix/branch-cleanup-batch7-20261219	272dd5a5a96a	2026-12-19	INFLIGHT_NAME_20261219,TIP_DATE_TODAY,REPORT_EVIDENCE
fix/bridge-beta-promote-integrate4-20261219	784c608f9c9e	2026-12-19	EXPLICIT_INFLIGHT_6524_6525,INFLIGHT_NAME_20261219,TIP_DATE_TODAY
fix/capability-binding-live-20261216	eba7d64ec776	2026-12-16	PR_HEAD
fix/disk-retention-verify-20261219	d81b2dcbd54f	2026-12-19	INFLIGHT_NAME_20261219,TIP_DATE_TODAY
fix/laneq-auto-settle-20261219	cf9fd87f927a	2026-12-18	INFLIGHT_NAME_20261219
fix/laneq-dispatch-sink-20261219	58bfdbfb6c57	2026-12-18	INFLIGHT_NAME_20261219
fix/laneq-inflight-ledger-20261219	9aadab954c47	2026-12-18	INFLIGHT_NAME_20261219
fix/merge-bridge-batch-bp-20261219	201184f97fea	2026-12-19	INFLIGHT_NAME_20261219,TIP_DATE_TODAY
fix/merge-bridge-batch-bq-20261219	ea8041fcba69	2026-12-19	EXPLICIT_INFLIGHT_6524_6525,INFLIGHT_NAME_20261219,TIP_DATE_TODAY
fix/no-self-imposed-limits-20261219	39d885347e88	2026-12-19	WORKTREE_CHECKOUT,INFLIGHT_NAME_20261219,TIP_DATE_TODAY
fix/relay-detach-backend-stream-20261219	28865652552a	2026-12-18	INFLIGHT_NAME_20261219
fix/retention-delete-to-main-20261219	97ad6c843714	2026-12-18	INFLIGHT_NAME_20261219
fix/transcript-archive-disk-20261219	bf9845ca35ae	2026-12-18	INFLIGHT_NAME_20261219
```

## 7. 未受保护未证清单（95，全部保留不删）

格式：`branch  tip12  tip_date  unique_vs_beta`。

```text
feat/deploy-chain-gpt62sol-20261216	1858e234e47d	2026-12-16	3
feat/deploy-manifest-order-20261217	55637e9b7b2f	2026-12-17	2
feat/deploy-version-handshake-20261217	f0ed77c849a3	2026-12-17	3
feat/infra-perf-gpt62sol-20261216	670bbd9ba0f1	2026-12-16	1
feat/lane-queue-live-20261217	6bd50c2d0016	2026-12-17	2
feat/second-deploy-gpt62sol-20261216	88911d249419	2026-12-16	3
feat/unicom-win-probe-20261217	3793c114b8a9	2026-12-17	1
fix/acp-sync-limit-20261217	94cdcfb96b3c	2026-12-17	1
fix/audit-true-verify-20261218	d35e67a62d90	2026-12-18	2
fix/backtest-check-gate-post-20261216	b3b9a229f05b	2026-12-16	1
fix/backtest-env-separation-v2-20261216	3a79ee61ed3c	2026-12-16	1
fix/backtest-env-separation-v3-20261216	62741b82f929	2026-12-16	1
fix/bridge-beta-promote-preflight-20261218	292d7a5f4002	2026-12-18	1
fix/bridge-beta-promote-preflight2-20261218	69cdf68d6c51	2026-12-18	2
fix/bridge-beta-promote-rehearsal-20261218	3f68e18fc173	2026-12-18	1
fix/bridge-lane-queue-internal-20261216	0cbf0ab38448	2026-12-15	1
fix/broker-entry-investigate-widen-v2-20261216	f69df4708f53	2026-12-16	1
fix/broker-ref-policy-sync-20261216	e71d3b73f47b	2026-12-16	1
fix/canary-merge-4c29f40-20261217	4523e6a40096	2026-12-17	5
fix/canary-pool-20261218-1600	75bb9f54cf3c	2026-12-18	1
fix/capmint-placement-v2-20261217	04af980c5ac5	2026-12-17	12
fix/check-user-feedback-clean-20261215	2bfbd2dc46fa	2026-12-15	1
fix/checkout-tmp-gate-v3-20261217	c0e3fa65fc88	2026-12-17	1
fix/cooldown-reprobe-deadlock-20261218	d92ede169a69	2026-12-18	1
fix/cred-beta-push-retest-20261216	ed46bc702b87	2026-12-15	4
fix/cred-beta-push-retest-probe-20261218	a24d8279e921	2026-12-17	1
fix/cred-beta-push-retest2-20261216	1ef71721f297	2026-12-16	2
fix/cred-broker-secret-import-20261214	a04f61b8bf92	2026-12-14	1
fix/cred-canary-v11-20261215	25b5c86e11ce	2026-12-15	1
fix/cred-delete-stale-comments-20261218	e8057ccfc86f	2026-12-18	1
fix/cred-delete-stale-comments-rebase-20261218	4cacd036f5a3	2026-12-18	1
fix/cred-delete-stale-comments-rebase3-20261218	f325944ab461	2026-12-18	1
fix/cred-deploy-retest-20261217	0cd704050381	2026-12-17	1
fix/cred-derive-live-debug-20261215	bb78d9a78ec9	2026-12-15	1
fix/cred-install-rewrite-20261218-rebased-beta	63ce06c1d0ad	2026-12-18	4
fix/cred-lease-exact-repo-v2-20261216	e7b2bf107a1d	2026-12-16	3
fix/cred-multirepo-v2-20261217	887013088eab	2026-12-17	1
fix/cred-relay-rebase-beta-20261218	e69675f65849	2026-12-18	6
fix/cred-resign-refresh-e2e-20261218	4dd6028e19c1	2026-12-17	2
fix/dash-envelope-missing-pool-20261218	7429fd45d7f4	2026-12-18	1
fix/dash-execqueue-readonly-20261217	4da7f24d5168	2026-12-17	2
fix/dash-firstbuild-backtest-20261216	6e308e806a48	2026-12-16	3
fix/dash-overview-backtest-harness-20261216	1c78c0e13666	2026-12-16	2
fix/dash-provider-envelope-pool-20261218	aaa79b797619	2026-12-18	1
fix/dash-session-count-20261216	9b02b369080e	2026-12-15	3
fix/dash-session-count-recheck-20261218	2de57dcbe929	2026-12-18	1
fix/deploy-acpbin-sync-20261217	2547eb6003f4	2026-12-17	1
fix/disk-memory-governance-20261216	04be93433b27	2026-12-15	1
fix/dispatch-capability-repo-binding-20261218	228772b51dfd	2026-12-18	2
fix/double-heartbeat-20261216	227ee6a52cb4	2026-12-16	1
fix/double-heartbeat-v2-20261216	f05e7d36d110	2026-12-16	4
fix/double-heartbeat-v4-20261216	984a87cdc9a8	2026-12-16	2
fix/double-heartbeat-v5-20261216	99d3877fe61b	2026-12-16	4
fix/empty-workspace-regress-20261218	c6152b97365e	2026-12-17	2
fix/emptyws-writecheck-20261218	a0376d27ee3f	2026-12-17	1
fix/keeper-inbox-wake-integration-v2-20261216	ddb06e3ec375	2026-12-16	4
fix/lane-hibernate-wake-20261216	ef9253434603	2026-12-16	1
fix/lane-hibernate-wake-v2-20261216	c34df563591d	2026-12-16	2
fix/lane-hibernate-wake-v3-20261216	6be4569ed71a	2026-12-16	4
fix/lane-hibernate-wake-v4-20261216	9865c971e541	2026-12-16	5
fix/lane-notify-done-gate-20261216	4c367cadc84c	2026-12-16	2
fix/lane-notify-migration-verify-20261216	20ebd0621eae	2026-12-15	2
fix/lane-notify-migration-verify-v2-20261216	149e8b4df1a2	2026-12-16	2
fix/lane-queue-depends-on-20261216	8062c1b0d93c	2026-12-16	2
fix/lanequeue-mvp-backtest-20261216	34569fbaf097	2026-12-16	4
fix/mcp-relay-conn-limit-20261217	5756a4cc1780	2026-12-17	1
fix/mcp-tunnel-failopen-20261215	561f174911ea	2026-12-15	1
fix/merge-bridge-batch-z-20261218	df6c159799c3	2026-12-18	1
fix/merge-bridge-batch54-20261217	152abbdcbac4	2026-12-16	1
fix/migrate-cred-coords-20261217	f20504194f6e	2026-12-17	1
fix/migration-exhausted-cooldown-20261216	cdb6e6a74377	2026-12-16	1
fix/path-selfcheck-g-20261218	9db12e98a097	2026-12-18	1
fix/pi-acp-dist-sync-20261218	6c18f47b38b2	2026-12-18	1
fix/pool-recovery-probe-20261215-1355	d47babf1e5c7	2026-12-15	1
fix/quarantine-pr-preflight-20261218	e2739dafed7a	2026-12-18	2
fix/relay-backends-hotreload-20261216	8b25d2fefe7b	2026-12-16	1
fix/relay-closefin-retest-20261218	03e48dad1597	2026-12-18	1
fix/relay-entrypoint-perm-test-20261218	1849a41c79ef	2026-12-18	1
fix/relay-entrypoint-perm-test-20261218-rebased-beta	5287380ac7f8	2026-12-18	3
fix/relay-lease-register-reject-verify-20261218	21669141ece9	2026-12-18	1
fix/relay-stream-drop-20261218b	e3ddf6686396	2026-12-18	1
fix/session-backups-retention-20261217	19eb31c1d9d8	2026-12-17	1
fix/stale-investigate-comments-20261218	37a57b8bcaad	2026-12-17	1
fix/windows-exe-self-uninstall-20261216	8acda9fbbb26	2026-12-16	1
fix/windows-exe-self-uninstall-v2-20261216	d1979e080292	2026-12-16	2
fix/windows-exe-vet-20261217	2a28dec134cf	2026-12-17	1
fix/zombie-close-verify-20261218	289d7be19433	2026-12-18	1
fix/zombie-session-audit-20261218	4d86ff5a10fc	2026-12-18	2
fix/zombie-session-close-20261218b	d56395c60905	2026-12-18	4
investigate/bridge-beta-ready-9cb3104-20261215	4f7abbb68756	2026-12-15	1
investigate/bridge-beta-ready-dba1e135-20261215	969491bf1dee	2026-12-15	1
investigate/bridge-control-image-49b66bb-20261215	402d1ff5dd97	2026-12-15	1
investigate/bridge-deploy-ready-2f7a154-20261215	1794a73717e5	2026-12-15	1
investigate/bridge-deploy-ready-49b66bb-20261215	b90b46ba53e0	2026-12-15	2
investigate/bridge-image-ready-49b66bb-20261215	a7d82ec42c69	2026-12-15	1
```

逐支完整字段（含祖先 rc）见 `reports/branch-cleanup-batch9-20261219.tsv`（112 行 + 表头）。

## 8. Smoke

- 本批为纯报告/只读核对，**未修改任何代码模块**，因此没有模块冒烟（无启动/关键路径/接口调用冒烟）。
- 未删除分支，故没有逐支删后复核；等价复核为最终全量 `ls-remote` 快照（rc=0，112/112 与开始一致）。
- 无前端改动。

## 9. 新问题

无。
