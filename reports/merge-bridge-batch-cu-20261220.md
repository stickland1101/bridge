# Bridge merge lane CU 结算（6836 cleanup19 审计报告 -> beta；6839 merge-CT 未结算）

- Lane：`fix/merge-bridge-batch-cu-20261220`；Marker：`MERGE-BRIDGE-CU-DONE`
- 任务：6836 核对并合 `fix/cleanup19-mcpjson-audit-20261220`（先 ls-remote 核头 + 冒烟节；含敏感配置内容则不合、只报告点名）；6839 `merge-bridge-CT` 已结算才合其报告支，未结算不等待。逐支祖先核，合后目标头测试/CLI 真调用冒烟，源支删除尝试，保护分支不删。
- 隔离目录：`/work/bridge-cu-1797715489-40540`（唯一后缀，未使用共享 checkout）
- 会话临时目录：`/tmp/bridge-cu-1797715489-40540`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；未匿名直连 github.com，凭据未入日志/报告）
- Trace：`6085a121`

## 0. Gate0

| 项 | 结果 |
|---|---|
| 宿主/租约 | `BRIDGE_CRED_LANE=6085a121`、`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；hostname `ef216e68a7f1`（12 位 hex，仅记录，不单独作为沙箱证明） |
| `/work/bridge` | PASS：`git rev-parse --is-inside-work-tree` -> `true` |
| remote | PASS：broker URL（见上） |
| insteadOf | PASS：`https://github.com/`、`git@github.com:` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`；cnb 同形 |
| 磁盘 | PASS：overlay 108G，可用 104G（>=20G） |
| 凭据 | 由 capability broker / credential helper 提供；未读取或回显 token |

## 1. 源支核对（ls-remote 与隔离 clone 为准）

| 源支 | 头（ls-remote） | 与 beta 关系 | 结算头/冒烟节 | 结果 |
|---|---|---|---|---|
| `fix/cleanup19-mcpjson-audit-20261220`（6836） | `595d56c12821007d0115193599b250651e82d72b`（与本地 fetch 一致） | `beta` 为祖先（merge-base=`08aee0b`）；分支另含 main 领先 beta 的 3 个提交 `b2ae06c`/`a0402f9`/`e831610` 及 1 个报告提交 | 头提交 `report(cleanup19): audit .pi/mcp.json credential exposure (BLOCK, no beta merge)`；冒烟节原文“纯文档/报告，无冒烟” | **合入**（见下） |
| `merge-bridge-CT`（6839） | `git ls-remote --heads origin` 无 `fix/merge-bridge-batch-ct*` / CT 分支 | 无分支 | 未结算 | **不等待**，无可合报告支 |

6836 敏感内容核对：该支相对 beta 只新增 `reports/cleanup19-mcpjson-audit-20261220.md` 一个报告文件（另有 main 既有代码提交）；报告只出现键名与“疑似凭据：是”，值未回显，未含 `.pi/mcp.json` 或任何 token 值。报告自身的 **BLOCK** 结论针对被审计支 `fix/branch-cleanup-batch19-20261220`，该支未合、未读其配置内容。

## 2. 合并记录

```text
BASE_BETA=08aee0b2416a8a90b7cdc22178e6b3d463f03cef
git merge --no-ff --no-edit -m "merge(beta): batch CU 6836 fix/cleanup19-mcpjson-audit-20261220 (MERGE-BRIDGE-CU)" origin/fix/cleanup19-mcpjson-audit-20261220
Merge made by the 'ort' strategy.
 16 files changed, 1905 insertions(+), 100 deletions(-)
MERGE_RC=0   # 2ad9ed70b22a77f801f674aba8fe9bbbcc5a9781
```

`git merge-tree --write-tree beta <源支>` rc=0，无冲突、无强解。因源支基于 main，合入同时带入 main 领先 beta 的 3 个提交（beta 合后内容树等于源支头）。

