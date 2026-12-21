# bridge 已合未删分支清单增量核对（2026-12-19）

- 任务分支：`fix/branch-cleanup-verify-20261219`
- 基线：`main` @ `7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`（起始时远端无本任务分支，从 main 新建）
- Marker：`BRANCH-CLEANUP-VERIFY-DONE`
- 性质：纯报告/只读核对。**未删除任何分支**，未推 `main`/`beta`。
- 明细清单：`reports/branch-cleanup-verify-20261219.tsv`（314 行 + 表头，按 `确已合` / `不明保留` / `保护` 分级）。

## 1. 结论摘要

| 项目 | 结果 |
| --- | --- |
| 远端 bridge heads（最终 ls-remote） | **314**（fix 290、feat 16、investigate 6、main 1、beta 1） |
| 账本数（任务给定） | 已合未删 **193** |
| 本次本地可证已合 | **193**（184 fix + 9 feat），全部为 `beta@386e417` 祖先 |
| 计数对账 | **193 = 193，delta 0** |
| 不明保留 | **119**（106 fix + 7 feat + 6 investigate） |
| 保护 | **2**（`main`、`beta`） |

结论：账本 193 与本地对象可证明的“非 beta、已合入 beta”分支数**逐数吻合**，且没有发现“本地有对象但并非 beta 祖先”的分支。119 支因当前 tip 不在本地对象库，不能在不懒取回的前提下证明已合，按不明保留，不建议批量删。

## 2. Gate0

- `hostname` = `b962a90fc880`（12 位 hex，**不是** `hcss-ecs-47d5`）；`/work` 存在。
- 12 位 hex 不作为沙箱单独证据，已正面核对：
  - `/work/bridge` 为 git 工作树（`git rev-parse --is-inside-work-tree` → `true`）。
  - `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
  - insteadOf 原文存在并指向 broker：
    `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/`
    （另有 `git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` 同形 rewrite）。
  - `credential.helper` = `!cred-git-helper`，二进制 `/usr/local/bin/cred-git-helper` 存在。
- 磁盘：`/` 可用约 **106G**（> 20G 租约下限）。
- 会话专属目录：`/tmp/lane-branch-cleanup-0433`。
- 工作隔离：`/work/bridge-branch-cleanup-0433`（唯一后缀 worktree，未在共享 checkout 上改文件）。

## 3. 方法（本地对象/浅核，无 fetch 比对）

1. `git ls-remote --heads origin` 取全支 name+tip；开始时 313，报告定稿前复跑为 314（期间新增 `fix/laneq-deploy-owner-20261219`，无删除/改 tip）。
2. 对 314 个 tip 逐个 `git cat-file --batch-check`，分别在：
   - `/work/bridge`（浅克隆，只有 main 历史）；
   - `/work/bridge-ownerlock-0433/.git`（**完整克隆，只读对象库**；未修改、未 fetch、无 promisor/partial-clone 配置）。
3. 仅对本地已有 commit 对象执行 `git merge-base --is-ancestor <tip> 386e417df37fcc33963c5a8ef20610584a6f6cc7`（beta），不触发任何取回。
4. 以 branchcleanup 的 keep patterns 标注保护分支。

实测：

```text
ls-remote final heads = 314
ownerlock cat-file (final 314 tips): 194 commit / 120 missing
merge-base --is-ancestor for 193 confirmed: confirmed_rc0=193 bad=0
beta  real tip = 386e417df37fcc33963c5a8ef20610584a6f6cc7 (与本地对象一致)
main  real tip = 7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a
```

`/work/bridge` 浅克隆只命中 `7d80b3e`（main 与 `fix/canary-7d80b3e-20261219` 同 tip），其余 tip 无本地对象；因此祖先核验来自完整克隆的本地对象库，而不是浅克隆猜测。

## 4. 分级与批量删建议

| 级别 | 数量 | 处理建议 |
| --- | --- | --- |
| `确已合` | 193 | 可作为批量删候选。删除前仍应由删除工具对**实时** beta tip 再做一次祖先门；若返回 403/delete-denied，只记录一次，不重试、不强删、不放宽权限。 |
| `不明保留` | 119 | **不要批量删**。当前 tip 不在本地对象库，无法离线证已合；其中 `investigate/*` 6 支本就不在 fix/feat 删除策略内，需人工决定。 |
| `保护` | 2 | `main`、`beta` 永不删。 |

近端（按分支名日期）分布：

| 日期 | 确已合 | 不明保留 |
| --- | --- | --- |
| 20261214 | 0 | 1 |
| 20261215 | 1 | 11 |
| 20261216 | 82 | 35 |
| 20261217 | 17 | 17 |
| 20261218 | 82 | 36 |
| 20261219 | 11 | 19 |

特别说明：`fix/canary-7d80b3e-20261219` 的 tip 就是 `main@7d80b3e`，可证已合入 main（相等），但该对象不在完整克隆中，**不能证**它是 beta 祖先，故仍列不明保留，不进 193 批量删清单。

## 5. 对账细节

- 当前 fix+feat 源分支共 **306**：193 已证合 + 113 未证合。
- 账本 193 恰好等于“本地对象存在、且为 beta 祖先、排除 beta 自身”的数量；没有多余或缺口。
- 账本只提供了计数，没有逐支 name/tip 清单，因此本次对账是**计数级**；不能声称 193 支与账本条目一一对应。
- 新增的 `fix/laneq-deploy-owner-20261219`（核对期间出现）本地无对象，归不明保留。

## 6. 新问题

无新增阻断问题。已知限制/风险（非本 lane 新引入）：

1. 119 支 tip 不在本地对象库，离线无法证祖先；遵守“禁懒取回全量比对”，保留待实时门。
2. 已知 `6205` 删支根治已合 beta 但未部署，批量删仍可能 403；本 lane 未尝试删除，不重试不绕。
3. `newapi` 53 / `colab` 41 不在本 lane 的 bridge 对账范围，未核。

## 7. 冒烟

纯报告任务：未修改代码模块，无启动/接口冒烟。核验本身使用真实 git 命令（`ls-remote`、`cat-file`、`merge-base --is-ancestor`）执行并记录退出码；无 unit/build/vet 替代冒烟的问题。

## 8. 远端自核

最终 `git ls-remote --heads origin` 计数 **314**，`main`/`beta` 头为上列值，`refs/heads/fix/branch-cleanup-verify-20261219` 在报告提交前不存在。本分支推送后的实际 head 记录在 `lane_notify done`（marker `BRANCH-CLEANUP-VERIFY-DONE`）摘要中；报告文档无法自包含其提交后的 SHA。
