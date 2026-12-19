# Bridge merge lane CR 结算（6806 merge-CQ + 6789 merge-CN -> beta）

- Lane：`fix/merge-bridge-batch-cr-20261220`；Marker：`MERGE-BRIDGE-CR-DONE`
- 任务：核对并合入 6806（`fix/merge-bridge-batch-cq-20261220`）、6792（`fix/branch-cleanup-batch22-20261220`）、6789（`fix/merge-bridge-batch-cn-20261220`，结算头与冒烟节；缺冒烟不合）；6804（merge-CP2）在飞不重复；6752（cleanup19）带 `.pi/mcp.json` 敏感配置未清，严禁合。祖先核后合 `beta` 且只 push 一次；合后关键包测试与真启动/CLI 冒烟；源支删除尝试列明。
- 隔离目录：`/work/bridge-cr-20261219T191129Z-630073`（唯一后缀，未使用共享 checkout）
- 会话临时目录：`/tmp/bridge-cr-20261219T191129Z-630073`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；未匿名直连 github.com，凭据未入日志/报告）
- Trace：`38ae280e`

## 0. Gate0

| 项 | 结果 |
|---|---|
| 宿主/租约 | `BRIDGE_CRED_LANE=38ae280e`、`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；hostname `f35b8fff820f`（12 位 hex，仅记录，不单独作为沙箱证明） |
| `/work/bridge` | PASS：git 仓，remote 与 insteadOf 已先查 |
| remote | PASS：broker URL（见上） |
| insteadOf | PASS：`https://github.com/`、`git@github.com:` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`；cnb 同形 |
| 磁盘 | PASS：overlay 108G，可用 102G（>=20G） |
| 凭据 | 由 capability broker/credential helper 提供；未读取或回显 token |

## 1. 源支核对（ls-remote 与隔离 clone 为准）

| 源支 | 头 | 与 beta 关系 | 冒烟节 | 结果 |
|---|---|---|---|---|
| `fix/merge-bridge-batch-cq-20261220`（6806） | `597b1d2ef2e0ee12854b976705058726f77e7aec` | 非祖先；merge-base `dd277fa`；独有 1 提交，仅结算报告 | 有：§3 构建/关键包/dash 真启动/cleanup CLI，PASS | **合入** `09ab116`（ort，rc=0） |
| `fix/branch-cleanup-batch22-20261220`（6792） | `2b8447ea008c367556e0c478ec722e77127e7f0e`（远端 ref 已不在） | `beta` 祖先：经 CP2 `4724f1d` 合入 | 已有 CP2 结算 | **NO-OP**，未重复其内容 |
| `fix/merge-bridge-batch-cn-20261220`（6789） | `6c4f4c6f4ef76691e79291d7b05b5b80311e86b4` | 非祖先；merge-base `c55223f`（实体合并已在 beta），独有 1 提交=结算报告 | 有：§3 构建/关键包/dash 真启动/cleanup CLI，PASS | **合入** `9bde830`（ort，rc=0） |
| `fix/merge-bridge-batch-cp2-20261220`（6804） | `ff96102c033f633c031746949ae31f695aba20eb` | 起点 `beta` 即其头，已祖先 | CP2 结算已在 beta | **NO-OP**，未触碰其分支 |
| `fix/branch-cleanup-batch19-20261220`（6752） | `039a4a7d878c3c7d57182c7f5cd9becfc1ebf1b3` | 非祖先 | tree 含 `.pi/mcp.json`（只核对路径，未读内容） | **严禁合**：未合、未删 |

## 2. 合并记录

```text
BASE_BETA=ff96102c033f633c031746949ae31f695aba20eb
git merge --no-ff --no-edit -m "merge(beta): batch CR 6806 fix/merge-bridge-batch-cq-20261220 (MERGE-BRIDGE-CR)"
Merge made by the 'ort' strategy.        MERGE_CQ_RC=0   # 09ab116
git merge --no-ff --no-edit -m "merge(beta): batch CR 6789 fix/merge-bridge-batch-cn-20261220 (MERGE-BRIDGE-CR)"
Merge made by the 'ort' strategy.        MERGE_CN_RC=0   # 9bde830
```

