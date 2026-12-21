# bridge 已合未删分支清理批5（2026-12-19）

- 任务分支：`fix/branch-cleanup-batch5-20261219`
- Marker：`BRANCH-CLEANUP-BATCH5-DONE`
- 性质：纯删支操作 + 报告。未修改代码模块，未推 `main`/`beta`。
- 上限：本批最多 60 支；实际删除 **27** 支。
- 证据明细：`reports/branch-cleanup-batch5-20261219.tsv`（27 行 + 表头）。

## 1. 结论摘要

| 项目 | 结果 |
| --- | --- |
| 开始前远端 bridge heads | **135** |
| 本地对象可证为 live `beta` 祖先 | **30**（含 `main`、`beta`） |
| 保护名单排除 | **3**（`main`、`beta`、在飞 lane 支 `fix/merge-bridge-batch-bj-20261219`） |
| 本批删除 | **27** |
| 删除后远端 heads | **108**（135 - 27） |
| 删后复核仍存在 | **0 / 27** |
| 剩余已合未删 | **3**（`main`、`beta` 永久保护；`fix/merge-bridge-batch-bj-20261219` 在飞保护） |
| 未证保留 | **105**（103 非祖先 + 2 UNKNOWN） |
| 403 | **0** |

## 2. Gate0

- `hostname` = `7e654dc8aafc`（12 位 hex，**不是** `hcss-ecs-47d5`）；`/work` 存在。
- 12 位 hex 不作为沙箱单独证据，已正面核对：
  - `/work/bridge` 为 git 工作树（`git rev-parse --is-inside-work-tree` → `true`），`origin` 经 insteadOf rewrite 指向 broker `code.stickland.top`。
  - `credential.helper` = `!cred-git-helper`，`git ls-remote --heads origin` 实际成功（rc=0），证明 capability/broker 通路在位；未读取任何真实密钥值。
- 磁盘：`/` 可用约 **106G**（> 20G 下限）。
- 会话专属目录：`/tmp/lane-branch-cleanup-batch5-5c3329-r2`。
- 隔离工作目录：`/work/bridge-branch-cleanup-batch5-5c33299a`（唯一后缀 `5c33299a`，独立 worktree，未在共享 checkout 上改文件）。
- 会话迁移说明：本 lane 中途发生一次网关错误/会话迁移（控制面快照时间 `2026-12-19T04:01:46Z`）。迁移前的 `/tmp` 证据目录与 worktree 丢失；删支结果以远端实际状态为准重新复核。迁移前主机名为 `60be56a0ce40`，迁移后为 `7e654dc8aafc`，两次均按上述方式正面核过 `/work/bridge`。

## 3. 方法（本地已有对象，无懒取回）

1. `git ls-remote --heads origin` 取全部 135 个 head 的 name+tip。
2. 对每个 tip 执行 `git cat-file -e <tip>^{commit}`，只在**本地已有对象**上执行 `git merge-base --is-ancestor <tip> <live-beta-tip>`；缺失对象直接标 UNKNOWN，不 fetch。
3. 祖先基准为 ls-remote 的实时 `beta` tip `a0b3d4c0e29ee9743375ac705f71052037fa6f1f`（该对象在本地完整克隆 `/work/merge-bl-1118` 中存在，已核）。`main` tip `9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06` 是 live beta 的祖先，故 beta 门同时覆盖 main。
4. 未使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对，未 fetch 任何对象。
5. 保护名单：branchcleanup keep patterns（`main`/`master`/`beta`/`backup*`/`live*` 等）+ 本任务追加 `crawl*` + 在飞 lane 支。`fix/merge-bridge-batch-bj-20261219` 被保护：`/work/bridge-merge-bj1103` 当时正 checkout 该支（`## fix/merge-bridge-batch-bj-20261219...origin/beta [behind 7]`），且 `/tmp/lane-merge-bridge-batch-bj-20261219` 近期有活动。
6. 删除前对 27 个候选逐支复核：live tip 未变、对象在本地、仍为 live beta 祖先（27/27 通过）。
7. `git push origin --delete <branch>` 逐支删除并记录 rc/输出；删后再次 `ls-remote` 复核消失。403 不重试；本次 0 个 403。

## 4. 删除清单（27）

全部为 `beta@a0b3d4c` 祖先，删除后 ls-remote 已确认消失：

