# Attempt epoch fencing v2 — ATTEMPT-EPOCH-V2-DONE

- Marker: ATTEMPT-EPOCH-V2-DONE
- Lane: lane-epochv21448
- Branch: `fix/attempt-epoch-fencing-v2-20261216`
- Base: `origin/beta` @ `f830afed823069a157e60c4ed7dcf1aefa12069c`
- Source settled branch: `fix/attempt-epoch-fencing-20261216` @ `eb1db301cdda9b3af83ea0b169f39c029d893e95`
  (merge-base with beta then: `ce5feeb`)
- Gate0: executor host `880c0035d70a` (≠ `hcss-ecs-47d5`), `/work` writable probe OK,
  `df` ≈107G free (>20G). Isolated worktree `/tmp/lane-lane-epochv21448/wt`.

## 背景

一期 `eb1db30` 已结算，但 merge 批 18 合 beta 时
`internal/bridgedb/store.go` 与 `internal/lanequeue/store.go` 冲突被跳过
（cred-events `7146803`、wip-checkpoint `d344372` 已入 beta）。
本分支从当前 `origin/beta` 建线，引入 `eb1db30` 并逐文件解冲突，
保留一期 fencing 语义：旧 attempt 写被拒、新 attempt 正常。

## 冲突与解法（`git merge eb1db30`，4 文件冲突）

| 文件 | 冲突本质 | 解法 |
| --- | --- | --- |
| `internal/bridgedb/schema.go` | beta v2 = cross-executor mailbox (`schemaV2`)；eb v2 = lane_queue epoch | mailbox v2 原样保留；epoch 改号 **v3** `lane_queue_attempt_epoch` (`schemaV3`)；`migrations=[1,2,3]` |
| `internal/bridgedb/store.go` | beta 新增 `ErrUnsupported` 与 eb `ErrStaleEpoch` 同块冲突；`CurrentSchemaVersion` beta=2 / eb=2 | 两错误都保留；`CurrentSchemaVersion=3` |
| `internal/bridgedb/store_test.go` | 迁移计数硬编码 2、未来版本硬编码 3（与新 Current=3 冲突） | 计数用 `len(migrations)`；未来版本用 `MAX(version)+1` 与 `CurrentSchemaVersion+1`（保留 beta 泛化写法） |
| `internal/lanequeue/store.go` | beta 大幅扩展 ticket 列（`env_tier`、`lane_id`、`session_tmp`、资源上限…）与 `migrateTicketColumns`；eb 同位置加 `epoch` 且 `schema_version=2` | `ticketCols`/`scanTicket` = beta 全列 + `epoch`（位于 `attempts` 后）；epoch 列加入 beta 共享增量迁移 `migrateTicketColumns`，`meta.schema_version` 保持 beta 的 3 不回退 |
| `internal/lanequeue/dispatcher.go` | 自动合并 | claim 后改调 `RequeueFenced`/`MarkDispatchedFenced` 并传 claim 捕获的 `t.Epoch`，beta 的 env_tier/lane 变更比较保留 |

### beta 侧集成补强（auto-merge 未覆盖的语义缺口）

- `internal/lanequeue/unified.go`：`ticketToUnified` / `unifiedToTicket` 补传 `Epoch`
  （否则镜像行 epoch 恒 0、读回丢失 fencing token）。
- `internal/bridgedb/lane_import.go`：`UpsertLaneTicket` INSERT 带 `epoch`，
  ON CONFLICT `epoch=MAX(lane_queue.epoch, excluded.epoch)` —— 过期镜像不得把
  epoch 回退解 fencing，前向镜像仍可推进。
- `internal/bridgedb/mailbox_migration_test.go`：beta 测试硬编码
  `SchemaVersion==2` / 迁移数==2，随 v3 改为 `CurrentSchemaVersion` / `len(migrations)`，
  并断言 v1 库升级后 `lane_queue.epoch` 已存在（v2+v3 同程升级）。

## 与 beta 既有字段的关系（不互相覆盖）

- **wip checkpoint**（`d344372` 已入 beta）：仅 docs/Makefile/validator，无 store 字段，本分支未触碰。
- **双心跳**：核实 beta 当前**尚无** `lease_heartbeat_at_ms`/`progress_heartbeat_at_ms`
  （`fix/double-heartbeat-20261216@227ee6a` 未入 beta）。本分支的 epoch 迁移走共享
  增量列清单、claim 只做 `epoch=epoch+1`，不删除/不重写任何列；后续双心跳合入时
  其 claim/heartbeat 更新须与 epoch 条件更新叠加（见「新问题」）。
