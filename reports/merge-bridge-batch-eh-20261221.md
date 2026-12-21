# Bridge merge lane EH 结算（接管 7205 merge-EG 冻结批：7201/7198/7131/7111 全 no-op）

MERGE-BRIDGE-EH-DONE

- Lane：`fix/merge-bridge-batch-eh-20261221`；Marker：`MERGE-BRIDGE-EH-DONE`
- Repo：`bridge`；隔离目录：`/work/bridge-mergeeh-0150`（唯一后缀 `0150`，独立 clone）
- 会话临时目录：`/tmp/lane-mergeeh`（`TMPDIR`、构建与冒烟产物）
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经既有 insteadOf broker rewrite；凭据值未入日志/报告）
- 基线：`beta=4dfc4903de7b7ceb963d6b6aa4a361fbe542fe45`；`main=d7847e40723a06cfa32e2fc6a07ec839c2d4918e`（`main` 为 `beta` 祖先）
- 日期：2026-12-20（UTC）

## 0. 批次来源与 7205 merge-EG 冻结判定

本 lane 的派发正文未附独立的源支清单。从控制面 lane inbox 可恢复的唯一清单是 7205 `merge-EG` 的 start 记录：

`/home/collin/.local/state/bridge/lane-inbox/lane-merge-bridge-batch-eg-20261221/1-start-20261220T171531Z.json`

其 summary 原文：

```text
merge-EG 启动：隔离 clone /work/bridge-merge-eg-0103；beta=11e7dd6；待处理 7201 merge-EF 报告支、7198 contains-unknown（已在 beta）、7131/7111（已在 beta，no-op）。
```

- EG 于 `2026-12-20T17:15:31Z` 启动，此后 >25 分钟无 milestone/done/blocked，判定为冻结/疑似僵尸。
- EG start 记录的目标头为 `beta=11e7dd6`。本 lane 复核时 `beta=4dfc490`：
  - `git merge-base --is-ancestor 11e7dd66b56896539fd81d601063745f73dcdcb3 origin/beta` -> `rc=0`
  - `4dfc490` 同时是 7201 EF 报告支 `fix/merge-bridge-batch-ef-20261221` 的 tip。
- 结论：**目标头已推进，按指示不重复合**。本 lane 未重跑 EG 的 merge，也未再次 push `beta`。

## 1. Gate0

| 检查 | 实测 | 判定 |
|---|---|---|
| 落租约宿主 | `hostname=e45883165c6d`（12 位 hex 仅记录，不作单独沙箱证明）；`BRIDGE_TASK_ID=b10f8989`；`BRIDGE_CRED_LEASE=lease-cred-prod-20261214` | PASS（配合下列正面条件） |
| /work | `/work` 存在；`/work/bridge` 为 git 仓（`git rev-parse --show-toplevel`=`/work/bridge`） | PASS |
| 磁盘 | `df -h /work`：overlay 108G，Avail 104G（`>=20G`） | PASS |
| insteadOf | `/tmp/.gitconfig`：`https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` 均 rewrite 到 `https://code.stickland.top/v1/cred/v1/git/git/...`；`credential.helper=!cred-git-helper` | PASS |
| 隔离 | clone 到 `/work/bridge-mergeeh-0150` rc=0；临时目录 `/tmp/lane-mergeeh` | PASS |

Gate0 PASS；未触发 BLOCKED，未绕行匿名 clone。

## 2. 逐支核对（ls-remote / 祖先 / 独有内容）

合前 `beta`：

```text
4dfc4903de7b7ceb963d6b6aa4a361fbe542fe45	refs/heads/beta
```

