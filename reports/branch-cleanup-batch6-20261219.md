# bridge 已合未删分支清理批6（2026-12-19）

- 任务分支：`fix/branch-cleanup-batch6-20261219`
- Marker：`BRANCH-CLEANUP-BATCH6-DONE`（在 checkpoint 分支已推且 `ls-remote` 自核后写入）
- 性质：纯核验/报告。未修改代码模块，未推 `main`/`beta`，未删除任何远端分支。
- 上限：本批最多 60 支；实际删除 **0** 支。
- 证据明细：`reports/branch-cleanup-batch6-20261219.tsv`（110 行 + 表头，逐支 class/tip/祖先/独有提交数）。

## 1. 结论摘要

| 项目 | 结果 |
| --- | --- |
| 删支阶段开始前远端 heads | **110**（fix 95、feat 7、investigate 6、main 1、beta 1） |
| 本地对象可证为 `beta@348f7e5`/`main@9351369` 祖先 | **2**（`main`、`beta`，均为永久保护） |
| 可删候选（祖先且不受保护） | **0** |
| 本批删除 | **0** |
| 删支阶段结束后远端 heads | **110**（未删支，计数不变；期间 `main` 头变化见 §6） |
| 删后复核仍存在 | **0 / 0**（无候选可复核） |
| 剩余已合未删（除 main/beta） | **0** |
| 独有/未证保留 | **105**（全部相对 beta 有 >=1 个独有提交） |
| 已知在飞快照内保护 | **3**（`fix/merge-bridge-batch-bm-20261219`、`fix/dash-collect-owner-lock-20261219`、`fix/spawn-cancelled-recurrence-20261219`） |
| 403 | **0**（未发起任何删支 push） |
| 本报告支上远端后 heads | **111**（110 + 本支） |

结论：当前 110 个远端 branch heads 中，除永久保护的 `main`/`beta` 外，没有任何一支的 tip 是 `beta@348f7e5` 或 `main@9351369` 的祖先。按“只删已证祖先、独有不明不删”的口径，本批删除 0 支，不强行删除任何无法证明的分支。

## 2. Gate0

| 检查 | 结果 |
| --- | --- |
| hostname | `7dc80b524015`（12 位 hex，**不是** `hcss-ecs-47d5`；不单独作为沙箱证据） |
| /work/<repo> checkout | PASS：`/work/bridge` 是 git 工作树；本任务隔离 worktree `/work/bridge-cleanup6-20261219-044611-17902` |
| remote.origin.url | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker，非匿名直连 github） |
| url.*.insteadOf | `https://code.stickland.top/v1/cred/v1/git/git/github/` ← `https://github.com/`、`git@github.com:`；cnb 同形（凭据值未打印） |
| credential.helper | `!cred-git-helper`（broker capability；未读取/打印任何密钥） |
| 磁盘 | overlay 108G，Avail **104G** >= 20G |
| 会话专属临时目录 | `/tmp/cleanup6-20261219-044611-17902` |
| 隔离目录 | `/work/bridge-cleanup6-20261219-044611-17902`（唯一后缀） |

结论：Gate0 通过（`/work` 存在且为目标仓 checkout；主机名不是控制面 `hcss-ecs-47d5`；磁盘充足）。

## 3. 方法（本地已有对象，无懒取回）

1. `git ls-remote --heads origin` 取 110 个 head 的 name+tip；删支阶段结束前复跑仍为 110（仅 `main` 头变化，见 §6）。
2. 祖先判定只用**本地已有对象**：`/work/bridge-merge-bn-20261219T044205Z-6c64e3` 是非 shallow 本地克隆，`refs/remotes/origin/beta=348f7e5`、`refs/remotes/origin/main=9351369`，`git replace -l` 为空、无 grafts，且 110/110 个 tip 均存在。
3. 逐支执行 `git merge-base --is-ancestor <tip> refs/remotes/origin/beta` 与 `... origin/main`；退出码统计：**0 = 2 支**（main、beta），**1 = 108 支**，其他（对象缺失/错误）= 0。
4. 对非祖先逐支计 `git rev-list --count origin/beta..<tip>`，唯一提交数分布为 1..12（绝大多数 1-4），故均为“独有/不明”，不是可证已合。
5. 未 fetch 任何分支对象，未使用 `--no-filter`/`--unshallow`/`--find-object`，未做批量 blob 比对。
6. 保护名单：`main`/`beta` 永久；在飞 lane 支（含 merge-BN 源支与本支）；备份/live/供 PR 支按任务铁律保护。因候选为 0，未对任何保护支做删除尝试。

## 4. 删除清单（0）

