# Frozen11 冻结路核头审计（20261221）

- Marker：`FROZEN11-HEAD-AUDIT-DONE`
- 任务分支：`fix/frozen11-head-audit-20261221`
- 隔离目录：`/work/bridge-frozen11-1603`
- 会话临时目录：`/tmp/lane-frozen11-1603/`
- 审计时目标头（`git ls-remote`）：`origin/beta=402346e627d1f36a06bb71e3b1a52b61c66a3d58`，`origin/main=53f7c50853d79db53b334b8c034315c16dfea26e`
- Gate0 正面核：`hostname=019dc697d4a1`（12 位 hex，仅记录，**不单独作为沙箱判据**；不是控制面 `hcss-ecs-47d5`）；`/work` 存在；`/work/bridge` 是 git 工作树；broker `insteadOf` 已把 github.com 指到 `code.stickland.top`；`df -h /work` = overlay 108G，107G avail（充足）。
- 凭据面：只用 broker rewrite，未匿名直连 github.com 私仓；凭据值未出现在命令、日志、报告或提交中。
- 范围：只读核头 + 本报告。**未合 beta、未合 main、未删任何分支、未改生产模块、未硬改 DB、未杀会话。**

## 0. 逐路收口判定

| 路 ID | 可归属分支/头 | 已入 beta/main？ | 载荷是否已被后继重派结算 | 判定 |
| --- | --- | --- | --- | --- |
| 7205 | `7205 = merge-EG`（报告/inbox 明确映射）。EG 分支不在远端；会话快照里的本地分支头为 `4dfc4903de7b7ceb963d6b6aa4a361fbe542fe45` | **是**：`4dfc490` 同时是 beta 与 main 祖先（rc=0） | **是**：EH 已接管并结算；7201/7198/7131/7111 全部 no-op | **已被取代（已结算，可收口；可删远端清单为空）** |
| 7165 | 无可归属分支/头 | N/A | 无法判定 | **UNKNOWN** |
| 7195 | 无可归属分支/头 | N/A | 无法判定 | **UNKNOWN** |
| 7200 | 无可归属分支/头 | N/A | 无法判定 | **UNKNOWN** |
| 7203 | 无可归属分支/头 | N/A | 无法判定 | **UNKNOWN** |
| 7204 | 无可归属分支/头 | N/A | 无法判定 | **UNKNOWN** |
| 7206 | 无可归属分支/头 | N/A | 无法判定 | **UNKNOWN** |
| 7207 | 无可归属分支/头 | N/A | 无法判定 | **UNKNOWN** |
| 7208 | 无可归属分支/头 | N/A | 无法判定 | **UNKNOWN** |
| 7209 | 无可归属分支/头 | N/A | 无法判定 | **UNKNOWN** |
| 7210 | 无可归属分支/头 | N/A | 无法判定 | **UNKNOWN** |

**UNKNOWN 不等于 PASS**：上表 10 路没有任何可删除、可合并的授权。没有分支名、头或载荷证据时，既不能判“已合”，也不能判“可删”。

## 1. 逐路证据（为什么只有 7205 能收口）

### 1.1 git 侧

- `git ls-remote --heads origin`：163 个 head。head 名称中**没有**任何一路的编号（`7165/7195/7200/7203-7210` 命中数均为 0），也没有 `frozen` 字样。
- `refs/pull/*`：本镜像只有 PR 6–51（47 个 pull ref）；`refs/tags/*`：只有 `v0.1.26`/`v0.1.27`/`v0.1.28`。7xxx 编号不是本仓的 PR/tag 编号。
- `git log --all --grep` 逐号：7165/7195/7200/7203/7204/7206/7207/7208/7209/7210 = 0 个提交；7205 = 1 个文档提交（`settle MERGE-BRIDGE-EH-DONE (7205 EG takeover; sources no-op)`），不是分支头。
- `git grep` 在所有 `refs/remotes/origin/*` 的 `reports/`、`docs/` 中按词边界逐号搜索：
  - 7165：仅 `jscpd-baseline-20261221.md` 的百分比 `5.7165%`（普通小数）；
  - 7200：仅超时/退避数值（如 `120,600,1800,7200`、`session_suspend_ttl_s=7200`）；
  - 7205：仅 `merge-bridge-batch-eh-20261221.md`、`merge-bridge-batch-ei-20261221.md`、`bridge-beta-promote-decision-20261221.md` 对 merge-EG 的文字引用；
  - 其余 8 号：0 文件。

### 1.2 控制面 lane inbox / 状态文本

