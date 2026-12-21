# Bridge merge lane CW 结算（6848 merge-bridge-CU / 6854 cleanup24c 报告 -> beta）

- Lane：`fix/merge-bridge-batch-cw-20261220`；Marker：`MERGE-BRIDGE-CW-DONE`
- 任务：合已结算 6848 `fix/merge-bridge-batch-cu-20261220` / 6854 `fix/branch-cleanup-batch24c-20261220` 报告入 beta。逐支 ls-remote 核头 + 祖先/独有 + 冒烟节查收 + 冲突预判；合后目标头真构建/关键包测试 + 受影响模块冒烟一次覆盖整批；源支删除尝试；只 push beta 一次。
- 隔离目录：`/work/bridge-cw-cw-20261219215145-251855`（唯一后缀 `cw-20261219215145-251855`，未使用共享 checkout）
- 会话临时目录：`/tmp/bridge-cw-cw-20261219215145-251855`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；未匿名直连 github.com，凭据未入日志/报告）
- Trace：`4a871d9d`
- 日期：2026-12-19T21:56Z UTC（分支名窗口 20261220）

## 0. Gate0

| 项 | 结果 |
|---|---|
| 宿主/租约 | `BRIDGE_CRED_LANE=4a871d9d`、`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；hostname `ef216e68a7f1`（12 位 hex，仅记录，不单独作为沙箱证明） |
| `/work/bridge` | PASS：`git rev-parse --is-inside-work-tree` -> `true` |
| remote | PASS：broker URL（见上，`origin` fetch/push 同址） |
| insteadOf | PASS：`https://github.com/`、`git@github.com:` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`；cnb 同形 |
| 磁盘 | PASS：overlay 108G，可用 100G（>=20G） |
| 隔离 | PASS：clone 带唯一后缀；会话专属 `/tmp` 子目录；未使用共享 checkout |
| 凭据 | 由 capability broker / credential helper 提供；未读取或回显 token |

## 1. 源支核对（ls-remote 与隔离 clone 为准）

| 源支 | 头（ls-remote = 本地 fetch） | 与 beta 关系 | 独有提交 | 冒烟节 | 冲突预判 | 结果 |
|---|---|---|---|---|---|---|
| `fix/merge-bridge-batch-cu-20261220`（6848） | `22e3cd5d692a7c1f713e375a435307dad1077d8b` | merge-base `2ad9ed7`（旧 beta 头）；beta 非祖先（源支多 1 报告提交） | 1：`docs(report): settle MERGE-BRIDGE-CU-DONE ...` | 报告 §3：构建/关键包/CLI/dash/branch cleanup，综合 **PASS** | `git merge-tree --write-tree beta <源支>` rc=0，无冲突 | **合入** |
| `fix/branch-cleanup-batch24c-20261220`（6854） | `8d0707cc7d945d61efb1cc60ac00e3626b5b0263` | merge-base `b2ae06c`（main 头，已是 beta 祖先）；源支多 1 报告提交 | 1：`CLEANUP24C-DONE: branch cleanup batch24c report` | 报告 §7：纯报告；真跑只读 CLI（`ls-remote --heads` heads=118 rc=0；PR refs=41 rc=0） | `git merge-tree --write-tree beta <源支>` rc=0，无冲突 | **合入** |

```
$ git merge-base --is-ancestor b2ae06c HEAD   # main 头
main-tip IS ancestor of beta
```

## 2. 合并记录

