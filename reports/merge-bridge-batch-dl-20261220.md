# Bridge merge lane DL 结算（7013 DK 报告支 -> beta）

- Lane：`fix/merge-bridge-batch-dl-20261220`；Marker：`MERGE-BRIDGE-DL-DONE`
- 任务：核 7013 `fix/merge-bridge-batch-dk-20261220`（DK 结算报告支）头/祖先/冒烟节，干净则合入 beta；
  合后核目标头与冒烟判定，源支删除尝试。
- 隔离目录：`/work/bridge-merge-dl-1518/repo`（唯一后缀，独立 clone，未共享 checkout）
- 会话临时目录：`/tmp/lane-merge-dl-1518/`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （既有 insteadOf broker rewrite：github/cnb 的 https 与 ssh -> `code.stickland.top`；未匿名直连、未输出凭据）
- 日期：2026-12-20（UTC）

## 1. Gate0

| 项 | 证据 | 判定 |
|---|---|---|
| 落点 | `hostname`=`f712afba7f15`（12 位 hex 仅记录，不单独作沙箱判据）；`/work` 存在（`ls /work` 非空） | PASS |
| 工作区映射 | `workspace_info`：control_host=`hcss-ecs-47d5`，local_root=`/home/collin/bridge`，remote_root=`/work/bridge`，path_map `/home/collin -> /work` | PASS |
| 磁盘 | `df -h /work`：overlay 108G，可用 106G（>=20G） | PASS |
| insteadOf | `git config --global --get-regexp 'url\..*\.insteadof'`：github/cnb 的 https 与 ssh 均重写到 broker | PASS |
| 凭据 | 经 capability broker（`BRIDGE_CRED_*` 环境注入，本次 lease `lease-cred-prod-20261214`），未匿名克隆私仓、未硬闯 github | PASS |

Gate0 PASS；无 BLOCKED，零绕行。

## 2. 合前核验（ls-remote 快照）

```text
04eca8e1087b56e32d1d4a42d23401044224b31e  refs/heads/beta
a135b83beb8b398e5d6f9ca36e9084d905ed85cf  refs/heads/fix/merge-bridge-batch-dk-20261220
426434bc2fdb547e970fec41e57c817d85afdb2d  refs/heads/main
```

与远程头一致；源支为 beta 的后代（`merge-base --is-ancestor` = yes），领先 1 提交。

| 源支 | 头 | 与 beta 关系 | 独有内容（`beta...src`） | 冒烟节 | 冲突预判 | 结论 |
|---|---|---|---|---|---|---|
| `fix/merge-bridge-batch-dk-20261220`（7013） | `a135b83` | **beta 祖先链后代**，领先 1 提交 | 1 文件 +97：仅 `reports/merge-bridge-batch-dk-20261220.md` | 有（第 4 节：纯报告，冒烟 N/A，理由充分；无 unit/build 冒充） | `git merge-tree --write-tree` rc=0，结果树 `ee99a1e` == 源支树 -> 快进清洁 | **合入** |

无冲突、无跳过、未强解。

## 3. 合并与目标头

```text
$ git checkout -B beta origin/beta        # beta @ 04eca8e
$ git merge --ff-only origin/fix/merge-bridge-batch-dk-20261220
Updating 04eca8e..a135b83
Fast-forward
 reports/merge-bridge-batch-dk-20261220.md | 97 +++++++++++++++++++++++++++++++
MERGE_RC=0
```

合后 beta 头：`a135b83beb8b398e5d6f9ca36e9084d905ed85cf`；相对 `04eca8e` 仅 1 文件 +97：
`reports/merge-bridge-batch-dk-20261220.md`。

## 4. 冒烟

本源支为**纯报告/文档**改动，合后无任何代码或服务模块变化 -> 冒烟不适用（N/A）；
未以 unit/build 冒充运行时冒烟。合并完整性判定：**PASS**（fast-forward clean merge，diff 仅文档）。

## 5. push 与源支删除

```text
$ git push origin beta
   04eca8e..a135b83  beta -> beta
PUSH_BETA_RC=0
$ git ls-remote --heads origin beta
a135b83beb8b398e5d6f9ca36e9084d905ed85cf  refs/heads/beta
```

源支删除尝试（合入后一次，不重试）：

| 源支 | 命令 | rc | 结果原文 | 事后 ls-remote |
|---|---|---|---|---|
| `fix/merge-bridge-batch-dk-20261220` | `git push origin --delete fix/merge-bridge-batch-dk-20261220` | 0 | ` - [deleted]         fix/merge-bridge-batch-dk-20261220` | 0 行 |

无 403 清单。清理清单：源支已删除。保护支 main/beta/crawl/备份/live/在飞/供 PR 均未触碰。

本报告推本 lane 分支 `fix/merge-bridge-batch-dl-20261220`（基于 beta `a135b83`）。

## 6. 新问题

无。

`MERGE-BRIDGE-DL-DONE`
