# Bridge merge lane CX 结算（6860 merge-CW / 6863 cleanup25 报告 -> beta）

- Lane：`fix/merge-bridge-batch-cx-20261220`；Marker：`MERGE-BRIDGE-CX-DONE`
- 任务：合已结算 6860 `fix/merge-bridge-batch-cw-20261220` / 6863 `fix/branch-cleanup-batch25-20261220` 入 beta。逐支核头 + 祖先/独有 + 冒烟节查收 + 冲突预判；合后目标头冒烟判定；源支删除尝试；只 push beta 一次。
- 隔离目录：`/work/bridge-merge-cx-20261219T225539-24844`（唯一后缀 `merge-cx-20261219T225539-24844`，未使用共享 `/work/bridge`）
- 会话临时目录：`/tmp/lane-cx-20261220`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；未匿名直连 github.com，凭据未入日志/报告）
- 日期：2026-12-19 UTC（分支名窗口 20261220）

## 1. Gate0

| 项 | 证据 | 判定 |
|---|---|---|
| 落点 | hostname `1e488991306d`（12 位 hex，不单独作为沙箱证明）；正面核 `/work` 存在：`drwxr-xr-x 14 root root 4096 Dec 19 22:51 /work` | PASS |
| 非控制面 | 控制面主机为 `hcss-ecs-47d5`（workspace_info），本机不是该主机 | PASS |
| checkout | 在 `/work` 下 clone 并 `git checkout` 成功（`git rev-parse --is-inside-work-tree` 可用） | PASS |
| 磁盘 | `df -h /work /tmp`：overlay 108G，可用 105G（>=20G） | PASS |
| insteadOf | `git config --global --get-regexp insteadOf`：`https://github.com/`、`git@github.com:` -> broker；cnb 同形 | PASS |
| credential.helper | `!cred-git-helper`（global） | PASS |

Gate0 PASS；无 BLOCKED。

## 2. 合入前核验（ls-remote 快照 -> 本地 fetch 头）

ls-remote 快照（合入前）：

```text
311553e88641986b78c65cb9f26e58bbf097680a	refs/heads/beta
af67bd2d6997dcb34e5e1c33ca204bf87e5459f2	refs/heads/fix/branch-cleanup-batch25-20261220
046a7456453a102f29cf1ce281099e4c3f71c460	refs/heads/fix/merge-bridge-batch-cw-20261220
```

本路 lane 分支合入前不存在于远端（无重复合入）；beta 头 `311553e`。

| 源支 | 头（ls-remote = 本地） | 与 beta 关系 | 独有提交 | Marker | 冒烟节 | 冲突预判 | 结果 |
|---|---|---|---|---|---|---|---|
| `fix/merge-bridge-batch-cw-20261220`（6860） | `046a7456453a102f29cf1ce281099e4c3f71c460` | beta 是祖先（0 behind / 1 ahead，merge-base `311553e`） | 1：`docs(report): settle MERGE-BRIDGE-CW-DONE ...` | `MERGE-BRIDGE-CW-DONE` | 报告 §3：构建/关键包/CLI/branch cleanup 真删，综合 **PASS** | `git merge-tree --write-tree beta <源支>` rc=0 | **合入（fast-forward）** |
| `fix/branch-cleanup-batch25-20261220`（6863） | `af67bd2d6997dcb34e5e1c33ca204bf87e5459f2` | beta 非祖先（1 behind / 15 ahead，merge-base `b2ae06c`） | 1 个报告提交（其余提交内容已在 beta，diff 仅报告文件） | `CLEANUP25-DONE` | 报告 §7：纯报告 + 远端 ref 真调用 `ls-remote --heads` rc=0 heads=115 | `git merge-tree --write-tree beta <源支>` rc=0 | **合入（merge commit）** |

两支 diff 均只新增 `reports/` 文件，无业务模块修改。

## 3. 合入

```text
$ git merge --no-edit origin/fix/merge-bridge-batch-cw-20261220
Updating 311553e..046a745
Fast-forward
 reports/merge-bridge-batch-cw-20261220.md | 99 ++++++++++++++++++++++++++++++
 1 file changed, 99 insertions(+)
MERGE_CW_RC=0

$ git merge --no-edit origin/fix/branch-cleanup-batch25-20261220
Merge made by the 'ort' strategy.
 reports/branch-cleanup-batch25-20261220.md  | 221 ++++++++++++++++++++++++++++
 reports/branch-cleanup-batch25-20261220.tsv | 116 +++++++++++++++
 2 files changed, 337 insertions(+)
MERGE_CL25_RC=0
```

备注：第二次 merge 首跑因本隔离 clone 未设 committer identity 报 `fatal: unable to auto-detect email address`（rc=128，非冲突）；仅在本仓库 `git config user.name/user.email` 后重试成功，未改全局配置。

合后本地头：`0323b7b7195a1553db9e5bb602634bf32e2afc60`（`311553e..0323b7b` 仅新增 3 个报告文件，无冲突标记）。

## 4. 合后目标头与冒烟（目标头 `0323b7b`，真构建/真启动/真调用）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | `BUILD_RC=0`（首跑依赖下载超 300s 超时；重跑 real 4m1s，rc=0） | PASS |
| CLI 启动/接口 | `go run ./cmd/bridge --help` | 子命令清单正常输出（`bridge relay/serve/shim/exec/...`）；`CLI_HELP_RC=0` | PASS |
| branch cleanup 接口 | `go run ./cmd/bridge branch cleanup --help` | 正常打印 `-source/-merged-into/-remote/-json/...` 用法；缺必填 `-source` 退出 2（`go run` 映射 `BRANCH_HELP_RC=1`），符合预期 | PASS（接口可达） |

说明：本批仅合入报告文件，无修改的业务模块；仍对目标头真跑构建与 CLI 真调用。冒烟综合判定：**PASS**。

## 5. push 与源支删除

beta 只 push 一次：

```text
$ git push origin beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   311553e..0323b7b  beta -> beta
PUSH_BETA_RC=0

$ git ls-remote origin refs/heads/beta
0323b7b7195a1553db9e5bb602634bf32e2afc60	refs/heads/beta
```

源支删除尝试（合入后逐支执行一次，不重试）：

| 源支 | 命令 | rc | 结果原文 | 事后 ls-remote |
|---|---|---|---|---|
| `fix/merge-bridge-batch-cw-20261220` | `git push origin --delete fix/merge-bridge-batch-cw-20261220` | 0 | ` - [deleted]         fix/merge-bridge-batch-cw-20261220` | 0 行（已不存在） |
| `fix/branch-cleanup-batch25-20261220` | `git push origin --delete fix/branch-cleanup-batch25-20261220` | 0 | ` - [deleted]         fix/branch-cleanup-batch25-20261220` | 0 行（已不存在） |

（前序 cleanup25 报告中的 3x403 为本路之前的历史；本次两枚删除均成功，无 403。）

## 6. 新问题

无。

## 7. 交付核头

- 合后 `beta`：`0323b7b7195a1553db9e5bb602634bf32e2afc60`（已 push 一次并 ls-remote 自核）
- Lane 分支：`fix/merge-bridge-batch-cx-20261220`（本结算报告提交；推送后 ls-remote 自核）

`MERGE-BRIDGE-CX-DONE`