- `lane-inbox` 的 `*.json` 中按词边界逐号搜索：只有 7205 命中（EG 的 start，以及 EH 的 start/milestone/done）。
- `tasks.jsonl`、`dispatches.jsonl`、`sessions.jsonl`、`agent-ops.jsonl`、`receipts.jsonl`、`dash-history.jsonl`、`executor-events.jsonl`、`reaper.log`、`turn-retry.log`、`mcp-relay.log` 中没有“编号 → 分支/提交/会话”的权威映射。
- 被**拒绝**的巧合匹配（不能当身份）：
  - `dispatches.jsonl` 的 `"seq":7165`：时间是 2026-12-08T11:45:07Z，与本轮 01:20 冻结事故无关；
  - `"ms":7165`、`"ms":7200` 之类的耗时；
  - UUID 片段（如 `...-7204-...`、`...-7203-...`）；
  - `turn-retry.log` 的 `session=01a2...-7203-...` 等 UUID 中段。

### 1.3 会话快照

- `session-git/` 按 **trace** 或 **session UUID** 命名，不按 7xxx 编号命名。快照 JSON 只有 `head/branch/sid/trace/root/repos`，没有 conversation/task 编号。
- 例：7205（merge-EG）的 trace `3c7abe14`，sid `01a2946f-bd03-70b8-84b1-c3eb183b2058`，快照 `at=1797786986`（2026-12-20T17:16Z）记录本地分支 `fix/merge-bridge-batch-eg-20261221`，头 `4dfc4903...`，dirty。该分支**不在**当前 origin head 列表里；该头是 EF 的报告提交（已合）。见第 2 节。
- 17:10–17:25Z 有多条活跃快照（如 `41a62227`、`a70ab84d`、`cc47ea58`、`e8fe627f`），但没有任何字段能把这些 trace 反向映射到 7165/7195/7200/7203-7210。相邻编号不等于同一路，未据此臆造。

## 2. 7205 merge-EG 的完整核头

### 2.1 事实链

1. EG start（inbox，2026-12-20T17:15:31Z）：隔离 clone `/work/bridge-merge-eg-0103`；`beta=11e7dd6`；待处理 `7201 merge-EF` 报告支、`7198 contains-unknown`、`7131/7111`（后两者称已在 beta，no-op）。
2. EG 冻结（>25 分钟无事件），EH start（2026-12-20T18:07:05Z）接管。
3. EH milestone/done：beta 已从 `11e7dd6` 推进到 `4dfc490`（含 7201 EF 报告支）；EG 批 `7201/7198/7131/7111` 逐支核为 beta 祖先/no-op；**不重复 merge、不再 push beta、main 未动**。7201 源支删除 rc=0；其余源支本已不存在；无 403。
4. EH 报告：`reports/merge-bridge-batch-eh-20261221.md`，分支 `fix/merge-bridge-batch-eh-20261221`，结算提交 `db119887a97287e6bd355760da0387c7bda2048f`。

### 2.2 本轮独立复核（在隔离 clone 中）

```text
git merge-base --is-ancestor 4dfc4903de7b7ceb963d6b6aa4a361fbe542fe45 origin/beta   -> rc=0
git merge-base --is-ancestor 4dfc4903de7b7ceb963d6b6aa4a361fbe542fe45 origin/main   -> rc=0
git merge-base --is-ancestor 3b0ed235d98bdcd0fdc8bc9e643502921ee90d38 origin/beta     -> rc=0
git merge-base --is-ancestor 3b0ed235d98bdcd0fdc8bc9e643502921ee90d38 origin/main     -> rc=0
git merge-base --is-ancestor c8c9d744 (7111 merge-DY) origin/beta / origin/main          -> rc=0 / rc=0
```

- `4dfc490` = `docs(report): settle MERGE-BRIDGE-EF-DONE ...`（7201 报告支头，也是 EG 快照记录的本地头）。
- `3b0ed23` = contains-unknown 的报告提交（7198）。
- `c8c9d744` = `merge(beta): batch DY 7111 fix/bridge-lane-notify-mcp-20261220`。
- `7131 collect-cron`：没有在本任务正文里给出独立分支/头；EF 的 done 记录明确写“7131 collect-cron already ancestor (no-op)”，并以 `4dfc490` 结算提交落盘。本轮不以其它 collect-cron 提交冒充 7131 的锚点。
- 远端 `fix/merge-bridge-batch-eg-20261221`、`fix/merge-bridge-batch-ef-20261221`、`fix/merge-bridge-batch-eh-20261221` 均不在当前 163 个 head 中；**没有可删的远端分支**。

### 2.3 7205 判定

- 头：EG 无远端分支；其快照本地头 `4dfc490` 已是 beta/main 祖先。
- 载荷：EH 已接管结算，四个来源全部 no-op。
- 收口：**已被取代（已结算）**。可删清单为空；不需要再 merge、再 push 或删除。

## 3. 01:20 冻结事故的背景（不能据此填 ID 映射）