| 任务/源支 | ls-remote 结果 | 相对 beta | 独有内容 | 处置 |
|---|---|---|---|---|
| 7201 `fix/merge-bridge-batch-ef-20261221` | 存在：`4dfc4903de7b7ceb963d6b6aa4a361fbe542fe45` | 与 beta 同头；`merge-base --is-ancestor` rc=0 | 无（`beta...src` 为空） | **no-op**，不重复合；源支已删（见 §4） |
| 7198 `fix/contains-unknown-5800-6162-20261221` | 0 行（源支已不存在） | `3b0ed235d98bdcd0fdc8bc9e643502921ee90d38` 为 beta 祖先 rc=0 | 无（已被 EF 合入） | **no-op**；源支本已不存在 |
| 7131 `fix/collect-cron-solidify-20261220` | 0 行（源支已不存在） | merge `9b3bc61`、tip `5b087b4` 均为 beta 祖先 rc=0 | 无 | **no-op**；源支本已不存在 |
| 7111 `fix/bridge-lane-notify-mcp-20261220` | 0 行（源支已不存在） | `6e31132`、merge `c8c9d74` 均为 beta 祖先 rc=0 | 无 | **no-op**；源支本已不存在 |

说明：缺失源支对应的 commit 取自 beta 内既有报告（EF 结算、beta-promote-verify2303），并已直接用 `git merge-base --is-ancestor <sha> origin/beta` 复核为 `rc=0`。

冲突跳过：无（本批没有需要试合的非祖先支）。

## 3. 合并与推送

- 本 lane **未执行 merge**：上述四支全部已是 `beta` 祖先或 no-op。
- 本 lane **未 push `beta`/`main`/`crawl`**：`beta` 保持 `4dfc4903de7b7ceb963d6b6aa4a361fbe542fe45`；`main` 保持 `d7847e40723a06cfa32e2fc6a07ec839c2d4918e`。
- 唯一远端写：删除已合入的 7201 源支（§4）；以及推送本 lane 报告分支 `fix/merge-bridge-batch-eh-20261221`。

## 4. 源支删除尝试 / 403 清单

```text
$ git push origin --delete fix/merge-bridge-batch-ef-20261221
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
 - [deleted]         fix/merge-bridge-batch-ef-20261221
DELETE_7201_RC=0

$ git ls-remote --heads origin fix/merge-bridge-batch-ef-20261221
LS_REMOTE_AFTER_RC=0        # 0 行，已删
```

| 源支 | 结果 |
|---|---|
| `fix/merge-bridge-batch-ef-20261221` | 删除成功 rc=0，复核 0 行 |
| `fix/contains-unknown-5800-6162-20261221` | 未尝试（本已不存在） |
| `fix/collect-cron-solidify-20261220` | 未尝试（本已不存在） |
| `fix/bridge-lane-notify-mcp-20261220` | 未尝试（本已不存在） |

403/删除拒绝清单：**无**。

## 5. 冒烟（模块 / 确切命令 / 结果原文 / rc）

本批为 no-op/纯报告，无代码模块变更；仍以 beta 头做构建、关键包测试与真实 CLI 启动。

| 模块 | 确切命令 | 结果原文（脱敏） | rc |
|---|---|---|---|
| 全仓构建 | `go build ./...` | 仅依赖下载提示；`BUILD_RC=0` | 0 |
| 关键包测试 | `go test ./internal/sched ./internal/bridgedb ./internal/dashcollect ./internal/branchcleanup ./internal/lanelledger -count=1` | `ok github.com/stickland1101/bridge/internal/sched 4.325s`；`ok .../internal/bridgedb 4.087s`；`ok .../internal/dashcollect 2.195s`；`ok .../internal/branchcleanup 0.654s`；`ok .../internal/lanelledger 0.720s`；`TEST_RC=0` | 0 |
| CLI 真启动 | `go build -o "$TMPDIR/bridge" ./cmd/bridge && "$TMPDIR/bridge" --help` | `CLI_BUILD_RC=0`；首行 `bridge dev — 通用执行端 / 分流代理`；`CLI_HELP_RC=0` | 0 |

冒烟三态判定：**PASS**（构建、关键包测试、真实 CLI 启动均 rc=0）。FAIL：无；UNKNOWN：无。

## 6. 新问题

- 非阻塞流程缺口：本 lane 派发正文未附源支清单，只能从 7205 `merge-EG` 的 start inbox 恢复；如操作方另有源支，当前沙箱内无可读队列状态可核对。已在 milestone 中提示，需操作方确认。
- 7205 `merge-EG` 冻结（>25 分钟无事件）已按目标头推进判定并接管结算；无重复 merge。
- 本批未遇 broker 520/502、无 403、无冲突。
