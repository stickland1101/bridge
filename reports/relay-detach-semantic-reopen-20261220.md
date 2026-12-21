# relay detachBackend 语义重开核查（20261220）

状态：DONE（仅报告/判定分支，无生产代码改动）
标记：`RELAY-DETACH-REOPEN-DONE`

## 结论（可合判定）

- `6359@2886565`（`relay: drain in-flight streams when hot-reload removes a backend`）**不能原样合入 beta**：与当前 beta 的 `internal/relay/relay.go` 同 hunk 冲突（见下方 merge-tree 原文）。
- 但**无需重做补丁**：当前 `origin/beta`（`08aee0b`）与 `origin/main`（`b2ae06c`）都已包含独立等价修复（`c1f9349` 及其 `regs`/日志增强），并且都带有回归测试 `TestBackendRemovedDrainsActiveTunnel`。语义上 6359 已被 beta/main 的实现覆盖；当前实现还把摘牌与 `detached/retiring` 标记放在同一把 `s.mu` 内，优于 6359 独立 patch 的解锁后再挂 detached 窗口。
- 历史差异：旧 main `7d80b3e` 的 `detachBackend` 仍是 `closeDetached(ag, "backend-removed")`（会直杀在飞流）；新 main `b2ae06c` 已追上 beta 的 drain 实现。此前仅按 beta 判等价的结论需要在“现网 main 是否已更新”这一点上重开核对，现已核实当前 main 文件内容与 beta 一致。
- 因此判定：**6359 不再合代码、不重做补丁；当前 beta/main 已是修复态；合入本报告分支即可关闭重开项。**
- 现网计数边界：本环境没有 4h/437 条 STREAM-DROP 原始日志与生产部署版本，不能证明生产计数已下降。若部署含 `b2ae06c` 后仍高，应按 `class/reason` 拆分；本修复只覆盖 `class=tunnel-closed` + `reason=planned: relay closed tunnel (backend-removed)` 这一 detach 路径，不覆盖 `remote-rst`/`1006 abnormal` 等其他路径。

## Gate0 / 隔离环境

- `workspace_info` control_host: `hcss-ecs-47d5`；本地 `hostname` 仅为 12-hex，未以其单独作证据。
- 正向验证：`/work` 存在；`/work/bridge` 是 git work tree（`git rev-parse --is-inside-work-tree` = `true`）。
- `df -h /work`：可用 106G（>=20G）。
- 隔离目录：`/work/bridge-detach-1797715051`（未用共享 checkout）。
- session dir：`/tmp/lane-bridge-detach-1797715051/`。
- 远端：隔离 clone 使用 `/work/bridge` 的 broker remote URL；`insteadOf` rewrite 已存在；未直连私有仓库、未做控制面操作。
- 推送范围：仅 `fix/relay-detach-semantic-reopen-20261220`；未推 main/beta。

## 6359 与当前 beta/main 的冲突面证据

6359 改动范围：

```
git show --stat --oneline --no-renames 2886565
2886565 relay: drain in-flight streams when hot-reload removes a backend
 internal/relay/relay.go                    |  28 +++++++-
 internal/relay/relay_detach_stream_test.go | 100 +++++++++++++++++++++++++++++
 2 files changed, 126 insertions(+), 2 deletions(-)
```

`internal/relay/relay.go` 内容哈希：

```
main  27290d6cc136380426cb1346243f8de80ceeaad4e1befcf0ade6d8758670ffdb  -
beta  27290d6cc136380426cb1346243f8de80ceeaad4e1befcf0ade6d8758670ffdb  -
6359  3759eb74e97012598028c27a621ac380a39ac04e2422f7024749ebe42eaeb738  -
```

`git diff --stat origin/main origin/beta -- internal/relay/relay.go internal/relay/fencing.go internal/tunnel/tunnel.go` 输出为空：三者当前 main/beta 完全一致；回归测试文件也同哈希：

```
origin/main ccecab5fdd2b012fcccf06008fffd3c7aed614d2accc67c4c67a7ad4da5313f0  -
origin/beta ccecab5fdd2b012fcccf06008fffd3c7aed614d2accc67c4c67a7ad4da5313f0  -
```

`git merge-tree --write-tree origin/beta 2886565` 原文：

