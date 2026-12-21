# Bridge merge lane CY 结算（6875 merge-CX / 6883 cleanup26 报告 -> beta）

- Lane：`fix/merge-bridge-batch-cy-20261220`；Marker：`MERGE-BRIDGE-CY-DONE`
- 任务：合已结算 6875 `fix/merge-bridge-batch-cx-20261220` / 6883 `fix/branch-cleanup-batch26-20261220` 入 beta。逐支核头 + 祖先/独有 + 冒烟节查收 + 冲突预判；合后目标头冒烟判定；源支删除尝试；只 push beta 一次。
- 隔离目录：`/tmp/merge-cy-20261220-AjXlwM/bridge`（唯一后缀 `merge-cy-20261220-AjXlwM`，未使用共享 `/work/bridge` 工作树）
- 会话临时目录：`/tmp/merge-cy-20261220-AjXlwM`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；未匿名直连 github.com，凭据未入日志/报告）
- 日期：2026-12-19 23:46 UTC（分支名窗口 20261220）

## 1. Gate0

| 项 | 证据 | 判定 |
|---|---|---|
| 落点 | hostname `1e488991306d`（12 位 hex，不单独作为沙箱证明）；正面核 `/work` 存在且目标仓为 git 仓：`git -C /work/bridge rev-parse --show-toplevel` -> `/work/bridge` | PASS |
| 非控制面 | 控制面主机为 `hcss-ecs-47d5`（workspace_info），本机不是该主机 | PASS |
| checkout | 隔离 clone 后 `git checkout`/fetch 成功（`git rev-parse --show-toplevel` 可用） | PASS |
| 磁盘 | `df -h /work`：overlay 108G，可用 94G（>=20G） | PASS |
| insteadOf | `git config --get-regexp 'url\..*\.insteadof'`：github/cnb 的 `https://` 与 `git@` 均 rewrite 到 `code.stickland.top` broker | PASS |
| credential.helper | `!cred-git-helper` | PASS |

Gate0 PASS；无 BLOCKED。

## 2. 合入前核验（ls-remote 快照 -> 本地 fetch 头）

ls-remote 快照（合入前，与本地 fetch 头逐一相等）：

```text
0323b7b7195a1553db9e5bb602634bf32e2afc60	refs/heads/beta
9bb9ab4e82a77a42f6ecc3cff5713417719be352	refs/heads/fix/branch-cleanup-batch26-20261220
bf606504c3957f30f6972ccebd8953cc45d6f323	refs/heads/fix/merge-bridge-batch-cx-20261220
```

本路 lane 分支合入前不存在于远端（无重复合入）；beta 头 `0323b7b`。

| 源支 | 头（ls-remote = 本地） | 与 beta 关系 | 独有提交 | Marker | 冒烟节 | 冲突预判/结果 | 结论 |
|---|---|---|---|---|---|---|---|
| `fix/merge-bridge-batch-cx-20261220`（6875） | `bf606504c3957f30f6972ccebd8953cc45d6f323` | beta 是祖先（0 behind / 1 ahead，merge-base `0323b7b`） | 1：`docs(report): settle MERGE-BRIDGE-CX-DONE ...` | `MERGE-BRIDGE-CX-DONE` | 纯报告支，无代码冒烟节（报告内已注明）；diff 仅 `reports/merge-bridge-batch-cx-20261220.md`（+106） | 无冲突（fast-forward） | **合入** |
| `fix/branch-cleanup-batch26-20261220`（6883） | `9bb9ab4e82a77a42f6ecc3cff5713417719be352` | beta 非祖先（2053 behind / 1 ahead，merge-base `b2ae06c`） | 1 个报告提交（diff 仅报告文件） | `CLEANUP26-DONE` | 纯报告支，无代码冒烟节；diff 仅 `reports/branch-cleanup-batch26-20261220.{md,tsv}`（+139/+118） | 无冲突（ort merge） | **合入** |

