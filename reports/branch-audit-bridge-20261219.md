# bridge 未合分支全面检查（首次全扫·盘点）

- 任务日期：2026-12-19（+0800）；盘点执行：2026-12-18 17:12Z 起（快照 17:15Z）
- 仓库：bridge；工作目录：/work/bridge；执行 lane：lane-keeper0048-branchaudit-20261219
- 审计分支：fix/branch-audit-bridge-20261219
- 只盘点分类，不合并、不删除任何分支。删除动作本任务零执行。
- 快照主/beta 头：main=`9e5fba8638b73503afca37e5c48ae944168c5c5c`，beta=`b9a5a8d88174b85485e80ffb2959cf1d2df5c82a`
- 状态：**已结算待合（未完成）**。本报告自写自测，最高 C 级证据，不冒充回测完成。

## 1. Gate0 与环境实证

| 检查 | 结果 |
|---|---|
| hostname | `0e289b77b2b0`（12 位 hex，**不能单独证明沙箱**） |
| /work/<repo> checkout | PASS：/work/bridge 为 git checkout（HEAD=main@9e5fba8） |
| git remote.origin.url | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` |
| url.*.insteadOf | `https://code.stickland.top/v1/cred/v1/git/git/github/` ← `https://github.com/`；同前缀 ← `git@github.com:`；`https://code.stickland.top/v1/cred/v1/git/git/cnb/` ← `https://cnb.cool/`、`git@cnb.cool:` |
| credential.helper | `!cred-git-helper`（沿用现有全局配置，未匿名直连） |
| 磁盘 | overlay 108G，Avail **104G** ≥ 20G，允许 clone |
| 隔离 clone | PASS：/tmp/lane-keeper0048-branchaudit/bridge-full.git（16M，全量）；另有一份 blob:none 部分 clone 用于交叉核对 |

隔离目录带唯一后缀 keeper0048-branchaudit，未使用共享 checkout 做判定。

## 2. 方法与口径

