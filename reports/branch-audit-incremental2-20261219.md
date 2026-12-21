# bridge 分支增量审计 2（2026-12-19）

- 任务分支：`fix/branch-audit-incremental2-20261219`
- Marker：`BRANCH-AUDIT-INCREMENTAL2-DONE`
- 性质：**纯报告/只读审计**。未合并、未删除任何分支，未推 `main`/`beta`，未改运行时代码。
- 基线（任务所称“6330 报告”）：`reports/branch-cleanup-verify-20261219.md/.tsv` @ `origin/fix/branch-cleanup-verify-20261219`（314 heads / 已合未删 193 / 不明保留 119 / 保护 2）。
- 上一轮（任务所称“6357 报告”）：`reports/branch-audit-incremental-20261219.md/.tsv` @ `origin/fix/branch-audit-incremental-20261219`（318 heads / 已合未删 204）。
- 当前快照：`git ls-remote --heads origin` = **327 heads**（两次快照间隔 2s，内容一致）；`main=7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`，`beta=4ae72f727e115fff59851bcf926a9890d3ada18a`。
- 任务提示的 `beta 97257ca`：当前 `ls-remote` 无任何 ref 指向 `97257ca`，本地也无该对象；按规则不做懒取回，故无法证实其与当前 beta 的关系。**head 以 ls-remote 自核为准**。

## 1. Gate0

| 检查 | 结果 |
|---|---|
| hostname | `774737d865bb`（12 位 hex，**不是** `hcss-ecs-47d5`，不能单独证明沙箱） |
| /work 与目标仓 | PASS：`/work` 存在；`git -C /work/bridge rev-parse --is-inside-work-tree` -> `true` |
| 控制面旁证 | MCP `workspace_info`：control_host=`hcss-ecs-47d5`，remote_root=`/work/bridge` |
| remote.origin.url | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` |
| url.*.insteadOf | `https://code.stickland.top/v1/cred/v1/git/git/github/` ← `https://github.com/`、`git@github.com:`；cnb 同形 |
| credential.helper | `!cred-git-helper`（走 broker，未匿名克隆私仓、未直连 github） |
| 磁盘 | overlay 108G，Avail **107G** ≥ 20G |
| 隔离目录 | worktree `/tmp/lane-0718-branch-audit-incremental2`（唯一后缀 `0718`），分支 `fix/branch-audit-incremental2-20261219` |

结论：Gate0 通过（有 `/work` 且目标仓为 git 仓；磁盘充足）。12 位 hex 主机名未单独作为沙箱证据。

## 2. 方法与口径

1. 在 `/work/bridge`（shallow、仅 main@7d80b3e）建立隔离 worktree，未改动 main 工作树。
2. 为读取基线报告，**只对 3 个报告 ref** 做 `git fetch --depth=1`：
   - `fix/branch-audit-bridge-20261219`（首次全扫报告）
   - `fix/branch-audit-incremental-20261219`（6357）
   - `fix/branch-cleanup-verify-20261219`（6330 基线 TSV）
   未对任何代码/功能分支 tip 取回对象；其中 6357 报告支本身也在本轮新支清单中，仅按其报告用途读取。
3. 祖先判定**只用 `git ls-remote` + 本地已有对象**。本地对象库为 shallow：除 main tip 外仅有上述报告 tip；9 个新 head 中除 6357 报告支外，其余 8 个无本地 commit 对象，因此无法证明祖先/非祖先，一律按“未明保留/保护”处理，不删不合并。**本轮未做懒取回/全量比对。**
4. 已合未删复算：6330 TSV 的 `确已合` 均为 `beta@386e417` 祖先；叠加 6357 TSV 的升级/新增/tip 变化后得到 204。祖先关系单调（beta 只会前进），故“仍在且 tip 未变”即可继续计为已合未删；tip 变化必须重核，本轮已合集合无 tip 变化、无消失。

## 3. 总账（314 -> 318 -> 327）

| 项目 | 6330 基线 | 6357 上轮 | 本轮 327 |
|---|---:|---:|---:|
| 远端 heads | 314 | 318 | **327** |
| 已合未删（可证 beta 祖先，不含 main/beta） | 193 | 204 | **204** |
| 不明保留 | 119 | 110 | **114**（+4 新支） |
| 保护（main/beta + 在飞） | 2 | 2 | **6 ref**（+4 新支；另 merge-AY 仅任务声明、无 ref） |
| 报告支已入账 | 0 | 2 | **3**（+6357 报告支） |

