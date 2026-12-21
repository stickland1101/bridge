# Bridge merge lane DB 结算（DA / CZ 批次核验 -> beta）

- Lane：`fix/merge-bridge-batch-db-20261220`；Marker：`MERGE-BRIDGE-DB-DONE`
- 任务：ls-remote 核 `fix/merge-bridge-batch-da-20261220`（6908 结算）与 `fix/merge-bridge-batch-cz-20261220`（6903 结算）头/祖先，干净则合入 beta 只 push 一次；本报告推本分支。
- 隔离目录：`/tmp/merge-bridge-db2-cBJRyEbV/repo`（`mktemp -d` 唯一后缀；未写共享工作树）
- 会话临时目录：`/tmp/merge-bridge-db2-cBJRyEbV/tmp`（`TMPDIR` 已 export；Go cache 同目录隔离）
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（既有 insteadOf broker rewrite；未匿名直连、未输出凭据）
- 日期：2026-12-20（UTC）

## 1. Gate0

| 项 | 证据 | 判定 |
|---|---|---|
| 落点 | `hostname`=`1b6cb18087f4`（非控制面主机 `hcss-ecs-47d5`） | PASS |
| `/work` | `/work` 存在且可用；仓库 `/work/bridge` | PASS |
| 磁盘 | `df -h /work`：overlay 108G，可用 107G（>=20G） | PASS |
| insteadOf | `git config --get-regexp 'url\..*insteadOf'`：github/cnb 的 https 与 ssh -> `code.stickland.top` broker | PASS |

Gate0 PASS；无 BLOCKED。

## 2. 合前核验（ls-remote 快照）

```text
98c33fe38c5e25f095914ad45fd54d9344fc2d67  refs/heads/beta
776ce0750035fddd703834b7868d1dc5d8e011d0  refs/heads/fix/merge-bridge-batch-da-20261220
cf1341c0ad56e5c0d528781a61d7edd17d5163ab  refs/heads/fix/merge-bridge-batch-cz-20261220
```

| 源支 | 头 | 与 beta 关系 | 独有提交/内容 | 结算冒烟节 | 冲突预判 | 结论 |
|---|---|---|---|---|---|---|
| `fix/merge-bridge-batch-da-20261220`（6908 结算） | `776ce07` | 已是 beta 祖先（`merge-base` = 源头；`beta..src` 为空） | 0（已全部在 beta） | `reports/merge-bridge-batch-da-20261220.md` §5 真进程冒烟（`bridge relay`+`bridge serve`，`SMOKE_SCRIPT_RC=0`） | 无（无待合内容） | **no-op（已合入）** |
| `fix/merge-bridge-batch-cz-20261220`（6903 结算） | `cf1341c` | 非祖先，领先 beta 1 个提交 | 1：`docs(report): settle MERGE-BRIDGE-CZ-DONE`；仅 `reports/merge-bridge-batch-cz-20261220.md`（+92） | 报告 §4 真构建/关键包/真 CLI（transcript dry-run+apply rc=0，含脱敏结果原文） | 仅新增报告文件，无冲突 | **合入（仅报告）** |

beta 基线：`98c33fe38c5e25f095914ad45fd54d9344fc2d67`。

敏感配置核查：`6752 cleanup19` 的 `.pi/mcp.json` **不在** da/cz 任一分支树中（`git ls-tree -r` 无 `.pi/mcp.json`），本批未合入任何敏感配置。

## 3. 合入

```text
$ git merge --no-edit origin/fix/merge-bridge-batch-da-20261220
Already up to date.
MERGE_DA_RC=0
$ git merge --no-edit origin/fix/merge-bridge-batch-cz-20261220
Updating 98c33fe..cf1341c
Fast-forward
 reports/merge-bridge-batch-cz-20261220.md | 92 ++++++++++++++++++++++++++++++++
MERGE_CZ_RC=0
```

合后 beta 头：`cf1341c0ad56e5c0d528781a61d7edd17d5163ab`。

## 4. 冒烟（目标头 `cf1341c`，真构建/关键测试/真启动/真调用）

