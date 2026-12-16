# Lane hibernate/wake v2（重放 ef92534 到 beta）

LANE-HIBERNATE-WAKE-V2-DONE

- Lane：`lane-hibernatev21448`
- 分支：`fix/lane-hibernate-wake-v2-20261216`
- 源提交：`ef9253434603134c2443a961b78f2548b9d917e0`（`fix/lane-hibernate-wake-20261216`，merge 批24 合 beta 时 `internal/lanequeue/store.go` 冲突 abort 跳过）
- Base：`origin/beta` @ `a7e1e60186f9b8915c1125a85a37b7f00ee4c672`
  （派单时记 beta@`ea22ca9`，建分支前 fetch 发现 beta 已前进两步至 `a7e1e60`，故以最新 `origin/beta` 为基）
- Code commit：`ec4bf81a139fa23279cd4f63b3fab659862e28c0`（本报告为其上 docs commit）
- Worktree：`/tmp/lane-lane-hibernatev21448/repo`（由已有本地仓 `/work/bridge-brokeranc1433` 以 `git worktree add` 建立，非匿名 clone）

## Gate0

- `hostname`（executor）：`f23b6b34a5f3`，非控制机 `hcss-ecs-47d5`
- `/work` 可写：是（写测试通过后已清理）
- `df` 可用：约 106G（> 20G 拒绝线）
- 隔离 worktree 后缀唯一：`/tmp/lane-lane-hibernatev21448/`
- 结论：通过，执行写入。

## 冲突解决（cherry-pick ef92534 → beta@a7e1e60）

实际冲突 3 处（store.go 2 处 + dispatcher.go 1 处），逐处保留两边语义：

| # | 位置 | beta（HEAD） | ef92534 | 解法 |
| --- | --- | --- | --- | --- |
| 1 | `store.go` `Stats` 结构体 | 新增 `BacktestQueued/BacktestDepth/MaxBacktestDepth`（env-separation v3） | 新增 `Hibernated/OccupiedSlots` | 全字段保留：两组字段并存 |
| 2 | `store.go` `Stats()` 尾部 | `BacktestDepth=BacktestQueued; Depth=Queued-BacktestQueued` | `Depth=Queued; OccupiedSlots=Granted+Dispatched` | 保留 beta 的 Depth 分层语义 + `OccupiedSlots`；hibernate 的 Depth==0 断言在无 backtest 队列时仍成立 |
| 3 | `dispatcher.go` `maxBatch` 后 | 新增 `refillRate()`（done-event refill 30s 窗） | 新增 `Engine.Hibernate` | 两函数并存（冲突标记曾吞掉 `refillRate` 的右括号，已补全） |

cherry-pick 其余部分（`StateHibernated`、错误变量、`Ticket.OccupiesSlot`、`List` 排序、
`OccupiedSlots()`、`Store.Hibernate/Wake`、`ReadView`、`export.go`、`unified.go`、
原 v1 三个单测与 v1 报告）自动合并，逐项人工核对后保留。

## 保留的语义（验收三点）

- **等待外部条件 → lane 冻会话释放槽**：`Hibernate` 仅允许 `granted/dispatched -> hibernated`
  （清 `granted_at_ms`，写 `hibernated` 审计事件）；`OccupiedSlots()` 与 beta 新增的
  slot guardrail `ActiveSlots()`（13/18/8）都只计数 `granted+dispatched`，休眠立即不占槽；
  `Engine.Hibernate` 同步释放 in-flight 预留。
- **租约真死才迁移**：`RecoverStale` 只扫 `granted`、`RecoverStaleDispatched` 只扫
  `dispatched`、`Expire` 只扫 `queued/granted` — `hibernated` 全部不触碰，等待不是死亡，
  不触发 requeue/unknown 迁移。新增回归同时断言两个 recovery 路径。
- **唤醒续跑不丢 claim**：`Wake(ref, fence)` 要求 `state==hibernated && fence==Attempts`，
  否则 `ErrStaleWake`（未来代际/旧代际/重复 wake 全拒）；成功后回 `queued`，下一次 claim
  `attempts+1` 并保留 ticket 行与全部审计事件。

## v2 额外修复（超出 ef92534 原样）

- `Engine.Hibernate` 幂等防重复释放：原实现对已休眠票据再次调用会二次
  `ReleaseInflight`（双重释放可致超发槽位）。现先读 prior state，已休眠则跳过释放。
- `ExportSnapshot` 补填 `Stats.OccupiedSlots`（原 ef 只加了 `Hibernated` case，
  export 统计会恒为 0，与 `Stats()/ReadView` 不一致）。
- 新增回归 `TestHibernateWithBacktestTierStatsAndRecovery`（分层 Depth + 两 recovery
  排除 + `ActiveSlots` 一致 + Wake 重 claim + Export OccupiedSlots）与
  `TestHibernateRejectsQueuedAndEngineIdempotentRelease`（queued 不可休眠 +
  Engine 两次 Hibernate 只释放一次）。

## 测试

在 `/tmp/lane-lane-hibernatev21448/repo`：

```sh
$ gofmt -l internal/lanequeue            # 空
$ go vet ./internal/lanequeue            # 0
$ go test ./internal/lanequeue/ -run 'TestHibernate|TestWake|TestEngineHibernate' -v
# 5/5 PASS（含 v2 新增 2 个）
$ go test ./internal/lanequeue/ ./internal/bridgedb/ ./internal/dash/ ./cmd/bridge/ -count=1
ok lanequeue 4.102s / bridgedb 3.246s / dash 10.598s / cmd/bridge 32.297s
$ go build ./...                          # exit 0
$ git merge-tree --write-tree origin/beta HEAD   # exit 0 → tree 9279734056622e56232258b46aa69bdc063d3d8c
```

## New issues

- unified 只读视图的 `Stats.Hibernated` 按本页返回行计数（`bridgedb.LaneQueueStats`
  无 hibernated 字段）：`limit` 小于休眠总数时会少计。沿用 ef92534 做法，未扩 scope 改 bridgedb，建议后续补。
- `hibernated` 票据不可直接 `Cancel`/`Complete`（须先 Wake）：沿用 ef92534 skeleton 语义。
- `Wake` 不延长 `deadline_ms`：休眠跨过 deadline 后 wake 回 queued 会被 claim 路径排除并由
  `Expire` 到期 — 沿用 ef92534 语义；若后续期望长休眠，需单独设计 deadline 顺延。
- `ReadView` 的 `Stats.Depth` 仍为全部 queued（含 backtest），与 `Stats()` 的分层 Depth
  不一致：beta 既有分歧，本次未触碰，仅记录。
- `Engine.Hibernate` 的防双重释放是顺序幂等护栏；并发重复调用的竞态窗口理论上仍可能
  双重释放（store 事务保证状态行不损坏，仅 reserver 计数为 best-effort）。

## 约束遵守

- 只推送本分支 `fix/lane-hibernate-wake-v2-20261216`，未直推 `main`/`beta`。
- 未匿名 clone、未读密钥、未部署、未改部署/配置/控制面。
- 无新增 schema 迁移或外部依赖。
