# TUNNEL-YAMUX-TUNING-DONE

分支：`fix/tunnel-yamux-tuning-20261212`（从 bridge main `a2c2c2b` 切出）
目标：bridge main（本任务只推分支，不合 main、不部署、不重启任何容器/控制器）

## 落地内容

### 1. tunnel 配置/选项（`internal/tunnel/tunnel.go`）
- `Options.Window`：每条 v2 流接收窗口，默认 `DefaultWindow = 256KiB`，与原行为一致。
- `Options.PingInterval`：心跳间隔，默认 `DefaultPingInterval = 15s`，与原行为一致。
- `Options.DisableEarlyWindowUpdate`：关闭“读到半窗即回 WINDOW 授信”；零值 `false` 保持原早期授信行为，显式 `true` 改为读空缓冲才归还信用。
- `Options.PongTimeout`：v2 等待 PONG 的超时，零值取 `PingInterval`（Chisel 模式，默认 15s）。
- 新增 `ErrPongTimeout`；v2 下 `pongWatchLoop` 以首个 PING 为基线，超时未收到 PONG 则关闭整条隧道并唤醒所有流。v1 不期待 PONG，不启用该看门狗；不会因空闲业务流量而误判（只看 PONG）。
- 未改帧格式、协议版本与握手语义，无新依赖。

### 2. relay 配置旗标
- `cmd/bridge/tunnel_flags.go` 统一注册：
  - `-tunnel-window`（默认 256KiB）
  - `-tunnel-ping-interval`（默认 15s）
  - `-tunnel-pong-timeout`（默认 0 → 等于 ping 间隔）
  - `-tunnel-early-window-update`（默认 true）
- 两条 relay 启动路径均接入：`bridge relay`（`cmd/bridge/relay.go`）与 `bridge executor relay [-all]`（`cmd/bridge/executor.go` → `relayGroupOptions.Tunnel` → `relay.Config.Tunnel`）。
- 执行端 `bridge serve` 复用同一组旗标，注册时把 `tunnel.Options` 传给 `relay.DialWithLease`；默认旗标不改任何现有行为。

### 3. 执行端重连退避（`cmd/bridge/serve.go`）
- 下限：`reconnectMinDelay = 1s`（`-reconnect-delay` 显式小于 1s 也钳到 1s）。
- 上限：`reconnectMaxDelay = 5m`（原 30s）。
- 保留原指数退避 + ±20% 抖动与稳定后清零结构，只调参数。

## 硬边界核对
- 未改 `internal/relay/relay.go` 注册路径，未改 `internal/relay/death.go`；只改了 relay 测试里的心跳参数以适配新 pong 超时。
- 未改调度路由策略（sched.json mode/order）、blocked-tools allowlist、死亡分类规则。
- 未引入新依赖，未改隧道协议版本。
- 未碰控制面本地 checkout；仅在 `/work/bridge-yamux` 隔离目录操作，凭据只用 staged helper 做 `ls-remote`/`fetch`/`push`。

## 验证
- `go test ./internal/tunnel/... ./internal/relay/... ./cmd/bridge/...`
- 重复 `-count=3` 全绿；`go vet` 无输出。
- 新增测试锁住：
  - 零值/默认 `Options` 的窗口、心跳、早期 WindowUpdate 默认值，以及 pong 超时跟随 ping 间隔；
  - 早期 WindowUpdate 开关（半窗归还 vs 读空归还）；
  - v2 对端只读不回 PONG 时按 `ErrPongTimeout` 关闭，且不是读超时；
  - 健康 v2 隧道跨多个超时窗口不被误杀，v1 不受 pong 超时影响；
  - 旗标默认值/显式覆盖，以及重连退避 1s/5m 边界。

## 回滚
- 代码回滚：revert 本分支 commit 即可。
- 部署回滚：镜像 tag 回指上一版 relay；旗标不传即回到原隧道行为（新 pong 超时默认等于心跳）。

TUNNEL-YAMUX-TUNING-DONE
