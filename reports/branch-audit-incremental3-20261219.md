# bridge 未合分支增量盘点 3（2026-12-19）

- 任务分支：`fix/branch-audit-incremental3-20261219`
- Marker：`BRANCH-AUDIT-INCREMENTAL3-DONE`
- 性质：**纯报告/只读盘点**。未合并、未删除任何分支，未推 `main`/`beta`，未改运行时代码。
- 基线账本：`reports/branch-cleanup-verify-20261219.tsv` @ `4f2fee3`（6330：314 heads / 确已合 193 / 不明 119 / 保护 2）；增量 1 `reports/branch-audit-incremental-20261219.tsv` @ `e76266b`（6357：318 heads / 已合未删 204）；增量 2 `reports/branch-audit-incremental2-20261219.tsv` @ `f558f49`（6357b：327 heads）。
- 当前快照：`git ls-remote --heads origin` 两次复核，**327 heads @ 01:17:38Z**，**328 heads @ 01:29:42Z**（间隔内并发新增 1 支，见 §4）。`main=7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`，`beta=432c671a2573a3d6371c01b816ec3f4eda33c918`。
- 任务提示 `beta=65737f2`：本地已有该对象，`git merge-base --is-ancestor 65737f2 432c671a` -> rc=0，即提示值是当前 beta 的祖先（beta 已再前进 2 个提交）。以 `ls-remote` 自核头为准。

## 1. Gate0

| 检查 | 结果 |
|---|---|
| 租约宿主 | PASS：`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；`BRIDGE_CRED_URL` 指向 capability broker |
| hostname | `d487938ae0ea`（12 位 hex，**不能单独证明沙箱**，仅记录） |
| /work/bridge | PASS：`git rev-parse --show-toplevel` -> `/work/bridge` |
| remote 与 insteadOf | PASS：`.git/config` 的 `remote.origin.url=https://github.com/stickland1101/bridge.git`，全局 `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf=https://github.com/`（`git@github.com:` 同前缀），故实际走 `code.stickland.top` broker |
| 凭据 | `credential.helper=!cred-git-helper`；未匿名直连 github.com，未记录任何凭据 |
| 磁盘 | PASS：overlay 108G，Avail **107G** ≥ 20G |
| 隔离目录 | `/work/bridge-audit3-0918`（唯一后缀 `0918`，独立 worktree/checkout，分支 `fix/branch-audit-incremental3-20261219`） |
| 会话 /tmp | `/tmp/branch-audit3-0918` |

结论：Gate0 通过。`/work` 与目标仓存在；broker 重写与租约宿主有证据；12 位 hex 主机名未单独作为沙箱证据。

## 2. 方法与边界

1. 在 `/work/bridge-audit3-0918` 建独立 worktree，未改动 `/work/bridge` 的 main checkout。
2. 祖先判定只使用**本地已有对象**：一次 `git rev-list origin/beta` / `origin/main` 建集合后做成员判断；对缺失 tip 不做懒取回。
3. 仅对 3 个新支做**显式单支 `tree:0` fetch**（不是全量）：
   ```bash
   git fetch --filter=tree:0 --no-tags origin '+refs/heads/fix/merge-bridge-batch-bc-20261219:refs/audit3/merge-bridge-batch-bc-20261219'
   git fetch --filter=tree:0 --no-tags origin '+refs/heads/fix/merge-bridge-batch-bd-20261219:refs/audit3/merge-bridge-batch-bd-20261219'
   git fetch --filter=tree:0 --no-tags origin '+refs/heads/fix/bridge-beta-promote-integrate2-20261219:refs/audit3/bridge-beta-promote-integrate2-20261219'
   ```
   未使用 `--no-filter`、`--unshallow`、`--find-object`，未对代码分支做全量比对。
4. 分类优先级：`保护(main/beta/在飞)` > `已合未删` > `未合有价值(报告型)` > `冲突` > `被取代` > `不明保留`。无对象/无证据时停在 `不明保留`，不盲判。
5. 盘点脚本：`reports/artifacts/branch-audit-incremental3-inventory.py`（与本次真跑副本 sha256 一致）；全量逐支行见 `reports/branch-audit-incremental3-20261219.tsv`。

## 3. 总账对账

