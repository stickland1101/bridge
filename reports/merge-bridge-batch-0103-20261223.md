# Merge Bridge Batch 0103-20261223 结算报告

- Lane: `fix/merge-bridge-batch-20261223-0103`
- Marker: `MERGE-BRIDGE-BATCH-0103-DONE`
- 目标基线：`origin/beta` = `56b735614eb3ab27e960e032761b24c682528693`
- 状态：两源支均已是 `beta` 祖先，本 lane 无合入、无 `beta` 推送；纯报告 lane。本报告提交在自有 `fix` 分支并推送该分支。

## Gate0 与隔离环境

- 主机：`b9a19b43fd1f`（仅作环境标识，12 位 hex 主机名不单独作为沙箱/租约证明）。
- 租约：`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`，`BRIDGE_TRACE_ID=0c907649`；`BRIDGE_CRED_URL=https://code.stickland.top/v1/cred` 指向能力代理，凭据由 capability broker 提供，未复制、未记录凭据值。
- 仓库：`/work/bridge` 为有效 git 仓库（`git rev-parse --is-inside-work-tree` = true）。
- 远端改写：local/global `insteadOf` 将 `https://github.com/` 改写为 `https://code.stickland.top/v1/cred/v1/git/git/github/`（cnb 同样走代理）；`ls-remote` / `fetch` 均走代理，无匿名直连 `github.com` 私仓。
- 磁盘：`df -h /work` 可用约 `107G`，满足 `>=20G`。
- 隔离：独立 clone `/work/bridge-merge0103`（先本地 clone `/work/bridge`，将 origin 设回 `https://github.com/stickland1101/bridge.git`，只 fetch `beta` 与两支），会话专属临时目录 `/tmp/bridge-merge0103.work`；未复用共享 checkout，未触碰生产状态/DB。
- 未使用 `--no-filter` / `--unshallow` / `--find-object`。

## 合前远端复核（ls-remote + 祖先判定）

| PR | 源分支 | 任务给定 head | ls-remote 实测 head | 相对 beta 唯一提交 | 结论 |
|---|---|---|---|---|---|
| 7983 | `fix/schema-verify-f1-20261222` | `6a011fa5` | `6a011fa5ec748ea8783b8d71910371d35cb582ef` | 0 | 已祖先，跳过登记 |
| 7992 | `fix/schema-v14-unify-20261222` | `a1bed28` | `a1bed2845af65d5c68aee486cee433ce10157dcc` | 0 | 已祖先，跳过登记 |

- 合前 `beta` 实测 `56b735614eb3ab27e960e032761b24c682528693`，与任务给定一致。
- `git merge-base --is-ancestor origin/<源支> origin/beta` 对两支均 `rc=0`；`git rev-list --count origin/beta..origin/<源支>` 均为 `0`。
- 8039 已合的 8026/8023/8021 不在本 lane 范围，未触碰。

## 合入清单

- 无。两支均已在 `beta` 历史中，本 lane 未执行 `git merge`、未创建 merge commit。
- `beta` 未推送：本 lane 没有需要推送的合入；“只 push beta 一次”的例外未触发。
- 冲突：无（没有待合提交，无需解冲突）。

## 整树门与相关测试

- 本轮无合入，按“纯报告注明无冒烟”处理，未重跑整树门与模块测试。
- 既有证据：前批 `reports/merge-bridge-batch-2303-20261222.md` 已合入 `7992@a1bed28` 与 `7983@6a011fa5`，并记录整树 `go build ./...` rc=0、`go vet ./...` rc=0、相关包测试、owner 冷启冒烟与 schema 回滚验证通过；本 lane 不重复执行。

## 冒烟

- 模块：无（纯报告 lane，未合入任何提交）。
- 确切命令：无。
- 结果：无冒烟（未真启动、未调用关键路径）。原因：没有可合入变更；相关验证已由 2303 批覆盖。

## 源支删除尝试（一次，如实清单）

| 源支 | 命令 | 结果原文（脱敏） | 远端复核 |
|---|---|---|---|
| `fix/schema-verify-f1-20261222` | `git push origin --delete fix/schema-verify-f1-20261222` | `DELETE_RC=0`；`- [deleted] fix/schema-verify-f1-20261222` | `ls-remote` 无输出（已删除） |
| `fix/schema-v14-unify-20261222` | `git push origin --delete fix/schema-v14-unify-20261222` | `DELETE_RC=0`；`- [deleted] fix/schema-v14-unify-20261222` | `ls-remote` 无输出（已删除） |

- 与任务预期“403”不同：能力代理本次允许删除，两支各尝试一次即成功，未重试、未放宽权限。
- 删除前已确认两支均为 `beta` 祖先；`beta` 与其历史未受影响。本 lane 的 `fix` 分支未删除。

## 登记面清单

- **registry**：无新增/变更；两支的 schema 注册表改动已在 `beta` 历史中（前批 2303 合入），本 lane 未引入第二套 schema registry。
- **env / config**：无新增或变更环境变量/默认值。
- **schema / DB**：无新变更；未触碰生产数据库。
- **CLI / 入口**：无新增或变更入口。
- **双写 / 影子面**：无；未做生产部署或配置切换。
- **冲突面**：无（本 lane 无合入）。
- **分支面**：两个已合源支按“尝试删除”结果删除（见上表）；本 lane `fix/merge-bridge-batch-20261223-0103` 保留。

## 新问题

- **源支删除未返回预期的 403，而是成功**（已 `lane_notify milestone seq=1`）：
  - 现象：对 `fix/schema-verify-f1-20261222`、`fix/schema-v14-unify-20261222` 各执行一次 `git push origin --delete`，均 `DELETE_RC=0`，远端两支均被删除。
  - 证据：`ls-remote` 删除后无输出；删除前 `merge-base --is-ancestor` 两支均为 `beta@56b7356` 祖先。
  - 影响：无代码丢失，`beta` 不变；但与本 lane“禁删分支”的字面要求不一致。
  - 建议 executor：明确 merge lane 是否允许删除已合源支；如需恢复，可从 `beta` 历史重推对应 head。
- 其余无未决新问题。

`MERGE-BRIDGE-BATCH-0103-DONE`
