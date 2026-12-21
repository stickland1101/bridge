# relay STREAM-DROP root2：后端从动态源移除时 drain 旧隧道（20261219）

- Marker：`RELAY-STREAM-DROP-ROOT2-DONE`
- 分支：`fix/relay-stream-drop-root2-20261219`
- 基线：`origin/beta` @ `3e8719767f8272d539b041a4833aba5bfd3d2161`（代码提交前工作区；6213 报告结论来自 `fix/relay-stream-drop-20261218b@e3ddf66` 的独立报告支）
- 代码提交：`c1f934973af3acf212dfc98437d673e6382e8b1a`
- 代码提交时分支 head（`git ls-remote origin refs/heads/fix/relay-stream-drop-root2-20261219` 原文）：

```text
c1f934973af3acf212dfc98437d673e6382e8b1a	refs/heads/fix/relay-stream-drop-root2-20261219
```

> 报告提交会再推进一次 head；最终 settlement head 以最终 `git ls-remote` 输出为准。

## Gate0 / 隔离

- `hostname` = `1bf6412c9aef`，非 `hcss-ecs-47d5`；12 位 hex 主机名未单独作为沙箱判定依据。
- `/work` 存在，overlay 108G，可用约 105–107G（>=20G）；未在 `/work` 缺失或小盘条件下 clone。
- 未修改、未提交共享 checkout `/work/bridge`（停在 `b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0`，仍有其原有未跟踪 `.pi/mcp.json`）。
- 隔离 clone：`/work/bridge-lane-keeper0048`；临时目录：`/tmp/lane-keeper0048-root2`；remote 使用既有 broker URL/`insteadOf` 与 credential helper，不写凭据。仅推本分支，未推 `main`/`beta`，未删分支。

## 单机制与可证伪点

6213 报告确认租约轮换/stale lease 失效路径已由 `29f9579` + `5f80401` 改为 drain；本支在 beta 当前形态继续找出一条仍会直接杀流的独立机制：

- 触发形态：`SyncBackends()` 发现某后端从 `BackendsSource`（`backends.json` 或 `-policy-dir`）消失，例如账号/策略重写或轮换窗口内旧后端名被移除。
- 旧实现：`internal/relay/relay.go:692` `detachBackend` 摘白名单/配额后直接 `s.closeDetached(ag, "backend-removed")`；旧隧道上每个在途流立刻收到 `tunnel: closed`，`handleConn` 记为 `RELAY-STREAM-DROP ... class=tunnel-closed`，并给执行端留下 `DISCONNECT ... streams=N reason=planned: relay closed tunnel (backend-removed)`。
- 可证伪断言：删除动态后端时，监听端口必须立即关闭并拒绝新连接/新注册，但旧隧道上已经在途的请求必须完整跑完；`StreamDropStats`/日志不得新增 `RELAY-STREAM-DROP`/`class=tunnel-closed`，流归零后旧隧道才由 `retireAgent` 回收。该断言与 `close_fin` 无关，旧代码必失败。

## FAIL_TO_PASS（先失败复现）

新增回归 `internal/relay/relay_backend_removed_drain_test.go`：`TestBackendRemovedDrainsActiveTunnel` 使用动态 `BackendsSource`，真实注册一条 WS 隧道并把延迟 HTTP 请求发到 `part1` 在途状态，然后从源里删除 `agent` 并调用 `SyncBackends()`。

复现脚本：`scripts/relay-stream-drop-root2-repro.sh --baseline origin/beta`（把同一测试贴进旧代码 worktree，保持旧生产代码不动）。在旧实现上的实际输出：

```text
=== RUN   TestBackendRemovedDrainsActiveTunnel
    relay_backend_removed_drain_test.go:95: part2 应恰出现 1 次（0），剩余 ""
        RELAY-STREAM-DROP backend=agent remote=127.0.0.1:45100 class=tunnel-closed err=tunnel: closed
        DISCONNECT name=agent remote=127.0.0.1:46870 uptime=0s streams=1 opened=1 rtt_ms=0 err=tunnel: closed
        DISCONNECT-CLASS name=agent kind=planned dead=false reason="planned: relay closed tunnel (backend-removed)"
--- FAIL: TestBackendRemovedDrainsActiveTunnel (0.01s)
FAIL
BASELINE_FAIL_CONFIRMED rev=origin/beta (expected: 在途流被 tunnel-closed/backend-removed 切断)
```