| 项目 | 6330 | 6357 | 6357b | 本轮快照 B |
|---|---:|---:|---:|---:|
| 远端 heads | 314 | 318 | 327 | **328** |
| 已合未删（beta 祖先，不含 main/beta） | 193 | 204 | 204 | **209**（205 本地复核 + 4 沿用账本） |
| 不明保留 | 119 | 110 | 114 | **110** |
| 保护（main/beta/在飞） | 2 | 2 | 6 | **5** |
| 报告已入账（独立类） | 0 | 2 | 3 | **0**（见 §5） |
| 未合有价值（报告型） | 0 | 0 | 0 | **4** |
| 冲突 / 被取代（有证据） | 0 | 0 | 0 | **0 / 0** |

对账说明：
- 204 -> **209**：beta 前进后可新证 5 支已合（`fix/branch-audit-incremental2-20261219`、`fix/branch-cleanup-verify-20261219`、`fix/bridge-beta-main-reconcile-20261219`、`fix/merge-bridge-batch-bb-20261219`、`fix/relay-streamdrop-kerneldead-investigate-20261219`），无已合支消失。204+5=209。
- 209 中 **4 支**（`fix/canary-3300bdc2-20261219`、`fix/quarantine-cooldown-autoclear-20261218`、`fix/quarantine-integrate-pr-20261218`、`fix/zombie-session-close-rebase-20261218`）本地无 tip 对象，沿用 6357 账本“确已合”证据；因 beta 只前进且 tip 未变，不重复取回。
- 327 -> 328 是并发漂移：`fix/laneq-deploy-owner-verify-20261219@e3e39b2` 在两次 `ls-remote` 之间出现；其 tip 对象在本地对象库已存在，故按本地对象分类，未 fetch。

## 4. 变更集（相对 6357b）

- **新增 6**、**消失 5**、**tip 变化 1**（仅 beta）。

### 4.1 新增

| 支@头 | 分类 | 依据 |
|---|---|---|
| `fix/branch-audit-incremental2-20261219@f558f492585d` | 已合未删 | tip 是 beta 祖先；报告内容已经 merge-bridge-batch-bb 入 beta |
| `fix/merge-bridge-batch-bb-20261219@95b494cc1588` | 已合未删 | tip 是 beta 祖先 |
| `fix/bridge-beta-promote-integrate2-20261219@595493b10f10` | 未合有价值（报告型） | 非 beta/main 祖先；behind/ahead=2/1；`docs(report): settle beta promote integrate2 evidence` |
| `fix/laneq-deploy-owner-verify-20261219@e3e39b2f4ee1` | 未合有价值（报告型） | 并发出现；非 beta/main 祖先；behind/ahead=2/2；`docs(report): laneq deploy-owner verify and shadow cutover NO-GO` |
| `fix/merge-bridge-batch-bc-20261219@9ea13d3a280f` | 未合有价值（报告型） | 非 beta/main 祖先；behind/ahead=2/1；`docs(report): settle MERGE-BRIDGE-BATCH-BC-DONE` |
| `fix/merge-bridge-batch-bd-20261219@6b385fc2186f` | 未合有价值（报告型） | 非 beta/main 祖先；behind/ahead=0/1；`docs(report): settle MERGE-BRIDGE-BATCH-BD-DONE` |

### 4.2 消失（远端已删，非本 lane 操作）

| 支 | 旧 tip | 复核 |
|---|---|---|
| `fix/bridge-promote-manifest-20261219` | `f0e7881236be` | tip 现为 beta 祖先 rc=0；无其他 ref 复用；已合后删 |
| `fix/branch-audit-incremental-20261219` | `e76266b22250` | 同上；该支是 6357 报告支，内容已在 beta 历史 |
| `fix/cred-delete-stale-rebase-20261219` | `faffc669e19f` | 同上 |
| `fix/dash-session-count-verify-20261219` | `3059c480c99b` | 同上 |
| `fix/relay-detach-rebase-beta-20261219` | `434bc7af8e26` | 同上 |

说明：5 支均非本 lane 删除；其 tip 现都可证为 beta 祖先，属“已合入后清理”，不是丢失。此前 6357b 将 `bridge-promote-manifest` 记为保护在飞，现已消失，需主会话知悉。

### 4.3 tip 变化

| 支 | 旧 tip | 新 tip | 依据 |
|---|---|---|---|
| `beta` | `4ae72f727e11` | `432c671a2573` | `4ae72f7`、任务提示 `65737f2` 均为 `432c671a` 祖先（rc=0），单调前进，无重写证据 |

## 5. 当前分类清单

