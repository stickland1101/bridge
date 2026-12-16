# Double heartbeat v2 follow-up report (DOUBLE-HEARTBEAT-V2-DONE)

- marker: `DOUBLE-HEARTBEAT-V2-DONE`
- lane_id: `lane-heartbeatv21448`
- 分支: `fix/double-heartbeat-v2-20261216`（只推本分支，未直推 `main`/`beta`，未部署）
- 源提交: `227ee6a52cb44d637adffe1e43e02f7cc45e36fc`（`fix/double-heartbeat-20261216`，批22 合 beta 时 `internal/lanequeue/store.go` 4 冲突跳过）
- 基线 beta: 任务时点 `f90ea98`；本 lane 克隆时 `f830afe`，作业期间 beta 两次前移：`ea22ca9`（仅 settlement docs，零重叠）后又至 `a7e1e60`（合入 `fix/bridge-lane-queue-mvp-v2-20261216`：done-event refill、slot guardrails、pause/rollback，触及 `dispatcher.go`/`store.go`/`control.go`/`cmd/bridge/laneq.go`）。最终以 merge 方式吸收 `a7e1e60186f9b8915c1125a85a37b7f00ee4c672`（broker 拒绝 force push，见下）
- 隔离 worktree: `/tmp/lane-lane-heartbeatv21448/wt-lane-heartbeatv21448`；会话目录 `/tmp/lane-lane-heartbeatv21448/`

## Gate0

- hostname `f23b6b34a5f3`（非 `hcss-ecs-47d5`）；`/work` 可写；`df` 可用 107G（>=20G，未拒绝）
- 环境含 capability-broker 租约变量（未读取/打印密钥值）；`origin` 为 broker git URL，显式 `--filter=blob:none` clone，未匿名 clone

## 执行与冲突解决

从 `origin/beta` 建分支，`cherry-pick 227ee6a`。冲突 4 文件（与批22 记录一致，其余自动合并），逐项按“保留双心跳语义 + 保留 beta 已合入语义”取舍：

| 文件 | 冲突 | 解法 |
|---|---|---|
| `internal/bridgedb/schema.go` | beta mailbox `schemaV2` vs 227 双心跳 `schemaV2`（同名异物） | mailbox 保留 v2 不变（checksum/名称不动）；双心跳 renumber 为 `schemaV3`，migration `{Version:3, Name:"double_heartbeat_lane_claim"}` |
| `internal/bridgedb/store.go` | 自动合并以 227 为准（`CurrentSchemaVersion=2`） | 手工改 `CurrentSchemaVersion = 3`；注释 `pre-v2`→`pre-v3` |
| `internal/bridgedb/mailbox_migration_test.go` | beta 硬编码 v2 | 任务指定 2 断言：`SchemaVersion != 2`/`BinarySchemaVersion != 2` → `!= 3`；连带 `schema_migrations` 计数 `2`→`3`（否则必红），注释同步 v2 mailbox + v3 heartbeat |
| `internal/bridgedb/phase1_test.go`、`store_test.go` | beta `(SELECT MAX(version)+1 ...)` / `migrations != 2` vs 227 `CurrentSchemaVersion+1` / `!= CurrentSchemaVersion` | 取 227 写法（参数化/常量化），v3 下自然成立 |
| `internal/lanequeue/store.go`（4 处） | 常量、Ticket 结构、init meta、scanTicket 的 beta env-tier/backtest 列 vs 227 双心跳列 | **并集**：常量保留 `DefaultMaxBacktestDepth*` 并加 `DefaultProgressHeartbeatTTL`；Ticket 保留 `EnvTier/LaneID/SessionTmp/Max*` 并加 `ClaimToken/LeaseHeartbeatAtMS/LeaseExpiresAtMS/ProgressHeartbeatAtMS/ProgressExpiresAtMS`；scanTicket 按并集 `ticketCols` 顺序扫描（含 `claimHash` 丢弃、raw token 不回填）；init 保留 beta“只升不降”的 meta `schema_version` upsert 至 3（去掉 227 的 REPLACE 写 2） |
| `internal/lanequeue/dispatcher.go`（吸收新 beta `a7e1e60` 时） | mvp-v2 的 `TickResult{Paused,SlotLimit,ActiveSlots,Refill*}` vs 本分支 `LivenessExpiredOnly` 同结构体冲突（仅此 1 处） | 并集：两组字段全保留；`Engine` 同时保留 `RefillRate` 与 `ProgressTTL`，tick 体同时保留 pause/slot/refill 逻辑与 `RecoverStaleClaims(lease,progress)`/`ClaimTicketWithTTLs`（维护清扫在 pause 检查之前，与 mvp-v2 既有次序一致）；`store.go`/`control.go` 自动合并并经全测验证。解法与独立 rebase 验证版逐字一致（`diff` 为空） |
| `internal/lanequeue/store.go`（非标记暗坑） | 自动合并不报冲突但出现**两个** `migrateTicketColumns` 定义（227 心跳列 + beta env 列），无法编译 | 合并为单个函数，列清单并集（env 7 列 + `claim_token_hash`/lease/progress 4 列），保留 227 的 `rows.Err()` 检查；纯列存在性迁移，meta 版本号不参与判定 |