- **env-tier 等 beta 列**：`TestAttemptEpochFencingPreservesBetaTicketColumns` 断言
  claim/requeue/claim/stale-reject/complete 全程 `env_tier`、`lane_id` 不变，
  epoch 1→2 正常推进。

## fencing 语义（保留一期）

- claim 原子 `epoch=epoch+1`（lanequeue `ClaimNext`/`ClaimTicket`、bridgedb `ClaimLane`）。
- `ValidateAttemptEpoch(current, presented)`：`presented<=0` 或不等于 current → `ErrStaleEpoch`。
- lanequeue：`MarkDispatchedFenced`/`RequeueFenced`/`CompleteFenced` 事务内校验并
  `WHERE epoch=?` 条件更新；旧名兼容转调（读当前 epoch）。
- bridgedb：`HeartbeatLaneFenced`/`CompleteLaneFenced` 同语义；旧名兼容转调。
- 旧库：lanequeue 经 `migrateTicketColumns` 补 `epoch` 列（旧行 0，首次 claim 得 1），
  只读 `ReadView` 对缺列旧库返回 `epoch=0`；bridgedb 经 migration v3 补列，v1/v2 checksum 不变。

## 测试

- 新增/沿用回归：
  - lanequeue `TestAttemptEpochFencingRejectsOldAllowsCurrent`、
    `TestOpenMigratesLegacyTicketsWithoutEpoch`（一期，auto-merge）、
    `TestAttemptEpochFencingPreservesBetaTicketColumns`（v2 新增）、
    unified 镜像 epoch 断言（扩展 `TestUnifiedShadowMirrorPromptFreeAndFallback`）。
  - bridgedb `TestLaneQueueAttemptEpochFencing`（一期，auto-merge）、
    `TestUpsertLaneTicketEpochNeverRewinds`（v2 新增）、
    mailbox 迁移测试随 v3 更新。
- `go test ./internal/bridgedb/... ./internal/lanequeue/... ./internal/dispatch/...` 全绿。
- `go build ./...` 全绿。
- `go test ./...` 全仓全绿（exit 0）。

## 合 beta 验证

- 本分支基于 `origin/beta@f830afe`；推送前 beta 已前进至 `a7e1e60`
  （lanequeue control/refill 系列，含 `control.go` 与 dispatcher tick 重构）。
  在 scratch worktree 以 `origin/beta@a7e1e60` 为基底实际 merge 本分支：
  无冲突，`go test ./internal/bridgedb/... ./internal/lanequeue/...` 全绿、`go build ./...` 通过；
  随后把 `a7e1e60` 合入本分支并复测后推送，故最终 HEAD 可直接合入当前 beta。
  未直推 `beta`/`main`，只推本分支。

## 新问题 / 后续

1. **双心跳合入时的二次冲突预警**：`227ee6a` 未入 beta，其
   `ticketCols`/claim 双 TTL 更新写与本分支 epoch 列/条件更新同区域，
   合入时须叠加（保留 `epoch` 列与 `epoch=?` 条件、心跳列独立更新），预计小冲突、
   非语义冲突。本分支不预合双心跳（超出一期 eb1db30 范围）。
2. **系统路径未加 epoch 门禁**：beta 的 RecoverStale/Cancel/Expire 等系统写路径
   按 ticket/state 操作、不读 epoch（也完全不写 epoch 列），属调度侧恢复而非
   attempt 写；旧 attempt 后续写仍被 fenced 路径拒绝，下一次 claim 递增 epoch。
   若二期要收紧，须逐个评估这些路径的调用方，不在本分支范围。
3. lanequeue `meta.schema_version` 维持 beta 的 3（epoch 并入增量列迁移而非新版本），
   与 `envsep_test` 期望一致；如后续需要版本区分 epoch 迁移，可在双心跳合入时统一升版。

## 附件

- 一期 docs：`docs/attempt-epoch-fencing-20261216.md`（已更新 v3/共享迁移表述）
- 一期 report：`reports/attempt-epoch-fencing-20261216.md`