- 相对 6357：**+9 新支、0 消失、1 个 tip 变化（beta）**，无任何已合分支消失或改头。
- 相对 6330：heads +13；已合未删 193 -> 204（+11，全部来自 6357：6 个不明保留因 beta 前进可证 + 4 个新支已合 + 1 个 tip 快进后已合）。

## 4. 本轮新支/头变化分类（9 新支 + beta）

短头为前 12 位，全长见 TSV。

| 支@头 | 分类 | 依据 |
|---|---|---|
| `fix/merge-bridge-batch-ax-20261219@a07f9d846748` | **保护在飞** | merge 批在飞；不删 |
| `fix/bridge-beta-promote-refresh-20261219@ae4d14e5a3fc` | **保护在飞/供PR** | beta 提升/刷新在飞 |
| `fix/bridge-promote-manifest-20261219@f0e7881236be` | **保护在飞** | beta 提升 manifest 在飞 |
| `fix/p0-integrate-quarantine-refresh-20261219@4e5356c019c9` | **保护在飞** | P0 集成/隔离刷新在飞 |
| `fix/branch-audit-incremental-20261219@e76266b22250` | **报告已入账** | tip 为 `docs(report)` 6357 报告提交；报告 md/tsv 在树中；不删 |
| `fix/cred-delete-stale-rebase-20261219@faffc669e19f` | 未明保留 | 无本地对象，祖先不明；不删不合并 |
| `fix/dash-session-count-verify-20261219@3059c480c99b` | 未明保留 | 同上 |
| `fix/relay-detach-backend-stream-20261219@28865652552a` | 未明保留 | 同上 |
| `fix/relay-detach-rebase-beta-20261219@434bc7af8e26` | 未明保留 | 同上 |
| `beta@4ae72f727e11`（原 `386e417df37f`） | 保护（tip 变化） | 长期分支；ls-remote 自核；不删 |

新支小计：保护在飞 **4**、报告已入账 **1**、未明保留 **4**、已合未删 **0**（本轮无可证）、未合有价值/冲突/被取代 **0**（无对象，均不臆断）。

另：任务声明 **merge-AY 在飞**，但当前 `ls-remote` 无该 ref。按“在飞”处理，保留其名称/后续 ref，不因“当前不存在”列为可删。

## 5. 已合未删最新计数（供主会话批量删）

**204**。

- 即 6357 报告中的 204 支集合原样仍在：本轮 0 支消失、0 支 tip 变化（已合集合内）。
- 不含 `main`/`beta`（保护），也不含本轮 4 个“未明保留”和 4 个“保护在飞”。
- 204 为**可证明的下界**：若 8 个未证新 head 中有已合入 beta 的，需在有完整对象的会话中复核后才会增加。

## 6. 新问题

| 现象 | 证据 | 影响 | 建议 |
|---|---|---|---|
| 本地对象库 shallow，无法判定 9 个新 head 中 8 个代码/在飞支的祖先 | `git rev-parse --is-shallow-repository` -> `true`；仅 main tip 与报告 tip 有对象 | 新支只能未明保留，已合未删计数可能被低估 | 有完整对象的会话对这 8 个 tip 复跑 `merge-base --is-ancestor` |
| 任务提示 beta=`97257ca`，当前 ls-remote 为 `4ae72f7` | `git ls-remote origin refs/heads/beta` -> `4ae72f7...`；全量 refs 无 `97257ca` | 无法对应到具体提交 | 视为已被后续快进覆盖；beta 保护不删 |
| merge-AY 任务声明在飞但无 ref | 全量 `ls-remote` 无 `merge-AY` | 若误判“不存在”可能误删后续同名分支 | 保留名称/模式，后续出现时按 merge 批保护 |
| 基线报告只在报告分支，不在 main | `git ls-tree` main 无 `branch-cleanup-verify-20261219.tsv` | 增量对账必须先取报告 ref | 已只读定向取 3 个报告 ref；不建议再扩 |

## 7. 冒烟

**纯报告，无模块/代码修改，无冒烟**（未启动服务、未调用接口；按任务口径 unit/build/vet 也不替代冒烟）。

## 8. 结算

- 目标：只推本分支 `fix/branch-audit-incremental2-20261219`，不直推 `main`/`beta`，不删分支。
- Marker：`BRANCH-AUDIT-INCREMENTAL2-DONE`
- 推送后自核：`git ls-remote origin refs/heads/fix/branch-audit-incremental2-20261219`（head 以该输出为准，见 lane_notify done 摘要）。
