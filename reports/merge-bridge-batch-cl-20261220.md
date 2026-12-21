# Bridge merge lane CL 结算（6764 cleanup20 -> beta）

- Lane：`fix/merge-bridge-batch-cl-20261220`；Marker：`MERGE-BRIDGE-CL-DONE`
- 任务：核对 6764（`fix/branch-cleanup-batch20-20261220`）结算分支头/冒烟节；祖先核后合入 `beta` 并仅 push 一次；合后关键包冒烟；源支删除尝试。
- 隔离目录：`/work/bridge-cl-0b70b65f-20261219-1730`（唯一后缀，未用共享 checkout）
- 会话临时目录：`/tmp/lane-merge-bridge-batch-cl-0b70b65f-20261219-1730`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；未匿名直连 GitHub，凭据未入日志/报告）

## 0. Gate0

| 项 | 结果 |
|---|---|
| 宿主/租约 | `BRIDGE_CRED_LANE=0b70b65f`、`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；hostname `ade2293a8574`（12 位 hex，仅记录，不单独作为沙箱证明） |
| `/work/bridge` | PASS：`git rev-parse --is-inside-work-tree` = true |
| remote | PASS：broker URL（见上） |
| insteadOf | PASS：`https://github.com/`、`git@github.com:` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`；cnb 同形 |
| 磁盘 | PASS：overlay 108G，可用约 99G（>=20G） |
| 凭据 | 由 capability broker/credential helper 提供；未读取或回显 token |

说明：全局 `http.<broker>.extraheader` 含过期静态 Bearer，会让 git 直接 403（已知问题，CK2 报告已记录）。本 lane 全程用
`git -c http.https://code.stickland.top.extraheader= ...` 让 credential helper 生效，未把凭据写入日志/报告。

## 1. 结算支核对（6764 cleanup20）

| 项 | 实测 |
|---|---|
| 分支 | `fix/branch-cleanup-batch20-20261220` |
| ls-remote 头 | `96994460b0d81b89ba043115530e02b372e33510`（本地 `origin/...` 与远端一致） |
| 结算报告 | `reports/branch-cleanup-batch20-20261220.md`（marker `CLEANUP20-DONE`） |
| 冒烟节 | 有节但无功能冒烟：原文 `No functional changes, so no functional smoke test performed.` / `Git operations verified.`；按规则纯报告可注明无冒烟，本 lane 在合后补做关键路径冒烟 |
| merge-base / 祖先 | merge-base `d8dbf4c3f18d4af72b8efc6891c56318ec0991ac`；该支非 `beta` 祖先（rc=1），`beta` 亦非其祖先（rc=1） |
| 独有提交 / 变更 | 1 提交（`9699446`）；`git diff --stat beta...支` = 仅 `reports/branch-cleanup-batch20-20261220.md` 18 行新增 |
| merge-tree 预演 | rc=0，无冲突（tree `1468a8ebdf97b443ebec9dd34fd31505416d51c8`） |
| 处置 | **合入**（纯报告；源支头/报告/marker 齐全，无冲突） |

## 2. 合并记录

```text
git fetch origin refs/heads/beta          # 合前最新 beta = 9b88019eb44abd44dfe45ad48d80814cc2b1c4cc
git checkout -B beta origin/beta
git merge --no-ff --no-edit -m "merge(beta): batch CL 6764 fix/branch-cleanup-batch20-20261220 (MERGE-BRIDGE-CL)" origin/fix/branch-cleanup-batch20-20261220
```

首次 merge 报 `Unable to write index.`，重试一次成功：`Merge made by the 'ort' strategy.`；
merge commit `0000f962b2ae6491f29de745564005de2ace53e2`（父 `9b88019`、`9699446`），无冲突、无强解。

## 3. 合后冒烟（目标头 `0000f96`，真构建/真调用/真启动）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 无错误输出，`BUILD_RC=0` | PASS |
| 关键包测试（含 branchcleanup 与修改 CLI） | `env -u BRIDGE_SESSION_TMP go test ./internal/branchcleanup ./cmd/bridge ./internal/sched ./internal/router -count=1` | `ok .../internal/branchcleanup 3.137s`；`ok .../cmd/bridge 62.592s`；`ok .../internal/sched 4.942s`；`ok .../internal/router 7.999s`；`TEST_RC=0` | PASS |
| branch cleanup CLI（真删本地 bare 远端分支） | 临时 bare+work 仓（main 已 merge `fix/smoke-src`）后：`$SESS/bin/bridge branch cleanup -dir $SESS/smoke-cleanup/work -source fix/smoke-src -merged-into main -json` | `CLEANUP_CLI_RC=0`；JSON：`"status":"deleted"`、`"ok":true`、`"merged":true`、`"deleted":true`、`"verified_absent":true`、`"report_marker":"BRANCH-DELETE-VERIFIED refs/heads/fix/smoke-src"`；事后 bare 远端仅剩 `main` | PASS |
| dash 真启动/接口 | `$SESS/bin/bridge dash -listen 127.0.0.1:59375 -interval 1 -history 5 -procs 0 -agents=false -config $SESS/smoke-dash/backends.json`；`curl .../healthz`；`curl .../api/state?full=1` | `SMOKE_DASH port=59375 healthz_http=200`；`state_http=200`；state `{"ts":...,"rev":1,"version":"vdev","backends":[],...}`；启动日志 `bridge dash 已启动: http://127.0.0.1:59375/`；`dash_wait_rc=0`、`RESIDUAL=no` | PASS |

冒烟综合判定：**PASS**。本批为纯报告合并，无 Go 模块修改，仍在合后目标头真跑构建、关键包测试、branch cleanup CLI 与真实 dash 启动。

## 4. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta   # push 前
9b88019eb44abd44dfe45ad48d80814cc2b1c4cc  refs/heads/beta
$ git push origin HEAD:beta
   9b88019..0000f96  HEAD -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
0000f962b2ae6491f29de745564005de2ace53e2  refs/heads/beta
```

只成功推 `beta` 一次，未 force，未推 `main`。

## 5. 源支删除尝试与 403 清单

```text
$ git push origin --delete fix/branch-cleanup-batch20-20261220
 - [deleted]         fix/branch-cleanup-batch20-20261220
DELETE_RC=0 ; ls-remote 复核 0 行
```

403 清单：无（源支删除成功，未使用 `--force`/`-f`/`+refspec`）。

## 6. 新问题

无新增问题。已知项：全局过期 `http.<broker>.extraheader` 会导致 403（CK2 已报告，本 lane 用 credential helper 覆盖规避）；merge 时一次瞬时 `Unable to write index.`，重试成功，无影响。

## 7. 交付核头

- 合后 beta：`0000f962b2ae6491f29de745564005de2ace53e2`（已 push 一次并 ls-remote 自核）
- Lane 分支：`fix/merge-bridge-batch-cl-20261220`

`MERGE-BRIDGE-CL-DONE`