| 模块/项 | 确切命令 | 结果原文（脱敏，含 rc） | 判定 |
|---|---|---|---|
| 真构建 | `CGO_ENABLED=0 go build -trimpath -o <iso>/bin-bridge ./cmd/bridge` | `BUILD_RC=0`；产物 28,586,413 bytes | PASS |
| 关键包（整包） | `go test ./cmd/bridge -count=1 -timeout 90s -v` | 首次整包运行在 `TestRunReverseOnlineThenOffboardCleansUp` 挂起，`panic: test timed out after 1m30s`；此前 `RUN=285 PASS=259`，`TEST_RC=1`（无 FAIL 断言，纯超时） | FLAKE（见下） |
| 同一测试单跑（合并头） | `go test ./cmd/bridge -run '^TestRunReverseOnlineThenOffboardCleansUp$' -count=1 -timeout 60s` | `ok github.com/stickland1101/bridge/cmd/bridge 5.770s`；`HEAD_SINGLE_RC=0` | PASS |
| 同一测试单跑（基线 `98c33fe`） | 同上（worktree at `98c33fe`） | `ok github.com/stickland1101/bridge/cmd/bridge 4.492s`；`BASE_SINGLE_RC=0` | PASS |
| 关键包（跳过该 flake） | `go test ./cmd/bridge -skip '^TestRunReverseOnlineThenOffboardCleansUp$' -count=1 -timeout 600s` | `ok github.com/stickland1101/bridge/cmd/bridge 57.742s`；`HEAD_SKIP_RC=0` | PASS |
| 真 CLI 启动 | `<iso>/bin-bridge version` | `bridge dev`；`VERSION_RC=0` | PASS |
| 真 CLI 启动 | `<iso>/bin-bridge --help` | `HELP_RC=0`（用法/子命令清单正常输出） | PASS |
| 真调用 | `<iso>/bin-bridge transcript archive -root <iso>/transcript-fixture` | `summary mode=dry-run ... scanned=0 candidates=0 archived=0 ... errors=0`；`TRANSCRIPT_DRYRUN_RC=0` | PASS |

冒烟综判：**PASS**。整包唯一一次挂起在既有测试 `TestRunReverseOnlineThenOffboardCleansUp`（同测试单跑在合并头与基线均通过，跳过该测试整包通过；本批相对 beta 仅新增报告文件，无代码差异），判定为整包并发下的既有 flake，非本批引入。

## 5. push 与源支删除

beta 只 push 一次：

```text
$ git push origin beta
   98c33fe..cf1341c  beta -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta
cf1341c0ad56e5c0d528781a61d7edd17d5163ab  refs/heads/beta
```

源支删除尝试（合入后逐支一次，不重试）：

| 源支 | 命令 | rc | 结果原文 | 事后 ls-remote |
|---|---|---|---|---|
| `fix/merge-bridge-batch-da-20261220` | `git push origin --delete fix/merge-bridge-batch-da-20261220` | 0 | ` - [deleted]         fix/merge-bridge-batch-da-20261220` | 0 行 |
| `fix/merge-bridge-batch-cz-20261220` | `git push origin --delete fix/merge-bridge-batch-cz-20261220` | 0 | ` - [deleted]         fix/merge-bridge-batch-cz-20261220` | 0 行 |

无 403；清理清单为空（两支已删）。

## 6. 新问题

- 既有 flake：`TestRunReverseOnlineThenOffboardCleansUp` 在 `go test ./cmd/bridge` 整包并发下曾挂起 90s 超时；单跑（合并头/基线）与跳过该测试的整包均通过。与本批报告-only 合并无关，建议后续源 lane 单独修整包隔离/超时。
- 环境：作业期间发生一次会话迁移（网关错误，`/tmp` 丢失），已在新隔离目录 `/tmp/merge-bridge-db2-cBJRyEbV` 以磁盘/远端现状续做；checkpoint 分支此前已推送（`abf434e`）。非代码问题。

`MERGE-BRIDGE-DB-DONE`