```
c8a5427025ba406e74a99eea1161e19312665419
100644 469211cf51957b2b9ccd91c9161aafe6bb35c6f5 1	internal/relay/relay.go
100644 93d9d3af81220ee9e6c7097206aa21362c3b08da 2	internal/relay/relay.go
100644 1130bc6c711274d4475cfa1f1492dcf8cf47778d 3	internal/relay/relay.go

Auto-merging internal/relay/relay.go
CONFLICT (content): Merge conflict in internal/relay/relay.go
```

当前 beta/main 关键路径（`internal/relay/relay.go`）：`detachBackend` 行 700 在同一 `s.mu` 内删 `allowed/slots/agents/regs`、将旧 agent 写入 `s.detached`、置 `retiring=true`/`closed="backend-removed"`，然后调用 `retireAgent(ag)`（行 735）；`retireAgent` 等 `mux.Stats().Streams == 0` 后才关闭隧道，并记录 `BACKEND-REMOVED ... action=drain`（行 723）。

## 先失败验收（历史旧代码 FAIL，当前 HEAD PASS）

复现/验收命令：

```
cd /work/bridge-detach-1797715051
scripts/relay-stream-drop-root2-repro.sh --baseline 7d80b3e
```

baseline = 旧 main `7d80b3e`（只把当前回归测试贴到旧 production 代码，测试代码本身不修）。底层 `go test` 原始失败片段（地址已脱敏）：

```
=== RUN   TestBackendRemovedDrainsActiveTunnel
    relay_backend_removed_drain_test.go:95: part2 应恰出现 1 次（0），剩余 ""
        relay backend agent -> 127.0.0.1:<port>（热加载）
        REGISTER OK name=agent remote=127.0.0.1:<port> mux=v2 close_fin=true
        RELAY-STREAM-DROP backend=agent remote=127.0.0.1:<port> class=tunnel-closed err=tunnel: closed
        DISCONNECT name=agent remote=127.0.0.1:<port> uptime=0s streams=1 opened=1 rtt_ms=0 err=tunnel: closed (...)
        DISCONNECT-CLASS name=agent kind=planned dead=false reason="planned: relay closed tunnel (backend-removed)"
--- FAIL: TestBackendRemovedDrainsActiveTunnel (0.02s)
FAIL
FAIL	github.com/stickland1101/bridge/internal/relay	0.060s
```

脚本确认输出：`BASELINE_FAIL_CONFIRMED rev=7d80b3e (expected: 在途流被 tunnel-closed/backend-removed 切断)`，脚本 rc=0（预期失败模式）；底层测试 rc=1。

当前 HEAD 同一回归测试：

```
go test ./internal/relay -run '^TestBackendRemovedDrainsActiveTunnel$' -count=1 -v
=== RUN   TestBackendRemovedDrainsActiveTunnel
--- PASS: TestBackendRemovedDrainsActiveTunnel (0.02s)
PASS
ok  	github.com/stickland1101/bridge/internal/relay	0.065s
CURRENT_TEST_RC=0
```

相关包回归：

```
go test ./internal/relay ./internal/tunnel -count=1
ok  	github.com/stickland1101/bridge/internal/relay	4.377s
ok  	github.com/stickland1101/bridge/internal/tunnel	5.549s
RELATED_TESTS_RC=0
```

## 冒烟

本分支仅新增报告、无模块代码改动（纯报告/判定分支）。为验证判定所依赖的现网关键路径，仍执行了真实 `bridge relay` + `bridge serve` 进程冒烟（真实编译、真实隧道注册、真实 TCP/HTTP；延迟响应请求在途时从 `backends.json` 删除后端；检查请求完整收尾、监听端口立即关闭、relay 日志无 `RELAY-STREAM-DROP`、另一个后端 health 不受影响）。

命令：

```
cd /work/bridge-detach-1797715051
bash scripts/relay-stream-drop-root2-smoke.sh
```

结果原文（已脱敏）：

```
REAL_HEALTH_OK name=health proto=2
INFLIGHT_STREAM_COMPLETED bytes=137
REAL_RELAY_DRAIN_OK no_stream_drop backend_port_closed health_unaffected
SMOKE_RC=0
```

rc：`0`。

## 新问题

无。
