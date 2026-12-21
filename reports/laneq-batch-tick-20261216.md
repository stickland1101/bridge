# laneq 批量 tick 超卖修复（LANEQ-BATCH-TICK-0548）

- lane_id：`lane-laneq0548`
- 分支：`fix/laneq-batch-tick-20261216`
- 基线：`bridge beta=5743d0325a6fce5bff6d6edd5fddf7b0538687bb`
- 代码提交：`8f654f7cd09941a2e18d0fdfdf9f546b07399662`
- 隔离目录：`/work/laneq0548-bf2208516727/repo`
- 会话临时目录：`/tmp/lane-laneq0548`
- Marker：`LANEQ-BATCH-TICK-0548-DONE`

## Gate0

- `hostname` = `bf2208516727`，非 `hcss-ecs-47d5`；`/work` 存在。
- `df -h /work`：overlay 108G，可用 107G（≥20G），磁盘预检通过。
- 基线通过 `git ls-remote` 复核为 `5743d0325a6fce5bff6d6edd5fddf7b0538687bb`；凭据经
  capability broker（`cred-git-helper`）使用，非匿名克隆。

## 问题确认

按 `docs/keeper-integration-internal-20261216.md` §8 核实 `internal/lanequeue`：

1. 批量 tick 不扣空槽/不预留 inflight，且每次固定选 `eligible[0]`，同 tick 可反复
   使用同一后端并超卖。
2. `PeekNext` 与 `ClaimNext` 分离，claim 到的票面可能和容量判断不一致。
3. `dispatched` 没有超时回收；`Store.Complete` 没有 CLI 接线。

## 改动点

### `internal/lanequeue/dispatcher.go`

- `RouterCapacity.FreeSlots` 扣除共享的 sched inflight 计数；新增
  `RouterCapacity.ReserveInflight` / `ReleaseInflight`（60s 预留，best-effort）。
- `Engine` 新增 `Reserver`、`DispatchedTTL`、`TickResult.Reclaimed`。
- `Tick`：
  - 启动时调用 `RecoverStaleDispatched` 回收过期 `dispatched`。
  - 按后端维护本 tick 的剩余空槽预算：首个容量快照初始化，后续快照只取更小值
    （避免把本 tick 自己写的 inflight 预留重复扣减），成功 `MarkDispatched` 后递减。
  - 空位总数作为本 tick 批量上限，`MaxBatch` 仅作硬顶。
  - `PeekNext` 后按 `ClaimTicket(ticket_id)` 精确 claim，并复核票面字段
    （agent/working_dir/est_mb/requested_backend）一致，避免并发换票。
  - `pickSlot` 在 eligible 后端间轮转，替代固定 `eligible[0]`，修复批量不分片。
  - ledger claim 通过后预留 inflight；确定失败释放，unknown 保留到 TTL。
- 新增本地接口 `InflightState` / `InflightReserver`，避免 lanequeue 直接依赖 sched；
  `*sched.ColabRuntimeState` 在 CLI 层隐式实现。

### `internal/lanequeue/store.go`

- 新增 `ClaimTicket(ctx, ticketID)`：事务内精确把指定 eligible 票据转为 granted，
  返回 `(nil, nil)` 表示不再 eligible；事件 detail 标记 `exact`。
- 新增 `DefaultDispatchedTTL = 45m` 与 `RecoverStaleDispatched(ctx, ttl)`：
  `dispatched` 超时转 `unknown`（不自动重试），写队列事件，并在提交后 best-effort
  给未终结 dispatch 账本追加 `unknown` 事件；不会伪造 receipt。
- 新增 `noteDispatchUnknown`，只追加 unknown 审计事件，不改收据、不重排。

### `cmd/bridge/laneq.go`

- 新增 `bridge laneq complete <ticket|dispatch_id> [-detail TEXT] [-json]`，接线
  `Store.Complete`（仅收敛队列票据，不伪造 dispatch 收据）。
- `serve` 新增 `-dispatched-ttl`（默认 45m）；设置 `Engine.DispatchedTTL`，并在
  `RouterCapacity` 上接入 `sched.LoadColabRuntimeState()`。