```text
BASE_BETA=037e28517844debd1d2406481b05e7c604b6737d
$ git merge --no-ff --no-edit -m "merge(beta): batch CW 6848 fix/merge-bridge-batch-cu-20261220 (MERGE-BRIDGE-CW)" origin/merge-cu
Merge made by the 'ort' strategy.
 reports/merge-bridge-batch-cu-20261220.md | 92 +++++++++++++++++++++++++++++++
 1 file changed, 92 insertions(+)
MERGE_CU_RC=0   # 5f049d3d507ee11087d71d6d0ee66710dd295e89

$ git merge --no-ff --no-edit -m "merge(beta): batch CW 6854 fix/branch-cleanup-batch24c-20261220 (MERGE-BRIDGE-CW)" origin/cl24c
Merge made by the 'ort' strategy.
 reports/branch-cleanup-batch24c-20261220.md  |  96 +++++++++++++++++++++
 reports/branch-cleanup-batch24c-20261220.tsv | 119 +++++++++++++++++++++++++++
 2 files changed, 215 insertions(+)
MERGE_24C_RC=0  # 311553e88641986b78c65cb9f26e58bbf097680a
```

合后相对旧 beta 仅 3 个报告文件：`git diff --stat 037e285..311553e` -> `3 files changed, 307 insertions(+)`。无强解、无代码改动。

## 3. 合后测试与冒烟（目标头 `311553e`，真构建/真测试/真启动/真调用）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | `BUILD_RC=0` | PASS |
| 关键包测试 | `go test ./internal/credgate ./internal/pathmap ./internal/pathrewrite ./internal/mcpbridge ./internal/branchcleanup -count=1` | `ok .../internal/credgate 0.503s`；`ok .../internal/pathmap 0.013s`；`ok .../internal/pathrewrite 0.015s`；`ok .../internal/mcpbridge 0.280s`；`ok .../internal/branchcleanup 1.293s`；`TEST_RC=0` | PASS |
| CLI 真调用 | `go run ./cmd/bridge --help` | 子命令清单正常输出（`bridge dev ...`）；`CLI_HELP_RC=0` | PASS |
| branch cleanup 真删临时 bare 远端分支 | 临时 bare+work 仓（`main` 已 merge `fix/smoke-src`）后：`go run ./cmd/bridge branch cleanup -dir $SESS/smoke-cleanup/work -source fix/smoke-src -merged-into main -json` | `CLEANUP_REAL_RC=0`；JSON：`"status":"deleted"`、`"ok":true`、`"merged":true`、`"deleted":true`、`"verified_absent":true`、`"report_marker":"BRANCH-DELETE-VERIFIED refs/heads/fix/smoke-src"`；事后 bare 远端仅剩 `main` | PASS |

冒烟综合判定：**PASS**。本批为报告合并，无受影响业务模块；仍真跑构建、关键包测试、CLI 与 branch cleanup 删除路径一次覆盖整批。

## 4. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta   # push 前
037e28517844debd1d2406481b05e7c604b6737d  refs/heads/beta
$ git push origin beta:beta
   037e285..311553e  beta -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
311553e88641986b78c65cb9f26e58bbf097680a  refs/heads/beta
```

只成功推 `beta` 一次，未 force，未推 `main`。

## 5. 源支删除尝试与结果

| 源支 | 结果 |
|---|---|
| `fix/merge-bridge-batch-cu-20261220`（6848，已合入） | `git push origin --delete ...` -> ` - [deleted]`，`DELETE_RC=0`；`ls-remote` 复核 0 行 |
| `fix/branch-cleanup-batch24c-20261220`（6854，已合入） | `git push origin --delete ...` -> ` - [deleted]`，`DELETE_RC=0`；`ls-remote` 复核 0 行 |

403 清单：**无**。未使用 `--force`/`-f`/`+refspec`。`main`/`beta`/备份/live/在飞/供 PR 分支均未删。

## 6. 新问题

无。

## 7. 交付核头

- 合后 `beta`：`311553e88641986b78c65cb9f26e58bbf097680a`（已 push 一次并 ls-remote 自核）
- Lane 分支：`fix/merge-bridge-batch-cw-20261220`（本结算报告提交；推送后 ls-remote 自核）
- 源支两枚均已删除并复核 0 行

`MERGE-BRIDGE-CW-DONE`