两支 diff 均只新增 `reports/` 文件，无业务模块修改，无需代码冒烟节；报告支按规则只合报告文件。

## 3. 合入

```text
$ git merge --no-edit origin/fix/merge-bridge-batch-cx-20261220
Updating 0323b7b..bf60650
Fast-forward
 reports/merge-bridge-batch-cx-20261220.md | 106 ++++++++++++++++++++++++++++++
 1 file changed, 106 insertions(+)
MERGE_CX_RC=0

$ git merge --no-edit origin/fix/branch-cleanup-batch26-20261220
Merge made by the 'ort' strategy.
 reports/branch-cleanup-batch26-20261220.md  | 139 ++++++++++++++++++++++++++++
 reports/branch-cleanup-batch26-20261220.tsv | 118 +++++++++++++++++++++++
 2 files changed, 257 insertions(+)
MERGE_CL26_RC=0
```

合后本地头：`f9a0d1beb7bc69cf8faf29d4d7d7d1978faeecc2`（`0323b7b..f9a0d1b` 仅新增 3 个报告文件，无冲突标记）。

## 4. 合后目标头与冒烟（目标头 `f9a0d1b`，真构建/真启动/真调用）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `GOPROXY=off CGO_ENABLED=0 go build -trimpath -o /tmp/merge-cy-bridge-bin ./cmd/bridge` | `BUILD_RC=0`（首跑默认 GOPROXY 拉模块超 300s 超时；改用本地模块 cache `GOPROXY=off` 重跑 rc=0） | PASS |
| CLI 启动/接口 | `/tmp/merge-cy-bridge-bin --help` | 子命令清单正常输出（`bridge relay/serve/shim/exec/...`）；`CLI_HELP_RC=0` | PASS |
| CLI 版本接口 | `/tmp/merge-cy-bridge-bin version` | 输出 `bridge dev`；`CLI_VERSION_RC=0` | PASS |
| 关键包单测 | `GOPROXY=off go test ./internal/laneinbox/ ./internal/dispatch/` | `ok github.com/stickland1101/bridge/internal/laneinbox 0.235s` / `ok github.com/stickland1101/bridge/internal/dispatch 0.373s` | PASS |

说明：本批仅合入报告文件，无修改的业务模块；仍对合后目标头真跑构建、二进制真启动与关键包测试。冒烟综合判定：**PASS**。

## 5. push 与源支删除

beta 只 push 一次：

```text
$ git push origin beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   0323b7b..f9a0d1b  beta -> beta
PUSH_BETA_RC=0

$ git ls-remote origin refs/heads/beta
f9a0d1beb7bc69cf8faf29d4d7d7d1978faeecc2	refs/heads/beta
```

源支删除尝试（合入后逐支执行一次，不重试）：

| 源支 | 命令 | rc | 结果原文 | 事后 ls-remote |
|---|---|---|---|---|
| `fix/merge-bridge-batch-cx-20261220` | `git push origin --delete fix/merge-bridge-batch-cx-20261220` | 0 | ` - [deleted]         fix/merge-bridge-batch-cx-20261220` | 0 行（已不存在） |
| `fix/branch-cleanup-batch26-20261220` | `git push origin --delete fix/branch-cleanup-batch26-20261220` | 0 | ` - [deleted]         fix/branch-cleanup-batch26-20261220` | 0 行（已不存在） |

本次两枚删除均成功，无 403；源支清理清单为空（两支已删）。

## 6. 新问题

无阻塞新问题。附注：默认 `GOPROXY` 拉模块在本机超 300s（非代码问题），使用本地模块 cache（`GOPROXY=off`）后构建 rc=0。

## 7. 交付核头

- 合后 `beta`：`f9a0d1beb7bc69cf8faf29d4d7d7d1978faeecc2`（已 push 一次并 ls-remote 自核）
- Lane 分支：`fix/merge-bridge-batch-cy-20261220`（本结算报告提交；推送后 ls-remote 自核）

`MERGE-BRIDGE-CY-DONE`
