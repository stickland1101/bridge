# RELAY-STREAMDROP-BACKTEST-1433 回测硬化报告

marker: RELAY-STREAMDROP-BACKTEST-1433-DONE

分支：`fix/relay-streamdrop-hotreload-backtest-20261216`
基线：`origin/beta` @ `f90ea98`（已核 `f8201aa` 为其祖先：streamdrop-hotreload 已合入 beta 待部署）

## 审计范围与结论

基于最新 `origin/beta` 审计 relay stream-drop 路径与 hot-reload 逻辑：

- 流终止分类链：`tunnel.Stream` first-wins `TermReason` → `relay.handleConn`
  两阶段收尾（下行拷贝后 `DoneReason` 分类 → 半关闭上行等待），计数点
  `noteStreamDrop` 与日志点 `streamDrop` 分离，`remote-rst` 唯一可限频。
  结论：无丢帧、无重复计数；FIN（`TermRemoteClose`）正常完成不计数。
- 重连/顶替：`commitRegister` 原子换代、旧隧道进 detached 后 `retireAgent`
  drain（流归零才关），已有风暴用例只断言不杀流、从未核对在飞流跑完后的字节。
- 热加载：`SyncBackends`（`specMu` 串行对账、端口锁、退避、共享 listener
  复用、改地址先开新后关旧）、`hotReloadCounters` 原子计数、
  `BackendsFileSource`（SHA 防抖、坏配置保留旧表）。结论：无数据竞争、
  无重复绑端口；但既有测试只核监听存在性，未核对在飞流在热加载后跑完。
- 可观测口径（`b3c3909`）：`/v1/stats` 的 `stream_drops` / `hot_reload` /
  `backends_file` 与 `relay-status.json` 已透出进程累计计数。

## 发现的真实 bug（已修）

现象：`ServeBackend` 在 accept 时快照持有者 fence 后立刻 spawn
`handleConn`。若同名顶替恰好在两者之间提交，`handleConn` 运行时拿到的
快照已是旧凭证，被 `agentForFence` 当 stale forward 拒绝：连接收到
503 并记 `FENCE-REJECT op=forward`（复现证据：`gen=1` vs `current=gen=2`）。
这与 `agent.retiring` 字段注释的设计意图（“handleConn 取到旧 agent 时
重新解析到当前 agent，避免顶替竞态里新连接落空”）矛盾。

影响：重注册风暴（观测中 ~1s 一拍）下，刚被 accept 的生产连接有小窗口
概率被随机 503，shim 只能回落/重试；完整套件多轮跑
`TestRelayDisconnectLogsLiveStreams` 时观测到 1 次同类 503 flake
（“顶替后新隧道应正常服务，得到 503”）。不丢已开流的帧（流还没 Open），
但制造无谓的连接失败与 FENCE-REJECT 噪音，污染回测口径。

修复（最小，`internal/relay/relay.go` `ServeBackend`）：生产路径不再在
accept 时快照 fence，传零凭证，由 `handleConn` 在 Open 时原子采用当前
持有者（复用 `agentForFence` 既有零凭证语义）。显式 fence 的直接调用
路径保持严格拒绝旧凭证不变（`TestFencingRejectsStaleHolderWrites`、
`TestStaleForwardStillFenceRejected` 仍全过）——生产连接的 fence 只能
来自本表快照、无伪造面，快照在此只增加竞态误杀。

## 新增回归/竞态测试（`internal/relay/relay_backtest1433_test.go`）

| 用例 | 锁定语义 |
|---|---|
| `TestBacktestInFlightSurvivesReregisterStormExactlyOnce` | 在飞流发 part1 后经历 10 次同名重注册，释放后 part2 恰一次、part1 不重复、drop 计数与日志全零、当前隧道正常服务 |
| `TestBacktestHotReloadDoesNotInterruptInFlight` | 热加载三形态（no-op 同步 ×3、新增无关后端、同名改监听地址）全程在飞流跑完字节精确一次；改地址后新连接走新端口且执行端未重注册；`hot_reload` 同步/新增计数与最近变更精确 |
| `TestBacktestConcurrentSyncAndDropCountersRace` | 8×25 并发 `SyncBackends` + 8×100 并发 `noteStreamDrop`/快照（-race）：静默后 `total == sum(by_class) == 800`，`syncs == 200`，稳定真相源只 `Added` 一次 |
| `TestBacktestStaleSnapshotForwardRefusedNotMigrated` | 直接以旧 fence 调 `handleConn`（快照竞态的延迟运行形态）：503 + 一条 `FENCE-REJECT op=forward`，不迁移到新实例执行，drop 计数零增长 |
| `TestBacktestNewConnectionsDuringReplaceNever503` | 生产路径：30 轮重注册后立即发新连接，全部 200、无 `FENCE-REJECT op=forward`、drop 计数零（修复前为偶发 503 的形态） |