1. `git ls-remote --heads origin` 取全量远端分支清单（两次快照；首次 298，审计期间有并发推送，最终快照 **299**，见附录 A）。
2. 在租约隔离 clone 内，对每个支判：
   - 祖先：`git merge-base --is-ancestor <支> main|beta`；
   - 独有/落后：`git rev-list --left-right --count main...<支>`、`beta...<支>`；
   - 内容是否已合：`git cherry main|beta <支>`（patch-id 等价）；
   - 冲突：`git merge-tree --write-tree main|beta <支>`（rc=0 clean，rc=1 冲突，其余 UNKNOWN）；
   - 纯文档：对 main 分叉点 `git diff --name-only` 后过滤 reports/docs/*.md。
3. 分类互斥计数；同一支可能同时具备多种属性（如在飞支也可能未合），报告以“保护”优先展示，并在备注说明。
4. 未合并、未拉取与任务无关的对象；所有 fetch/clone 均在租约内完成。控制面未做懒取回。

### 2.1 判定命令样本（原样）

```bash
# 祖先
git merge-base --is-ancestor beta fix/stale-investigate-comments-20261218; echo $?   # -> 1 (非祖先)
# 独有/落后
git rev-list --left-right --count beta...fix/stale-investigate-comments-20261218    # -> 273 1
# 内容等价
git cherry beta fix/session-backups-retention-20261217 | cut -c1 | sort | uniq -c   # -> 1 -
# 冲突判定
git merge-tree --write-tree beta fix/stale-investigate-comments-20261218 >/dev/null; echo $?  # -> 1 (冲突)
git merge-tree --write-tree beta fix/path-selfcheck-g-20261218 >/dev/null; echo $?            # -> 0 (clean)
# 纯文档
git diff --name-only $(git merge-base main investigate/bridge-image-ready-49b66bb-20261215) investigate/bridge-image-ready-49b66bb-20261215
```

## 3. 总量与分类计数

- 远端 heads 总数：**299**（含 main、beta）
- 已合未删：**193**（是 main 祖先 92 + 是 beta 祖先 97 + beta 内容等价 4；含 main/beta 自身则祖先数各 +1）
- 按祖先关系未合：**108**（其中 4 为内容等价已合、37 为保护在飞/供PR）
- 保护/在飞/供PR：**39**（main、beta、37 个 12h 内有推送或 PR head 对应支）
- 未合冲突疑似：**31**
- 未合有价值：**11**
- 被取代废弃疑似：**10**
- 报告已入账（仅文档变更）：**15**

| 类别 | 数量 | 占比 |
|---|---:|---:|
| 已合未删 | 193 | 64.5% |
| 保护在飞/供PR | 39 | 13.0% |
| 未合冲突疑似 | 31 | 10.4% |
| 报告已入账（仅文档） | 15 | 5.0% |
| 未合有价值 | 11 | 3.7% |
| 被取代废弃疑似 | 10 | 3.3% |
| **合计** | **299** | 100% |

## 4. 各类清单（支@头；短头=前 12 位，全长见附录 A）

### 4.1 保护/在飞/供PR (PROTECTED) — 39

main/beta 两个长期分支；其余为 12h 内有推送或 PR head 对应的分支，均不入合并批。

| 支@头 | 保护理由 | 上次提交 | 主题 |
|---|---|---|---|
| main@9e5fba8638b7 | main | 2026-12-19 00:18 | Merge pull request #37 from stickland1101/fix/session-p0-integrate-20261218 |
| beta@b9a5a8d88174 | beta | 2026-12-18 16:20 | docs(report): settle MERGE-BRIDGE-BATCH-AJ-DONE |
| fix/bridge-beta-promote-integrate-20261219@4316cc91fc0a | recent<=12h | 2026-12-18 16:59 | docs(report): settle beta promotion integration evidence (BRIDGE-BETA-PROMOTE-INTEGRATE-DONE) |
| fix/bridge-beta-promote-preflight-20261218@292d7a5f4002 | recent<=12h | 2026-12-18 14:38 | docs(report): add beta promotion deploy preflight audit 20261218 |
| fix/bridge-beta-promote-preflight2-20261218@69cdf68d6c51 | recent<=12h | 2026-12-18 15:44 | docs(report): settle BRIDGE-BETA-PROMOTE-PREFLIGHT2-DONE |
| fix/bridge-beta-promote-rehearsal-20261218@3f68e18fc173 | recent<=12h | 2026-12-18 16:09 | docs(report): settle BRIDGE-BETA-PROMOTE-REHEARSAL-DONE |
| fix/canary-pool-20261218-1600@75bb9f54cf3c | recent<=12h | 2026-12-18 08:00 | canary: pool recovery probe 20261218-1600 |
| fix/channel-health-failover-20261219@5aa2352b6e6b | recent<=12h | 2026-12-18 16:59 | test(channel-health): add fake-upstream smoke and lane report |
| fix/cooldown-reprobe-deadlock-20261218@d92ede169a69 | recent<=12h | 2026-12-18 09:24 | fix(sched): stop cooldown reprobe self-renew and resume past terminal thaw |
| fix/cred-delete-stale-comments-20261218@e8057ccfc86f | recent<=12h | 2026-12-18 07:16 | fix(cred): drop stale investigate/* comments and UI placeholder |
| fix/cred-delete-stale-comments-rebase-20261218@4cacd036f5a3 | recent<=12h | 2026-12-18 14:11 | docs(cred): settle semantic rebase for cred-delete-stale-comments 20261218 |
| fix/cred-delete-stale-comments-rebase3-20261218@f325944ab461 | recent<=12h | 2026-12-18 15:24 | docs(cred): settle semantic rebase3 for cred-delete-stale 20261218 (CRED-DELETE-STALE-COMMENTS-REBASE3-DONE) |
| fix/cred-install-rewrite-20261218@d0f032158c15 | recent<=12h | 2026-12-18 07:03 | docs(cred): settlement report for install rewrite fallback 20261218 |
| fix/cred-install-rewrite-20261218-rebased-beta@63ce06c1d0ad | recent<=12h | 2026-12-18 09:16 | docs(cred): settlement report for install rewrite fallback 20261218 |
| fix/cred-relay-rebase-beta-20261218@e69675f65849 | recent<=12h | 2026-12-18 09:30 | docs(cred-relay): settle conflict-semantic rebase onto beta 20261218 |
| fix/cred-secrets-unified-db-20261219@15f4dfd624d9 | recent<=12h | 2026-12-18 17:07 | feat(creds): unify encrypted keystore in bridge.db (checkpoint) |
| fix/dash-envelope-missing-pool-20261218@7429fd45d7f4 | recent<=12h | 2026-12-18 14:03 | docs(report): settle DASH-ENVELOPE-MISSING-POOL-DONE |
| fix/dash-provider-envelope-pool-20261218@aaa79b797619 | recent<=12h | 2026-12-18 09:10 | fix(dash): provider_status envelope marks missing pools as no_data |
| fix/dash-session-count-recheck-20261218@2de57dcbe929 | recent<=12h | 2026-12-18 15:42 | fix(dash): keep card sessions when registry is transcript-only |
| fix/dispatch-capability-repo-binding-20261218@228772b51dfd | recent<=12h | 2026-12-18 08:38 | docs: add dispatch capability repo probe report |
| fix/lane-queue-verify-20261219@d314e6288589 | recent<=12h | 2026-12-18 17:00 | docs: finalize lane queue verification report |
| fix/merge-bridge-batch-z-20261218@df6c159799c3 | recent<=12h | 2026-12-18 11:50 | docs(report): record transient broker 522 before beta fast-forward |
| fix/p0-integrate-quarantine-zombie-20261219@3d4b88626cf8 | PR#38 | 2026-12-18 16:21 | test(acp-remote): make terminal cooldown fixture deterministic |
| fix/pi-acp-dist-sync-20261218@6c18f47b38b2 | recent<=12h | 2026-12-18 09:08 | fix(pi-acp): single source-level dist->bundle sync manifest with five consumer pins |
| fix/quarantine-cooldown-autoclear-20261218@e76a7879afa4 | recent<=12h | 2026-12-18 12:24 | docs: settle quarantine/cooldown autoclear report and smoke evidence |
| fix/quarantine-integrate-pr-20261218@0e34d79b8d06 | recent<=12h | 2026-12-18 16:06 | docs: settle quarantine integration PR report and smoke evidence |
| fix/quarantine-pr-preflight-20261218@e2739dafed7a | recent<=12h | 2026-12-18 15:41 | docs(report): note beta head advance during preflight |
| fix/relay-closefin-retest-20261218@03e48dad1597 | recent<=12h | 2026-12-18 11:38 | docs(report): relay close_fin retest UNKNOWN (RELAY-CLOSEFIN-RETEST-DONE) |
| fix/relay-entrypoint-perm-test-20261218@1849a41c79ef | recent<=12h | 2026-12-18 06:52 | test(relay): make foreign-uid permission checks independent of TMPDIR |
| fix/relay-entrypoint-perm-test-20261218-rebased-beta@5287380ac7f8 | recent<=12h | 2026-12-18 09:16 | test(relay): make foreign-uid permission checks independent of TMPDIR |
| fix/relay-stream-drop-20261218b@e3ddf6686396 | recent<=12h | 2026-12-18 15:43 | docs(report): verify RELAY-STREAM-DROP root cause covered by beta fixes (RELAY-STREAM-DROP-20261218B-DONE) |
| fix/relay-stream-drop-root2-20261219@b7bfd4b56be5 | recent<=12h | 2026-12-18 16:47 | fix(repro): default baseline revision to origin/beta |
| fix/retention-delete-to-main-20261219@97ad6c843714 | recent<=12h | 2026-12-18 16:28 | fix(credbroker): permit beta-merged source branch cleanup via static gate and ancestry proof |
| fix/transcript-archive-disk-20261219@bf9845ca35ae | recent<=12h | 2026-12-18 16:47 | docs: add transcript archive/disk/image retention settlement report |
| fix/zombie-close-verify-20261218@289d7be19433 | recent<=12h | 2026-12-18 16:03 | docs(report): verify zombie session close rebase on main b4ce142 (ZOMBIE-CLOSE-VERIFY-DONE) |
| fix/zombie-session-audit-20261218@4d86ff5a10fc | recent<=12h | 2026-12-18 09:45 | docs(report): tighten unverified mtime and process claims |
| fix/zombie-session-close-20261218b@d56395c60905 | recent<=12h | 2026-12-18 10:53 | docs(report): record source branch delete 403 |
| fix/zombie-session-close-rebase-20261218@4ff074432517 | recent<=12h | 2026-12-18 15:22 | docs(report): rebase zombie session close onto main b4ce142 (ZOMBIE-SESSION-CLOSE-REBASE-DONE) |
| fix/capability-binding-live-20261216@eba7d64ec776 | PR#16 | 2026-12-16 07:24 | fix(acp-remote): bind capabilities to the session folder repo, not process cwd |

### 4.2 已合未删-已并入 main (MERGED_MAIN) — 92

判定：头是 main 的祖先（`git merge-base --is-ancestor <支> main` rc=0）。含 main 自身。

fix/canary-9e5fba8-20261219@9e5fba8638b7
fix/canary-0fbf895-bridge-20261218@0fbf895f38fb
fix/canary-3cc0ea3-20261218@3cc0ea397412
fix/canary-ade3cff-bridge-20261218@ade3cffa8e4e
fix/canary-b4ce142-20261218@b4ce14235c4c
fix/canary-f4a77cb-bridge-20261218@4ec3e6c6664f
fix/session-diff-snapshot-20261218@4cba135e633d
fix/session-suspend-noalt-20261218@bc0cfa143824
fix/cred-beta-push-retest-20261217@7f20da88e3a4
feat/unified-db-gpt62sol-20261216@ceff6f56fc43
fix/attempt-epoch-fencing-20261216@eb1db301cdda
fix/attempt-epoch-fencing-v2-20261216@18789a71631a
fix/backtest-check-gate-post-v2-20261216@250588d22e36
fix/backtest-digest-cache-20261216@5a6ac5b6d37d
fix/backtest-env-separation-v4-20261216@ad9fa7d882b6
fix/bridge-lane-queue-mvp-v2-20261216@96f93fc8292c
fix/bridge-unified-db-design-20261216@654355f82b46
fix/bridge-unified-db-impl1-20261216@407e39056369
fix/bridge-unified-db-impl2-20261216@4c500b2bfded
fix/bridge-unified-db-impl3-20261216@ead7e3d73cb6
fix/bridge-unified-db-impl4-20261216@bdc1f932b476
fix/bridge-unified-db-impl5-20261216@61a3de5890b5
fix/broker-ancestry-update-delete-v2-20261216@a598ac0541d2
fix/broker-delete-branch-probe-v4-20261216@33ecfc3c3155
fix/broker-entry-investigate-widen-v3-20261216@9f1acf52dc0e
fix/broker-investigate-ref-allow-20261216@de19c8f034e7
fix/broker-policy-beta-sync-20261216@a1263c9a122f
fix/broker-ref-allow-feat-v2-20261216@9ff0f551f353
fix/broker-ref-policy-20261216@ade5aa0d28a1
fix/broker-thin-pack-20261216@7511a1453f5f
fix/capability-branch-delete-20261216@78710bc7c069
fix/capability-refallow-blocker-20261216@bcd94f7b6f99
fix/capability-repo-binding-20261216@59e624f3157e
fix/check-user-feedback-oserror-20261216@70a7cc908169
fix/container-memory-impl-20261216@149ed6d2e463
fix/container-memory-impl-v2-20261216@08ec17fe2790
fix/cred-events-unified-db-v2-20261216@7146803109f1
fix/cred-lease-exact-repo-v4-20261216@1456ee5b3cfd
fix/cred-lease-renew-retry-after-20261216@2a23300dd26b
fix/cred-renew-heartbeat-20261216@43c2fb947520
fix/cross-executor-interaction-20261216@a34bb763b04a
fix/cross-executor-mailbox-20261216@1ac3dd120602
fix/dash-data-envelope-20261216@abf85bfbd23b
fix/dash-kaggle-missing-20261216@7d1b01517571
fix/dash-session-count-reconcile-20261216@a0e88e84207d
fix/disk-memory-governance-v2-20261216@78eecc2097e0
fix/dispatch-efficiency-gpt62sol-20261216@9c483cea2986
fix/fence-reject-race-20261216@274f4cff6847
fix/keeper-inbox-wake-v3-20261216@607a1874c91a
fix/keeper-snapshot-integration-20261216@2bdbe46742b6
fix/lane-backtest-lease-impl-20261216@398c935af785
fix/lane-notify-migrated-lease-20261216@b67230846d9b
fix/lane-notify-socket-restore-v2-20261216@f8827e37f7d7
fix/lane-queue-depends-on-v2-20261216@2cd9bbdc05a8
fix/lane-queue-pause-rollback-20261216@0ad122bf01cf
fix/lanequeue-backfill-backtest-20261216@64f560486675
fix/lanequeue-depends-gate-v3-20261216@17d785274faf
fix/lease-warm-pool-20261216@ab04546a05c2
fix/lease-warm-pool-v2-20261216@1d2830fe8d0d
fix/mcp-get-session-info-20261216@ed0c26c2f8da
fix/mcp-relay-conn-limit-20261216@bc76a00b5125
fix/mcp-relay-conn-threadcount-20261216@727b36717e40
fix/mcp-relay-first-frame-filter-20261216@7c9ea66ed21f
fix/mcp-relay-notify-override-v2-20261216@97d54b820f72
fix/mcp-relay-override-persist-20261216@5c3ba9997b01
fix/merge-bridge-batch53-20261217@b08e75954056
fix/migration-cooldown-attempts0-20261216@057e95f22c98
fix/migration-worktree-preserve-v3-20261216@faf48f5eab15
fix/pi-110-migration-regression-20261216@7dd2d996581c
fix/relay-rebuild-user-20261216@c30a7618322e
fix/relay-streamdrop-hotreload-20261216@f8201aa417b3
fix/relay-streamdrop-hotreload-backtest-20261216@fd6ce34da53d
fix/share-bundle-endpoint-v2-20261216@cf4ea5ee70f3
fix/windows-exe-self-uninstall-v3-20261216@08b24d091eec
fix/windows-release-command-20261216@5a6ffdf095d4
fix/wip-checkpoint-template-20261216@d344372e21cb
fix/bridge-keeper-integration-internal-20261216@73c8e5242204
fix/bridge-lane-queue-mvp-20261216@2e8a0afeb218
fix/bridge-long-tmpdir-20261216@e15376f2bd5d
fix/broker-promisor-400-20261216@ae562fcb56c4
fix/check-user-feedback-clean-20261216@fc614cc1fd63
fix/cred-beta-push-scope-20261216@914ef10e9f44
fix/cred-lease-renew-too-soon-20261215@5293b6862213
fix/dash-session-count-v2-20261216@395c0c5a8020
fix/dash-windows-command-20261216@4ef05e4fe9a2
fix/executor-docs-visibility-20261216@737144862b10
fix/keeper-integration-mapping-20261216@6f294f811d5b
fix/laneq-batch-tick-20261216@ced2d68fa534
fix/mcp-tunnel-failopen-v2-20261216@454cbc0b1970
fix/merge-delete-branch-20261216@4552df3fa6cc
fix/relay-streamdrop-rootcause-20261216@e1aedd039719
fix/share-bundle-backend-20261216@f3afadd0ab03

### 4.3 已合未删-已并入 beta (MERGED_BETA) — 97

判定：非 main 祖先，头是 beta 的祖先。含 beta 自身。

fix/cred-broker-healthz-20261218@02618568cddf
fix/cred-delete-stale-rebase-20261218@08dcb45ca2ff
fix/cred-delete-stale-rebase2-20261218@c5e4b36d8423
fix/cred-delete-stale-rebase4-20261218@03ce4406ac9e
fix/cred-install-rewrite-rebase2-20261218@6141fcfe9cee
fix/dash-envelope-missing-pool2-20261218@791400b19401
fix/dash-envelope-pool2-rebase-20261218@e87ab90b559a
fix/dash-provider-missing-pool-20261218@26eea485ee94
fix/dash-provider-status-envelope-20261218@ef211d023382
fix/dash-provider-status-envelope-pool-20261218@8062b0cee76c
fix/dash-sched-admission-ledger-20261218@0a9edacb189f
fix/dash-unified-db-collect-20261218@aa40dc696b4b
fix/dash-unified-db-readsource-20261218@e2f5b8b23f9c
fix/dash-unified-db-sources-20261218@a25dd64d3f46
fix/dash-v3-pool-20261218@b0a706672db7
fix/deploy-canary-gate-20261218b@ae5ef7b49e48
fix/deploy-canary-gate-v2-20261218@32de7b4e0619
fix/deploy-manifest-atomic-20261218@182a10aa9271
fix/deploy-manifest-unknown-20261218@e6af281671d3
fix/dispatch-observability-20261218@578a57213eac
fix/dispatch-observability-e-20261218@6a425469d991
fix/executor-tier-overflow-20261218@1353794fc793
fix/live-shape-gate-template-20261218@085f96c46a46
fix/merge-bridge-batch-ab-20261218@b72699645143
fix/merge-bridge-batch-ac-20261218@2ae95e62412c
fix/merge-bridge-batch-af-20261218@5960c7b6e292
fix/merge-bridge-batch-ah-20261218@5decf0ccbc7b
fix/merge-bridge-batch-ai-20261218@3e8719767f82
fix/merge-bridge-batch-aj-20261219@b9a5a8d88174
fix/merge-bridge-batch-n-20261218@c46b0ce75927
fix/merge-bridge-batch-p-20261218@385d5b56af65
fix/merge-bridge-batch-w-20261218@cbac788ec08a
fix/merge-bridge-batch-x-20261218@0f5db66b2f9e
fix/merge-bridge-batch-y-20261218@26eea485ee94
fix/merge-delete-branch-root-20261218@b3415ea64df5
fix/merge-diskmem-20261218@695ce5e2a564
fix/migration-worktree-preserve-20261218@b7b7aae59b46
fix/path-selfcheck-probe-v2-20261218@097721185c7b
fix/path-selfcheck-timer-20261218@c93ab6b9c511
fix/pi-acp-initialize-smoke-20261218@5afbbb516576
fix/pi-provider-cred-ref-20261218@73029b6ebb54
fix/relay-entrypoint-perm-root-20261218@a5341f491dbf
fix/relay-entrypoint-root-test-20261218@f72d8028242b
fix/relay-hotload-backends-20261218@98d4cd3f3a53
fix/relay-lease-rotate-drain-20261218@b9558a1d14c7
fix/stale-cred-comments-20261218@fa0b197b045e
fix/zombie-session-close-20261218@fb8ad61e3d6a
feat/deploy-canary-gate-20261217@a1be662bf6bc
feat/deploy-manifest-schema-20261217@8ff66dba62af
feat/deploy-manifest-split-a-20261218@2f8c7127c6ba
feat/deploy-manifest-split-b-20261218@7d0829531a13
feat/executor-telemetry-20261217@49d8eff5f961
feat/executor-tier-grading-20261218@f92baa81dbd5
feat/lane-ledger-20261217@00cf10f58be0
fix/audit-true-verify-20261217@1d3493cc11db
fix/beta-ancestor-audit-20261218@71208ca62c72
fix/bridge-long-tmpdir-20261218@747030e3167a
fix/bridge-migration-cooldown-20261218@a862fed6e5af
fix/capability-grant-self-20261218@7336e3cf62cf
fix/check-user-feedback-os2-20261218@a632f121959b
fix/cnb-build-p0-20261217@1905e55ea86d
fix/cred-beta-push-retest-20261218@5fe7d4028312
fix/cred-delete-grant-20261217@97e5bfbb384d
fix/cred-renew-retry-after-20261218@6fe230f97bf8
fix/dash-calibrated-logspam-20261218@7d61e07ced04
fix/dash-colab-overview-20261218@43d800bdd56d
fix/dash-execqueue-readonly-20261218@7ff4ff206e55
fix/dash-overview-colab-backtest-20261218@094f6461c632
fix/dash-sched-admission-20261218@0485a873bc9c
fix/dash-sched-admission-adapters-20261218@f58e57f52e3c
fix/dash-session-v3-20261217@6f61e0b095ae
fix/disk-memory-governance-20261218@a4ce54796637
fix/dispatch-decision-log-20261218@1ce8d176a6cb
fix/integrate-bridge-batch-b-20261218@9e878cfb1162
fix/integrate-bridge-batch-e-20261218@875c9f155a78
fix/integrate-canary-gate-20261217@ec21c428a508
fix/integrate-infra1-20261217@3accdd6974e7
fix/integrate-infra2-20261217@8d6a560ec437
fix/lane-queue-db-missing-20261218@c67b2d2c4b9c
fix/mcp-relay-conn-limit-20261218@c7bf465b67ce
fix/merge-bridge-batch-a-20261218@d9262fecdaa3
fix/merge-bridge-batch-d-20261218@b09767e2309c
fix/merge-delete-branch-20261218@0cebd9f7ec8b
fix/model-429-retry-backoff-20261218@76c682cb5682
fix/observability-acp-stderr-20261218@b9fa5a63fc19
fix/path-selfcheck-probe-20261218@be7e962b2124
fix/pi110-migration-regression-20261218@fd1ed5bf562a
fix/quarantine-instance-key-20261217@9488111f236a
fix/relay-hot-reload-backends-20261218@2c6a68385f20
fix/relay-lease-register-reject-20261218@5f80401fdb44
fix/relay-stream-drop-20261217@78d730da4b9a
fix/session-backups-retention-20261218@5ccbf137514b
fix/settled-migration-gate-20261217@a50439c6e4ea
fix/stale-investigate-cleanup-20261218@87086c568b68
fix/windows-exe-self-uninstall-20261218@44887b734738
feat/epoch-fencing-gpt62sol-20261216@86fdfce34380
fix/epoch-fencing-align-beta-20261217@058ef4b6eb10

### 4.4 已合未删-beta 内容等价 (MERGED_BETA_CONTENT) — 4

判定：非祖先，但 `git cherry beta <支>` 全部为 `-`（patch-id 已在 beta）。

| 支@头 | 相对beta(-/+) | 主题 |
|---|---|---|
| fix/cred-beta-push-retest-probe-20261218@a24d8279e921 | 318/1 | test(cred): one-time beta push retest probe 20261218 |
| fix/cred-deploy-retest-20261217@0cd704050381 | 297/1 | chore: deploy retest probe (empty) 1418 |
| fix/emptyws-writecheck-20261218@a0376d27ee3f | 207/1 | probe: empty workspace write check 20261218 |
| fix/session-backups-retention-20261217@19eb31c1d9d8 | 273/1 | fix(deploy): bound session-backups by count/age/total bytes |

### 4.5 未合有价值 (UNMERGED_VALUE) — 11

判定：非 main/beta 祖先、非保护、非纯文档、相对 beta 合并不冲突（或冲突判定 UNKNOWN），且未被同族新支取代。

| 支@头 | 相对main(-/+) | 相对beta(-/+) | 并beta判定 | 上次提交 | 主题 |
|---|---|---|---|---|---|
| fix/path-selfcheck-g-20261218@9db12e98a097 | 23/1 | 271/1 | clean | 2026-12-18 04:07 | path-selfcheck: read-only G-path probe skeleton + fail-first acceptance |
| fix/relay-lease-register-reject-verify-20261218@21669141ece9 | 24/82 | 191/1 | clean | 2026-12-18 02:24 | docs(relay): verify duplicate RELAY-LEASE-REGISTER-REJECT dispatch |
| feat/deploy-manifest-order-20261217@55637e9b7b2f | 25/2 | 273/2 | clean | 2026-12-17 15:51 | feat(deploy): ordered deploy state machine with full rollback and UNKNOWN stop (MANIFEST-ORDER-DONE) |
| feat/lane-queue-live-20261217@6bd50c2d0016 | 38/2 | 286/2 | clean | 2026-12-17 11:20 | Merge remote-tracking branch 'origin/main' into feat/lane-queue-live-20261217 |
| feat/unicom-win-probe-20261217@3793c114b8a9 | 38/1 | 286/1 | clean | 2026-12-17 11:19 | feat(windows): add read-only Unicom probe and fix cmd shim quoting |
| fix/empty-workspace-regress-20261218@c6152b97365e | 25/69 | 206/2 | clean | 2026-12-17 20:08 | docs(report): note allow-empty checkout gate couples with missing provisioning |
| feat/deploy-chain-gpt62sol-20261216@1858e234e47d | 80/3 | 328/3 | clean | 2026-12-16 13:47 | fix(deploy): refuse promotion on stale origin tracking refs |
| fix/dash-firstbuild-backtest-20261216@6e308e806a48 | 311/3 | 559/3 | clean | 2026-12-16 02:00 | docs: clarify backtest report commit reference |
| fix/lane-notify-done-gate-20261216@4c367cadc84c | 149/2 | 397/2 | clean | 2026-12-16 07:30 | docs: lane-notifygate1503 duplicate-session review supplement |
| fix/cred-canary-v11-20261215@25b5c86e11ce | 1415/1 | 1663/1 | UNKNOWN(无共同祖先) | 2026-12-15 07:28 | cred canary v11: minimal orphan marker commit (CRED-CANARY-V11) 2026-12-15T07:28:40Z |
| fix/pool-recovery-probe-20261215-1355@d47babf1e5c7 | 451/1 | 699/1 | clean | 2026-12-15 05:39 | chore: pool recovery credential probe 1355 |

### 4.6 未合冲突疑似 (UNMERGED_CONFLICT) — 31

判定：非祖先、非保护、非纯文档，`git merge-tree --write-tree beta <支>` rc=1（对 beta 冲突）。按最近提交排序。

| 支@头 | 相对main(-/+) | 相对beta(-/+) | 上次提交 | 主题 |
|---|---|---|---|---|
| fix/audit-true-verify-20261218@d35e67a62d90 | 23/119 | 154/2 | 2026-12-18 04:29 | docs(report): audit true-verify settlement 20261218 |
| feat/deploy-version-handshake-20261217@f0ed77c849a3 | 25/3 | 273/3 | 2026-12-17 16:00 | feat(dash): expose cached local version drift report via dash hook |
| fix/acp-sync-limit-20261217@94cdcfb96b3c | 49/1 | 297/1 | 2026-12-17 07:54 | fix(sync): degrade workspace pre-sync over limit with task diagnostics |
| fix/capmint-placement-v2-20261217@04af980c5ac5 | 63/12 | 311/12 | 2026-12-17 04:55 | Report CAPMINT-V2-0349-DONE checkpoint and verification |
| fix/checkout-tmp-gate-v3-20261217@c0e3fa65fc88 | 49/1 | 297/1 | 2026-12-17 08:10 | fix(acp-remote): checkout gate path/quarantine, migration binding, task end and version stamp |
| fix/dash-execqueue-readonly-20261217@4da7f24d5168 | 73/2 | 321/2 | 2026-12-17 05:59 | docs: DASH-EXECQ-0103 结算报告 |
| fix/deploy-acpbin-sync-20261217@2547eb6003f4 | 49/1 | 297/1 | 2026-12-17 08:08 | fix(deploy): persist acp-remote image->codeg cache sync with rollback and version banner |
| fix/mcp-relay-conn-limit-20261217@5756a4cc1780 | 73/1 | 321/1 | 2026-12-17 05:53 | fix(mcp-relay): close connection-slot leaks and harden teardown |
| fix/migrate-cred-coords-20261217@f20504194f6e | 49/1 | 297/1 | 2026-12-17 08:05 | fix(cred): degrade migration capability when lease coords are unavailable |
| fix/stale-investigate-comments-20261218@37a57b8bcaad | 25/1 | 273/1 | 2026-12-17 18:46 | chore(credbroker,dash): remove stale investigate/* comments and UI placeholder (STALE-INVESTIGATE-COMMENTS-DONE) |
| feat/second-deploy-gpt62sol-20261216@88911d249419 | 80/3 | 328/3 | 2026-12-16 14:45 | Keep Compose replay and relay recovery fail-closed |
| fix/backtest-check-gate-post-20261216@b3b9a229f05b | 255/1 | 503/1 | 2026-12-16 04:42 | feat(backtest): add check/gate/post semantics and candidate-tree skeleton (BACKTEST-CHECK-GATE-POST-1103-DONE) |
| fix/backtest-env-separation-v3-20261216@62741b82f929 | 248/1 | 496/1 | 2026-12-16 05:18 | feat(backtest): separate backtest env tier from lane env (v3 phase 1) BACKTEST-ENV-SEPARATION-V3-1248-DONE |
| fix/broker-entry-investigate-widen-v2-20261216@f69df4708f53 | 248/1 | 496/1 | 2026-12-16 05:18 | test(credbroker): sync investigate lane-prefix template copies and record live entry widening checklist (BROKER-ENTRY-WIDEN-V2-1248-DONE) |
| fix/broker-ref-policy-sync-20261216@e71d3b73f47b | 149/1 | 397/1 | 2026-12-16 07:28 | fix(credbroker): single-source lane ref policy with startup sync check |
| fix/cred-lease-exact-repo-v2-20261216@e7b2bf107a1d | 311/3 | 559/3 | 2026-12-16 02:17 | docs: add cred-lease exact repo settlement report |
| fix/dash-overview-backtest-harness-20261216@1c78c0e13666 | 149/2 | 397/2 | 2026-12-16 07:28 | docs: record dash overview backtest harness settlement report |
| fix/double-heartbeat-v5-20261216@99d3877fe61b | 85/4 | 333/4 | 2026-12-16 12:31 | Merge remote-tracking branch 'origin/beta' into fix/double-heartbeat-v5-20261216 |
| fix/keeper-inbox-wake-integration-v2-20261216@ddb06e3ec375 | 149/4 | 397/4 | 2026-12-16 08:27 | docs: lane-inboxwake1503 settlement report (KEEPER-INBOX-WAKE-V2-DONE) |
| fix/lane-hibernate-wake-v4-20261216@9865c971e541 | 85/5 | 333/5 | 2026-12-16 12:30 | Merge remote-tracking branch 'origin/beta' into fix/lane-hibernate-wake-v4-20261216 |
| fix/lane-notify-migration-verify-v2-20261216@149e8b4df1a2 | 311/2 | 559/2 | 2026-12-16 01:54 | docs(lane-notify): add v2 migration verification and conflict-resolution report |
| fix/lane-queue-depends-on-20261216@8062c1b0d93c | 228/2 | 476/2 | 2026-12-16 06:11 | docs(lanequeue): add LANE-QUEUE-DEPENDS-ON-1318 report |
| fix/lanequeue-mvp-backtest-20261216@34569fbaf097 | 311/4 | 559/4 | 2026-12-16 02:10 | docs: record beta movement during lanequeue backtest |
| fix/migration-exhausted-cooldown-20261216@cdb6e6a74377 | 114/1 | 362/1 | 2026-12-16 12:05 | fix(acp-remote): observe successor when migration candidates all cooling |
| fix/relay-backends-hotreload-20261216@8b25d2fefe7b | 91/1 | 339/1 | 2026-12-16 12:25 | fix(relay): 策略目录新增 relay 端口时热建 group（enroll 免重启） |
| fix/windows-exe-self-uninstall-v2-20261216@d1979e080292 | 311/2 | 559/2 | 2026-12-16 02:03 | docs(windows): record v2 conflict resolution and verification (WINDOWS-EXE-SELFUNINSTALL-V2-0936-DONE) |
| fix/check-user-feedback-clean-20261215@2bfbd2dc46fa | 408/1 | 656/1 | 2026-12-15 12:43 | fix(mcp-workspace): recover delegation broker socket instead of os error 2 for check_user_feedback (CHECK-FEEDBACK-CLEAN-2028) |
| fix/dash-session-count-20261216@9b02b369080e | 360/3 | 608/3 | 2026-12-15 21:21 | sessionlog: keep fallback terminal in live registry |
| fix/disk-memory-governance-20261216@04be93433b27 | 367/1 | 615/1 | 2026-12-15 19:45 | fix(governance): add control-plane disk/memory trigger and provider-status retention (DISK-MEMORY-GOVERNANCE-0148-DONE) |
| fix/mcp-tunnel-failopen-20261215@561f174911ea | 449/1 | 697/1 | 2026-12-15 21:19 | fix(acp-remote): fail closed on MCP tunnel first-dispatch degradation |
| fix/cred-broker-secret-import-20261214@a04f61b8bf92 | 509/1 | 757/1 | 2026-12-14 04:19 | cred-broker: encrypted keyring import for GitHub App secrets |

### 4.7 被取代废弃疑似 (SUPERSEDED) — 10

判定：同主题族（去日期/版本/rebase后缀）中已有更新分支，旧支保留仅作历史；非删除建议，仅供归档参考。

| 支@头 | 同族较新支 | 相对beta(-/+) | 上次提交 | 主题 |
|---|---|---|---|---|
| fix/backtest-env-separation-v2-20261216@3a79ee61ed3c | fix/backtest-env-separation-v3-20261216 | 503/1 | 2026-12-16 04:01 | feat: separate backtest environment from lane environment (phase 1) |
| fix/double-heartbeat-20261216@227ee6a52cb4 | fix/double-heartbeat-v5-20261216 | 476/1 | 2026-12-16 06:25 | fix(lanequeue): separate lease liveness and progress heartbeats |
| fix/double-heartbeat-v2-20261216@f05e7d36d110 | fix/double-heartbeat-v5-20261216 | 408/4 | 2026-12-16 07:18 | docs: update DOUBLE-HEARTBEAT-V2 report for beta a7e1e60 merge |
| fix/double-heartbeat-v4-20261216@984a87cdc9a8 | fix/double-heartbeat-v5-20261216 | 388/2 | 2026-12-16 10:36 | docs: settlement report for double heartbeat v4 |
| fix/lane-hibernate-wake-20261216@ef9253434603 | fix/lane-hibernate-wake-v4-20261216 | 476/1 | 2026-12-16 06:16 | fix(lanequeue): hibernate/wake slot skeleton LANE-HIBERNATE-WAKE-1345-DONE |
| fix/lane-hibernate-wake-v2-20261216@c34df563591d | fix/lane-hibernate-wake-v4-20261216 | 408/2 | 2026-12-16 07:18 | docs(lanequeue): hibernate/wake v2 replay report LANE-HIBERNATE-WAKE-V2-DONE |
| fix/lane-hibernate-wake-v3-20261216@6be4569ed71a | fix/lane-hibernate-wake-v4-20261216 | 383/4 | 2026-12-16 10:30 | docs(lanequeue): hibernate/wake v3 settlement report LANE-HIBERNATE-WAKE-V3-1818-DONE |
| fix/windows-exe-self-uninstall-20261216@8acda9fbbb26 | fix/windows-exe-self-uninstall-v2-20261216 | 566/1 | 2026-12-16 01:22 | fix(windows): self-uninstall bridge.exe on permanent deregistration (WINDOWS-EXE-SELFUNINSTALL-0848-DONE) |
| fix/cred-beta-push-retest-20261216@ed46bc702b87 | fix/cred-beta-push-retest2-20261216 | 576/4 | 2026-12-15 23:41 | docs(cred): note colab beta external concurrent merge in 0718 retest for bridge |
| fix/lane-notify-migration-verify-20261216@20ebd0621eae | fix/lane-notify-migration-verify-v2-20261216 | 576/2 | 2026-12-15 22:58 | docs(lane-notify): add migration verification settlement report |

### 4.8 报告已入账-仅文档变更 (REPORT_ONLY) — 15

判定：非祖先、非保护、对 main 分叉点 diff 仅 reports/docs/*.md；代码价值低，文档是否已另有入账未逐份核对（UNKNOWN）。

| 支@头 | 相对beta(-/+) | 并beta判定 | 上次提交 | 主题 |
|---|---|---|---|---|
| fix/canary-merge-4c29f40-20261217@4523e6a40096 | 273/5 | clean | 2026-12-17 15:29 | canary: two-parent merge commit |
| fix/cred-multirepo-v2-20261217@887013088eab | 299/1 | clean | 2026-12-17 05:58 | docs: settle cred multirepo v2 0349 |
| fix/cred-resign-refresh-e2e-20261218@4dd6028e19c1 | 273/2 | clean | 2026-12-17 19:47 | docs(report): cred resign refresh E2E settlement (CRED-RESIGN-REFRESH-E2E-DONE) |
| fix/windows-exe-vet-20261217@2a28dec134cf | 273/1 | clean | 2026-12-17 15:31 | docs(windows-exe-vet): record green vet/build verification on baseline |
| feat/infra-perf-gpt62sol-20261216@670bbd9ba0f1 | 339/1 | clean | 2026-12-16 12:13 | docs: rank Bridge infrastructure performance bottlenecks |
| fix/cred-beta-push-retest2-20261216@1ef71721f297 | 566/2 | clean | 2026-12-16 01:10 | docs(reports): note concurrent beta advance after retest2 probe |
| fix/merge-bridge-batch54-20261217@152abbdcbac4 | 318/1 | clean | 2026-12-16 17:47 | Record Bridge beta batch 54 verification and cleanup |
| fix/bridge-lane-queue-internal-20261216@0cbf0ab38448 | 619/1 | clean | 2026-12-15 17:33 | docs: lane queue internal feasibility investigation (2026-12-16) |
| fix/cred-derive-live-debug-20261215@bb78d9a78ec9 | 703/1 | clean | 2026-12-15 04:31 | docs(cred): diagnose live derive block at dispatch refresh |
| investigate/bridge-beta-ready-9cb3104-20261215@4f7abbb68756 | 701/1 | clean | 2026-12-15 04:01 | report: bridge beta 9cb3104 readiness (BRIDGE-BETA-READY-1146-DONE) |
| investigate/bridge-beta-ready-dba1e135-20261215@969491bf1dee | 699/1 | clean | 2026-12-15 06:04 | docs(report): BRIDGE-BETA-READY-1246 bridge beta dba1e135 readiness audit |
| investigate/bridge-control-image-49b66bb-20261215@402d1ff5dd97 | 703/1 | clean | 2026-12-15 04:10 | docs(report): investigate missing bridge-control image for 49b66bb |
| investigate/bridge-deploy-ready-2f7a154-20261215@1794a73717e5 | 709/1 | clean | 2026-12-15 02:09 | docs(deploy-ready): 2f7a154 部署就绪核查（head/祖先、包测试、GHCR 镜像、回测清单） |
| investigate/bridge-deploy-ready-49b66bb-20261215@b90b46ba53e0 | 703/2 | clean | 2026-12-15 03:19 | report: note main advanced to 49b66bb during lane and images still pending |
| investigate/bridge-image-ready-49b66bb-20261215@a7d82ec42c69 | 703/1 | clean | 2026-12-15 03:44 | report: bridge image readiness for 49b66bb (BRIDGE-IMAGE-READY-1126) |## 5. 价值排序与 merge 批建议（仅准备，不执行）

排序口径：可合性（对 beta clean 优先）> 代码变更 > 新鲜度/较小 delta > DONE/结算标记；冲突支单列“先 rebase”。所有非保护未合支都落后 beta ≥154，**没有可直接合并的现成支**，每批都需要先 rebase/重验。

| 排名 | 支@头 | 对 beta(-/+) | 对 beta 判定 | 说明 |
|---:|---|---:|---|---|
| 1 | fix/empty-workspace-regress-20261218@c6152b97365e | 206/2 | clean | 较近、代码、无冲突 |
| 2 | fix/relay-lease-register-reject-verify-20261218@21669141ece9 | 191/82 | clean | 较近、代码、delta 较大 |
| 3 | fix/path-selfcheck-g-20261218@9db12e98a097 | 271/1 | clean | 小 delta、代码 |
| 4 | feat/deploy-manifest-order-20261217@55637e9b7b2f | 273/2 | clean | 功能、DONE |
| 5 | feat/unicom-win-probe-20261217@3793c114b8a9 | 286/1 | clean | 小 delta、功能 |
| 6 | feat/lane-queue-live-20261217@6bd50c2d0016 | 286/2 | clean | 功能 |
| 7 | feat/deploy-chain-gpt62sol-20261216@1858e234e47d | 328/3 | clean | 功能 |
| 8 | fix/lane-notify-done-gate-20261216@4c367cadc84c | 397/2 | clean | 代码 |
| 9 | fix/dash-firstbuild-backtest-20261216@6e308e806a48 | 559/3 | clean | 文档+代码 |
| 10 | fix/pool-recovery-probe-20261215-1355@d47babf1e5c7 | 699/1 | clean | 探针，价值低 |
| 11 | fix/audit-true-verify-20261218@d35e67a62d90 | 154/2 | CONFLICT | 最近冲突支，先 rebase |
| 12 | feat/deploy-version-handshake-20261217@f0ed77c849a3 | 273/3 | CONFLICT | 先 rebase |
| 13 | fix/stale-investigate-comments-20261218@37a57b8bcaad | 273/1 | CONFLICT | 先 rebase |
| 14 | fix/acp-sync-limit-20261217@94cdcfb96b3c | 297/1 | CONFLICT | 先 rebase |
| 15 | fix/checkout-tmp-gate-v3-20261217@c0e3fa65fc88 | 297/1 | CONFLICT | 先 rebase |

### 5.1 批 A（排名 1-5，clean，先准备）

- fix/empty-workspace-regress-20261218@c6152b97365e7873eebf1db2183b426075970ccc
- fix/relay-lease-register-reject-verify-20261218@21669141ece9c3131101b9d3f1322264fb743435
- fix/path-selfcheck-g-20261218@9db12e98a097252cad5341d65dfa6a230e709d09
- feat/deploy-manifest-order-20261217@55637e9b7b2fbc1199bc17f5545f070d6082cd6c
- feat/unicom-win-probe-20261217@3793c114b8a932dcef07f33e262ccb6eb2623caa

### 5.2 批 B（排名 6-10，clean，次优先）

- feat/lane-queue-live-20261217@6bd50c2d0016892634d29a7e08f609ff5a2611c3
- feat/deploy-chain-gpt62sol-20261216@1858e234e47d1bbe345fd783271149e12ba1ab51
- fix/lane-notify-done-gate-20261216@4c367cadc84ce7a99c0173e1a4f0a8bc0a219c10
- fix/dash-firstbuild-backtest-20261216@6e308e806a48e4f61db80fae0e3956fca966fe31
- fix/pool-recovery-probe-20261215-1355@d47babf1e5c73a56042f2ba1983018290633ce24

### 5.3 批 C（排名 11-15，冲突，先 rebase 后重验）

- fix/audit-true-verify-20261218@d35e67a62d90522b66be75e847713750e9e33b13
- feat/deploy-version-handshake-20261217@f0ed77c849a37cc9f54b5a944741fa84db87be61
- fix/stale-investigate-comments-20261218@37a57b8bcaad52f163c03774b7b26cb9c5abcae4
- fix/acp-sync-limit-20261217@94cdcfb96b3c738023c09a524ab0ffba3d398a58
- fix/checkout-tmp-gate-v3-20261217@c0e3fa65fc8888b364dd02971ff2955c47f4c5ac

### 5.4 归档候选（不建议合并）

- 被取代废弃疑似 10 支（见 4.7），同族保留最新支即可。
- 报告已入账/仅文档 15 支（见 4.8）：是否合并由文档归属决定，不属于代码 merge 批。
- 已合未删 193 支（见 4.2-4.4）：归删除/清理流程，本任务不执行。

## 6. 保护与 UNKNOWN 说明

- main、beta：长期保护。
- 在飞 lane 支：以“12h 内有推送”近似（36 支），实际 lane 占用无法从远端证实 → **UNKNOWN**；本任务不合并/不删除，故不影响结论。
- 供 PR 支：`fix/p0-integrate-quarantine-zombie-20261219@3d4b88626cf8723319661c347fd7edd2eaf8b6df` = refs/pull/38/head（任务所述 6235@3d4b886 对应本仓 PR#38）。另 PR#14/#15 head 分别对应 fix/capability-refallow-blocker-20261216、feat/unified-db-gpt62sol-20261216（两支均已并入 main，故不在 4.1 保护表）。
- 备份/live：heads 中未发现 backup/live 专用支；refs 只有 heads、pull、tags（v0.1.26/27/28）与 HEAD。若“备份/live”指其他命名或外部存储 → **UNKNOWN**。
- 冲突判定 UNKNOWN：fix/cred-canary-v11-20261215（孤儿历史，与 main/beta 无共同祖先，merge-tree rc=128）。
- 是否“报告已入账”：未逐份读 reports（避免整读大文件），仅按 diff 是否纯文档判定 → 具体入账状态 **UNKNOWN**。

## 7. 新问题（现象/证据/影响/建议 executor 段）

1. **审计期间并发 ref 移动**
   - 现象：首次 ls-remote 298 支；clone 时 `fix/cred-secrets-unified-db-20261219` 为 `9e5fba8`，最终快照为 `15f4dfd`。
   - 证据：两次 ls-remote 与 clone heads 对比（17:13/17:14/17:15Z）。
   - 影响：任何盘点都是时点快照；按旧头合并会漏/错。
   - 建议 executor：后续批次以“快照时间+头清单”为准，合并前重新核头。
2. **已合未删占 64.5%（193/299）**
   - 现象：main 祖先 92、beta 祖先 97、beta 内容等价 4。
   - 证据：4.2-4.4 清单。
   - 影响：远端噪声大、审计误判、credential/broker 负担。
   - 建议 executor：另立清理批次（delete=false/403 已知，需按策略逐批列清单）。
3. **非保护未合支全部落后 beta ≥154**
   - 现象：最有价值的 15 支也全部需要 rebase，无 clean fast-forward。
   - 证据：第 5 节表。
   - 影响：不能直接“合一批”；必须先 rebase+重测。
   - 建议 executor：按批 A/B/C 顺序做 rebase 准备，每批 ≤5。
4. **31 支对 beta 冲突**
   - 现象：多为 20261215-17 同主题迭代残留。
   - 证据：4.6 清单（merge-tree rc=1）。
   - 影响：直接 merge 会冲突/重复。
   - 建议 executor：同族只保留最新支，其余归档；冲突支逐个 rebase。
5. **孤儿历史支**
   - 现象：fix/cred-canary-v11-20261215 与 main/beta 无共同祖先。
   - 证据：merge-tree rc=128，“refusing to merge unrelated histories”。
   - 影响：不能进普通 merge 批。
   - 建议 executor：单独确认其 canary 用途，不合并。
6. **main/beta 双轨分叉**
   - 现象：beta 领先 main 258 个提交，merge-base=b4ce142；main 走 PR 集成，beta 走批量直合。
   - 证据：rev-list 计数与 first-parent 日志。
   - 影响：长期双轨会导致 promotion 冲突与重复审计。
   - 建议 executor：明确 beta→main promotion 节奏。

## 8. 冒烟

**纯报告，无模块修改，无冒烟**（按用户令：仅 unit/build/vet 不算冒烟；本任务未改代码，故无启动/关键路径/接口真调用冒烟）。所有判定为本地 git 只读命令，输出见 2.1 与附录。

## 9. 结算

```
BRANCH-AUDIT-BRIDGE-DONE
状态: 已结算待合 (未完成)
分支: fix/branch-audit-bridge-20261219
报告: reports/branch-audit-bridge-20261219.md
冒烟: 无 (纯报告)
新问题: 6 条 (见第 7 节)
```

## 附录 A：ls-remote 全量 heads 原文（最终快照 2026-12-18 17:15Z，299 行）

```text
b9a5a8d88174b85485e80ffb2959cf1d2df5c82a	refs/heads/beta
a1be662bf6bcaf5bb04229fe020ff3f5a84f3f4b	refs/heads/feat/deploy-canary-gate-20261217
1858e234e47d1bbe345fd783271149e12ba1ab51	refs/heads/feat/deploy-chain-gpt62sol-20261216
55637e9b7b2fbc1199bc17f5545f070d6082cd6c	refs/heads/feat/deploy-manifest-order-20261217
8ff66dba62afe09132eea931578132f79cf190ba	refs/heads/feat/deploy-manifest-schema-20261217
2f8c7127c6ba64217a15fac43b28e85a4fd01d6c	refs/heads/feat/deploy-manifest-split-a-20261218
7d0829531a13b04d02c8d78b9949a537622e826e	refs/heads/feat/deploy-manifest-split-b-20261218
f0ed77c849a37cc9f54b5a944741fa84db87be61	refs/heads/feat/deploy-version-handshake-20261217
86fdfce34380e9726292a2d6b7deb12ab4e16bd5	refs/heads/feat/epoch-fencing-gpt62sol-20261216
49d8eff5f961c812a7606a28d692444b60d5d838	refs/heads/feat/executor-telemetry-20261217
f92baa81dbd5daf59995896d5a91e4fa12cb5ddf	refs/heads/feat/executor-tier-grading-20261218
670bbd9ba0f1ab6174eb07d3d73c581497a6665a	refs/heads/feat/infra-perf-gpt62sol-20261216
00cf10f58be0f50c1fceff91e7649a1c5827aade	refs/heads/feat/lane-ledger-20261217
6bd50c2d0016892634d29a7e08f609ff5a2611c3	refs/heads/feat/lane-queue-live-20261217
88911d2494197e1b6704afccdff498a033449e8b	refs/heads/feat/second-deploy-gpt62sol-20261216
3793c114b8a932dcef07f33e262ccb6eb2623caa	refs/heads/feat/unicom-win-probe-20261217
ceff6f56fc43b4d6d076147c7ffd969fce963624	refs/heads/feat/unified-db-gpt62sol-20261216
94cdcfb96b3c738023c09a524ab0ffba3d398a58	refs/heads/fix/acp-sync-limit-20261217
eb1db301cdda9b3af83ea0b169f39c029d893e95	refs/heads/fix/attempt-epoch-fencing-20261216
18789a71631a46b402f479e8420ba8b1ac6a29f4	refs/heads/fix/attempt-epoch-fencing-v2-20261216
1d3493cc11dbdb2d03472cab42354fbd53c3abc1	refs/heads/fix/audit-true-verify-20261217
d35e67a62d90522b66be75e847713750e9e33b13	refs/heads/fix/audit-true-verify-20261218
b3b9a229f05b45bd54595d661244f834201da75f	refs/heads/fix/backtest-check-gate-post-20261216
250588d22e36c6831827db3089e7078e5abc424e	refs/heads/fix/backtest-check-gate-post-v2-20261216
5a6ac5b6d37d8a4a5f3245fbefe09051c5ce5953	refs/heads/fix/backtest-digest-cache-20261216
3a79ee61ed3c51d0e12b0d4e29dc8a5896dc92ac	refs/heads/fix/backtest-env-separation-v2-20261216
62741b82f92935a9afaafd4b8341015fc2008cdf	refs/heads/fix/backtest-env-separation-v3-20261216
ad9fa7d882b6a37d20b7dfbb2240761d658efb6e	refs/heads/fix/backtest-env-separation-v4-20261216
71208ca62c72eee7631fe534b6aaf2941aff16f5	refs/heads/fix/beta-ancestor-audit-20261218
4316cc91fc0ae08cc8e41a8b2ab5ba5fd9ee32cf	refs/heads/fix/bridge-beta-promote-integrate-20261219
292d7a5f40025fbe65c2dbcc4c86e491e34e0941	refs/heads/fix/bridge-beta-promote-preflight-20261218
69cdf68d6c51749590a184cac20e72e5d2e59a2b	refs/heads/fix/bridge-beta-promote-preflight2-20261218
3f68e18fc173ef182111633bd0dbc1e365e60dad	refs/heads/fix/bridge-beta-promote-rehearsal-20261218
73c8e5242204cc35964dc24a637db6727d0a0021	refs/heads/fix/bridge-keeper-integration-internal-20261216
0cbf0ab384480aaf54bfb5242c40e35979b766b6	refs/heads/fix/bridge-lane-queue-internal-20261216
2e8a0afeb2181d974b66945756ebe3d320d19f86	refs/heads/fix/bridge-lane-queue-mvp-20261216
96f93fc8292ca0b0f02ff321b5ad2bce4ece9e1a	refs/heads/fix/bridge-lane-queue-mvp-v2-20261216
e15376f2bd5d6bd9bf7c5499bb79e878e023513c	refs/heads/fix/bridge-long-tmpdir-20261216
747030e3167a23012d39cf65408e66afd8ac3455	refs/heads/fix/bridge-long-tmpdir-20261218
a862fed6e5af94e3b91dbc8f624a307d73d1237d	refs/heads/fix/bridge-migration-cooldown-20261218
654355f82b46f062be0246ab410af4dad79956c3	refs/heads/fix/bridge-unified-db-design-20261216
407e39056369538ec76654ab97f411bd1c0885c5	refs/heads/fix/bridge-unified-db-impl1-20261216
4c500b2bfdedeab10da20fbe2764d3baa227e4c2	refs/heads/fix/bridge-unified-db-impl2-20261216
ead7e3d73cb61e8603ff5ef9cb04bbd4d04c8672	refs/heads/fix/bridge-unified-db-impl3-20261216
bdc1f932b476312bc5e735563d60b5fc66a418f8	refs/heads/fix/bridge-unified-db-impl4-20261216
61a3de5890b529058556a637b9faf96b1bb68a4d	refs/heads/fix/bridge-unified-db-impl5-20261216
a598ac0541d284fbc22a547b344649e14d26b9ea	refs/heads/fix/broker-ancestry-update-delete-v2-20261216
33ecfc3c3155cb589913e2c5df1f901be42095a0	refs/heads/fix/broker-delete-branch-probe-v4-20261216
f69df4708f53bc093d85ee2da3d7940f03cfbcd1	refs/heads/fix/broker-entry-investigate-widen-v2-20261216
9f1acf52dc0e9e8dea2a851bb9345dd980007db5	refs/heads/fix/broker-entry-investigate-widen-v3-20261216
de19c8f034e751af843f2fd0b0b7fbcf5ddfcd9c	refs/heads/fix/broker-investigate-ref-allow-20261216
a1263c9a122f8c36f96fd78f4c37d54276486fd3	refs/heads/fix/broker-policy-beta-sync-20261216
ae562fcb56c4638fada39e89b24a66e340af1ad1	refs/heads/fix/broker-promisor-400-20261216
9ff0f551f35357867d1268121b7011948f34f95d	refs/heads/fix/broker-ref-allow-feat-v2-20261216
ade5aa0d28a17035ccb7f602152afd4525e312e6	refs/heads/fix/broker-ref-policy-20261216
e71d3b73f47b00a4284310c79d08ac7a813f5963	refs/heads/fix/broker-ref-policy-sync-20261216
7511a1453f5ff1c2e8e31a530bf656ad53f6186e	refs/heads/fix/broker-thin-pack-20261216
0fbf895f38fb312b5a09cb082ab3d2c979f5c72b	refs/heads/fix/canary-0fbf895-bridge-20261218
3cc0ea397412b2dfef267f152b10aaf4903edc66	refs/heads/fix/canary-3cc0ea3-20261218
9e5fba8638b73503afca37e5c48ae944168c5c5c	refs/heads/fix/canary-9e5fba8-20261219
ade3cffa8e4e191ea25b736b383d4dd1fb8b04c9	refs/heads/fix/canary-ade3cff-bridge-20261218
b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0	refs/heads/fix/canary-b4ce142-20261218
4ec3e6c6664f16a31b03c3b2249497ad9ffeaed8	refs/heads/fix/canary-f4a77cb-bridge-20261218
4523e6a40096e1b47cb1f3cd55a1f04aed721848	refs/heads/fix/canary-merge-4c29f40-20261217
75bb9f54cf3ceae1643054a1db480150e3a1400d	refs/heads/fix/canary-pool-20261218-1600
eba7d64ec776f9c16eff25f841e46e0a33a46613	refs/heads/fix/capability-binding-live-20261216
78710bc7c0694c3f1d5e0fc858f8f2d2066315e2	refs/heads/fix/capability-branch-delete-20261216
7336e3cf62cf82fd7ff6cccf0328008f5ca268f4	refs/heads/fix/capability-grant-self-20261218
bcd94f7b6f995f46cdc82442e83217c864c85f38	refs/heads/fix/capability-refallow-blocker-20261216
59e624f3157e027648e32f7e7a1c13e150c4331e	refs/heads/fix/capability-repo-binding-20261216
04af980c5ac5f70799780be040465f7ac3bf6f45	refs/heads/fix/capmint-placement-v2-20261217
5aa2352b6e6bf48eb5d91f8e720e3fbcacebbc5c	refs/heads/fix/channel-health-failover-20261219
2bfbd2dc46fadb6434e71825d36546c734f25c21	refs/heads/fix/check-user-feedback-clean-20261215
fc614cc1fd63a2f32f95b54ec9782038f8ca3061	refs/heads/fix/check-user-feedback-clean-20261216
a632f121959ba9c70c9af7b60c49fd173fa57d2f	refs/heads/fix/check-user-feedback-os2-20261218
70a7cc908169cc68703aac08c7d8d0dba9a25a2a	refs/heads/fix/check-user-feedback-oserror-20261216
c0e3fa65fc8888b364dd02971ff2955c47f4c5ac	refs/heads/fix/checkout-tmp-gate-v3-20261217
1905e55ea86da257c8152d59dc0ecbb5ee945305	refs/heads/fix/cnb-build-p0-20261217
149ed6d2e4631b73b3775fc3a0385f4bf7c64e25	refs/heads/fix/container-memory-impl-20261216
08ec17fe279042a0546b5997f203107917ac9c56	refs/heads/fix/container-memory-impl-v2-20261216
d92ede169a69033501c5eed1471aa666e6904a9a	refs/heads/fix/cooldown-reprobe-deadlock-20261218
ed46bc702b873b5fbc4b252030f6afe869f6666d	refs/heads/fix/cred-beta-push-retest-20261216
7f20da88e3a464d7844797afa1e0182325c73a38	refs/heads/fix/cred-beta-push-retest-20261217
5fe7d40283127a87383700614a97106622b331b2	refs/heads/fix/cred-beta-push-retest-20261218
a24d8279e9212119efff428c23e1c48ef28d6c60	refs/heads/fix/cred-beta-push-retest-probe-20261218
1ef71721f297924d5619c49e8badec015396e0fc	refs/heads/fix/cred-beta-push-retest2-20261216
914ef10e9f4428a4a58e238e7dfede62b81c8ad2	refs/heads/fix/cred-beta-push-scope-20261216
02618568cddf3a5ef2684ed2ab63b9161b4d11dc	refs/heads/fix/cred-broker-healthz-20261218
a04f61b8bf9287f6b23c8b550b7666cf6b2ffc18	refs/heads/fix/cred-broker-secret-import-20261214
25b5c86e11ce7759d3c78702c059607da69ca443	refs/heads/fix/cred-canary-v11-20261215
97e5bfbb384d6fb12f312bb3620b644176f0929e	refs/heads/fix/cred-delete-grant-20261217
e8057ccfc86f8e818b1ed4aabfb89585d4745099	refs/heads/fix/cred-delete-stale-comments-20261218
4cacd036f5a313284805ab920ee7ff048cf91ace	refs/heads/fix/cred-delete-stale-comments-rebase-20261218
f325944ab46127dab46dea78f3393f406f432443	refs/heads/fix/cred-delete-stale-comments-rebase3-20261218
08dcb45ca2ff4795b429206754f417ab6a86de27	refs/heads/fix/cred-delete-stale-rebase-20261218
c5e4b36d84236733e410045a6ec83fe80005044c	refs/heads/fix/cred-delete-stale-rebase2-20261218
03ce4406ac9e2c8c1fb2bb9b2da0fe6af501b975	refs/heads/fix/cred-delete-stale-rebase4-20261218
0cd704050381fe6fe0053eecf6d52e72d78dd869	refs/heads/fix/cred-deploy-retest-20261217
bb78d9a78ec9c584add3a79127673635ccfa1544	refs/heads/fix/cred-derive-live-debug-20261215
7146803109f190ec4fe0dbe6b48090e172815b64	refs/heads/fix/cred-events-unified-db-v2-20261216
d0f032158c15bbd77d0ae9bdceec2e5a6fa88b08	refs/heads/fix/cred-install-rewrite-20261218
63ce06c1d0ad9c8840d0f237233ed4bbaea205a5	refs/heads/fix/cred-install-rewrite-20261218-rebased-beta
6141fcfe9ceecf8d6e52dd627101a47bc05319e2	refs/heads/fix/cred-install-rewrite-rebase2-20261218
e7b2bf107a1dbd7434e4959767340f22d75aa036	refs/heads/fix/cred-lease-exact-repo-v2-20261216
1456ee5b3cfd696a3d3df2fb4be95f46f17553e2	refs/heads/fix/cred-lease-exact-repo-v4-20261216
2a23300dd26bba4008754015402208c0f6005c3e	refs/heads/fix/cred-lease-renew-retry-after-20261216
5293b68622136219b7bcf7eea564d4a31507b7cc	refs/heads/fix/cred-lease-renew-too-soon-20261215
887013088eab30692696fce09401395ddd3329e8	refs/heads/fix/cred-multirepo-v2-20261217
e69675f6584938627fb86b49dfea71762c1311fd	refs/heads/fix/cred-relay-rebase-beta-20261218
43c2fb9475209616609cecb405045257431693ea	refs/heads/fix/cred-renew-heartbeat-20261216
6fe230f97bf88ab2dc91b1fd1f1ddb48134e3bd0	refs/heads/fix/cred-renew-retry-after-20261218
4dd6028e19c161d4b88de4cf08d57e41e93d68f4	refs/heads/fix/cred-resign-refresh-e2e-20261218
15f4dfd624d9030e9b70596f23e92d337efef630	refs/heads/fix/cred-secrets-unified-db-20261219
a34bb763b04a15621289f710fbf285b3da21e262	refs/heads/fix/cross-executor-interaction-20261216
1ac3dd120602e8ba19e02c4f0dda1ab3b1a100d9	refs/heads/fix/cross-executor-mailbox-20261216
7d61e07ced048dd3ebbf5c9fe23ae5a1ecf3741b	refs/heads/fix/dash-calibrated-logspam-20261218
43d800bdd56d465dd879b47f4fc6463a3e5a47df	refs/heads/fix/dash-colab-overview-20261218
abf85bfbd23bc8bc293e1b3d5f3b2ffc52a8d206	refs/heads/fix/dash-data-envelope-20261216
7429fd45d7f41884bc82a3ca1f129284ac294ed1	refs/heads/fix/dash-envelope-missing-pool-20261218
791400b194014ea3003ee20607441244912bd20b	refs/heads/fix/dash-envelope-missing-pool2-20261218
e87ab90b559ae268e86343113bb71f8b77e1288e	refs/heads/fix/dash-envelope-pool2-rebase-20261218
4da7f24d5168c5ba9d7414aac68702634868056c	refs/heads/fix/dash-execqueue-readonly-20261217
7ff4ff206e556aa738ff0207e3754632f0740321	refs/heads/fix/dash-execqueue-readonly-20261218
6e308e806a48e4f61db80fae0e3956fca966fe31	refs/heads/fix/dash-firstbuild-backtest-20261216
7d1b01517571dd23312ecd25c43c693a28c308ee	refs/heads/fix/dash-kaggle-missing-20261216
1c78c0e13666718244e5f3e8da1b593ec81acf88	refs/heads/fix/dash-overview-backtest-harness-20261216
094f6461c632f807bdaf3f7b7530860981edff1b	refs/heads/fix/dash-overview-colab-backtest-20261218
aaa79b7976191bf6c419fbbe14488cbf6d1f1373	refs/heads/fix/dash-provider-envelope-pool-20261218
26eea485ee94bf939442b3935897a902982f69db	refs/heads/fix/dash-provider-missing-pool-20261218
ef211d023382b116a7064c31b732ad97f9fe8d9e	refs/heads/fix/dash-provider-status-envelope-20261218
8062b0cee76c6e90ab85a036188d0a1292cfc0de	refs/heads/fix/dash-provider-status-envelope-pool-20261218
0485a873bc9c6bd1fd3fc107f352ce8927bf4d95	refs/heads/fix/dash-sched-admission-20261218
f58e57f52e3c1fdc4bab1eb60d1fe6968573ef13	refs/heads/fix/dash-sched-admission-adapters-20261218
0a9edacb189fc429be17602a4528730015f47a74	refs/heads/fix/dash-sched-admission-ledger-20261218
9b02b369080e17715cd220167c2439a721b24573	refs/heads/fix/dash-session-count-20261216
2de57dcbe929917ee5c83a6e7b5b99ff2612ed70	refs/heads/fix/dash-session-count-recheck-20261218
a0e88e84207da834e4f9445fe7bc2fb834aa41aa	refs/heads/fix/dash-session-count-reconcile-20261216
395c0c5a802046d4884fa17c7a8b8aa343348fdc	refs/heads/fix/dash-session-count-v2-20261216
6f61e0b095ae0bdbfcd9f73f9e112c1856e6fd4d	refs/heads/fix/dash-session-v3-20261217
aa40dc696b4bc41d4a363c0e2ec4716ad71ffdf0	refs/heads/fix/dash-unified-db-collect-20261218
e2f5b8b23f9cd69a62795767c17a8390a2528c55	refs/heads/fix/dash-unified-db-readsource-20261218
a25dd64d3f46b295d153615cb7b170df9a4c2bb0	refs/heads/fix/dash-unified-db-sources-20261218
b0a706672db7203f3da344106eb3a7f3e6bce196	refs/heads/fix/dash-v3-pool-20261218
4ef05e4fe9a2dd79b046af6db8b31c5e0b9989e7	refs/heads/fix/dash-windows-command-20261216
2547eb6003f4374d3237c8366c4033016ce673ae	refs/heads/fix/deploy-acpbin-sync-20261217
ae5ef7b49e48da5edb6867e18938bda8e8b22b45	refs/heads/fix/deploy-canary-gate-20261218b
32de7b4e0619267e1e62e7bd7f44e07c8f0eccf9	refs/heads/fix/deploy-canary-gate-v2-20261218
182a10aa9271698ccff6220ee69dea3f7378e651	refs/heads/fix/deploy-manifest-atomic-20261218
e6af281671d3167a6c65c20dca1f54a0178ff50c	refs/heads/fix/deploy-manifest-unknown-20261218
04be93433b2736703f77b2c0b22f14a1aff48c1a	refs/heads/fix/disk-memory-governance-20261216
a4ce54796637f6ae8da782b64b5652447890f7b6	refs/heads/fix/disk-memory-governance-20261218
78eecc2097e0d8efe3570307a35f484a29803660	refs/heads/fix/disk-memory-governance-v2-20261216
228772b51dfd9d992f956a7329b47daad0569854	refs/heads/fix/dispatch-capability-repo-binding-20261218
1ce8d176a6cb9224f49d901696a8f84ad7d8ff20	refs/heads/fix/dispatch-decision-log-20261218
9c483cea298699b08e23ae16e05119251aa37b53	refs/heads/fix/dispatch-efficiency-gpt62sol-20261216
578a57213eac4b284f4674c03380330e5fcf1e37	refs/heads/fix/dispatch-observability-20261218
6a425469d991a51b031a757e499f9e139cb0af2b	refs/heads/fix/dispatch-observability-e-20261218
227ee6a52cb44d637adffe1e43e02f7cc45e36fc	refs/heads/fix/double-heartbeat-20261216
f05e7d36d110f35d01223a22d3f70b6bb1e6f63d	refs/heads/fix/double-heartbeat-v2-20261216
984a87cdc9a8a4129daa852ac629c19a04a04353	refs/heads/fix/double-heartbeat-v4-20261216
99d3877fe61b2cbb6aef0e853f021a821b2669f9	refs/heads/fix/double-heartbeat-v5-20261216
c6152b97365e7873eebf1db2183b426075970ccc	refs/heads/fix/empty-workspace-regress-20261218
a0376d27ee3f973512f3eae9db74f182ea1e24fd	refs/heads/fix/emptyws-writecheck-20261218
058ef4b6eb10a7e08aa6d92beaa9e80c91a92a0e	refs/heads/fix/epoch-fencing-align-beta-20261217
737144862b10f672b5bcb004f6eb5769aa4c7e87	refs/heads/fix/executor-docs-visibility-20261216
1353794fc7933b917f748bc4d3bcb988ea1e74e2	refs/heads/fix/executor-tier-overflow-20261218
274f4cff6847b12e5d5a35be44b60897f733bbf1	refs/heads/fix/fence-reject-race-20261216
9e878cfb11629b2f56cd684e608790df08f8d16c	refs/heads/fix/integrate-bridge-batch-b-20261218
875c9f155a78ad147d50368a5400ac12525bef01	refs/heads/fix/integrate-bridge-batch-e-20261218
ec21c428a5088230af2ff3f3b1fe889d863d101d	refs/heads/fix/integrate-canary-gate-20261217
3accdd6974e7c89886ba085742fa0d8ceeb4ffb7	refs/heads/fix/integrate-infra1-20261217
8d6a560ec437db5c64a6b041b33876691cac4ab0	refs/heads/fix/integrate-infra2-20261217
ddb06e3ec375c45d65da409936bf8a8185e3ddb2	refs/heads/fix/keeper-inbox-wake-integration-v2-20261216
607a1874c91abcad191bbd81f2de29acce977c09	refs/heads/fix/keeper-inbox-wake-v3-20261216
6f294f811d5bc4093183c9df6659a35ab9d72e5b	refs/heads/fix/keeper-integration-mapping-20261216
2bdbe46742b6943505876688a219358b0a8ff9f7	refs/heads/fix/keeper-snapshot-integration-20261216
398c935af7855bb8ff6ab6c0bdf91f720535ae9d	refs/heads/fix/lane-backtest-lease-impl-20261216
ef9253434603134c2443a961b78f2548b9d917e0	refs/heads/fix/lane-hibernate-wake-20261216
c34df563591d6faf6f678277a88d9227347d8fa5	refs/heads/fix/lane-hibernate-wake-v2-20261216
6be4569ed71a11c3bdc9510b5900fbd8ee838e02	refs/heads/fix/lane-hibernate-wake-v3-20261216
9865c971e54179f0c4ced4a1eaa3a3a3ad59bcf6	refs/heads/fix/lane-hibernate-wake-v4-20261216
4c367cadc84ce7a99c0173e1a4f0a8bc0a219c10	refs/heads/fix/lane-notify-done-gate-20261216
b67230846d9b253b09aa5c9cdb717b2e73bd86a6	refs/heads/fix/lane-notify-migrated-lease-20261216
20ebd0621eaebb92210dc078fa3d477afa615a95	refs/heads/fix/lane-notify-migration-verify-20261216
149e8b4df1a2f8df110e7739afb9131150a655a7	refs/heads/fix/lane-notify-migration-verify-v2-20261216
f8827e37f7d76b439a369a17678111edcdb31703	refs/heads/fix/lane-notify-socket-restore-v2-20261216
c67b2d2c4b9c63d39810e381b71981e79b0e1901	refs/heads/fix/lane-queue-db-missing-20261218
8062c1b0d93c7036940929ae2d9117e3504a0ccd	refs/heads/fix/lane-queue-depends-on-20261216
2cd9bbdc05a8e4fc295d535d5fc47493504a0d6e	refs/heads/fix/lane-queue-depends-on-v2-20261216
0ad122bf01cf69136a4ab9bfec207a368d974985	refs/heads/fix/lane-queue-pause-rollback-20261216
d314e62885896bbecc5107c2e1757166994ad467	refs/heads/fix/lane-queue-verify-20261219
ced2d68fa53491a9a37a887c9f7103f45c7182ed	refs/heads/fix/laneq-batch-tick-20261216
64f560486675a800e15de0a2b2e06956b669d445	refs/heads/fix/lanequeue-backfill-backtest-20261216
17d785274fafc8675477e73a5e96f8630e8d09d7	refs/heads/fix/lanequeue-depends-gate-v3-20261216
34569fbaf0972fbaa9f22f685f977f0f723aa710	refs/heads/fix/lanequeue-mvp-backtest-20261216
ab04546a05c2ac5695ff47e4cc744956617e907b	refs/heads/fix/lease-warm-pool-20261216
1d2830fe8d0d5d9df5e75785cdfcdba93f59c11a	refs/heads/fix/lease-warm-pool-v2-20261216
085f96c46a46ef8c8f39859e9aeebbe2994252c5	refs/heads/fix/live-shape-gate-template-20261218
ed0c26c2f8da44faf65852eb5d3eee6c79cc3acd	refs/heads/fix/mcp-get-session-info-20261216
bc76a00b5125e70d2dc6ce69970f73011c6f2c37	refs/heads/fix/mcp-relay-conn-limit-20261216
5756a4cc178031959f9c6c53d6608f3ee564f298	refs/heads/fix/mcp-relay-conn-limit-20261217
c7bf465b67ce63558dd111c8ba8b374679865bbb	refs/heads/fix/mcp-relay-conn-limit-20261218
727b36717e40150c7a13049c98cee53d22ab691e	refs/heads/fix/mcp-relay-conn-threadcount-20261216
7c9ea66ed21f3d983b06ade71128a1f735cc6dfa	refs/heads/fix/mcp-relay-first-frame-filter-20261216
97d54b820f722b6e6df01383926596d3f5d7175a	refs/heads/fix/mcp-relay-notify-override-v2-20261216
5c3ba9997b01c91523d988d642be38a81717c42c	refs/heads/fix/mcp-relay-override-persist-20261216
561f174911ea25fb9e2178680d6a86e9d7385972	refs/heads/fix/mcp-tunnel-failopen-20261215
454cbc0b197047b48121c58a116455ac121d726c	refs/heads/fix/mcp-tunnel-failopen-v2-20261216
d9262fecdaa3d9a8a7a705761b021e738abc0bd4	refs/heads/fix/merge-bridge-batch-a-20261218
b726996451434e8a772c2defd4bcbaa8b1db556e	refs/heads/fix/merge-bridge-batch-ab-20261218
2ae95e62412cdad01719472f4aff4d82edf8135d	refs/heads/fix/merge-bridge-batch-ac-20261218
5960c7b6e2929d3e37fbed931cdcfb7cf34532c6	refs/heads/fix/merge-bridge-batch-af-20261218
5decf0ccbc7b4863cb30096991280e171be71f92	refs/heads/fix/merge-bridge-batch-ah-20261218
3e8719767f8272d539b041a4833aba5bfd3d2161	refs/heads/fix/merge-bridge-batch-ai-20261218
b9a5a8d88174b85485e80ffb2959cf1d2df5c82a	refs/heads/fix/merge-bridge-batch-aj-20261219
b09767e2309cac6c74210869fffbfe82ae2aa28d	refs/heads/fix/merge-bridge-batch-d-20261218
c46b0ce75927663b4f2e11351170de2f578a732d	refs/heads/fix/merge-bridge-batch-n-20261218
385d5b56af65169f3060c2e27af9aa2690d6ba0e	refs/heads/fix/merge-bridge-batch-p-20261218
cbac788ec08af701b09f2839c0c9c724d8c7838f	refs/heads/fix/merge-bridge-batch-w-20261218
0f5db66b2f9e8777e78c1ea6090cc99b0f2a369a	refs/heads/fix/merge-bridge-batch-x-20261218
26eea485ee94bf939442b3935897a902982f69db	refs/heads/fix/merge-bridge-batch-y-20261218
df6c159799c3d261aefef67b0d0896fbda80abb5	refs/heads/fix/merge-bridge-batch-z-20261218
b08e75954056f0d5abab6d0f83a8d301ac17295e	refs/heads/fix/merge-bridge-batch53-20261217
152abbdcbac483243fd090b09519aa2cc9b9206a	refs/heads/fix/merge-bridge-batch54-20261217
4552df3fa6ccd82ebfff5da3242a880ed21c102a	refs/heads/fix/merge-delete-branch-20261216
0cebd9f7ec8b03592dc55b8d9548adfb573c2fd8	refs/heads/fix/merge-delete-branch-20261218
b3415ea64df5fc0c91c255ac4c8b8a9e76a7b370	refs/heads/fix/merge-delete-branch-root-20261218
695ce5e2a5642a5d8f35a6301ce96937ecb083f2	refs/heads/fix/merge-diskmem-20261218
f20504194f6e6895d5955725bf9b36d44ba123f9	refs/heads/fix/migrate-cred-coords-20261217
057e95f22c98ac00a391007be549b0d1c096fcf0	refs/heads/fix/migration-cooldown-attempts0-20261216
cdb6e6a74377b6596d8e903f68896ccdf1c2dad6	refs/heads/fix/migration-exhausted-cooldown-20261216
b7b7aae59b4690b533a44ee411126a180470780c	refs/heads/fix/migration-worktree-preserve-20261218
faf48f5eab15dfba517d26efcf10fd9574d11d06	refs/heads/fix/migration-worktree-preserve-v3-20261216
76c682cb5682fd335fa86f502fdd26b4b61ed13b	refs/heads/fix/model-429-retry-backoff-20261218
b9fa5a63fc19325d9048eb3a7e6bef831b9a1c6a	refs/heads/fix/observability-acp-stderr-20261218
3d4b88626cf8723319661c347fd7edd2eaf8b6df	refs/heads/fix/p0-integrate-quarantine-zombie-20261219
9db12e98a097252cad5341d65dfa6a230e709d09	refs/heads/fix/path-selfcheck-g-20261218
be7e962b2124826ff0a0a92ab8b765e2e063277e	refs/heads/fix/path-selfcheck-probe-20261218
097721185c7b69c71e868d00e7e36522261c1dc8	refs/heads/fix/path-selfcheck-probe-v2-20261218
c93ab6b9c511d987e4531dad44cdf590ecc75da2	refs/heads/fix/path-selfcheck-timer-20261218
7dd2d996581ceb86c249e295acccc5b73fdd75d6	refs/heads/fix/pi-110-migration-regression-20261216
6c18f47b38b2c228a89d4f0545d7198305d01f9d	refs/heads/fix/pi-acp-dist-sync-20261218
5afbbb516576834383d4bc60310e2cba7af7260f	refs/heads/fix/pi-acp-initialize-smoke-20261218
73029b6ebb54b74e70f0ed6aedb0bbff9ba39f96	refs/heads/fix/pi-provider-cred-ref-20261218
fd1ed5bf562a08d144c1d3f29531f076fda678b3	refs/heads/fix/pi110-migration-regression-20261218
d47babf1e5c73a56042f2ba1983018290633ce24	refs/heads/fix/pool-recovery-probe-20261215-1355
e76a7879afa450776f9d769b700aef77cb0e1db4	refs/heads/fix/quarantine-cooldown-autoclear-20261218
9488111f236acf1b5a6f274335e0018bf78a8896	refs/heads/fix/quarantine-instance-key-20261217
0e34d79b8d06fe5aff0a4c0ea8bb9d39edbacf58	refs/heads/fix/quarantine-integrate-pr-20261218
e2739dafed7a31b1d1054e3cb03d0e2a96b4efc2	refs/heads/fix/quarantine-pr-preflight-20261218
8b25d2fefe7b5aa9dc7019d82efc0a34d7b20c0a	refs/heads/fix/relay-backends-hotreload-20261216
03e48dad15973138990c62ad08bed4593d92aa79	refs/heads/fix/relay-closefin-retest-20261218
a5341f491dbfc02b140557a3ab000d373313b97c	refs/heads/fix/relay-entrypoint-perm-root-20261218
1849a41c79efbf044290d749ae122c7a3d438933	refs/heads/fix/relay-entrypoint-perm-test-20261218
5287380ac7f8b1e2c51e4110edbe1f84b3b7c993	refs/heads/fix/relay-entrypoint-perm-test-20261218-rebased-beta
f72d8028242be9c4fba613615f5e10f30e35fc98	refs/heads/fix/relay-entrypoint-root-test-20261218
2c6a68385f209baba56ea3373557c4bb8406b41e	refs/heads/fix/relay-hot-reload-backends-20261218
98d4cd3f3a530dd4ced9dee5b9c673cf6bf19513	refs/heads/fix/relay-hotload-backends-20261218
5f80401fdb4490ea86db07540eedaf7f23735dce	refs/heads/fix/relay-lease-register-reject-20261218
21669141ece9c3131101b9d3f1322264fb743435	refs/heads/fix/relay-lease-register-reject-verify-20261218
b9558a1d14c7713a738d5271eb692c1cc1430547	refs/heads/fix/relay-lease-rotate-drain-20261218
c30a7618322e842c57443fe23c30c532c3b71e7d	refs/heads/fix/relay-rebuild-user-20261216
78d730da4b9a8e43005ff56e8d314ed5d8e6be12	refs/heads/fix/relay-stream-drop-20261217
e3ddf6686396e3b0de1a480b07bba37cb3e95c1e	refs/heads/fix/relay-stream-drop-20261218b
b7bfd4b56be591b8ccb9742eb700080a26946a5e	refs/heads/fix/relay-stream-drop-root2-20261219
f8201aa417b3acd6d1bf19459652dbc2d18ca3db	refs/heads/fix/relay-streamdrop-hotreload-20261216
fd6ce34da53d333958094c35f98e3f5bc7551539	refs/heads/fix/relay-streamdrop-hotreload-backtest-20261216
e1aedd0397198d23cb7aec2b5215815c001ebe5b	refs/heads/fix/relay-streamdrop-rootcause-20261216
97ad6c843714751cb8969bfc05c5d58f8a441939	refs/heads/fix/retention-delete-to-main-20261219
19eb31c1d9d896474c403f1dd2719442520b1927	refs/heads/fix/session-backups-retention-20261217
5ccbf137514b8b5b10dd8b1977d571eec0bf7be1	refs/heads/fix/session-backups-retention-20261218
4cba135e633dfeaa5bf6aaf837673ad93374e835	refs/heads/fix/session-diff-snapshot-20261218
bc0cfa14382409a50f40d20e1c4917728ec65d0b	refs/heads/fix/session-suspend-noalt-20261218
a50439c6e4eac938b80a303e8223c63dd4d8a9e4	refs/heads/fix/settled-migration-gate-20261217
f3afadd0ab0355726d3f79f26aedcaae03e49400	refs/heads/fix/share-bundle-backend-20261216
cf4ea5ee70f3e219682a79c2c007769ccc5c915c	refs/heads/fix/share-bundle-endpoint-v2-20261216
fa0b197b045e34af73ec9eebbbdbfd25e0184707	refs/heads/fix/stale-cred-comments-20261218
87086c568b682552ac209014bff50f0093425396	refs/heads/fix/stale-investigate-cleanup-20261218
37a57b8bcaad52f163c03774b7b26cb9c5abcae4	refs/heads/fix/stale-investigate-comments-20261218
bf9845ca35aea9016d206a9f020245302864bb5f	refs/heads/fix/transcript-archive-disk-20261219
8acda9fbbb2670371f1efd7b6b41f2e3ca1706d7	refs/heads/fix/windows-exe-self-uninstall-20261216
44887b734738c59f5a530aeee1b84e6914140f0a	refs/heads/fix/windows-exe-self-uninstall-20261218
d1979e08029208478e91f640a72edb0aa25e9287	refs/heads/fix/windows-exe-self-uninstall-v2-20261216
08b24d091eec33ad816d78b76bcc67c3e9af16e6	refs/heads/fix/windows-exe-self-uninstall-v3-20261216
2a28dec134cf9ef7e87478bdfe94889005a2cead	refs/heads/fix/windows-exe-vet-20261217
5a6ffdf095d4fbe66e3627780e81dee2bd02ff37	refs/heads/fix/windows-release-command-20261216
d344372e21cbd7d717bb69ff624dacf97689a073	refs/heads/fix/wip-checkpoint-template-20261216
289d7be19433366620e0e8e60ec3e4919760cef3	refs/heads/fix/zombie-close-verify-20261218
4d86ff5a10fce5dc6e8d709ba33853fd9bca04d3	refs/heads/fix/zombie-session-audit-20261218
fb8ad61e3d6a07c72618bc2f22fd7e8a4295b916	refs/heads/fix/zombie-session-close-20261218
d56395c609053f6aeb8e4b0dca3d3a8e7a8cf5c9	refs/heads/fix/zombie-session-close-20261218b
4ff07443251779cd561ce89831d97f484fc9bb41	refs/heads/fix/zombie-session-close-rebase-20261218
4f7abbb687562f51dada19a7a642d6527e9d5188	refs/heads/investigate/bridge-beta-ready-9cb3104-20261215
969491bf1deedfe60aebd0e1aa1faeb3e2782906	refs/heads/investigate/bridge-beta-ready-dba1e135-20261215
402d1ff5dd9772caa69c62ac029926999005daad	refs/heads/investigate/bridge-control-image-49b66bb-20261215
1794a73717e5f5c4ccbf1e86c0eba6a3bc8feb80	refs/heads/investigate/bridge-deploy-ready-2f7a154-20261215
b90b46ba53e0fc5ee3ebece01b367b067e42881d	refs/heads/investigate/bridge-deploy-ready-49b66bb-20261215
a7d82ec42c69c0e2166d690b3a95de7141049fff	refs/heads/investigate/bridge-image-ready-49b66bb-20261215
9e5fba8638b73503afca37e5c48ae944168c5c5c	refs/heads/main
```

## 附录 B：计数与 refs 原文

```text
$ git ls-remote --heads origin | wc -l
299

$ git ls-remote --heads origin refs/heads/main refs/heads/beta
35d965a9c3f073bddbf36d887fa252b395a3c645	refs/heads/beta
9e5fba8638b73503afca37e5c48ae944168c5c5c	refs/heads/main

$ git ls-remote origin | awk '{print $2}' | sed -E 's#(refs/[^/]+/[^/]+).*#\1#' | sort | uniq -c
      1 HEAD
      1 refs/heads/beta
     16 refs/heads/feat
    275 refs/heads/fix
      6 refs/heads/investigate
      1 refs/heads/main
      1 refs/pull/10
      1 refs/pull/11
      1 refs/pull/12
      1 refs/pull/13
      1 refs/pull/14
      1 refs/pull/15
      1 refs/pull/16
      1 refs/pull/17
      1 refs/pull/18
      1 refs/pull/19
      1 refs/pull/20
      1 refs/pull/21
      1 refs/pull/22
      1 refs/pull/23
      1 refs/pull/24
      1 refs/pull/25
      1 refs/pull/26
      1 refs/pull/27
      1 refs/pull/28
      1 refs/pull/29
      1 refs/pull/30
      1 refs/pull/31
      1 refs/pull/32
      1 refs/pull/33
      1 refs/pull/34
      1 refs/pull/35
      1 refs/pull/36
      1 refs/pull/37
      1 refs/pull/38
      1 refs/pull/6
      1 refs/pull/7
      1 refs/pull/8
      1 refs/pull/9
      1 refs/tags/v0.1.26
      1 refs/tags/v0.1.26^{}
      1 refs/tags/v0.1.27
      1 refs/tags/v0.1.27^{}
      1 refs/tags/v0.1.28
      1 refs/tags/v0.1.28^{}

# 首次快照(17:13Z)为 298；最终快照(17:15Z)为 299；审计期间并发新增 fix/cred-secrets-unified-db-20261219
```
