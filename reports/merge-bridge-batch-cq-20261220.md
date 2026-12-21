# Bridge merge lane CQ 结算（6789 merge-CN 已在 beta -> NO-OP）

- Lane：`fix/merge-bridge-batch-cq-20261220`；Marker：`MERGE-BRIDGE-CQ-DONE`
- 任务：核对 6789（`fix/merge-bridge-batch-cn-20261220`）结算头/冒烟节；祖先核后合 `beta` 且只 push 一次；若已合则 no-op 报告；合后关键包测试与真启动冒烟；源支删除尝试列明。6752（`fix/branch-cleanup-batch19-20261220`）带敏感配置未清，不得合。
- 隔离目录：`/work/bridge-cq-20261219183600-15235`（唯一后缀，未使用共享 checkout）
- 会话临时目录：`/tmp/bridge-cq-sess-JrEP3C`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；未匿名直连 github.com，凭据未入日志/报告）
- Trace：`dd6fb520`

## 0. Gate0

| 项 | 结果 |
|---|---|
| 宿主/租约 | `BRIDGE_CRED_LANE=dd6fb520`、`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；hostname `1852ebd533b9`（12 位 hex，仅记录，不单独作为沙箱证明） |
| `/work/bridge` | PASS：git 仓，`git status` 正常 |
| remote | PASS：broker URL（见上） |
| insteadOf | PASS：`https://github.com/`、`git@github.com:` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`；cnb 同形 |
| 磁盘 | PASS：overlay 108G，可用 102G（>=20G） |
| 凭据 | 由 capability broker/credential helper 提供；未读取或回显 token |

## 1. 6789 merge-CN 结算头与祖先核

| 项 | 证据 |
|---|---|
| ls-remote 头 | `6c4f4c6f4ef76691e79291d7b05b5b80311e86b4 refs/heads/fix/merge-bridge-batch-cn-20261220` |
| 隔离 clone 抓取头 | 同上，`git rev-parse` 一致 |
| 结算头提交 | `docs(report): settle MERGE-BRIDGE-CN-DONE (6777 cleanup21 + 6776 merge-CL -> beta)` |
| 冒烟节 | 报告 §3 存在：`go build ./...` rc=0；`go test ./internal/branchcleanup ./cmd/bridge ./internal/sched ./internal/router` 四包 ok；cleanup CLI `status=deleted/verified_absent=true`；dash 真启动 healthz/state 200。判定 PASS |
| 祖先核 | CN 上 19 个 merge 提交全部是 `beta` 祖先（`git log --merges origin/beta..CN` = 0 行）；`merge-base CN beta = c55223f8145d18e0565e19257f49369a6be7af45` |
| 内容核 | `git diff CN origin/beta -- . ':!reports'` 输出 0 行（非报告内容零差异）；`beta..CN` 仅 1 提交 = 上述结算报告 |

判定：**已合并 -> NO-OP**。6789 的实体合并（6776/6777 等）均已在 `beta` 历史中，未重复合并，未 push `beta`。

在飞排除：`6796`（`fix/merge-bridge-batch-co-20261220`，头 `e5e4941`，仅为其结算报告领先 beta；已合 6776/6777/6792）未重复；`6804` merge-CP2 无可见 ref，未触碰。

## 2. 6752 cleanup19 排除

`fix/branch-cleanup-batch19-20261220` 头 `039a4a7d878c3c7d57182c7f5cd9becfc1ebf1b3`：tree 含 `.pi/mcp.json`（只核对路径，未读取内容）；非 `beta`/`main` 祖先。**未合入、未删除**。

## 3. 合后验证（目标头 `beta=dd277fa`，真构建/真测试/真启动）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 无错误输出，`BUILD_RC=0` | PASS |
| 关键包测试 | `env -u BRIDGE_SESSION_TMP go test ./internal/branchcleanup ./cmd/bridge ./internal/sched ./internal/router -count=1` | `ok .../internal/branchcleanup 0.805s`；`ok .../cmd/bridge 46.872s`；`ok .../internal/sched 3.883s`；`ok .../internal/router 7.609s`；`TEST_RC=0` | PASS |
| dash 真启动/接口 | `$SESS/bin/bridge dash -listen 127.0.0.1:40485 -interval 1 -history 5 -procs 0 -agents=false -config $SESS/smoke-dash/backends.json`；`curl .../healthz`；`curl .../api/state?full=1` | `HEALTHZ_OK=1`，body `{"ok":true}`；`STATE_HTTP=200`，state `{"ts":1797706047,"rev":1,"version":"vdev","backends":[]...}`；启动日志 `bridge dash 已启动: http://127.0.0.1:40485/`；`DASH_KILL_RC=0`、`RESIDUAL=no` | PASS |
| branch cleanup CLI（真删临时 bare 远端分支） | 临时 bare+work 仓（`main` 已 merge `fix/smoke-src`）后：`$SESS/bin/bridge branch cleanup -dir $SESS/smoke-cleanup/work -source fix/smoke-src -merged-into main -json` | `CLEANUP_CLI_RC=0`；JSON：`"status":"deleted"`、`"ok":true`、`"merged":true`、`"deleted":true`、`"verified_absent":true`、`"report_marker":"BRANCH-DELETE-VERIFIED refs/heads/fix/smoke-src"`；事后 bare 远端仅剩 `main` | PASS |

冒烟综合判定：**PASS**。本 lane 为 no-op 结算（无代码修改），仍在 `beta` 头真跑构建、关键包测试、dash 真启动与 cleanup CLI。

## 4. 仅 push beta 一次

本 lane 为 no-op，**未 push `beta`**：

```text
$ git ls-remote origin refs/heads/beta
dd277fabc7c96e8b6213401204410c9a9a79fc02  refs/heads/beta   # 任务前后一致，未变
```

未 force，未推 `main`。

## 5. 源支删除尝试与结果

| 源支 | 结果 |
|---|---|
| `fix/merge-bridge-batch-cn-20261220`（6789） | **未删除**：头 `6c4f4c6` 非 `beta` 祖先（仅其结算报告提交未合），删除会丢弃未合提交；未发起删除请求 |
| `fix/branch-cleanup-batch19-20261220`（6752） | 不属本 lane 合入范围且明确不得合；未删除 |
| `fix/merge-bridge-batch-co-20261220` / merge-CP2 | 其他在飞 lane；未动 |

403 清单：无（未发起删除请求）。

## 6. 新问题

无。broker 本会话两次瞬时 522，均按 3 次退避重试后成功，未构成 blocked。

## 7. 交付核头

- 合后 `beta`：`dd277fabc7c96e8b6213401204410c9a9a79fc02`（no-op，未 push）
- Lane 分支：`fix/merge-bridge-batch-cq-20261220`

`MERGE-BRIDGE-CQ-DONE`
