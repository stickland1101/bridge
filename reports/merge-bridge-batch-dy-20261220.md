# Bridge merge lane DY 结算（7111 lane_notify MCP + 7100 long TMPDIR socket -> beta）

- Lane：`fix/merge-bridge-batch-dy-20261220`；Marker：`MERGE-BRIDGE-DY-DONE`
- 目标：核对并按祖先/独有/冒烟节合入 `fix/bridge-lane-notify-mcp-20261220`（7111）与 `fix/long-tmpdir-socket-20261220`（7100）；合入 `beta` 且只 push `beta` 一次；合后 build + 相关包测试 + 长 TMPDIR 冒烟 + 真实 `lane_notify` 调用；源支删除尝试与清单。
- 隔离目录：`/work/bridge-merge-dy-2118`（唯一后缀）；会话临时目录：`/tmp/bridge-merge-dy-2118`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；凭据由 capability broker 提供，凭据值未入日志/报告）
- 报告支：派发指定 `fix/merge-bridge-batch-dx-20261220`（复用既有报告支，不新建 dy 报告支，不占名额）

## 1. Gate0

- 主机名 `62e348fb4cb0` 为 12 位 hex，未单独作为沙箱证明；结合 `/work` 存在、隔离 clone 与独立临时目录作业。
- `/work` 存在；`/work/bridge` 是 git 仓（`git rev-parse --show-toplevel` = `/work/bridge`）。
- `/work/bridge` remote：`origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（fetch/push 同）；`git config --get-regexp insteadOf`（file:/tmp/.gitconfig）确认 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` 均 rewrite 到 broker。未匿名直连 GitHub 私仓。
- `df -h /work`：overlay size `108G`，avail `104G`（>= 20G）。
- 隔离 clone：`git clone --filter=blob:none --no-checkout https://github.com/stickland1101/bridge.git /work/bridge-merge-dy-2118` → rc=0；未在共享 checkout 修改。

## 2. 源支核对（合并前）

派发前 `git ls-remote origin` 核源支均存在。

| 源支 | 头 / 祖先核对 | 独有内容 | 冒烟节 | 处置 |
|---|---|---|---|---|
| `fix/bridge-lane-notify-mcp-20261220`（7111，已结算 @6e31132） | 头 `6e31132274867edeff527b3f2e61296e83806c0f`；merge-base `426434bc2fdb547e970fec41e57c817d85afdb2d`；`beta` 非其祖先（rc=1），该支亦非 `beta` 祖先 | 独有 1 提交：`6e31132 fix(mcp): bound tools/list child wait below client timeout`；diff 3 文件（+202/-20）：`deploy/codeg-mcp-workspace.py`、`deploy/test_codeg_mcp_workspace_degraded.py`、`reports/lane-notify-mcp-timeout-20261220.md` | 有：报告 §冒烟 记录真实 `lane_notify` MCP 调用与 `test_lane_notify_inbox.py` 14 tests OK 等；本次合后另做真调用复验 | **合入**（无冲突） |
| `fix/long-tmpdir-socket-20261220`（7100，已结算） | 头 `5f83cd37d8424fa21416891f3543327502ada0a4`；merge-base `426434bc2fdb547e970fec41e57c817d85afdb2d`；`beta` 非其祖先（rc=1），该支亦非 `beta` 祖先 | 独有 3 提交：`7aeeff8 test: keep unix socket paths short under long TMPDIR`、`ae0c854 test: make testsock dirs private on every T.TempDir call`、`5f83cd3 docs: settle long TMPDIR unix socket fix`；diff 15 文件（+242/-53）：`internal/testsock` + 各包测试夹具 + 报告 | 有：报告 §冒烟 记录 123 字节长 TMPDIR 下 8 个测试 `--- PASS`、各包 `ok`、`rc=0`（真实启动 state owner/creds broker unix socket 并完成请求） | **合入**（无冲突） |

## 3. 合并

合前 `beta` 头：`25b119ae9a6d43730492929e2a746216f261787d`。