## 3. 合后测试与冒烟（目标头 `2ad9ed7`，真构建/真测试/真启动/真调用）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 仅依赖下载输出，`BUILD_RC=0` | PASS |
| 关键包测试 | `go test ./internal/credgate ./internal/pathmap ./internal/pathrewrite ./internal/mcpbridge -count=1` | `ok .../internal/credgate 1.173s`；`ok .../internal/pathmap 0.021s`；`ok .../internal/pathrewrite 0.013s`；`ok .../internal/mcpbridge 0.363s`；`TEST_RC=0` | PASS |
| acp-remote 测试（宿主环境） | `go test ./cmd/acp-remote -count=1` | 仅 `--- FAIL: TestEnvPairsForSessionTmpFallback (0.00s)`：`回退环境 = []string{"A=1", "TMPDIR=/tmp/.pi/agent/sessions/tmp", "BRIDGE_SESSION_TMP=/tmp/.pi/agent/sessions/tmp"}, want []string{"A=1", "TMPDIR=/tmp"}`；`TEST_RC=1` | 环境致 FAIL（非产品回归） |
| acp-remote 测试（清宿主变量） | `env -u BRIDGE_SESSION_TMP TMPDIR=/tmp go test ./cmd/acp-remote -count=1` | `ok github.com/stickland1101/bridge/cmd/acp-remote 93.709s`；`TEST_CLEAN_RC=0` | PASS |
| CLI 真调用 | `bridge --help` | 子命令清单正常输出，`CLI_HELP_RC=0` | PASS |
| dash 真启动/接口 | `bridge dash -listen 127.0.0.1:42470 -interval 1 -history 5 -procs 0 -agents=false -config $SESS/smoke-dash/backends.json`；`curl .../healthz`；`curl .../api/state?full=1` | `healthz_http=200` body `{"ok":true}`；`state_http=200`，state 含 `{"ts":...,"rev":1,"version":"vdev","backends":[...]}`；`dash_kill_rc=0`，进程复核 `RESIDUAL=no` | PASS |
| branch cleanup CLI（真删临时 bare 远端分支） | 临时 bare+work 仓（`main` 已 merge `fix/smoke-src`）后：`bridge branch cleanup -dir $SESS/smoke-cleanup/work -source fix/smoke-src -merged-into main -json` | `CLEANUP_CLI_RC=0`；JSON：`"status":"deleted"`、`"ok":true`、`"merged":true`、`"deleted":true`、`"verified_absent":true`、`"report_marker":"BRANCH-DELETE-VERIFIED refs/heads/fix/smoke-src"`；事后 bare 远端仅剩 `main` | PASS |

冒烟综合判定：**PASS**（acp-remote 唯一失败已定位为宿主 `BRIDGE_SESSION_TMP`/`TMPDIR` 继承，清变量后整包通过）。本批为报告合并，无业务代码修改。

## 4. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta   # push 前
08aee0b2416a8a90b7cdc22178e6b3d463f03cef  refs/heads/beta
$ git push origin beta:beta
   08aee0b..2ad9ed7  beta -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
2ad9ed70b22a77f801f674aba8fe9bbbcc5a9781  refs/heads/beta
```

只成功推 `beta` 一次，未 force，未推 `main`。

## 5. 源支删除尝试与结果

| 源支 | 结果 |
|---|---|
| `fix/cleanup19-mcpjson-audit-20261220`（6836，已合入） | `git push origin --delete ...` -> ` - [deleted]`，`DELETE_RC=0`；复核 `ls-remote` 0 行，`LS_RC=0` |
| `merge-bridge-CT`（6839） | 远端无对应分支（未结算），无可删 |
| `fix/branch-cleanup-batch19-20261220`（被审计支） | 未合（报告 BLOCK），未删 |

403 清单：无。未使用 `--force`/`-f`/`+refspec`。`main`/`beta`/备份/live/在飞/供 PR 分支均未删。

## 6. 新问题

- 非产品（测试隔离）：`cmd/acp-remote` 的 `TestEnvPairsForSessionTmpFallback` 直接继承宿主 `BRIDGE_SESSION_TMP`/`TMPDIR`，在 lane 会话环境中会误报失败；建议测试内显式 `t.Setenv`/清空这两个变量。清变量后整包 PASS。
- 观察（非阻塞）：6836 报告支基于 `main` 而非 `beta`，合入时连带 main 领先的 3 个提交进入 beta；beta 原为 main 祖先，合后无冲突且内容等于源支头。
- 无其它新增问题。

## 7. 交付核头

- 合后 `beta`：`2ad9ed70b22a77f801f674aba8fe9bbbcc5a9781`（已 push 一次并 ls-remote 自核）
- Lane 分支：`fix/merge-bridge-batch-cu-20261220`（本结算报告提交）
- 源支 `fix/cleanup19-mcpjson-audit-20261220` 已删除并复核 0 行；6839 无分支、未等待

`MERGE-BRIDGE-CU-DONE`
