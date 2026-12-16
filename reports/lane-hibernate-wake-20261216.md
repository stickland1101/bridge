# Lane hibernate/wake skeleton（phase 1）

- Lane: `lane-hibernate1345`
- 分支：`fix/lane-hibernate-wake-20261216`
- Base：`origin/beta` @ `faf48f5eab15dfba517d26efcf10fd9574d11d06`
- Worktree：`/work/bridge-lane-hibernate1345-uniq`
- 任务：PLAN sec4 P2（executor-bridge-ui ephemeral-sandbox row）的最小骨架：
  等待外部条件的 lane 进入 `hibernated`（冻结会话、释放并发槽位），只有真实租约
  死亡才走后续迁移；`wake` 通过 `/fencing` 代际校验后回到 claim 路径。
- 范围：只改 `internal/lanequeue` 模型与单测；不改部署/配置/控制面，不重启服务。

## Gate0

- `hostname`：`1b7f55cfdcf2`（非生产 host `hcss-ecs-47d5`）
- `/work` 存在：是
- `origin`：`stickland1101/bridge`（`code.stickland.top` capability broker URL）
- `df` `/work` 可用：>= 20G（约 107G 起）
- 隔离 worktree：`/work/bridge-lane-hibernate1345-uniq`
- session tmp：`/tmp/lane-hibernate1345/`
- 结论：通过，执行写入。

## 模型改动

| 位置 | 改动 | 说明 |
| --- | --- | --- |
| `internal/lanequeue/store.go` | `StateHibernated = "hibernated"` | 新增休眠态，不占并发槽位 |
| `internal/lanequeue/store.go` | `Ticket.OccupiesSlot()` | 仅 `granted` / `dispatched` 占用槽位；`queued` / `hibernated` 不占 |
| `internal/lanequeue/store.go` | `Store.Hibernate(ctx, ref, reason)` | `granted` / `dispatched` -> `hibernated`，清 `granted_at_ms`，写 `hibernated` 审计事件；已休眠幂等；非活动票据返回 `ErrNotHibernatable` |
| `internal/lanequeue/store.go` | `Store.Wake(ctx, ref, fence)` | `hibernated` -> `queued`，要求 fence 等于当前 `Attempts` 代际，否则 `ErrStaleWake`；写 `woken` 事件；下一次 claim 递增 `Attempts` |
| `internal/lanequeue/store.go` | `Store.OccupiedSlots(ctx)` | 仅统计 `granted` + `dispatched`；休眠/排队不计入 |
| `internal/lanequeue/store.go` | `Stats.Hibernated` / `Stats.OccupiedSlots` | `Stats`、`ReadView`、列表排序、`Export` 统计同步支持休眠态 |
| `internal/lanequeue/dispatcher.go` | `Engine.Hibernate(ctx, ref, reason)` | 调用 store 休眠，并尽力释放该 ticket 的 in-flight 预留，使槽位立即归还 |
| `internal/lanequeue/unified.go` | unified 只读视图 | 统计 `hibernated` 与 `occupied_slots`（仍只读、不改 unified schema） |

### 状态机增量

```
queued ──claim──> granted ──dispatch──> dispatched
                     │                     │
                     └──────Hibernate──────┴──> hibernated
                                                    │
                                        Wake(fence==Attempts)
                                                    │
                                                    v
                                                  queued ──claim──> granted
```

- `hibernated` 不在 `RecoverStale` 的 `granted` 扫描范围内：等待外部条件不是租约死亡，
  不会触发迁移/重试。
- 休眠只释放槽位，不丢 ticket 行和审计事件；wake 后重新进入 claim 路径。
- **Epoch/fencing 说明**：base `faf48f5` 尚无 `fix/attempt-epoch-fencing-20261216`
  的 `Epoch` 字段；本骨架使用已有的单调 `Attempts` 作为 phase-1 代际 fence。
  `Wake` 必须携带休眠时的 `Attempts`，旧代际/未来代际/重复 wake 统一返回
  `ErrStaleWake`；后续 epoch 分支合入后可将同一 fence 参数替换为 epoch 校验。
- 未改 SQLite schema（不新增列），旧库无需迁移。

## 测试

命令与结果（`/tmp/lane-hibernate1345/`）：

```sh
$ gofmt -l internal/lanequeue          # 空
$ go test ./internal/lanequeue -count=1 -v
ok  github.com/stickland1101/bridge/internal/lanequeue  2.503s
$ go build -p 2 ./internal/lanequeue ./cmd/bridge       # BUILD_RC=0
```

新增单测：

- `TestHibernateFreesSlotAndWakeReclaims`：claim 占 1 槽 -> hibernate 后
  `OccupiedSlots=0`、`Stats.Hibernated=1`、`RecoverStale` 不触碰休眠票据；其他票据可
  使用释放的槽位；wake 后回到 `queued` 并被成功重新 claim（attempts 递增）。
- `TestWakeRejectsStaleFence`：未来 fence、重复 wake、新 claim 后的旧代际 wake 全部
  `ErrStaleWake`；当前代际按 `dispatch_id` wake 放行。
- `TestEngineHibernateReleasesInflightSlot`：`Engine.Hibernate` 对已派发票据释放
  `colab` in-flight 预留并归还槽位。

既有 `internal/lanequeue` 全部测试通过（含 unified mirror/export/claim/requeue/
stale recovery 回归）。

## New issues

none

## 约束遵守

- 只推送本 lane 分支 `fix/lane-hibernate-wake-20261216`，不推 `main`，不推 `beta`。
- 未改部署/配置/控制面，未重启服务。
- 未使用匿名 clone、未使用禁用 git 参数，未触碰其它 worktree。
- 无新增 schema 迁移或外部依赖。