- `serve` 对同一队列加单实例锁 `<queue>.serve.lock`，防止两个 tick 在写 inflight
  预留前同时探测同一空位。
- tick 输出增加 `reclaimed=%d`。

### `docs/lane-queue-mvp-20261216.md`

- 更新 CLI、批量预算/轮转/inflight 语义、dispatched TTL 与已知边界。

### `internal/lanequeue/lanequeue_test.go`

新增用例：

- `TestEngineBatchRespectsFreeSlotsAndRotates`：总空槽=3 时最多派发 3 票，后端轮转
  `A,B,A`，成功预留 3 次且不释放，剩余 3 票 attempts=0。
- `TestEngineSingleFreeSlotIsNotReused`：单空槽只派发 1 票，第二票未被 claim/超卖。
- `TestEngineReleasesInflightOnDefiniteFailure`：确定失败释放 inflight 并 requeue。
- `TestRecoverStaleDispatchedToUnknown`：超时 dispatched 转 unknown、账本追加
  unknown 事件、下一 tick 不重试。
- `TestCompleteKeepsCompletedOutOfStaleRecovery`：`Complete` 后不被 stale recovery
  覆盖。
- `TestClaimTicketClaimsExactPeekedTicket`：按 ticket_id 精确 claim，不替换 Peek 票。

## 测试证据

使用 `/tmp/lane-laneq0548/tools/go/bin/go`（go1.27.1）：

```text
$ go test -count=1 ./internal/lanequeue/... ./cmd/bridge/... ./internal/dash/...
ok  github.com/stickland1101/bridge/internal/lanequeue  0.664s
ok  github.com/stickland1101/bridge/cmd/bridge           25.130s
ok  github.com/stickland1101/bridge/internal/dash        9.461s

$ go vet ./internal/lanequeue/... ./cmd/bridge/...
（无输出，PASS）
```

全仓 `go test -count=1 ./...` 首轮仅既有 `internal/server`
`TestDestroyKillsEscapedProcess` 进程树清理超时（与本改动无关）；隔离重跑及
`go test -count=1 ./internal/server` 均 PASS：

```text
$ go test -count=1 ./internal/server -run '^TestDestroyKillsEscapedProcess$'
ok  github.com/stickland1101/bridge/internal/server  0.093s
$ go test -count=1 ./internal/server
ok  github.com/stickland1101/bridge/internal/server  27.635s
```

## 未做项

- 自动完成回执/session 回调未接线：当前通过 `bridge laneq complete` 人工/外部
  调用收敛；没有把 dispatch 账本 receipt 自动映射为队列 completed。
- `dispatch.Claim` 账本写入失败仍是 fail-open（只记 warning 后派发），未改为
  fail-closed（既有边界，需单独兼容性评审）。
- `Stats.Depth` 仍只统计 `queued`；`Expire` 仍只处理 queued/granted，dispatched
  由 `DispatchedTTL` 转 unknown 收敛。
- laneq 的 inflight 预留固定 60s TTL，未做长派发续期，也未在成功
  `MarkDispatched` 时立即释放（按 sched 既有语义，会话绑定后由执行端健康计数
  接管）。
- 仓库内仍无 HTTP 派发接收端（既有 §8 项 5）；SQLite 直接依赖未变（既有 §8 项 6）。
- 工作期间远端 `beta` 已从基线 `5743d03` 前进到 `8963576f`；本分支按任务指定
  基线 `5743d03` 提交，未直推/强合 `beta`，合入时需由集成方处理合并。

## 新问题

- **`check_user_feedback` 不可用**：调用返回
  `broker round-trip failed: No such file or directory (os error 2)`。
  现象/证据：本会话迁移后旧 `/tmp/.pi/mcp.json` 仍指向旧 parent connection，
  feedback broker 路径不存在；同通道 `lane_notify` 正常（start seq=1、milestone
  seq=2 均落盘）。影响：无法在任务中读取用户/委派者的中途反馈。建议：会话迁移
  后刷新 MCP parent-connection/socket 参数，或让 `check_user_feedback` 在 broker
  缺失时返回明确的“会话迁移后不可用”并自动重建连接。
- 未发现本次代码改动引入的新问题；§8 其余既有项见「未做项」。

LANEQ-BATCH-TICK-0548-DONE