```text
feat/unified-db-gpt62sol-20261216
fix/branch-audit-incremental2-20261219
fix/branch-cleanup-verify-20261219
fix/bridge-beta-main-reconcile-20261219
fix/bridge-beta-promote-refresh-20261219
fix/canary-3300bdc2-20261219
fix/canary-7d80b3e-20261219
fix/canary-9351369-20261219
fix/canary-9e5fba8-20261219
fix/capability-refallow-blocker-20261216
fix/channel-health-beta-integrate-20261219
fix/channel-health-failover-20261219
fix/cred-secrets-beta-integrate-20261219
fix/dash-calibrated-recheck-20261219
fix/dash-unified-beta-integrate-20261219
fix/deploy-spawn-loss-20261219
fix/executor-checkout-missing-verify-20261219
fix/laneq-integrate-20261219
fix/merge-bridge-batch-aj-20261219
fix/merge-bridge-batch-al-20261219
fix/merge-bridge-batch-ar-20261219
fix/merge-bridge-batch-au-20261219
fix/merge-bridge-batch-bb-20261219
fix/newapi-checkout-origin-20261219
fix/relay-stream-drop-root2-20261219
fix/session-backups-retention-20261218
fix/transcript-archive-rebase2-20261219
```

删除执行记录：

- 首轮 27 次：**24 次 rc=0**（`[deleted]`）。
- 3 次 rc=1，均为 broker/上游瞬时 5xx，不是 403：
  - `feat/unified-db-gpt62sol-20261216`：`HTTP 520 ... send-pack: unexpected disconnect ... Everything up-to-date`
  - `fix/branch-cleanup-verify-20261219`：`HTTP 502 ... send-pack: unexpected disconnect ... Everything up-to-date`
  - `fix/merge-bridge-batch-au-20261219`：`HTTP 502 ... send-pack: unexpected disconnect ... Everything up-to-date`
- 复核 3 支 tip 未变后**各重试一次**：3/3 rc=0（`[deleted]`）。未对 403 做任何重试。

## 5. 剩余与未证

- 剩余 heads：**108**。
- 已合未删：**3**
  - `main` `9351369...`（永久保护）
  - `beta` `a0b3d4c...`（永久保护）
  - `fix/merge-bridge-batch-bj-20261219` `d117610...`（在飞 lane checkout 保护，下一批复核后再删）
- 未证保留：**105**
  - `NOTMERGED` **103**：本地有对象，但不是 live beta 祖先（未合入或 squash/rebase 合入，不能证明）。
  - `UNKNOWN` **2**：`fix/branch-cleanup-batch4-20261219`、`fix/merge-bridge-batch-bk-20261219`（tip 不在本地对象库；不懒取回，故不删）。

## 6. 新问题

1. **删支 push 出现瞬时 5xx（520/502）**：3/27 首轮失败，错误原文见上；tip 未变时重试一次全部成功。影响：删支偶发失败但无策略拒绝；建议 5xx 最多重试一次，403 永不重试。
2. **会话迁移丢证据目录**：网关错误导致旧租约中断，`/tmp/lane-branch-cleanup-batch5-5c3329` 与 worktree 丢失，只能从远端状态重建复核；本次重建后 `ls-remote` 计数与迁移前最终复核一致（108），27 支逐支确认消失。
3. **2 支 UNKNOWN 长期无法离线证明**：`fix/branch-cleanup-batch4-20261219`、`fix/merge-bridge-batch-bk-20261219`。建议后续由持有完整对象库的 lane 或实时祖先门处理，不在本批强行删除。

## 7. 冒烟

纯报告 + 删支操作，未修改代码模块，无启动/接口冒烟。按任务定义，冒烟 = 删后 `ls-remote` 复核原文：

```text
$ date -u
2026-12-19T04:09:18Z
$ cd /work/bridge && git ls-remote --heads origin | wc -l
108
$ # 27 个已删分支逐个匹配 refs/heads/<name>$
checked=27 still_present=0
$ git ls-remote --heads origin | grep -E 'refs/heads/(main|beta|fix/merge-bridge-batch-bj-20261219)$'
a0b3d4c0e29ee9743375ac705f71052037fa6f1f	refs/heads/beta
d1176101b2cae6f3d7b6e690512bb4a188bae46d	refs/heads/fix/merge-bridge-batch-bj-20261219
9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06	refs/heads/main
```

`ls-remote` rc=0；复核计数 108；已删 27 支全部消失；保护支 `main`/`beta`/在飞 `bj` 均在。

## 8. 远端自核

报告提交前 `refs/heads/fix/branch-cleanup-batch5-20261219` 不存在；推送后的实际 head 记录在 `lane_notify done`（marker `BRANCH-CLEANUP-BATCH5-DONE`）摘要中。本报告不自称完成，只表示已结算待合。