```bash
git checkout -B beta origin/beta
git merge --no-ff -m "merge(beta): batch DY 7111 fix/bridge-lane-notify-mcp-20261220 (MERGE-BRIDGE-DY)" origin/fix/bridge-lane-notify-mcp-20261220
git merge --no-ff -m "merge(beta): batch DY 7100 fix/long-tmpdir-socket-20261220 (MERGE-BRIDGE-DY)" origin/fix/long-tmpdir-socket-20261220
```

结果原文（脱敏）：

- 7111：`Auto-merging deploy/codeg-mcp-workspace.py`、`Merge made by the 'ort' strategy.`，`MERGE_RC=0`，合并提交 `c8c9d74`。
- 7100：`Auto-merging internal/dashcollect/collect_test.go`、`Merge made by the 'ort' strategy.`，`MERGE_RC=0`，合并提交 `b96ce1f`。
- 无冲突、未跳过任何源支。合后目标头：`b96ce1f7bd5cd7ff77260958dbe87d330bbb2dbb`。

## 4. 合后冒烟（目标头 `b96ce1f`，真实执行）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 全仓构建 | `go build ./...` | 无错误输出；`BUILD_RC=0`（real 1m25.380s） | PASS |
| Go 相关包 | `go test -count=1 ./internal/testsock ./internal/dash ./internal/stateowner ./internal/dashcollect ./cmd/acp-remote ./internal/credbroker ./internal/archive ./internal/client ./cmd/cred-lease` | `ok  \tgithub.com/stickland1101/bridge/internal/testsock\t0.014s`；`ok  \tgithub.com/stickland1101/bridge/internal/dash\t17.576s`；`ok  \tgithub.com/stickland1101/bridge/internal/stateowner\t0.778s`；`ok  \tgithub.com/stickland1101/bridge/internal/dashcollect\t0.622s`；`ok  \tgithub.com/stickland1101/bridge/internal/credbroker\t68.124s`；`ok  \tgithub.com/stickland1101/bridge/internal/archive\t0.044s`；`ok  \tgithub.com/stickland1101/bridge/internal/client\t3.430s`；`ok  \tgithub.com/stickland1101/bridge/cmd/cred-lease\t1.149s`。`cmd/acp-remote` 首轮 FAIL，见下 | 除 acp-remote 环境项外 PASS |
| acp-remote 环境复核 | 首轮失败原文：`--- FAIL: TestEnvPairsForSessionTmpFallback (0.00s)` / `sessiontmp_test.go:18: 回退环境 = []string{"A=1", "TMPDIR=/tmp/.pi/agent/sessions/tmp", "BRIDGE_SESSION_TMP=/tmp/.pi/agent/sessions/tmp"}, want []string{"A=1", "TMPDIR=/tmp"}`；复核：`env -u BRIDGE_SESSION_TMP TMPDIR=/tmp go test -count=1 ./cmd/acp-remote` | 复核 `ok  \tgithub.com/stickland1101/bridge/cmd/acp-remote\t93.521s`，`RC=0`。失败由会话环境 `TMPDIR`/`BRIDGE_SESSION_TMP` 注入导致，非合并回归 | 环境项，复核 PASS |
| 长 TMPDIR unix socket | `LONG` 为 123 字节；`env -u BRIDGE_SESSION_TMP TMPDIR="$LONG" go test -count=1 -v -run 'TestCredsBrokerModeDashWithoutMasterKey\|TestObserverLongTMPDIR\|TestOwnerLongTMPDIR\|TestOwnerDeployCanaryRoute\|TestCollectOnceSocketMissingSourcesStayNoData\|TestAwaitAdmissionHoldsDuringCredBrokerDeployWindow\|TestAwaitAdmissionFailsAfterCredBrokerOutageBudget\|TestDirHashesLongTMPDIRAndCleansUp' ./internal/testsock ./internal/dash ./internal/stateowner ./internal/dashcollect ./cmd/acp-remote` | 8 个测试全部 `--- PASS`：`TestDirHashesLongTMPDIRAndCleansUp`、`TestCredsBrokerModeDashWithoutMasterKey`、`TestObserverLongTMPDIR`、`TestOwnerLongTMPDIR`、`TestOwnerDeployCanaryRoute`、`TestCollectOnceSocketMissingSourcesStayNoData`、`TestAwaitAdmissionHoldsDuringCredBrokerDeployWindow`、`TestAwaitAdmissionFailsAfterCredBrokerOutageBudget`；各包 `ok`（testsock/dash/stateowner/dashcollect/acp-remote）；`RC=0` | PASS |
| deploy Python | `python3 deploy/test_codeg_mcp_workspace_degraded.py`；`python3 deploy/test_lane_notify_inbox.py`；`python3 deploy/test_mcp_relay_override_persist.py` | `Ran 3 tests in 1.309s` / `OK`（rc=0）；`Ran 19 tests in 0.234s` / `OK`（rc=0）；`Ran 43 tests in 6.078s` / `OK`（rc=0） | PASS |
| `lane_notify` 真调用 | MCP 工具 `lane_notify`（lane_id=`merge-bridge-batch-dy-20261220`, kind=`milestone`, marker=`MERGE-BRIDGE-DY-CHECKPOINT`, branch=`beta`, commit=`b96ce1f`） | `{"ok": true, "lane_id": "merge-bridge-batch-dy-20261220", "external_id": "merge-bridge-batch-dy-20261220", "seq": 1, "kind": "milestone", "path": "<lane-inbox>/merge-bridge-batch-dy-20261220/1-milestone-20261220T133803Z.json", "dedup": false}` | PASS |

