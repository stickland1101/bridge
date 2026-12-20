# CLEANUP-BRIDGE39-DONE

- lane: `fix/cleanup-bridge39-20261221`
- repo: bridge（`stickland1101/bridge`）
- isolated clone: `/work/bridge-cleanup39-0218`（唯一后缀 `cleanup39-0218`；未使用共享 checkout 做判定）
- session tmp: `/tmp/bridge-cleanup39-0218-sess`
- marker: `CLEANUP-BRIDGE39-DONE`
- date: 2026-12-20 18:40 UTC（最终快照约 18:36Z）
- 性质：纯判定/分支核对 lane。未修改代码模块；未推 `main`/`beta`；未删除任何远端分支。

## 1. Gate0

| 检查 | 实测 | 结论 |
|---|---|---|
| hostname | `8788ec2f0987`（12 位 hex，不单独作为沙箱证明） | 非控制面 |
| 控制面主机名 | `hcss-ecs-47d5`（不是当前主机） | 排除控制面 |
| /work 正面存在 | `ls -d /work` -> `/work` | OK |
| /work/bridge 是 git checkout | `git -C /work/bridge remote -v` 正常；origin 指向 broker | OK |
| remote 经 insteadOf 指向 broker | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | OK |
| 磁盘 | `df -h /work /tmp` -> overlay 108G，Avail **103G**（>= 20G） | OK |
| 隔离 | clone 带唯一后缀；`/tmp/bridge-cleanup39-0218-sess` 为会话专属 | OK |

`insteadOf` 关键行（不含凭据）：

```text
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
```

12 位 hex 主机名不单独作为沙箱证明；`/work` 实际存在、`/work/bridge` checkout 与 broker rewrite 共同作为正面条件。Gate0 PASS。

## 2. 凭据与远端

使用本 lane 的 capability 注入凭据（`BRIDGE_CRED`，值不入日志/报告）。所有远端读写统一走 broker URL；未匿名克隆私仓。隔离 clone 由已核验的 `/work/bridge` checkout 本地播种，未对公网发起全量拉取；未使用 promisor 懒取回。

## 3. 远端快照

- 最终 `git ls-remote --heads origin`：rc=0，**123 heads**；排序后原文 sha256 `98ddec8aab775c2ce85ea36fa0d5ae6a2f1fd7bf32590d9351fa114125c5278f`。
- `main` = `d7847e40723a06cfa32e2fc6a07ec839c2d4918e`
- `beta` = `35f54f942a0da601e52f87661ab10874d3ff97cf`
- `refs/pull/*/head`：**43** refs，sha256 `0ca6979f5e5c48cfe5a4d94ae6ebc212c6d7ffe6f4279f6b117ba17429a0cb1f`；命中 heads 的 PR-serving 分支：`fix/capability-binding-live-20261216` @ `eba7d64ec776`。
- 并发观察：本 lane 开始时快照为 125 heads、`beta`=`e75ad4a0`；期间另一 merge 批把 `beta` 推到 `35f54f94` 并删除了 `fix/merge-source-precheck-20261221`、`fix/zombie-freeze-audit-20261221`。最终判定使用重新取得的最终快照，本 lane 未参与这些变更。

## 4. 方法

1. 隔离 clone：`/work/bridge-cleanup39-0218`，由 `/work/bridge` 本地播种并只读引用其对象库；只在隔离 clone 内去掉 shallow 标记以遍历完整历史，未改动 `/work/bridge`。
2. 用最终 `git ls-remote --heads origin` 一次性取清单；未逐分支 fetch，未使用 `--unshallow`/`--no-filter`/`--find-object` 或 promisor 懒取回。
3. 祖先判定：对 123 个 head 逐个执行 `git merge-base --is-ancestor <tip> refs/remotes/origin/main` 与 `... refs/remotes/origin/beta`；**只有 rc=0 记为已合入**，rc=1 或其他一律不删。
4. 保护判定：`main`/`master`/`beta`；`backup*`/`live*`/`*-backup*`/`*-live*`；`investigate/*`；`merge-*`/`*/merge-*`/`branch-cleanup*`/`cleanup*`；在飞窗口（tip 提交 <12h，或分支名含 `20261219`/`20261220`/`20261221`）；tip 命中 `refs/pull/*/head` 的 PR-serving 分支。
5. 分类优先级：`protected` > `merged-not-deleted` > 已被 cleanup38 报告入账的保留分支 > `unmerged-valuable`。未证祖先且未保护的一律保留，不盲删。
6. 本机 `/work` 活跃 checkout 交叉核对：`/work/bridge-drain-0203` -> `fix/deploy-drain-requeue-20261221`（在飞，已保护）。

