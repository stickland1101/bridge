# relay REGISTER 拒绝刷屏与 lease 标识误拒

- Lane: `fix/relay-register-reject-20261221`
- Marker: `RELAY-REGISTER-REJECT-DONE`
- 基线: `origin/beta` = `e75ad4a0`
- 分支: `fix/relay-register-reject-20261221`
- 提交: `41cda969`（本报告随后续提交追加）
- 范围: 只改 relay 注册拒绝路径；未部署、未动 main/beta。

## 根因

三条独立路径叠加，表现为“注册一直被拒、日志一直刷”：

1. **lease 标识误拒**：`verifyLease` 直接把执行端带来的 lease 与租约文件里的
   `ID` 做精确比较（`internal/relay/relay.go:1011`、`:1049`）。lease 是 opaque
   字符串，环境变量行尾换行、JSON 缩进残留等首尾空白会让同一个 ID 变成
   “lease 标识与活跃租约不符”。这是误拒，不是真实身份差异。
2. **lease 拒绝日志已有 60s 限频，但没有可观测计数**：`logLeaseReject`
   （`relay.go:1177`）窗口内只留首条，`/v1/stats` 却只有 `stream_drops`/
   `hot_reload`。日志被压住后无法判断“真的好了”还是“只是没打印”。
3. **身份拒绝日志完全没限频**：`handleRegister` 的 `case registerReject`
   （`relay.go:1757`）每次重试都打一行 `REGISTER-ID-REJECT` 和一条生命周期
   日志。不同 runID 抢健康同名隧道时，执行端按退避持续重试，日志线性增长。
   这是真拒绝，需要保留拒绝判定，只收住日志。

## 修复

- `verifyLease` 先 `strings.TrimSpace` 归一化呈现的 lease；`verifyLeaseInFiles`
  对租约文件里的 `ID` 同样归一化后再精确比较，`expectedLeaseSummary` 用同一
  口径展示期望值（`relay.go:1014`、`:1065`、`:1148`）。只去首尾空白，
  `L2` 仍然拒绝，租约/后端绑定与 HMAC 校验未改。
- 新增 `register_rejects` 计数并挂到 `/v1/stats`
  （`RegisterRejectStats` 类型 `relay.go:222`，`StatsView`/`handleStats`
  `relay.go:1985`、`:2001`）。lease 与 identity 分开：
  `total/logged/log_suppressed/by_reason/last_at`；`total` 不受日志限频影响。
- `REGISTER-ID-REJECT` 复用 `rateLog`，按 `name\x00reason` 60s 抑制
  （`relay.go:1759`）。拒绝判定、fence、原隧道都不变；窗口结束的日志带出
  此前抑制次数。

## 测试

新增 `internal/relay/relay_register_reject_observability_test.go`，先红后绿：

- 红：
  - `stats 缺少路径 [register_rejects lease total]`
  - `同一身份不符原因应只记 1 条，实际 20`
- 绿：3 个用例覆盖
  - 20 次旧 lease 重试：1 条日志，`lease.total=20 logged=1 log_suppressed=19`，
    `by_reason["lease 标识与活跃租约不符"]=20`，合法 lease 仍可注册；
  - 20 次异 runID 重试：全部拒绝，1 条 `REGISTER-ID-REJECT`，
    `identity.total=20 logged=1 log_suppressed=19`，fence 与原隧道不变；
  - `" L1"`/`"L1 "`/`"\tL1\n"`/`"  L1  "` 均可注册，`"L2"` 仍拒绝。

回归：

```
$ go test ./internal/relay/ -count=1
ok  github.com/stickland1101/bridge/internal/relay

$ go test -race ./internal/relay/ -count=1
ok  github.com/stickland1101/bridge/internal/relay

$ env TMPDIR=/tmp BRIDGE_SESSION_TMP= go test ./... -count=1
# 全部包 ok
```

说明：本会话默认 `TMPDIR` 指向 pi session tmp，会让 `cmd/acp-remote` 既有的
fallback 测试失败；显式 `TMPDIR=/tmp` 后全仓通过，与本次改动无关。

## 冒烟

真实启动 relay HTTP/WS 端点并用 WebSocket 客户端走注册握手（不是直接调函数）：

```
$ go test ./internal/relay/ -run 'TestLeaseRejectRetriesAreSuppressedAndCounted|TestIdentityRejectRetriesAreSuppressedAndCounted|TestLeaseIDWhitespaceIsNotAnIdentityMismatch' -count=1 -v
=== RUN   TestLeaseRejectRetriesAreSuppressedAndCounted
--- PASS: TestLeaseRejectRetriesAreSuppressedAndCounted (0.02s)
=== RUN   TestIdentityRejectRetriesAreSuppressedAndCounted
--- PASS: TestIdentityRejectRetriesAreSuppressedAndCounted (0.01s)
=== RUN   TestLeaseIDWhitespaceIsNotAnIdentityMismatch
--- PASS: TestLeaseIDWhitespaceIsNotAnIdentityMismatch (0.00s)
PASS
ok  github.com/stickland1101/bridge/internal/relay	0.045s
```

## 未做 / 边界

- 未部署，未推 main/beta。
- 未放宽注册鉴权：lease 归一化后仍要求精确匹配，identity/fence 判定原样。
- 全仓并行跑时 `TestStreamDropTunnelClosedPerStream` 出现过一次 3.3s 等待超时，
  单独 `-count=10` 与随后全仓重跑均通过；不是本改动的流丢弃路径。