无。没有同时满足“已证为 beta/main 祖先”且“不受保护”的分支，故本批未执行 `git push origin --delete`。

- 403 清单：**无**（0 次删支请求）。
- 删后 `ls-remote` 复核：`checked=0 still_present=0`。

## 5. 保留清单

### 5.1 保护（永久/在飞）

- `main` @ `9351369`（快照期间已前进到 `ea5115e`，见 §6）
- `beta` @ `348f7e5`
- `fix/merge-bridge-batch-bm-20261219`（merge-BN 源支，`/work/bridge-merge-bm-20261219-d23591fc` checkout）
- `fix/dash-collect-owner-lock-20261219`（`/work/bridge-dash-collect-owner-lock-20261219-20c045d3` checkout）
- `fix/spawn-cancelled-recurrence-20261219`（`/work/bridge-fix-spawn-cancelled-20261219-041701-6a23` checkout）
- `fix/branch-cleanup-batch6-20261219`（本支）

说明：merge-BN 其余源支的 ref 已不在当前远端快照中（其 tip 已在 beta 历史中或已被其他 lane 清理）；本 lane 未删除任何一支。

### 5.2 独有/未证保留（105）

全部 `a_beta=no`、`a_main=no`，各自相对 `beta@348f7e5` 有至少 1 个独有提交；不满足祖先证明，不删。完整 tip/独有提交数见 TSV。

```text
feat/deploy-chain-gpt62sol-20261216
feat/deploy-manifest-order-20261217
feat/deploy-version-handshake-20261217
feat/infra-perf-gpt62sol-20261216
feat/lane-queue-live-20261217
feat/second-deploy-gpt62sol-20261216
feat/unicom-win-probe-20261217
fix/acp-sync-limit-20261217
fix/audit-true-verify-20261218
fix/backtest-check-gate-post-20261216
fix/backtest-env-separation-v2-20261216
fix/backtest-env-separation-v3-20261216
fix/branch-cleanup-batch5-20261219
fix/bridge-beta-promote-preflight-20261218
fix/bridge-beta-promote-preflight2-20261218
fix/bridge-beta-promote-rehearsal-20261218
fix/bridge-lane-queue-internal-20261216
fix/broker-entry-investigate-widen-v2-20261216
fix/broker-ref-policy-sync-20261216
fix/canary-merge-4c29f40-20261217
fix/canary-pool-20261218-1600
fix/capability-binding-live-20261216
fix/capmint-placement-v2-20261217
fix/check-user-feedback-clean-20261215
fix/checkout-tmp-gate-v3-20261217
fix/cooldown-reprobe-deadlock-20261218
fix/cred-beta-push-retest-20261216
fix/cred-beta-push-retest-probe-20261218
fix/cred-beta-push-retest2-20261216
fix/cred-broker-secret-import-20261214
fix/cred-canary-v11-20261215
fix/cred-delete-stale-comments-20261218
fix/cred-delete-stale-comments-rebase-20261218
fix/cred-delete-stale-comments-rebase3-20261218
fix/cred-deploy-retest-20261217
fix/cred-derive-live-debug-20261215
fix/cred-install-rewrite-20261218-rebased-beta
fix/cred-lease-exact-repo-v2-20261216
fix/cred-multirepo-v2-20261217
fix/cred-relay-rebase-beta-20261218
fix/cred-resign-refresh-e2e-20261218
fix/dash-envelope-missing-pool-20261218
fix/dash-execqueue-readonly-20261217
fix/dash-firstbuild-backtest-20261216
fix/dash-overview-backtest-harness-20261216
fix/dash-provider-envelope-pool-20261218
fix/dash-session-count-20261216
fix/dash-session-count-recheck-20261218
fix/deploy-acpbin-sync-20261217
fix/deploy-manifest-fivepiece-20261219
fix/disk-memory-governance-20261216
fix/dispatch-capability-repo-binding-20261218
fix/double-heartbeat-20261216
fix/double-heartbeat-v2-20261216
fix/double-heartbeat-v4-20261216
fix/double-heartbeat-v5-20261216
fix/empty-workspace-regress-20261218
fix/emptyws-writecheck-20261218
fix/keeper-inbox-wake-integration-v2-20261216
fix/lane-hibernate-wake-20261216
fix/lane-hibernate-wake-v2-20261216
fix/lane-hibernate-wake-v3-20261216
fix/lane-hibernate-wake-v4-20261216
fix/lane-notify-done-gate-20261216
fix/lane-notify-migration-verify-20261216
fix/lane-notify-migration-verify-v2-20261216
fix/lane-queue-depends-on-20261216
fix/laneq-auto-settle-20261219
fix/laneq-dispatch-sink-20261219
fix/laneq-inflight-ledger-20261219
fix/lanequeue-mvp-backtest-20261216
fix/mcp-relay-conn-limit-20261217
fix/mcp-tunnel-failopen-20261215
fix/merge-bridge-batch-z-20261218
fix/merge-bridge-batch54-20261217
fix/migrate-cred-coords-20261217
fix/migration-exhausted-cooldown-20261216
fix/path-selfcheck-g-20261218
fix/pi-acp-dist-sync-20261218
fix/pool-recovery-probe-20261215-1355
fix/quarantine-pr-preflight-20261218
fix/relay-backends-hotreload-20261216
fix/relay-closefin-retest-20261218
fix/relay-detach-backend-stream-20261219
fix/relay-detach-semantic-20261219
fix/relay-entrypoint-perm-test-20261218
fix/relay-entrypoint-perm-test-20261218-rebased-beta
fix/relay-lease-register-reject-verify-20261218
fix/relay-stream-drop-20261218b
fix/retention-delete-to-main-20261219
fix/session-backups-retention-20261217
fix/stale-investigate-comments-20261218
fix/transcript-archive-disk-20261219
fix/windows-exe-self-uninstall-20261216
fix/windows-exe-self-uninstall-v2-20261216
fix/windows-exe-vet-20261217
fix/zombie-close-verify-20261218
fix/zombie-session-audit-20261218
fix/zombie-session-close-20261218b
investigate/bridge-beta-ready-9cb3104-20261215
investigate/bridge-beta-ready-dba1e135-20261215
investigate/bridge-control-image-49b66bb-20261215
investigate/bridge-deploy-ready-2f7a154-20261215
investigate/bridge-deploy-ready-49b66bb-20261215
investigate/bridge-image-ready-49b66bb-20261215
```