验证：`go test -race ./internal/relay/ ./internal/tunnel/` 连跑 6 轮全过
（无 DATA RACE）；新增用例 `-count=10` 全过；`go build ./...` 过；
`go test ./cmd/bridge/ ./internal/relayctl/ ./internal/dash/` 全过；
`go vet ./internal/relay/` 过。

## 部署后线上回测的 drop 计数口径（供对照）

以 `/v1/stats` 的 `stream_drops`（或 `relay-status.json` 同名字段）为准，
**不要用日志行数当口径**（`remote-rst` 按 backend 5 分钟窗口限频）：

- `total` / `by_class`：进程内单调累计，**进程重启清零**——对比时先记
  T0 快照（同时记录 pid/启动时间确认期间未重启），4h 后用增量
  `Δtotal`、`Δby_class` 对照基线，不用绝对值跨重启相减。
- `log_suppressed`：被限频吞掉的日志条数。日志口径换算：
  `remote-rst` 真实次数 = `by_class["remote-rst"]`；
  日志行数 ≈ 该类次数 − `log_suppressed`（窗口放行行尾带“此前 N 次未记录”）。
  旧基线 916 行/4h 是限频后的日志行数（且混有修复前正常完成误计的 remote-rst），
  不能与修复后的 `total` 直接比大小——请同时 reported Δtotal 与 Δ日志行数双口径。
- 分类判读：
  - `remote-close`（新端 FIN 正常完成）**不计数**，出现即说明统计被误读；
  - `remote-rst`：旧执行端正常关流的滚动升级噪音，可限频；执行端全部升级
    发 FIN 后应趋近 0；
  - `tunnel-closed` / `local-overflow` / `local-abort` / `accept-backlog` /
    `half-open-timeout`：逐条记日志、绝不抑制，**任一非零即真信号**，
    须按 class 与 `last_at` 定位（隧道死/慢消费者/半开泄漏）。
- 快照一致性：`total` 先于 `by_class` 自增，并发读取瞬间可能
  `total > sum(by_class)`（差为在飞的两条原子加），两个相邻快照取后者为准；
  静默后恒等（用例 3 已锁定）。
- 热加载回测口径：`hot_reload.syncs` 持续增长证明轮询活着；
  `added`/`removed`/`last_added`/`last_removed`/`last_change_at` 证明变更生效；
  `source_unavailable` 非零增量表示某轮读不到真相源（保持现状、不踢在线）；
  `backends_file.rejected` 增量表示坏配置被拒绝且旧表保留。

判定建议（部署后 4h 窗口）：`Δtunnel-closed = Δlocal-overflow =
Δlocal-abort = Δaccept-backlog = Δhalf-open-timeout = 0`，且
`Δtotal` 全部可由 `remote-rst`（存量旧执行端）解释 → 根因修复在线生效。

## 新问题

- 本支已修：上述 fence 快照竞态（生产路径 accept→顶替→handleConn 的
  调度窗口误杀新连接）。已同步 `lane_notify` 说明（现象/证据/影响/建议）。
- 残余观察（非阻塞，不在本支修复）：`streamUpWaitTimeout` /
  `retirePollInterval` 仍为包级普通变量，仅测试改写、生产代码不写，
  无生产竞争；但测试若在处理 goroutine 读到它们的窗口改写会触发
  `-race` 报告（开发中观测到 1 次与用例失败时序叠加的报告，
  基线与修复后多轮全量均未复现）。建议后续单独把该超时改为 atomic
  或在测试改写前停流，不阻塞本支回测结论。
