# Lane 队列 MVP v2 审计与关键缺口实现（2026-12-16）

- Marker: `BRIDGE-LANE-QUEUE-MVP-V2-DONE`
- Lane: `lane-laneqmvp1427`
- 分支: `fix/bridge-lane-queue-mvp-v2-20261216`
- 基线: `origin/beta` @ `f90ea98`，合入 beta 前已同步最新 `origin/beta` @ `f830afe`（工作树 `/work/bridge-laneqmvp-880c0035`）
- 范围: 审计 beta 现有 `internal/lanequeue`，实现最关键缺口切片并补单测

## 1. 验收项逐条审计（缺口表）

| 验收项 | beta 基线现状 | 结论 | 本次切片 |
| --- | --- | --- | --- |
| control 内嵌 lanequeue + SQLite WAL | `internal/lanequeue/store.go` 已使用 `modernc.org/sqlite`、WAL、`busy_timeout`、单连接、`_txlock=immediate`；`cmd/bridge/laneq.go` 的 `serve` 在控制面二进制内运行；`0600` 权限、缺失 DB 自动 init、单实例锁均已有 | 已满足（不重做） | 保持，仅新增默认 guardrail meta（`INSERT OR IGNORE`，不覆盖旧库） |
| 槽位 target 13 / 硬顶 18 / 下限 8 | 只有排队深度上限 `DefaultMaxDepth=26`、`DefaultHardMaxDepth=512`，这是 backlog 深度不是并发槽位；`Engine` 实际并发只受 capacity 与 `MaxBatch=64` 限制，没有 13/18/8 护栏 | **核心缺口** | 新增 `SlotPolicy`（默认 13/18/8），`Normalize()` 强制夹取；`SetSlotPolicy` 持久化并写变更审计事件；`Engine.Tick` 用 `ActiveSlots(granted+dispatched) >= Effective()` 停止继续 claim |
| done 事件补位触发，rate 30s | `Complete()` 只写 `completed` 状态和事件；没有补位触发信号；`Engine` 只按周期 tick 盲目扫队列，无 30s 限速/合并 | **核心缺口** | `Complete()` 在同一事务内原子写 `done` 事件和 `refill_pending`；新增 `ClaimRefillTrigger` 原子消费：首次立即触发，30s 窗口内的新 done 合并为 pending 并返回 `RateLimited`；`Engine.Tick` 消费触发并在限速窗口内推迟该次补位，新增显式 `Engine.Refill` 事件驱动入口 |
| 护栏内移 | 已有 store 层深度/配额（prod/backtest 分离）、TTL、ledger 冲突、fail-closed dispatcher、envsep 校验；缺少并发槽位护栏和暂停态护栏 | 部分缺口 | 槽位策略、暂停态、补位限速均下沉到 store/Engine 事务与 tick，CLI 不能通过 `-max-batch` 绕过 13/18/8 |
| 失败 retry / resume-fix + 参数修改审计 | 已有可重试失败按 `RetryBackoff` 退避并受 `MaxAttempts` 限制，明确拒绝/unknown fail-closed，`complete`/`cancel` 人工收敛；没有独立的 `resume-fix` 子命令，也没有失败重试参数修改审计 | 仍有缺口（未在本切片全做） | 本切片仅对新增参数变更（slot policy、pause/resume）写 append-only 审计事件 `slot_policy_changed` / `queue_paused` / `queue_resumed`；完整 resume-fix 流程留作后续 |
| pause 回滚 | 无队列 pause 状态；只能改 dispatch/进程 | **缺口** | 新增持久化 `Pause/Resume/Paused`（meta + 审计事件）；`Engine.Tick` 在 paused 时只做维护、不 claim/dispatch，保留队列状态和 pending done 触发；resume 即无损回滚暂停；CLI 增加 `pause`/`resume` |

说明：`max_depth=26` / `hard_max_depth=512` 是排队积压深度上限，与本次验收的并发**槽位** 13/18/8 是两套不同护栏，因此未改动 backlog 默认值，避免破坏已有 429/backtest 配额语义。

## 2. 本次实现切片与理由