## 最小修复

`internal/relay/relay.go` `detachBackend`：

1. 仍在 `s.mu` 下立即删除 `allowed`/`slots`/`agents`/`regs`，停止接新注册和转发请求（`SyncBackends` 同时已关闭该后端监听端口，先断新连接）。
2. 若存在旧 agent，不再 `closeDetached`：挂入 `detached`、置 `retiring=true`、预置 `closed="backend-removed"`（避免 drain 期间错误分类），记录 `BACKEND-REMOVED name=... old_streams=N action=drain`。
3. 调用既有 `retireAgent(ag)`：不在飞时立即回收，有在途流时等 `Streams==0` 再关闭；`detached` 项由原注册处理器退出时清理，`Server.Close()` 仍能一起收掉。

修复后验收：

```text
$ scripts/relay-stream-drop-root2-repro.sh
=== RUN   TestBackendRemovedDrainsActiveTunnel
--- PASS: TestBackendRemovedDrainsActiveTunnel (0.05s)
ACCEPTANCE_PASS ^TestBackendRemovedDrainsActiveTunnel$
```

修复后日志变为 `BACKEND-REMOVED name=agent ... action=drain` → `REGISTER-RETIRE ... streams=0`，`DISCONNECT-CLASS reason=planned: relay closed tunnel (backend-removed)` 且无 drop。测试同时验证：删除后端口关闭；同名后端写回后可重新注册并由新隧道正常返回 `/ping`。

## PASS_TO_PASS

```text
$ go test ./internal/relay -count=1
ok  	github.com/stickland1101/bridge/internal/relay	3.788s

$ go test -race ./internal/relay -count=1
ok  	github.com/stickland1101/bridge/internal/relay	12.539s

$ go test ./cmd/bridge -count=1 -run '^(TestRunReverseOnlineThenOffboardCleansUp|TestRunReverseOnlineThenOffboardDisabledGroupCleansUp|TestRelayHotReloadNewBackendFromEnroll|TestRelayHotloadNewBackendFromEnroll|TestNewRelayGroupRefreshLoop|TestRelayGroupSetReconcileAddsEnrolledDevice|TestRelayGroupNewDeviceJoinsExistingGroupWithOwnToken|TestRelayGroupSetReconcileKeepsGroupsOnBadPolicy|TestRelayGroupsCrossGroupBackendPortNotRebound|TestPolicyBackends)$'
ok  	github.com/stickland1101/bridge/cmd/bridge	10.305s

$ go vet ./internal/relay ./cmd/bridge
VET_OK
```

验证限制：本环境尝试全量 `go test ./cmd/bridge -count=1` 超过 300s 未结束且无失败输出，已用与 relay 热加载/后端移除/offboard 相关的 focused 子集覆盖上述 PASS_TO_PASS；`internal/relay` 全量已通过并加跑 `-race`（含既有租约轮换 drain、stale lease reject drain、重注册风暴、热加载改地址、fencing 用例）。

## 真实进程冒烟

脚本：`scripts/relay-stream-drop-root2-smoke.sh`。实际编译并启动 `bridge relay -backends-file ... -policy-refresh 100ms` 与 `bridge serve` 反向注册，实际 TCP/HTTP 调用 `/v1/health`；另用真实 `relay.Dial` + 真实隧道协议挂延迟执行端，在 `/stream` 已返回 `part1-` 的在途状态下原子重写 `backends.json` 删除该后端，核对旧流完整收尾、端口关闭、日志零 `RELAY-STREAM-DROP`、另一真实后端 `/v1/health` 仍正常。实际输出：

```text
REAL_HEALTH_OK name=health proto=2
INFLIGHT_STREAM_COMPLETED bytes=137
REAL_RELAY_DRAIN_OK no_stream_drop backend_port_closed health_unaffected
```

## 部署说明

本支基于 `origin/beta@3e87197`，目标先并入 beta；生产 `main@b4ce142` 仍缺此前 beta 修复链，单靠本支不会自动更新生产。本次只推进“后端移除 drain”这一条可证伪机制，不把未提供的 142 次生产日志单归因于它。

## 新问题

无。