## 保留的双心跳语义（两套 store 一致）

- lease/liveness 与 lane progress 为独立字段/独立 Go 类型（`LeaseHeartbeat(LMS)`≠`ProgressHeartbeat(LMS)`）、独立 TTL（`DefaultGrantLease`/`defaultGrantLease` vs `DefaultProgressHeartbeatTTL`）
- progress 过期才释放 claim：回 `queued`，账本已有 started 行则 `unknown`（不盲重试）；liveness 单独过期**不释放**，只在 sweep/`RecoverStaleClaims` 记 `LivenessExpiredOnly` 报告
- progress heartbeat 可在 liveness 已过期后受理（只续 progress）；lease heartbeat 仅当 progress 仍 fresh 时续 lease
- raw claim token 只在 claim 时内存返回一次，持久化只有 `sha256`（`claim_token_hash`/`tokenHash`/`claimTokenHash`），释放/完成时清 hash 与双心跳字段；DB scan 不回填 raw token
- unified mirror/import（`lane_import.go`、`unified.go`）双向携带两组 heartbeat/expiry
- beta 专属面未回退：backtest quota、`PeekNextExcluding`、`Stats` backtest 字段、legacy `RecoverStale`（现以同一 ttl 为 progress 窗的兼容层）均保留在位

## 验收

环境 `go1.27.5 linux/amd64`，rebase 到 `ea22ca9` 后的功能头上实测：

```text
go test -count=1 ./internal/lanequeue/ ./internal/bridgedb/ ./internal/sched/ ./internal/dash/ ./cmd/bridge/
ok  internal/lanequeue 2.781s
ok  internal/bridgedb  2.497s
ok  internal/sched     4.218s
ok  internal/dash      12.215s
ok  internal/cmd/bridge 33.038s
go build ./...  -> BUILD_OK (exit 0)
```

- 与 beta 无冲突可合：`ea22ca9` 时点 merge-tree exit 0 无冲突；beta 前移至 `a7e1e60`（mvp-v2）后 merge-tree 报 `dispatcher.go` 1 处冲突。本 lane 先以 rebase 验证解法（全测通过）准备 force-with-lease 更新，但 broker git relay 对 force push 返回 HTTP 403 拒绝，故改走快进路径：回到已推头 `62f9ad3`、`git merge origin/beta` 解同一冲突（结果与 rebase 版 `dispatcher.go` 逐字一致）、全测重跑通过后普通 push。最终分支第二父为 `a7e1e60`，对该 beta 天然无冲突可合。
- `gofmt -l` 仅报 `cmd/bridge/executorlink.go`，已核实 beta 原文件同样未格式化（既有问题，本分支未触碰）。

## 新问题（不阻塞，续动建议）

1. **lanequeue meta `schema_version` 语义含混**：beta 已是 3（env 列），本次并集列迁移后仍写 3，于是“v3”同时可能指仅 env 列或 env+心跳列两代 DB。功能上由列存在性迁移兜底，无实际故障；但下一次 lanequeue 列变更应 bump 到 4 以消歧（本次按任务范围未动，任务只要求 bridgedb renumber v3）。
2. **心跳 API 尚无周期性生产调用方**（phase-1 既有状态）：`HeartbeatLease/HeartbeatProgress`、`HeartbeatLane/HeartbeatLaneProgress` 除测试外无线上周期调用点，dispatcher 只在 claim/tick 时按双 TTL 建立/清扫。若续动工人不补发 progress 心跳，2m progress 窗会把长任务 claim 释放回队列——接入方必须先接好 progress 定期上报再依赖此保证（227 文档已定位 phase 1）。
3. **legacy `RecoverStale(ctx, ttl)` 语义已变**：现在 ttl 同时充当 lease 与 progress 窗（progress 过期才释放）。仓库内已无非测试调用方（dispatcher 已迁 `RecoverStaleClaims`），但仓外若有按“grant 时间+lease”口径调用的老代码，需按新口径复核。
4. beta 在本 lane 作业期间三次前移（`f90ea98`→`f830afe`→`ea22ca9`→`a7e1e60`）：最后一跳合入 mvp-v2 并与本分支在 `dispatcher.go` 产生真实冲突，已 merge 解为并集全测通过；合入批处理本分支时仍须对当时的 beta 复跑 `merge-tree`（当前证据对 `a7e1e60` 成立）。另注：mvp-v2 的 pause/slot/refill 与双心跳同处 dispatcher tick，语义正交，但后续若再改 Tick 维护次序，须同时保住“progress 清扫先于 pause 返回”这一既有次序。broker 拒绝 force push（403），后续 lane 如需 rebase 已推分支应改用 merge 或在首推前完成基线对齐。

DOUBLE-HEARTBEAT-V2-DONE
