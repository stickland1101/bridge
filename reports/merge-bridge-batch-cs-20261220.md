# Bridge merge lane CS 结算（6804 merge-CP2 / 6810 cleanup23 -> beta）

- Lane：`fix/merge-bridge-batch-cs-20261220`；Marker：`MERGE-BRIDGE-CS-DONE`
- 任务：核对 6804（merge-CP2）与 6810（cleanup23）结算头/冒烟节（缺冒烟不合）；6816（merge-CR）在飞，先 fetch 核祖先、不重复其内容；6752（cleanup19）带 `.pi/mcp.json` 敏感配置未清，严禁合。祖先核后合 `beta` 且只 push 一次；push 被拒则 fetch/rebase 重试；冲突跳过；合后 go test 相关包 + 真启动/CLI 冒烟判定 PASS/FAIL/UNKNOWN；源支删除尝试列明。
- 隔离目录：`/work/bridge-cs-20261219T200939Z-6194`（唯一后缀，未使用共享 checkout）
- 会话临时目录：`/tmp/.pi/agent/sessions/tmp/cs-20261219T200939Z-6194`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；未匿名直连 github.com，凭据未入日志/报告）
- Trace：`7aa37a7e`

## 0. Gate0

| 项 | 结果 |
|---|---|
| 宿主/租约 | `BRIDGE_CRED_LANE=7aa37a7e`、`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；hostname `f35b8fff820f`（12 位 hex，仅记录，不单独作为沙箱证明） |
| `/work/bridge` | PASS：`git rev-parse --is-inside-work-tree` -> `true` |
| remote | PASS：broker URL（见上） |
| insteadOf | PASS：`https://github.com/`、`git@github.com:` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`；cnb 同形 |
| 磁盘 | PASS：overlay 108G，可用 107G（>=20G） |
| 凭据 | 由 capability broker/credential helper 提供；未读取或回显 token |

## 1. 源支核对（ls-remote 与隔离 clone 为准）

| 源支 | 头（ls-remote） | 与 beta 关系 | 结算头/冒烟节 | 结果 |
|---|---|---|---|---|
| `fix/merge-bridge-batch-cp2-20261220`（6804 merge-CP2） | `ff96102c033f633c031746949ae31f695aba20eb` | `beta` 祖先（经 `4724f1d` 合入，`ff96102` 结算） | 头：`# Bridge merge lane CP2 结算` + `MERGE-BRIDGE-CP2-DONE`；§3 真跑 `go build ./...` 与 4 个关键包测试，PASS | **NO-OP**，未重复其内容 |
| `fix/branch-cleanup-batch23-20261220`（6810 cleanup23） | `77b1ef674da8f3229d312a37f59f55ac0a984085` | 非祖先；merge-base `d8dbf4c`；独有 2 提交，仅 `reports/` 两文件 | 头：`# CLEANUP23-DONE`；§7 真跑只读 CLI `git ls-remote --heads origin`（rc=0 heads=110）与 `refs/pull/*/head`（rc=0 pr_refs=40） | **合入** `08aee0b`（ort，rc=0） |
| `fix/merge-bridge-batch-cr-20261220`（6816 merge-CR，在飞） | `abe8945ecc71f0cde68db8f1c0dc264a9dab0664` | 非祖先，但仅比 `beta` 多 1 个结算提交；其实体合并 `09ab116`/`9bde830` 已在 `beta` | 在飞 lane 的结算报告 | **NO-OP**，未重复其内容，未删其分支 |
| `fix/branch-cleanup-batch19-20261220`（6752 cleanup19） | `039a4a7d878c3c7d57182c7f5cd9becfc1ebf1b3` | 非祖先；独有 1 提交 | 含 `.pi/mcp.json`（+22 行）敏感配置，未清理 | **严禁合**：未合、未读其配置内容、未删分支 |

## 2. 合并记录

```text
BASE_BETA=9bde83008ed56ec3fab2f70d6dc25b581f4caf3f
git merge --no-ff --no-edit -m "merge(beta): batch CS 6810 fix/branch-cleanup-batch23-20261220 (MERGE-BRIDGE-CS)" origin/fix/branch-cleanup-batch23-20261220
Merge made by the 'ort' strategy.
 reports/branch-cleanup-batch23-20261220.md  |  94 +++++++++++++++++++++
 reports/branch-cleanup-batch23-20261220.tsv | 111 +++++++++++++++++++++++++++++
 2 files changed, 205 insertions(+)
MERGE_RC=0   # 08aee0b
```