冒烟综合判定：**PASS**（真实构建、真实包测试、真实长 TMPDIR unix socket 启动、真实 `lane_notify` 工具调用；非仅 unit/build）。

## 5. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta        # push 前
25b119ae9a6d43730492929e2a746216f261787d  refs/heads/beta
$ git push origin beta
   25b119a..b96ce1f  beta -> beta
PUSH_RC=0
$ git ls-remote origin refs/heads/beta        # push 后
b96ce1f7bd5cd7ff77260958dbe87d330bbb2dbb  refs/heads/beta
```

只成功推 `beta` 一次，未 force，未推 `main`。

## 6. 源支删除尝试与清单

```text
$ git push origin --delete fix/bridge-lane-notify-mcp-20261220
 - [deleted]         fix/bridge-lane-notify-mcp-20261220
DELETE_RC=0

$ git push origin --delete fix/long-tmpdir-socket-20261220
error: RPC failed; HTTP 520 curl 22 The requested URL returned error: 520
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
DELETE_RC=1   # 重试一次，仍 HTTP 520
```

- `fix/bridge-lane-notify-mcp-20261220`：已删除（`DELETE_RC=0`）。
- `fix/long-tmpdir-socket-20261220`：删除两次均遇 broker `HTTP 520`，`DELETE_RC=1`；ls-remote 仍在 `5f83cd37d8424fa21416891f3543327502ada0a4`，保留待后续清理。
- 403 清单：无（未出现 403）；520 清单：`fix/long-tmpdir-socket-20261220`（broker 520，非权限拒绝）。

## 7. 新问题

- broker `HTTP 520`：删除 `fix/long-tmpdir-socket-20261220` 时连续两次 520，分支未删；不影响已完成的 beta 合并与推送，建议稍后重试或由清理 lane 处理。
- `cmd/acp-remote` 的 `TestEnvPairsForSessionTmpFallback` 对会话环境 `TMPDIR`/`BRIDGE_SESSION_TMP` 敏感：本会话环境下 FAIL，`env -u BRIDGE_SESSION_TMP TMPDIR=/tmp` 下整包 `ok ... 93.521s`。非本次合并引入。
- 其余无。

## 8. 结论

- `beta` 目标头：`b96ce1f7bd5cd7ff77260958dbe87d330bbb2dbb`（已 push 并 `ls-remote` 自核）
- `fix/bridge-lane-notify-mcp-20261220` 已合入并删除；`fix/long-tmpdir-socket-20261220` 已合入，源支删除遇 520 保留
- P0 三根治 7071/7082/7091 已在 beta，本批未触碰、未重复合
- 本报告支：`fix/merge-bridge-batch-dx-20261220`（派发指定，不占名额）

`MERGE-BRIDGE-DY-DONE`
