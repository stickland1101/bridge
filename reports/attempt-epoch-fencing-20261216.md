# attempt epoch / fencing token 一期 — 结算报告

- Lane: `fix/attempt-epoch-fencing-20261216`
- Marker: `ATTEMPT-EPOCH-1303-DONE`
- Branch: `fix/attempt-epoch-fencing-20261216`
- Base: `beta` @ `ce5feeb9791454457924d64f5d4bec24ac3eed78`
- Merge target: `beta`；`main` 不动
- 结论：一期 epoch 字段、迁移、校验骨架与单测完成；不改部署配置。

## Gate0 与隔离

- 初始 Gate0：hostname 为 12 位 hex，未单独采信；正面核验 `/work` 存在、
  `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`、
  `df -h /work` 可用 ≥20G，均通过后才写入。
- 隔离 worktree：`/work/bridge-lane-epochwip1303`（从 `origin/beta` 单分支
  `--filter=blob:none --no-tags` 拉取后建分支）；会话临时目录
  `/tmp/lane-lane-epochwip1303`。
- 仅提交/推送本 lane 分支；未改部署配置、未重启、未改控制面。

## 执行过程与迁移恢复

- 初始在 `/work/bridge-lane-epochwip1303` 完成子项 1 代码修改后，发生会话迁移
  （旧租约传输中断）；新环境 hostname 变化，worktree 与会话临时目录均已丢失。
- 按「迁移丢 worktree 时按上下文重建并 milestone 上报」处理：重新做 Gate0
  （`/work` 存在、origin 核对、可用 107G），重建
  `/work/bridge-lane-epochwip1303` 与 `/tmp/lane-lane-epochwip1303`，按上下文
  重放代码/测试修改并重新跑通测试；已发 `lane_notify(kind=milestone,
  marker=MIGRATION-REBUILD)`。
- 未推送中间未完成状态；最终以一次完整分支提交推送。

## 修复内容

| 文件 | 改动 |
| --- | --- |
| `internal/lanequeue/store.go` | `Ticket.Epoch`；`tickets.epoch` 列与旧库幂等 ALTER 迁移（meta schema_version=2）；`ErrStaleEpoch` + `ValidateAttemptEpoch`；`MarkDispatchedFenced`/`RequeueFenced`/`CompleteFenced` 及事务内 epoch 条件更新；旧方法兼容转调 fenced；`ReadView` 对旧库以 `0 AS epoch` 兼容；claim 时 `epoch=epoch+1` 并记事件。 |
| `internal/lanequeue/dispatcher.go` | claim 后所有 requeue/mark-dispatched 改用 ticket 捕获的 `Epoch` 调 fenced 方法。 |
| `internal/lanequeue/lanequeue_test.go` | 新增旧 epoch 写被拒/当前 epoch 放行测试；旧表迁移与只读兼容测试。 |
| `internal/bridgedb/schema.go` | 新增 migration v2 `lane_queue_attempt_epoch`（`ALTER TABLE lane_queue ADD COLUMN epoch ...`），`schemaV1` 不变。 |
| `internal/bridgedb/store.go` | `LaneTicket.Epoch`；`CurrentSchemaVersion=2`；`ErrStaleEpoch` + `ValidateAttemptEpoch`；claim 原子递增 epoch；`HeartbeatLaneFenced`/`CompleteLaneFenced`；旧方法兼容转调。 |
| `internal/bridgedb/store_test.go` | 迁移计数/版本更新；新增 bridgedb epoch fencing 测试。 |
| `docs/attempt-epoch-fencing-20261216.md` | 一期设计、威胁假设、模型/迁移/校验接口、测试与后续边界说明。 |

## 验收结果（相关测试）

```text
cd /work/bridge-lane-epochwip1303
go test -timeout 90s ./internal/bridgedb/...
ok  github.com/stickland1101/bridge/internal/bridgedb  2.166s

go test -timeout 90s ./internal/dispatch/...
ok  github.com/stickland1101/bridge/internal/dispatch  0.240s

go test -timeout 90s ./internal/lanequeue/...
ok  github.com/stickland1101/bridge/internal/lanequeue  1.062s

go test -timeout 90s ./internal/lanequeue/... ./internal/bridgedb/... ./internal/dispatch/...
```

回测说明：覆盖旧 epoch 写（mark dispatched / requeue / complete / heartbeat）被
`ErrStaleEpoch` 拒绝、当前 epoch 放行；cover 旧 schema 无 `epoch` 列时只读兼容与
`Open` 迁移后首次 claim 分配 epoch=1；`schemaV1` 未改动以避免已部署 DB checksum
冲突。未改部署配置，故无部署/重启回测。

## 推送与远端核对

见结算时 `git ls-remote --heads origin refs/heads/fix/attempt-epoch-fencing-20261216`
及最终 commit SHA（推送后记录于结算摘要）。

## 新问题

无（仅会话迁移导致 worktree 丢失，已按流程重建并 milestone 上报，非代码缺陷）。