无冲突、无强解；源支只新增 `reports/` 两个结算文件。

## 3. 合后测试与冒烟（目标头 `08aee0b`，真构建/真测试/真启动/真调用）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 无错误输出，`BUILD_RC=0` | PASS |
| 关键包测试 | `go test ./internal/branchcleanup ./cmd/bridge ./internal/sched ./internal/router -count=1` | `ok .../internal/branchcleanup 1.309s`；`ok .../cmd/bridge 44.848s`；`ok .../internal/sched 3.352s`；`ok .../internal/router 7.625s`；`TEST_RC=0` | PASS |
| dash 真启动/接口 | `$SESS/bin/bridge dash -listen 127.0.0.1:44124 -interval 1 -history 5 -procs 0 -agents=false -config $SESS/smoke-dash/backends.json`；`curl .../healthz`；`curl .../api/state?full=1` | `healthz_http=200` body `{"ok":true}`；`state_http=200` state `{"ts":1797711410,"rev":2,"version":"vdev","backends":[]...}`；启动日志 `bridge dash 已启动: http://127.0.0.1:44124/`；`dash_kill_rc=0`，进程已退出（`RESIDUAL=no`，pid 复核 gone） | PASS |
| branch cleanup CLI（真删临时 bare 远端分支） | 临时 bare+work 仓（`main` 已 merge `fix/smoke-src`）后：`$SESS/bin/bridge branch cleanup -dir $SESS/smoke-cleanup/work -source fix/smoke-src -merged-into main -json` | `CLEANUP_CLI_RC=0`；JSON：`"status":"deleted"`、`"ok":true`、`"merged":true`、`"deleted":true`、`"verified_absent":true`、`"report_marker":"BRANCH-DELETE-VERIFIED refs/heads/fix/smoke-src"`；事后 bare 远端仅剩 `main` | PASS |

冒烟综合判定：**PASS**。本批为纯报告合并，无 Go 模块修改，仍在合后目标头真跑构建、关键包测试、dash 真启动与 cleanup CLI。

## 4. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta   # push 前
9bde83008ed56ec3fab2f70d6dc25b581f4caf3f  refs/heads/beta
$ git push origin HEAD:beta
   9bde830..08aee0b  HEAD -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
08aee0b2416a8a90b7cdc22178e6b3d463f03cef  refs/heads/beta
```

只成功推 `beta` 一次，未 force，未推 `main`。

## 5. 源支删除尝试与结果

| 源支 | 结果 |
|---|---|
| `fix/branch-cleanup-batch23-20261220`（6810，已合入） | `git push origin --delete ...` -> ` - [deleted]`，`DELETE_RC=0`；复核 `ls-remote` 0 行，`LS_RC=0` |
| `fix/merge-bridge-batch-cp2-20261220`（6804） | 已合入 beta，但非本 lane 所有（在飞 lane 分支），未删 |
| `fix/merge-bridge-batch-cr-20261220`（6816） | 在飞 lane 分支，本 lane 未重复其内容，未删 |
| `fix/branch-cleanup-batch19-20261220`（6752） | 严禁合（含未清理的 `.pi/mcp.json`），未删 |

403 清单：无。未使用 `--force`/`-f`/`+refspec`。

## 6. 新问题

- 环境事件（非产品问题）：本 lane 前段一次网关错误触发会话迁移，原隔离目录 `/work/bridge-cs-20261219T192856Z-999590` 的 `.git` 在恢复后丢失（恢复包 work.patch/untracked.txt 均为 0 字节）；当时无任何推送，已在新隔离目录重做本地合并与验证。
- 无其它新增问题。

## 7. 交付核头

- 合后 `beta`：`08aee0b2416a8a90b7cdc22178e6b3d463f03cef`（已 push 一次并 ls-remote 自核）
- Lane 分支：`fix/merge-bridge-batch-cs-20261220`
- 源支 `fix/branch-cleanup-batch23-20261220` 已删除并复核 0 行

`MERGE-BRIDGE-CS-DONE`
