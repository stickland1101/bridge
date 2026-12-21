# Bridge merge lane CN 结算（6777 cleanup21 + 6776 merge-CL -> beta）

- Lane：`fix/merge-bridge-batch-cn-20261220`；Marker：`MERGE-BRIDGE-CN-DONE`
- 任务：核对 6777（`fix/branch-cleanup-batch21-20261220`）与 6776（`fix/merge-bridge-batch-cl-20261220`）结算分支头/冒烟节；祖先核后合入 `beta` 并仅 push 一次；合后关键包测试与真启动冒烟；源支删除尝试。
- 隔离目录：`/work/bridge-cn-20261219T174811Z-28712`（唯一后缀，未使用共享 checkout）
- 会话临时目录：`/tmp/bridge-cn-bridge-cn-20261219T174811Z-28712`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；未匿名直连 GitHub，凭据未入日志/报告）

## 0. Gate0

| 项 | 结果 |
|---|---|
| 宿主/租约 | `BRIDGE_CRED_LANE=ce2ac62f`、`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；hostname `60dcc9055a6f`（12 位 hex，仅记录，不单独作为沙箱证明） |
| `/work/bridge` | PASS：git 仓，`git status` 正常 |
| remote | PASS：broker URL（见上） |
| insteadOf | PASS：`https://github.com/`、`git@github.com:` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`；cnb 同形 |
| 磁盘 | PASS：overlay 108G，可用 105G（>=20G） |
| 凭据 | 由 capability broker/credential helper 提供；未读取或回显 token |

## 1. 源支核对（ls-remote 为准）

| 源支 | ls-remote 头 | 与 beta 关系 | 冒烟节 | 结果 |
|---|---|---|---|---|
| `fix/branch-cleanup-batch21-20261220`（6777） | `9e4c8847da8364b8750571416310dc9849f7b75a` | 非 beta 祖先；merge-base `d8dbf4c`；独有 2 提交，仅 2 个 reports 文件 | 有：§8 纯报告，真跑 `ls-remote` CLI（bridge rc=0 heads=109；其余四仓 403） | **合入**（merge-tree rc=0，tree `4fd99721dacce3601dcc5a23ce2840c699da8c95`） |
| `fix/merge-bridge-batch-cl-20261220`（6776） | `a7cc59034f872a91bf44bfe103445755fa58761c` | 非 beta 祖先；父 `0000f96` 已在 beta；独有 1 提交，仅 `reports/merge-bridge-batch-cl-20261220.md` | 有：§3 合后冒烟 PASS（构建/关键包/dash 真启动/cleanup CLI） | **合入**（merge-tree rc=0，tree `54d521051cc2d85714a93f8eb0b73f4ef765dbc7`） |

排除：`6766`（merge-CM 在飞，beta 起点 `2282616` 已是 `MERGE-BRIDGE-CM` 的合并提交）未重复合入。

## 2. 合并记录

```text
BASE_BETA=2282616af99e666c7e880562d0d7ac147ebb43ce
git merge --no-ff --no-edit -m "merge(beta): batch CN 6777 fix/branch-cleanup-batch21-20261220 (MERGE-BRIDGE-CN)" origin/fix/branch-cleanup-batch21-20261220
Merge made by the 'ort' strategy.  MERGE_C21_RC=0   # 56c068a
git merge --no-ff --no-edit -m "merge(beta): batch CN 6776 fix/merge-bridge-batch-cl-20261220 (MERGE-BRIDGE-CN)" origin/fix/merge-bridge-batch-cl-20261220
Merge made by the 'ort' strategy.  MERGE_CL_RC=0    # c55223f
```

无冲突、无强解。

## 3. 合后测试与冒烟（目标头 `c55223f`，真构建/真调用/真启动）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 无错误输出，`BUILD_RC=0` | PASS |
| 关键包测试 | `env -u BRIDGE_SESSION_TMP go test ./internal/branchcleanup ./cmd/bridge ./internal/sched ./internal/router -count=1` | `ok .../internal/branchcleanup 1.307s`；`ok .../cmd/bridge 58.645s`；`ok .../internal/sched 5.878s`；`ok .../internal/router 7.957s`；`TEST_RC=0` | PASS |
| branch cleanup CLI（真删本地 bare 远端分支） | 临时 bare+work 仓（main 已 merge `fix/smoke-src`）后：`$SESS/bin/bridge branch cleanup -dir $SESS/smoke-cleanup/work -source fix/smoke-src -merged-into main -json` | `CLEANUP_CLI_RC=0`；JSON：`"status":"deleted"`、`"ok":true`、`"merged":true`、`"deleted":true`、`"verified_absent":true`、`"report_marker":"BRANCH-DELETE-VERIFIED refs/heads/fix/smoke-src"`；事后 bare 远端仅剩 `main` | PASS |
| dash 真启动/接口 | `$SESS/bin/bridge dash -listen 127.0.0.1:43203 -interval 1 -history 5 -procs 0 -agents=false -config $SESS/smoke-dash/backends.json`；`curl .../healthz`；`curl .../api/state?full=1` | `SMOKE_DASH port=43203 healthz_http=200`；`state_http=200`；state `{"ts":...,"rev":1,"version":"vdev","backends":[],...}`；启动日志 `bridge dash 已启动: http://127.0.0.1:43203/`；`dash_kill_rc=0`、`RESIDUAL=no` | PASS |

冒烟综合判定：**PASS**。本批为纯报告合并，无 Go 模块修改，仍在合后目标头真跑构建、关键包测试、cleanup CLI 与真实 dash 启动。

## 4. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta   # push 前
2282616af99e666c7e880562d0d7ac147ebb43ce  refs/heads/beta
$ git push origin HEAD:beta
   2282616..c55223f  HEAD -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
c55223f8145d18e0565e19257f49369a6be7af45  refs/heads/beta
```

只成功推 `beta` 一次，未 force，未推 `main`。

## 5. 源支删除尝试与结果

```text
$ git push origin --delete fix/branch-cleanup-batch21-20261220
 - [deleted]         fix/branch-cleanup-batch21-20261220      DELETE_RC=0
$ git push origin --delete fix/merge-bridge-batch-cl-20261220
 - [deleted]         fix/merge-bridge-batch-cl-20261220       DELETE_RC=0
$ git ls-remote --heads origin <both refs>   # 复核
（0 行）LS_RC=0
```

403 清单：无。未使用 `--force`/`-f`/`+refspec`。

## 6. 新问题

无新增问题。

## 7. 交付核头

- 合后 beta：`c55223f8145d18e0565e19257f49369a6be7af45`（已 push 一次并 ls-remote 自核）
- Lane 分支：`fix/merge-bridge-batch-cn-20261220`

`MERGE-BRIDGE-CN-DONE`