`reports/zombie-freeze-audit-20261221.md`（7222）记录了：01:20 同一分钟 11 路 detach，01:31 codeg 重启后无增长；报告给出 F1–F4 四类代码缺陷与判别日志，但**明确没有**当时的执行端/控制面日志和 DB 查询通道，因此**逐路无法唯一判定**，不臆造因果。该报告没有列出这 11 路的编号。

本任务给出的编号与 7205/7221/7222 属同一类 conversation/task 编号，但在本 lane 可达的资源里没有“编号 → 分支/会话”表；`session-git` 只按 trace/sid 存快照。故不能断言 7165/7195/7200/7203-7210 就是那 11 条 detach 会话，也不能反过来给它们安分支。

## 4. 新问题

1. **缺权威 ID 映射**：7xxx 编号只出现在派发正文/UI/报告文字里；控制面状态与 git 中都没有 `conversation_id → lane_id/branch/head` 的持久表。没有该表时，逐路核头无法闭合。
2. **事故报告未枚举 11 路**：`zombie-freeze-audit-20261221.md` 有 11 路的统计，但没有 ID 清单和逐路 `detached/frozen/thawed/resumed` 日志配对；需要保留/导出事故时段的执行端与控制面日志。
3. **整数复用造成假阳性**：`dispatches.jsonl` 的 seq、UUID 中段、毫秒数都能与 7xxx 数字巧合。必须用带命名空间的键，不能用裸整数检索。
4. **EG 快照的分支头指向别路报告提交**：trace `3c7abe14` 的快照记录 `fix/merge-bridge-batch-eg-20261221 @ 4dfc490`（EF 的报告提交），说明本地分支可能被复用/快照滞后；不能把快照里的 branch/head 当远端真相。
5. **PR/tag 面不覆盖 7xxx**：本镜像只有 PR 6–51、tag v0.1.26–28；7xxx 不是本仓 PR 号，不能拿 PR ref 去核。

## 5. 建议动作

- 7205：收口即可；无需删除或合并。
- 其余 10 路：**保持现状**。在拿到权威 ID→branch/head 表之前，不删、不合、不重派；给它们标 UNKNOWN。
- 若操作方提供映射表，逐路重跑：`git ls-remote origin refs/heads/<branch>` → `git merge-base --is-ancestor <head> origin/beta` 与 `origin/main` → 查 `lane-inbox` 是否有后继重派/结算，再按同一张表收口。

## 6. 冒烟

本路为**纯报告**：没有修改生产模块，因此没有“修改模块冒烟”（真启动/关键路径/接口真调用）可做。未跑冒烟测试；上述 git/ancestry 检查是只读审计命令，不是冒烟。

## 7. 全流程

- **碰过的资源**：隔离 clone `/work/bridge-frozen11-1603`；临时目录 `/tmp/lane-frozen11-1603/`；控制面 `lane-inbox`、`session-git` 与 bridge 状态文本日志（经 MCP 只读）；`origin` 的 heads/tags/pull refs；`beta`/`main` 头。
- **不存在时怎么办**：checkout 缺失 → 查 `insteadOf`，必要时补 broker rewrite 后隔离 clone；仍不通则如实 blocked、零写停。本次迁移后原 checkout 丢失，已按此重新 clone（rc=0，165 个本地 ref）。lane inbox/session-git 缺失时 → 只能用 git 证据，缺映射的一律 UNKNOWN。broker 不可达时 → 不进 git 写操作。
- **欠账入 PLAN**：
  1. 导出/提供 Codeg 的 conversation ID → lane/branch/head 表；
  2. 保留 01:20 事故时段的执行端/控制面日志，并补齐 11 路的 detach/frozen/thawed/resumed 配对；
  3. 给 lane 注册表加稳定的命名空间键（禁止裸整数做身份）；
  4. 修正 EG 快照分支头指向别路提交的问题，或明确快照不是远端真相；
  5. 若要审计 7xxx PR 面，需要旧 forge/PR 导出（本镜像 refs 不覆盖）。

## 8. 通用规则对照

- 单真相源：git refs + `ls-remote` + lane inbox/报告文字；未用单一日志猜测。
- 0=不限：本路不涉及配置上限。
- 完成定义：只对 7205 达到“已合/已结算”；其余 10 路因缺映射不满足，标 UNKNOWN。
- 验收先行：先列 `ls-remote`/ancestor 可判据，再下判定；UNKNOWN ≠ PASS。
- 整树门：`go build ./...` 未跑（纯报告、未改代码）；不以局部命令冒充整树门。
- 不可变历史：只读审计；未 rebase、未 force push、未改写任何历史。
- shadow 有出口：本路不涉及 shadow。
- 错误分类统一：区分 `not-found`（搜索无命中）、`not-ancestor`（有头但未入）、`UNKNOWN`（无映射，不能判）、`已合`（ancestor rc=0）。
- 复用现成模块：未写新工具/新模块，只用 git/MCP 现成能力，无复制粘贴。