- **保护在飞（5）**：`main`、`beta`，以及沿用 6357b 的 `fix/merge-bridge-batch-ax-20261219`、`fix/bridge-beta-promote-refresh-20261219`、`fix/p0-integrate-quarantine-refresh-20261219`。另：任务声明过的 merge-AY 仍无 ref，保留名称/模式，不因“不存在”而判可删。
- **已合未删（209）**：205 支本地复核为 beta 祖先 + 4 支沿用账本（见 §3）。供主会话批量删。
- **未合有价值（4）**：均是有本地 commit 对象、非祖先、tip 为 `docs(report)` 提交的报告支：`bridge-beta-promote-integrate2`、`laneq-deploy-owner-verify`、`merge-bridge-batch-bc`、`merge-bridge-batch-bd`。因只取 `tree:0`，未看文件内容，不声称“纯报告 diff”；按提交信息与 ahead/behind 记录，供 PR/保护判断。
- **冲突（0）**：本轮新支无 tree 对象，未做 merge-tree，不能证明冲突；不臆断。
- **被取代（0）**：无“tip 是另一支祖先/内容已在他支”的证据。
- **报告已入账（独立类 0）**：6357b 的 3 个报告支中，2 个已因 beta 前进归入已合未删，1 个已消失（内容在 beta）；未合报告提交现列在“未合有价值（报告型）”，避免重复计数。
- **不明保留（110）**：全部无本地 tip 对象，沿用 6357b 的“不明”状态。要判定需对 110 支逐一取回，等同全量懒取回，按任务禁令不做。

## 6. 新问题

| 现象 | 证据 | 影响 | 建议 |
|---|---|---|---|
| 审计期间远端在动：327 -> 328 | 两次 `ls-remote` 间隔 12 分钟，仅新增 `fix/laneq-deploy-owner-verify-20261219@e3e39b2` | 任何计数都是时间点快照 | 以本报告时间戳为准；主会话复核时重跑 `ls-remote` |
| 5 支在 6357b 后消失 | 见 §4.2；5 个旧 tip 均为 beta 祖先 rc=0，无 ref 复用 | 其中含此前“保护在飞”的 `bridge-promote-manifest` | 知悉已合后清理；若保护策略要求保留，应由主会话确认 |
| 任务提示 beta 已过期 | 提示 `65737f2`，当前 `432c671a`；前者是后者祖先 rc=0 | 不影响保护/分类，但会误导对账 | 以 ls-remote 为准 |
| 4 个已合 tip 本地缺失 | §3 列表；`git cat-file -e` 失败 | 209 中 4 支未能本地复核，依赖旧账本 | 有完整对象时复跑 `merge-base --is-ancestor` |
| 110 个不明 tip 本地缺失 | 盘点 TSV `why` 列均含 `no local object` | 无法判定已合/未合/冲突 | 不做全量取回；留待有完整对象的会话 |

## 7. 冒烟

模块/对象：分支盘点脚本 + `ls-remote` 复核。非 unit/build 替代。

```bash
# 真实运行（会话目录 /tmp/branch-audit3-0918）
python3 /tmp/branch-audit3-0918/inventory.py /work/bridge-audit3-0918 lsremote-2.txt
# 输出原文（脱敏，无凭据）：
heads   328
class_merged    205
class_merged-carried    4
class_protected 5
class_unknown   110
class_valuable-report   4
added   6
removed 5
tip_changed     1
# added_list fix/branch-audit-incremental2-20261219,fix/bridge-beta-promote-integrate2-20261219,fix/laneq-deploy-owner-verify-20261219,fix/merge-bridge-batch-bb-20261219,fix/merge-bridge-batch-bc-20261219,fix/merge-bridge-batch-bd-20261219
# removed_list fix/bridge-promote-manifest-20261219,fix/branch-audit-incremental-20261219,fix/cred-delete-stale-rebase-20261219,fix/dash-session-count-verify-20261219,fix/relay-detach-rebase-beta-20261219
# tipchanged_list beta

# ls-remote 原文计数复核
git ls-remote --heads origin | wc -l        # 327 @01:17:38Z；328 @01:29:42Z
git ls-remote --heads origin | grep -E 'refs/heads/(main|beta)$'
# 432c671a2573a3d6371c01b816ec3f4eda33c918  refs/heads/beta
# 7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a  refs/heads/main
```

结果：脚本 rc=0；两次 `ls-remote` rc=0，计数差异仅并发新增 1 支（已记录）。纯报告，无服务启动/接口调用；本任务要求的相关 CLI/脚本冒烟已真跑。

## 8. 结算

- 只推本分支 `fix/branch-audit-incremental3-20261219`；不推 `main`/`beta`，不删任何分支。
- Marker：`BRANCH-AUDIT-INCREMENTAL3-DONE`
- 状态：**已结算待合**（报告分支推送后由 `ls-remote` 自核头，并在 lane_notify done 摘要记录）。