## 6. 新问题

1. **`main` 头在任务期间前进**：`ls-remote` 由 `9351369` 变为 `ea5115e`（`beta` 保持 `348f7e5` 不变）。影响：本批仍按任务给定的 `main@9351369`/`beta@348f7e5` 口径核验；`9351369` 是 `348f7e5` 的祖先，故 beta 门覆盖旧 main。后续批次若要对新 main 取证，需重新固定基线并确认本地对象，勿直接假定。
2. **可证的“已合未删”已耗尽**：110 支中除 main/beta 外 108 支均非 beta 祖先（其中 3 支为已知在飞保护，105 支独有/不明）。影响：批6 为 0 删除；继续清理需要 squash/rebase 内容证据或 PR 合并状态，而本任务明确禁止批量 blob 比对与懒取回，故不臆断删除。
3. **批量报告中的在飞保护支已消失**：批5 报告保护 `fix/merge-bridge-batch-bj-20261219`，当前快照已无该 ref；其 tip `d117610` 是 `beta@348f7e5` 祖先（rc=0），说明已合入并很可能被其他 lane 清理。本 lane 未操作该支，提醒主会话保护名单需要随快照刷新。

## 7. 冒烟

本次为纯报告 + 0 删支，未修改任何代码模块，因此无启动/接口/构建冒烟理由；仍按要求真跑以下核验命令（输出原文，未脱敏项均非凭据）：

```text
$ hostname
7dc80b524015
$ df -h /work | tail -1
overlay         108G  4.1G  104G   4% /
$ git ls-remote --heads origin | wc -l
110
$ git ls-remote --heads origin refs/heads/beta refs/heads/main
348f7e557f2931a72166959622d8254ad35eb319	refs/heads/beta
ea5115e09b2ee8792a777b5d189e8d25200c766b	refs/heads/main
$ git -C /work/bridge-merge-bn-20261219T044205Z-6c64e3 rev-parse refs/remotes/origin/beta refs/remotes/origin/main
348f7e557f2931a72166959622d8254ad35eb319
9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06
$ # 110 tips: cat-file -e <tip>^{commit}
present=110 missing=0
$ # per tip: merge-base --is-ancestor <tip> refs/remotes/origin/beta
exit0=2 (main,beta)  exit1=108  other=0
$ git -C /work/bridge-merge-bn-20261219T044205Z-6c64e3 replace -l | wc -l
0
$ # delete phase
candidates=0 deleted=0 still_present=0 http_403=0
$ git ls-remote --heads origin refs/heads/fix/branch-cleanup-batch6-20261219
251a354a3a1ba2066250ba02e1d85091c1873375	refs/heads/fix/branch-cleanup-batch6-20261219
```

判定：**PASS**（Gate0 通过、祖先核验完整、0 候选、0 删除、0 403、分支自核存在）。无 FAIL/UNKNOWN 项。