无冲突、无强解；两源支均只新增各自的 `reports/` 结算文件（共 169 行）。

## 3. 合后测试与冒烟（目标头 `9bde830`，真构建/真测试/真启动）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 无错误输出，`BUILD_RC=0` | PASS |
| 关键包测试 | `env -u BRIDGE_SESSION_TMP go test ./internal/branchcleanup ./cmd/bridge ./internal/sched ./internal/router -count=1` | `ok .../internal/branchcleanup 1.616s`；`ok .../cmd/bridge 48.564s`；`ok .../internal/sched 3.425s`；`ok .../internal/router 7.645s`；`TEST_RC=0` | PASS |
| dash 真启动/接口 | `$SESS/bin/bridge dash -listen 127.0.0.1:44123 -interval 1 -history 5 -procs 0 -agents=false -config $SESS/smoke-dash/backends.json`；`curl .../healthz`；`curl .../api/state?full=1` | `healthz_http=200` body `{"ok":true}`；`state_http=200` state `{"ts":...,"rev":1,"version":"vdev","backends":[]...}`；启动日志 `bridge dash 已启动: http://127.0.0.1:44123/`；`dash_kill_rc=0`、`RESIDUAL=no` | PASS |
| branch cleanup CLI（真删临时 bare 远端分支） | 临时 bare+work 仓（`main` 已 merge `fix/smoke-src`）后：`$SESS/bin/bridge branch cleanup -dir $SESS/smoke-cleanup/work -source fix/smoke-src -merged-into main -json` | `CLEANUP_CLI_RC=0`；JSON：`"status":"deleted"`、`"ok":true`、`"merged":true`、`"deleted":true`、`"verified_absent":true`、`"report_marker":"BRANCH-DELETE-VERIFIED refs/heads/fix/smoke-src"`；事后 bare 远端仅剩 `main` | PASS |

冒烟综合判定：**PASS**。本批为纯报告合并，无 Go 模块修改，仍在合后目标头真跑构建、关键包测试、dash 真启动与 cleanup CLI。

## 4. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta          # push 前
ff96102c033f633c031746949ae31f695aba20eb  refs/heads/beta
$ git push origin HEAD:beta
   ff96102..9bde830  HEAD -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta          # push 后
9bde83008ed56ec3fab2f70d6dc25b581f4caf3f  refs/heads/beta
```

只成功推 `beta` 一次，未 force，未推 `main`。

## 5. 源支删除尝试与结果

| 源支 | 结果 |
|---|---|
| `fix/merge-bridge-batch-cq-20261220`（6806） | 已合入 beta 后删除：` - [deleted]`，`DEL_RC=0` |
| `fix/merge-bridge-batch-cn-20261220`（6789） | 首次 broker 瞬时 522（`DEL_RC=128`）；按退避重试 1 次成功：` - [deleted]`，`DEL_RC=0` |
| `fix/branch-cleanup-batch22-20261220`（6792） | 远端已无该 ref（无需删除） |
| `fix/merge-bridge-batch-cp2-20261220`（6804） | 在飞 lane 分支；非本 lane 所有，未删 |
| `fix/branch-cleanup-batch19-20261220`（6752） | 非祖先且含未清敏感配置；未合未删 |

403 清单：无。未使用 `--force`/`-f`/`+refspec`。

## 6. 新问题

无新增问题。broker 一次瞬时 522（删除 CN 源支时），按 3 次退避重试策略首次重试即成功，未构成 blocked。

## 7. 交付核头

- 合后 `beta`：`9bde83008ed56ec3fab2f70d6dc25b581f4caf3f`（已 push 一次并 ls-remote 自核）
- Lane 分支：`fix/merge-bridge-batch-cr-20261220`

`MERGE-BRIDGE-CR-DONE`
