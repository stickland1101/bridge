# Lane / 回测 / 租约关系模型一期（只读面，2026-12-16）

状态：一期已实现于 `internal/backtest/relations.go`。本阶段只提供**只读**关系投影与
就绪判断，不落库、不改队列 schema、不改调度状态机、不领取或续期租约。

## 范围决策

仓内已有的关系模型对齐文档把“租约/所有权、依赖就绪、失败传播、门禁结果绑定、字段
所有权”留给后续关系模型阶段，并明确：若关系模型需要扩展字段/索引/状态迁移，应在
队列 schema 的下一版本统一设计，而不是在一期抢改
（`fix/backtest-check-gate-post-v2-20261216` 分支上的
`docs/backtest-check-gate-post-20261216.md` 的“与 5475 对齐点”一节；
`docs/backtest-env-separation-v3-20261216.md` 也指出租约关系模型仍由
`internal/backtest` / 后续 lane 拥有）。

因此一期选择 **API 只读面**：

- 输入是调用方给出的只读快照（lane、回测任务、租约），不假设三者已在同一张表；
- 输出是确定性的关系图、诊断、依赖环与逐任务就绪原因；
- 不新增表/列，不与在飞的 `depends_on`、heartbeat、warm-pool 等分支争同一 schema；
- 后续落库阶段可把 `RelationSnapshot` 的来源换成 SQLite/统一 DB 查询，而无需改变
  本期的判定语义。

## 实体与关系

| 节点 | 关键字段 | 说明 |
| --- | --- | --- |
| `lane` | `lane_id`、`lease_id`、`lease_epoch` | 执行车道；当前绑定一条租约（可空） |
| `backtest` | `dispatch_id`、`lane_id`、`task_class`/`kind`、`depends_on`、`lease_id`、`lease_epoch`、`state` | 一个 check/gate/post 回测任务 |
| `lease` | `lease_id`、`lane_id`、`epoch`、`expires_at_ms`、`released_at_ms` | 会话租约；代际用于 fencing |

有向边：

| 边 | 语义 |
| --- | --- |
| `lane_owns_lease` | lane 当前绑定该租约 |
| `backtest_runs_in_lane` | 回测任务归属该 lane |
| `backtest_uses_lease` | 回测任务在该租约/代际下执行 |
| `backtest_depends_on` | 回测任务之间的显式依赖 |

`task_class` 只接受 `backtest.check` / `backtest.gate` / `backtest.post`，也接受
`check` / `gate` / `post` 简写；阶段顺序固定为 check(1) < gate(2) < post(3)。

## 就绪判定（fail-closed）

`(*RelationView).Readiness(dispatchID)` 返回 `Ready` 与全部阻塞原因：

1. `completed` / `failed` / `cancelled` / `expired` 等终结态返回 `task_terminal`，
   不再可运行；
2. `queued` 允许尚未绑定租约（领取时才绑定）；`granted` / `dispatched` 必须有租约，
   否则 `lease_missing`；
3. 已绑定租约必须存在、未释放、未过期；否则 `lease_expired`；
4. 租约归属 lane 与任务 lane 不一致时 `lease_lane_mismatch`；
5. 任务记录的 `lease_epoch` 与租约当前 `epoch` 不一致时 `lease_epoch_mismatch`
   （旧代际写入必须被拒绝，而不是静默接受）；
6. 每个显式依赖必须为 `completed`：未完成 `dependency_pending`、失败/取消/过期
   `dependency_failed`、状态未知 `dependency_unknown`、不在快照中 `dependency_missing`；
7. 可选的 `ImplicitStageBarrier` 打开时，同 lane 更早阶段任务必须全部完成，否则
   `stage_barrier`。

依赖环用强连通分量检测，`Cycles()` 返回每个环内排序后的 dispatch ID 列表；
`Diagnostics()` 同时给出一致性错误/告警（缺失引用、代际不一致、阶段倒置、依赖环、
租约过期等）。

## API 用法

```go
view, err := backtest.BuildRelationView(backtest.RelationSnapshot{
    NowMS: nowMS,
    Lanes: []backtest.LaneRelation{{
        LaneID: "lane-a", LeaseID: "lease-1", LeaseEpoch: 3,
    }},
    Leases: []backtest.LeaseRelation{{
        LeaseID: "lease-1", LaneID: "lane-a", Epoch: 3, ExpiresAtMS: expiresMS,
    }},
    Backtests: []backtest.BacktestRelation{{
        DispatchID: "bt-check-1", LaneID: "lane-a", TaskClass: "backtest.check",
        LeaseID: "lease-1", LeaseEpoch: 3, State: "completed",
    }, {
        DispatchID: "bt-gate-1", LaneID: "lane-a", TaskClass: "backtest.gate",
        DependsOn: []string{"bt-check-1"}, LeaseID: "lease-1", LeaseEpoch: 3, State: "queued",
    }},
}, backtest.RelationOptions{ImplicitStageBarrier: true})
if err != nil {
    return err
}
ready, err := view.Readiness("bt-gate-1")
// ready.Ready == true；Lease 过期或代际不一致时 ready.Blockers 给出原因。
```

所有访问器返回副本：`Lanes()` / `Leases()` / `Backtests()` 按 ID 排序，
`Edges()` / `Diagnostics()` / `Cycles()` / `Dependencies()` / `Dependents()` 同样是
排序后的防御性拷贝；`Snapshot()` 返回规范化后的只读快照。

## 明确不在本期

- 关系表/列的持久化与迁移；
- 队列 claim 时根据 `depends_on` 做运行时准入、隐式屏障的强制执行；
- 失败传播、重试/取消策略、gate 结果与合入授权的绑定；
- 租约领取/续期/回收、执行端归属；
- CLI/HTTP 接口与 dash 展示；
- 任何部署、重启或控制面配置变更。

这些应在设计 lane 的关系模型定稿后，基于本期的类型与判定语义增量实现。