## 5. 结果（123 heads）

| 分类 | 数量 |
|---|---:|
| 已合未删 merged-not-deleted（非保护） | **0** |
| 保护 protected | **43** |
| 报告已入账 report-accounted（cleanup38 已审，仍未合，保留） | **80** |
| 冲突 conflict（有删除证据） | **0** |
| 被取代 superseded（有删除证据） | **0** |
| 新增未合有价值 unmerged-valuable | **0** |

- 祖先检查共 **246** 次（123 x 2）：rc=0 共 **3** 次；rc=1 共 **243** 次。
  - 对 `main`：rc=0 仅 1 次（`main` 自身）。
  - 对 `beta`：rc=0 共 2 次（`beta` 自身、`main`；`main` 是 `beta` 的祖先）。
- 非主线已证祖先分支：**0**。
- 删除候选：**0**；删除尝试：**0**；删除成功：**0**；`git push --delete` 未执行；**403：0**（无可列清单）。
- 保护原因计数（可重叠，合计 58 个原因 / 43 支）：`backup-live` 4、`inflight-window` 33、`investigate-evidence` 6、`permanent-mainline` 2、`pr-serving` 1、`report-merge-evidence` 12。
- 与 cleanup38 快照（122 heads，`beta`=`4dfc4903`）相比：共有 121 支，tip 仅 `beta` 变化；新增 2 支（`fix/deploy-drain-requeue-20261221`、`fix/okx-spawn-probe-20261221`，均在飞保护）；消失 1 支（`fix/merge-bridge-batch-ef-20261221`）。非保护已合未删仍为 **0**。
- 逐支明细（tip、日期、两条祖先 rc、PR、领先提交数、保护原因、分类）：`reports/branch-cleanup-bridge39-20261221.tsv`（123 行数据）。

## 6. 保护名单（43）

见 TSV 的 `protection` 列。按原因分组：

- `permanent-mainline`(2)：`main`、`beta`
- `backup-live`(4)：`feat/lane-queue-live-20261217`、`fix/capability-binding-live-20261216`、`fix/cred-derive-live-debug-20261215`、`fix/session-backups-retention-20261217`
- `investigate-evidence`(6)：`investigate/bridge-*-20261215`
- `report-merge-evidence`(12)：`fix/branch-cleanup-batch19-20261220`、`fix/merge-bridge-batch-{ce,cj,co,cr,cs,cv,do,dp,dq,dt,dx}-*`
- `pr-serving`(1)：`fix/capability-binding-live-20261216`
- `inflight-window`(33)：含 20261219/20/21 命名与 tip <12h 的分支（含 `fix/deploy-drain-requeue-20261221`、`fix/okx-spawn-probe-20261221`、`fix/spawn-canary-*`、`fix/laneq-*`、`fix/contains-batch-*` 等）

## 7. 新问题

- 仓库侧：无。
- 环境侧：无。
- 观察（非新问题）：远端在本 lane 期间被其他 merge 批推进（`beta` 移动、2 支临时分支出现后删除）。本报告以最终快照为准；未据此做任何删除。

## 8. 冒烟

纯报告 lane，未修改代码模块，**无冒烟**（不把 unit/build 当冒烟）。只读证据命令：`git ls-remote --heads origin`、`git merge-base --is-ancestor`、`git rev-list --count`；结果见上。

## 9. 结算

- marker: `CLEANUP-BRIDGE39-DONE`
- 已合未删候选：0；删除尝试：0；删除成功：0；删除被拒/403：0。
- 保护保留：43；报告已入账保留：80。
- 本分支：`fix/cleanup-bridge39-20261221`（只推此分支，不推 `main`/`beta`）。
- 状态：DONE。
