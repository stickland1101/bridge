# RELAY-TEST-RACE-STREAMUP-20261222 结算

- lane/branch: `fix/relay-test-race-streamup-20261222`
- 基线: `7b63ea2e804f7cd33510cf14e390472ca5de5f3f`（main）
- marker: `RELAY-TEST-RACE-DONE`

## Gate0

- 主机名: `15d0d82bfbf7`（不是控制面 `hcss-ecs-47d5`；未把 12 位 hex 单独当作沙箱证明）
- `/work` 存在，`/work/bridge` 为 git 仓；`df -P /work` 可用 107G 量级（2% used）
- global `insteadOf` 将 `https://github.com/` 与 `git@github.com:` 指向 `https://code.stickland.top/v1/cred/v1/git/git/github/`，origin 经该 broker；未直连 github.com，未输出/复制凭据
- 先失败复现确切命令与 rc 原文：

```
$ go test -race ./internal/relay -run '^TestStreamDropHalfOpenUpWaitTimeout$' -count=30
==================
WARNING: DATA RACE
Write at 0x000000fb5a18 by goroutine 247:
  github.com/stickland1101/bridge/internal/relay.TestStreamDropHalfOpenUpWaitTimeout.func1()
      /work/bridge/internal/relay/relay_stream_drop_class_test.go:267 +0x30
...
Previous read at 0x000000fb5a18 by goroutine 261:
  github.com/stickland1101/bridge/internal/relay.(*Server).handleConn()
      /work/bridge/internal/relay/relay.go:2328 +0xc30
...
--- FAIL: TestStreamDropHalfOpenUpWaitTimeout (0.01s)
    relay_stream_drop_class_test.go:308: 执行端 handler 未运行（半关闭未发生）
    testing.go:1867: race detected during execution of test
FAIL
FAIL	github.com/stickland1101/bridge/internal/relay	6.138s
RC=1
```

## 最小修复

- `internal/relay/relay.go`: `streamUpWaitTimeout` 普通包级变量改为 `streamUpWaitTimeoutNanos atomic.Int64` + `streamUpWaitTimeout()`/`setStreamUpWaitTimeout()`，复用同文件 `streamDropLogWindowNanos` 的现成模式；`init()` 写入 120s 默认值；`handleConn` 读取改用 getter。
- `internal/relay/relay_stream_drop_class_test.go`: 测试改写/恢复改走 setter/getter；`started` 由非阻塞 `default` 改为 2s 超时等待，消除响应已读完但 handler 尚未发信号的偶发时序失败。
- 未改 `internal/tunnel`/`internal/v1ref` 产品代码：v1 storm 用可运行用例核查通过，未见需要修复的失败或竞态。

## 复跑与真冒烟（确切命令 + rc 原文）

- 修复后竞态复跑：`go test -race ./internal/relay -run '^TestStreamDropHalfOpenUpWaitTimeout$' -count=30` -> `ok ... 7.508s`，`RC=0`
- 修复后整包竞态：`go test -race ./internal/relay -count=1` -> `ok ... 6.040s`，`RC=0`
- v1 storm 核查：`go test -race ./internal/tunnel -run 'V1|Interop' -count=10` -> `ok ... 17.758s`，`RC=0`；另 `go test -race ./internal/tunnel -run '^TestV1ReferenceReallyStorms$|^TestInterop' -count=30` -> `RC=0`，`go test -race ./internal/v1ref -count=10` -> `RC=0`
- 整树 build/vet：`go build ./...` -> `RC=0`；`go vet ./...` -> `RC=0`
- 关键路径真冒烟（真启动 relay + reverse 执行端注册 + 经隧道 exec/health/文件/断联）：`CGO_ENABLED=0 go build -trimpath -o /tmp/bridge-relay-race-smoke ./cmd/bridge && bash test/regress.sh /tmp/bridge-relay-race-smoke` -> `===== 通过 25 / 失败 0 =====`，`SMOKE_RC=0`

## 登记面 / 冲突面

- 登记面清单：registry 清单无改动；env 变量无新增/修改；DB/schema 无迁移/无改动（本次无登记面）。
- 冲突面核查：
  - 7830 支 `origin/fix/relay-fencereject-race-20261222`（`3465cad`）
  - 7841 merge `origin/fix/merge-bridge-batch-20261222-1348`（`f0bf229`），并核对 `origin/beta`（`da74493`）
  - 与上述引用比较，`internal/relay/relay.go`、`internal/relay/relay_stream_drop_class_test.go`、`internal/tunnel`、`internal/v1ref` 无内容差分冲突；本支只改本支文件，无双写。

## 新问题

- 本次未发现新的生产问题。
- 观察项（非阻塞）：`streamUpWaitTimeout` 竞态已修；`retirePollInterval` 仍为普通包级变量，既有实现已在启动 goroutine 前读取一次以避开测试 Cleanup 改写，本次复跑未见相关竞态，保持不动避免扩大改动面。

## 全流程节

- 触碰资源：`/work/bridge` 工作树（`internal/relay/relay.go`、`internal/relay/relay_stream_drop_class_test.go`、本报告）；新建并只推 `origin/fix/relay-test-race-streamup-20261222`；`/tmp` 下日志与冒烟二进制。
- 不存在项处理：未发现仓根 `PLAN` 文件；本次无剩余欠账，观察项已在本报告登记。工作树原有未跟踪 `.pi/mcp.json` 未触碰。
- 未合 main、未部署；未使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对；凭据仅由 broker rewrite 提供，未进入日志/报告/提交。