选择“done 事件补位触发 + 槽位护栏 + pause/回滚”作为切片：

1. 这三项是验收里 beta 完全缺失或直接缺失的控制面核心护栏，且都在 `Engine.Tick` 同一路径上，能形成闭环：**paused 阻断** → **done 触发** → **30s 限速合并** → **槽位 13/18/8 限制并发**。
2. `SlotPolicy` 默认值与验收数字一致，并作为硬护栏在 `Normalize()` / `Engine` 内生效，外部传更大 desired 最多夹到 18、传更小最多抬到 8。
3. 让 `Complete()` 与补位触发同事务写入，避免“票据已完成但触发丢失”的中间态；暂停时保留 pending 触发，恢复后仍可补位，保证回滚无损。
4. 失败 retry/resume-fix 流程涉及更大范围的状态机与操作契约，beta 已有退避/最大尝试/unknown 人工核对基础，故本切片不做半成品，只补参数变更审计事件并在缺口表明确标注剩余范围。

### 改动文件

- `internal/lanequeue/control.go`（新增）：`SlotPolicy`、`SetSlotPolicy`/`SlotPolicy`、`Pause`/`Resume`/`Paused`、`ClaimRefillTrigger`、`ActiveSlots`、meta 辅助与审计事件。
- `internal/lanequeue/store.go`：init 写入默认 guardrail meta；`Complete()` 原子写 `done` 事件与 pending 触发。
- `internal/lanequeue/dispatcher.go`：`Engine.Tick` 接入 pause、slot 上限、done 触发与 30s 限速；新增 `Engine.Refill` 与结果字段。
- `cmd/bridge/laneq.go`：新增 `pause` / `resume` 子命令与用法说明。
- `internal/lanequeue/control_test.go`（新增）：4 个单测覆盖槽位策略夹取/持久化、Engine 槽位上限（13→18→8）、done 补位触发与 30s 限速、pause 阻断与 resume 无损回滚。

## 3. 测试结果

执行命令：

```sh
go test ./internal/lanequeue/... ./cmd/bridge/...
```

结果：全部通过。

```text
ok  github.com/stickland1101/bridge/internal/lanequeue  1.612s
ok  github.com/stickland1101/bridge/cmd/bridge          25.583s
```

另复跑相关包（lanequeue/dash/bridgedb/cmd-bridge）与 `CGO_ENABLED=0 go build ./cmd/bridge`，均通过；合并最新 `origin/beta` 后再复测 lanequeue 包为准。

新增单测清单：

- `TestSlotPolicyGuardrails`：默认 13/18/8、desired 越界夹取到 18/8、hard_max 超 18 夹取、meta 持久化、参数变更审计事件。
- `TestEngineSlotCapEnforcesTargetHardMaxAndFloor`：capacity=100 / MaxBatch=64 时默认最多派发 13；desired=99 仅再派 5 到 18；desired=1 夹到 8 且 active=18 时不再 claim。
- `TestDoneEventRefillTriggerRateLimitedAt30s`：Complete 写 `done` 并立即触发补位；10s/25s 内 Tick/Refill 均限速且不派发；+30s 触发合并的 pending 并派发；无 pending 时 `Refill` 不扫 backlog。
- `TestPauseBlocksDispatchAndResumeRollsBack`：pause 后 Tick 不 claim、票据保持 queued；resume 恢复派发；paused 期间 pending done 触发不被消费，resume 后仍触发补位。

## 4. 新问题

- **lane_notify / check_user_feedback MCP 工具在本 harness 不可用**：当前工具面仅 bash/read/edit/write，无 `lane_notify` MCP 工具（旧沙箱曾报 `broker round-trip failed: No such file or directory (os error 2)`）。本 lane 按 `docs/lane-notify-inbox.md` 契约用仓内 `deploy/codeg-mcp-workspace.py` 的同一 `lane_notify()` 实现在本地 inbox 写 start/milestone/done 留痕（降级证据，不冒充控制面投递），事实仍以 origin 分支、beta 合入头与本报告 marker 交叉核验。建议迁移/执行端镜像恢复 codeg-mcp 工具面。其余无新增问题。
