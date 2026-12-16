# 双心跳分离 v4 结算报告

- 任务：`lane-heartbeat1736`
- 分支：`fix/double-heartbeat-v4-20261216`
- 基线：`beta` @ `5e7daa3`
- 参考：`fix/double-heartbeat-v2-20261216` @ `f05e7d3`（按内容语义重放，未整分支 cherry-pick）
- 代码提交：`7d0293f6b7730a087f3048b28b98c21a0ddef7e2`
- 标记：`DOUBLE-HEARTBEAT-V4-DONE`

## 结论

已完成双心跳分离并推送指定分支。`internal/bridgedb`、`internal/lanequeue` 及相关
dispatcher 集成均通过测试；完整 `go test ./...` 与
`CGO_ENABLED=0 go build ./cmd/bridge` 均通过。

## 心跳语义

| 域 | 含义 | 只延长 | 到期后果 |
| --- | --- | --- | --- |
| lease / liveness 心跳 | worker 或 lease 进程仍存活 | `lease_expires_at` | 仅 liveness 到期**不释放** claim |
| lane progress 心跳 | 车道工作仍在推进 | `progress_expires_at` | progress 到期**释放** claim |

- 只要 progress 新鲜，即使 liveness 已过期，claim 仍有效；此时上报 progress
  合法，且只更新 progress 截止时间。
- progress 到期后清除 owner、claim token hash 和两组心跳字段，ticket 回到
  `queued`；若 dispatch ledger 已有 started 行则回到 `unknown`，不做盲目重试。
- 两个域使用不同的 Go 类型（`LeaseHeartbeat`/`ProgressHeartbeat`、
  `LeaseHeartbeatMS`/`ProgressHeartbeatMS`），避免静默混用。
- claim token 只在领取时返回一次，数据库仅保存 `sha256(token)`。

## 与旧单心跳的兼容性

- `bridgedb` 迁移为增量 v4（beta 已有 mailbox v2、attempt epoch v3）。旧
  `lane_queue` 行保留原值，新心跳列默认 0；打开更新版本数据库仍进入只读降级。
- `ClaimLane`、`ClaimNext`、`ClaimTicket`、`HeartbeatLaneFenced`、
  `RecoverStale(ctx, ttl)`、`RecoverStaleDispatched(ctx, ttl)` 等旧入口保留。
  默认 progress 窗口为 2 分钟。
- `RecoverStale(ctx, ttl)` 将单一 `ttl` 同时用于两个窗口，保持旧的“到期即释放”
  行为；新代码使用 `RecoverStaleClaims(ctx, leaseTTL, progressTTL)`。
- `RecoverStaleDispatched` 语义不变：无回执的 dispatched ticket 仍转
  `unknown`，绝不自动重试。
- 升级前已 granted 的行若心跳列为 0，sweep 回退到 `granted_at + 默认窗口`，
  不会因升级立即释放或永久卡住。
- `lanequeue` 的 meta `schema_version` 仍为 beta 的 3；心跳列通过列检查 +
  `ALTER TABLE ... ADD COLUMN` 增量迁移，避免覆盖 beta 的受保护 v3 upsert。

## 验证

- `go test ./...`：通过（全部包）。
- `CGO_ENABLED=0 go build ./cmd/bridge`：通过。
- 新增测试：
  - `internal/bridgedb`: `TestLaneDoubleHeartbeatExpirySemantics`
  - `internal/lanequeue`: `TestDoubleHeartbeatExpirySemantics`、
    `TestEngineSeparatesLivenessAndProgressWindows`
- 分支远端 head（推送后 `ls-remote` 验证）：
  `refs/heads/fix/double-heartbeat-v4-20261216` 指向代码提交
  `7d0293f6b7730a087f3048b28b98c21a0ddef7e2`；本报告以后续独立提交推送。

## 新问题

无新增阻塞问题。沿用 v2 已知的残余风险：`lanequeue` 的 meta
`schema_version` 仍为 3 而表结构已有心跳列，版本号语义偏含混；当前由列检查
迁移兜底，未影响测试或兼容性。
