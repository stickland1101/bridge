# Bridge merge lane DK 结算（6752 audit / cleanup31 报告支 -> beta）

- Lane：`fix/merge-bridge-batch-dk-20261220`；Marker：`MERGE-BRIDGE-DK-DONE`
- 任务：核 `fix/mcpjson6752-audit-20261220`（7006）与 `fix/branch-cleanup31-20261220`（6979）
  头/祖先/冒烟节，干净则合入 beta；6752 涉及的 cleanup19 凭据支不得合 beta，只判定废弃清单。
- 隔离目录：`/work/bridge-merge-dk-1518/repo`（唯一后缀，独立 clone，未共享 checkout）
- 会话临时目录：`/tmp/lane-merge-dk-1518/`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （既有 insteadOf broker rewrite：github/cnb 的 https 与 ssh -> `code.stickland.top`；未匿名直连、未输出凭据）
- 日期：2026-12-20（UTC）

## 1. Gate0

| 项 | 证据 | 判定 |
|---|---|---|
| 落点 | `hostname`=`86670f958b39`（12 位 hex 仅记录，不单独作沙箱判据）；`/work` 存在（`ls /work` 非空） | PASS |
| 工作区映射 | `workspace_info`：control_host=`hcss-ecs-47d5`，local_root=`/home/collin/bridge`，remote_root=`/work/bridge` | PASS |
| 磁盘 | `df -h /work`：overlay 108G，可用 104G（>=20G） | PASS |
| insteadOf | `git config --get-regexp 'url\..*\.insteadof'`：github/cnb 的 https 与 ssh 均重写到 broker | PASS |
| 凭据 | 经 capability broker（`BRIDGE_CRED_*` 环境注入），未匿名克隆私仓、未硬闯 github | PASS |

Gate0 PASS；无 BLOCKED，零绕行。

## 2. 合前核验（ls-remote 快照）

```text
339da2b0162c25f8801b6d64561a90b64ef07238  refs/heads/beta
cbffa65f51c283cf45c8b52845573c53a3fba4f3  refs/heads/fix/branch-cleanup31-20261220
6d01fc2d43df784ae1fa6207503c12df8d2a980c  refs/heads/fix/mcpjson6752-audit-20261220
426434bc2fdb547e970fec41e57c817d85afdb2d  refs/heads/main
039a4a7d878c3c7d57182c7f5cd9becfc1ebf1b3  refs/heads/fix/branch-cleanup-batch19-20261220
```

与远程头逐支一致；两支均**非** beta 祖先。

| 源支 | 头 | 与 beta 关系 | 独有内容（`beta...src`） | 冒烟节 | 冲突预判 | 结论 |
|---|---|---|---|---|---|---|
| `fix/mcpjson6752-audit-20261220`（7006） | `6d01fc2` | 非祖先，领先 1 提交 | 1 文件 +73：仅 `reports/mcpjson6752-audit-20261220.md` | 有（纯审计；git CLI 核查 rc 记录，无服务运行时冒烟，属合理） | 文件不在 beta；`git merge-tree --write-tree` 清洁 | **合入** |
| `fix/branch-cleanup31-20261220`（6979） | `cbffa65` | 非祖先，领先 3 提交 | 1 文件 +60：仅 `cleanup31_report.md` | 有（`go vet ./...` rc=0；纯报告支） | 文件不在 beta；`merge-tree` 清洁 | **合入** |

无冲突、无跳过、未强解。

### cleanup19 凭据支判定（不合 beta）

`fix/branch-cleanup-batch19-20261220` @ `039a4a7`：6752 审计确认相对 merge-base `2b21921`
仅新增 `.pi/mcp.json`（+22 行），args 内含凭据形态值（值未回显）；该文件不在 `origin/beta`/`origin/main`，
`.gitignore` 未覆盖，全 refs 唯一命中 `039a4a7`；该支落后 beta 114 提交，非 beta/main 祖先。

判定：**废弃支（YES），不得合入 beta/main**；如需批次 19 记录，应以不含敏感文件的替代报告支承载。
本次未合并、未删除该支（仅判定废弃清单）。

## 3. 合并与目标头

```text
$ git checkout -b beta origin/beta
beta @ 339da2b
$ git merge --no-ff origin/fix/mcpjson6752-audit-20261220
MERGE_6752_RC=0   -> a426f9b
$ git merge --no-ff origin/fix/branch-cleanup31-20261220
MERGE_CLEANUP31_RC=0   -> 04eca8e
```

合后 beta 头：`04eca8e1087b56e32d1d4a42d23401044224b31e`；相对 `339da2b` 仅 2 文件 +133：
`cleanup31_report.md` 60 行、`reports/mcpjson6752-audit-20261220.md` 73 行。

## 4. 冒烟

本批两源支均为**纯报告/文档**改动，合后无任何代码或服务模块变化 -> 冒烟不适用（N/A）；
未以 unit/build 冒充运行时冒烟。合并完整性判定：**PASS**（clean merge，diff 仅文档）。

## 5. push 与源支删除

```text
$ git push origin beta
   339da2b..04eca8e  beta -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta
04eca8e1087b56e32d1d4a42d23401044224b31e  refs/heads/beta
```

源支删除尝试（合入后逐支一次，不重试）：

| 源支 | 命令 | rc | 结果原文 | 事后 ls-remote |
|---|---|---|---|---|
| `fix/mcpjson6752-audit-20261220` | `git push origin --delete fix/mcpjson6752-audit-20261220` | 0 | ` - [deleted]         fix/mcpjson6752-audit-20261220` | 0 行 |
| `fix/branch-cleanup31-20261220` | `git push origin --delete fix/branch-cleanup31-20261220` | 0 | ` - [deleted]         fix/branch-cleanup31-20261220` | 0 行 |

无 403 清单。清理清单：两源支均已删除；`fix/branch-cleanup-batch19-20261220` 为
**废弃凭据支**，保留待所有者删除（不得合 beta/main）。保护支 main/beta/crawl/备份/live/在飞/供 PR 均未触碰。

本报告推本 lane 分支 `fix/merge-bridge-batch-dk-20261220`（基于 beta `04eca8e`）。

## 6. 新问题

无。

`MERGE-BRIDGE-DK-DONE`
