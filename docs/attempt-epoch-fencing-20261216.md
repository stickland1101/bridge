# Attempt epoch / fencing token（一期 P0）

- 日期：2026-12-16
- 状态：一期代码骨架已落（分支 `fix/attempt-epoch-fencing-20261216`）；v2 已合入 beta 基线
  （分支 `fix/attempt-epoch-fencing-v2-20261216`，引入 `eb1db30` 并解与 beta 的冲突，见
  `reports/attempt-epoch-v2-20261216.md`）
- 范围：`internal/lanequeue` 与 `internal/bridgedb` 的 lane/attempt 模型；不改部署配置
- 二期候选的 receiver latch、v4 authority、回收与补位协议见
  [Attempt epoch phase 2](attempt-epoch-fencing-gpt62sol-20261216.md)；下文记录一期基线。

## 背景与威胁假设

调研结论：租约是 spot 资源，被回收/抢占时执行侧不会收到可靠预警。因此不能依赖
“租约还活着”的假设来决定谁能写票据；正确方向是 fencing epoch：每次 claim 在
资源侧（持久化 ticket 行上）分配一个单调递增的 epoch，所有 attempt 写都必须携带
自己捕获的 epoch，由存储层原子校验。旧 attempt 的迟到写（心跳、标记已派发、
requeue、完成）在 epoch 已推进后必须被拒绝。

一期只落字段、校验骨架与写入路径，不改变部署配置，也不改控制面。

## 模型改动

| 位置 | 字段/符号 | 说明 |
| --- | --- | --- |
| `internal/lanequeue.Ticket` | `Epoch int64` (`json:"epoch,omitempty"`) | `tickets.epoch`，claim 时 `epoch=epoch+1` |
| `internal/lanequeue` | `ErrStaleEpoch`、`ValidateAttemptEpoch(current, presented)` | `presented<=0` 或不等于 `current` 即拒绝 |
| `internal/bridgedb.LaneTicket` | `Epoch int64` (`json:"epoch,omitempty"`) | `lane_queue.epoch`，claim 时 `epoch=epoch+1` |
| `internal/bridgedb` | `ErrStaleEpoch`、`ValidateAttemptEpoch(current, presented)` | 同语义 |

### 存储与迁移

- `internal/lanequeue`：新库 `CREATE TABLE tickets` 直接带 `epoch`；旧库在 `Open`
  时经共享的增量迁移 `migrateTicketColumns` 检测并 `ALTER TABLE tickets ADD COLUMN
  epoch INTEGER NOT NULL DEFAULT 0`（与 beta 的 `env_tier` 等列同一条增量路径，互不
  覆盖；`meta.schema_version` 仍为 beta 的 `3`，不回退）。只读 `ReadView`
  在旧库尚未迁移时用 `0 AS epoch` 兼容读取，不创建/修改数据库。
- `internal/bridgedb`：forward-only migration **v3**
  `lane_queue_attempt_epoch` 执行 `ALTER TABLE lane_queue ADD COLUMN epoch INTEGER
  NOT NULL DEFAULT 0`（原分支的 v2 在 beta 已被 mailbox 迁移占用，故改号 v3）；
  `schemaV1`/`schemaV2` 保持字节不变，旧库 checksum 不受影响。二期对齐 beta 后，
  v4 仍为 `source_observations`；集成批E再顺延为 **v8**：
  v5=deploy_canary_results、v6=executor_memory_telemetry、
  v7=lane_ledger_evaluations、v8=lane_queue_authority；v1–v5 校验和不变。
  unified 镜像 `UpsertLaneTicket` 只更新同一 dispatch 的 `legacy_mirror` 行，
  且整个快照按 `(epoch, updated_at)` 严格前进。

旧行在 epoch 迁移中默认 `epoch=0`；可领取的行在下一次 claim 时原子递增至 `1`。
Unified v8（原 beta 对齐分支 v5）不猜测旧行来源：迁移前的行归为 `unclassified`，只读可见，既不能被领取
也不能被镜像覆盖。只有 `native` 行可以走 unified DB 的 claim 和 worker 写入路径。

## 校验与写入路径

- 纯校验骨架：`ValidateAttemptEpoch(current, presented)`；旧 epoch、0、未来 epoch
  统一返回可 `errors.Is` 的 `ErrStaleEpoch`。
- `internal/lanequeue` 新增 fenced 写入：
  - `MarkDispatchedFenced(ctx, ticketID, epoch, ...)`
  - `RequeueFenced(ctx, ticketID, epoch, reason, backoff, permanent)`
  - `CompleteFenced(ctx, ref, epoch, detail)`
  - 均在事务内校验 `t.Epoch == epoch`，并以 `WHERE ticket_id=? AND epoch=?`
    （以及 state 条件）更新；影响 0 行返回 `ErrStaleEpoch`/冲突。
  - dispatcher 在 claim 后使用 ticket 捕获的 `Epoch` 调用上述 fenced 方法。
- `internal/bridgedb` 新增 fenced 写入：
  - `HeartbeatLaneFenced(ctx, ticketID, claimToken, epoch, ttl)`
  - `CompleteLaneFenced(ctx, ticketID, claimToken, epoch, state, lastError)`
  - 事务内读取当前 epoch，校验后更新且附加 `AND epoch=?`。
- 兼容旧调用名（`MarkDispatched`/`Requeue`/`Complete`/`HeartbeatLane`/
  `CompleteLane`）保留，但内部读取当前 epoch 后转调 fenced 版本；新 worker 必须
  使用 fenced 方法并传 claim 时捕获的 epoch。

## 测试

- `TestAttemptEpochFencingRejectsOldAllowsCurrent`（lanequeue）：claim1→epoch1，
  requeue→claim2→epoch2；旧 epoch 的 mark/requeue/complete 全部 `ErrStaleEpoch`，
  当前 epoch 的 dispatcher/complete 放行。
- `TestOpenMigratesLegacyTicketsWithoutEpoch`（lanequeue）：模拟缺 `epoch` 的旧表，
  `ReadView` 兼容返回 epoch=0，`Open` 迁移后首次 claim 得 epoch=1。
- `TestLaneQueueAttemptEpochFencing`（bridgedb）：claim 递增 epoch；旧 epoch 的
  heartbeat/complete 被拒，当前 epoch 放行。
- 既有 `lanequeue`、`dispatch`、`bridgedb` 测试回归。

## 后续（不在本分支）

- [二期存储骨架与启用门禁](attempt-epoch-fencing-gpt62sol-20261216.md)提供 receiver
  latch 和确证补位；真实 receiver/keeper 的接线和 unified requeue API 不在此次范围内。
- 不改部署配置、不重启服务。
