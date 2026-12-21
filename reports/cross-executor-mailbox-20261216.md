# Cross-executor mailbox Phase 1 存储核心 — 结算报告

- Lane: `lane-mailbox1318`
- Branch: `fix/cross-executor-mailbox-20261216`
- Marker: `CROSS-EXECUTOR-MAILBOX-1318-DONE`
- Base: `beta` @ `faf48f5eab15dfba517d26efcf10fd9574d11d06`
- Code commit: `9918031211fc05f292f8494b2ba66206d0a3a51c`
- Design input: `docs/cross-executor-interaction.md`（来自 `origin/fix/cross-executor-interaction-20261216` @ `a34bb76`，原 marker `CROSS-EXECUTOR-INTERACTION-1037-DONE`）
- Merge target: `beta`；`main` 不动。本 lane 只推功能分支，合入由 merge lane 执行。
- 结论：Phase 1 控制面持久 mailbox 存储核心已完成，schema v2 以 forward-only 迁移叠加在 `beta` 的统一 DB v1 之上；实现 at-least-once poll、idempotent ack、handoff package、TTL/retry dead-letter、lease epoch fencing、cursor/subscription/gap 检测。未接网络/API、未部署/重启、未改控制面配置，也未引入 lease→lease 点对点传输。

## Gate0 与隔离

- 执行容器主机名 `1b7f55cfdcf2`（非控制面 `hcss-ecs-47d5`）。
- `/work` 存在；`df -BG /work` 可用约 `104G`（>=20G 门槛）。
- `origin` 为 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`，匹配 `stickland1101/bridge`；`remote.origin.promisor=true`、`partialclonefilter=tree:0` 保持。
- 隔离 worktree：`/work/bridge-lane-mailbox1318-uniq`；会话临时目录：`/tmp/lane-mailbox1318`。
- 未部署、未重启服务、未改控制面配置；未使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob diff；未匿名 clone，git 通过 `cred-git-helper` capability broker。

## Phase 1 交付范围

| 路径 | 内容 |
|---|---|
| `internal/bridgedb/schema.go` | 新增 `schemaV2`（`cross_executor_mailbox_v1`），`migrations` 追加 version 2；v1 checksum 原样保留。新增表：`lane_bindings`、`messages`、`message_deliveries`、`message_acks`、`topic_subscriptions`、`mailbox_cursors` 及 due/stream/rate/dead/cursor 索引。 |
| `internal/bridgedb/store.go` | `CurrentSchemaVersion=2`；新增 `SQL()`、`WithTx(ctx, fn)`（degraded 写入直接拒绝）、`DegradedReason()`、`NowMS()`，让 sibling store 复用统一 DB 连接、WAL/busy-timeout/foreign-key pragma 与单写事务。 |
| `internal/mailbox/mailbox.go` | `Open`/`Close`，上限/默认值/kind/state/result 常量，sentinel errors，payload_ref scheme、token/secret 正则前置拒绝。 |
| `internal/mailbox/send.go` | `Send` 事务内分配 per-`(from_lane, channel_key)` seq、写 message + delivery 快照；`(from_lane, idempotency_key)` 唯一，重复返回原消息且不新增 fan-out。`HandoffPackage`/`SendHandoff`/`ParseHandoffPackage`。 |
| `internal/mailbox/bindings.go` | `BindLane`/`RebindLane` lease/epoch fencing；epoch 前进时 requeue pending/sent 到新 lease；`Subscribe`/`Unsubscribe`；`State`/cursor 查询。 |
| `internal/mailbox/poll.go` | `Poll` 先 sweep 再按流 seq 升序 lease 到期 delivery（state=sent、attempts++、cursor seen），不删除未 ack；`Sweep` TTL→expired、重试上限→dead（control/handoff 不受 retry cap，保留到 TTL/显式 dead），同时置 message/delivery dead_letter；`MarkDeadLetter`；`DetectSequenceGaps`。 |
| `internal/mailbox/ack.go` | `Ack` 唯一键 `(message_id, lane_id)`；相同 result/detail_ref 重放返回 `Idempotent=true`，不同结果 `ErrAckConflict`；旧 epoch `ErrStaleLeaseEpoch`；acked/expired/dead 按状态拒绝；ack 推进 cursor acked。 |
| `internal/bridgedb/mailbox_migration_test.go` | v1 DB 原 checksum、原数据保留，原地升级到 v2；migration 数为 2，全部 mailbox 表存在。 |
| `internal/mailbox/mailbox_test.go` | 并发 send 跨两个 handle、重复 key、at-least-once poll、重复 ack/冲突、旧 epoch、TTL/retry dead、control 保留到 TTL、manual dead、handoff 往返/非法字段、topic fan-out/unsubscribe、cursor/gap、速率/pending 上限、secret 不落库。 |
| `internal/bridgedb/store_test.go`、`phase1_test.go` | 更新到 schema v2；未来 schema/degraded 测试改用 `CurrentSchemaVersion`/`MAX(version)+1`；新增表清单补齐。 |
| `docs/cross-executor-mailbox-p1.md` | 实现契约、schema/API、边界与上线后 backtest 复核清单。 |

## 关键语义

- **发送成功 = 事务提交**：send 返回时消息已可 poll；push 不在本 phase。
- **at-least-once**：poll 不删除/隐藏未 ack 消息，重复 poll 会重投；消费者必须用 `message_id` 或业务幂等键去重。
- **ack-once**：`message_acks` PK `(message_id, lane_id)`；第一次 ack 不可变，同结果重放幂等，不同结果冲突，不覆盖原 ack。
- **lease fencing**：`lane_id` 稳定，`lease_id`/`lease_epoch` 临时；旧 epoch poll/ack 返回 `ErrStaleLeaseEpoch`，旧 lease 不能 ack 新 lease 的消息。
- **handoff**：`kind=handoff` + `metadata_json` 中的 `task_id`/`state_ref`/branch/commit/cursor；`state_ref` 必填，metadata 的 `from_lane` 必须与消息发送 lane 一致。
- **dead-letter**：`dead_letter` 同时记录在 message 与 delivery；`expired` 与 `dead` 分状态保留审计，不物理删除 pending。
- **限制**：body ≤4096B；payload_ref ≤512B 且仅 `git://`/`bundle://`/`object://`/`artifact://`；metadata ≤16384B；默认 30 sends/min/sender（滚动 60s）、256 pending/sent/recipient、5 attempts、poll limit 20（max 50）。
- **secret**：capability token、`ghp_`/`github_pat_`/`sk-`、URL userinfo、PEM key 等模式在写 SQL 前拒绝；测试确认失败 send 不增加 message 行。

## 验收结果（实测）

环境：Go `1.27.5` linux/amd64；最终代码状态为 code commit `9918031`（报告提交前的功能提交）。

```text
$ go test -count=1 ./internal/mailbox ./internal/bridgedb ./internal/lanequeue ./internal/relayctl
ok  github.com/stickland1101/bridge/internal/mailbox    0.880s
ok  github.com/stickland1101/bridge/internal/bridgedb   1.748s
ok  github.com/stickland1101/bridge/internal/lanequeue  0.899s
ok  github.com/stickland1101/bridge/internal/relayctl   0.242s
exit 0

$ go test -count=1 -race ./internal/mailbox
ok  github.com/stickland1101/bridge/internal/mailbox    5.125s
exit 0

$ go test ./...
所有包 PASS（66 个 ok，0 FAIL）

$ go build ./...
exit 0

$ git diff --check
exit 0
```

覆盖验收点：并发 send/唯一 seq、重复 `idempotency_key` 不重复 fan-out、重复 poll 重投、重复 ack 幂等/冲突、stale epoch、TTL 过期、retry 上限 dead、control/handoff 保留至 TTL、handoff 往返、topic fan-out/unsubscribe、gap 检测、速率/深度上限、secret 拒绝且不落库、v1→v2 原地迁移且数据保留。

## 推送与远端核对

本 lane 只推 `fix/cross-executor-mailbox-20261216`；不推 `main`、不直接改 `beta`。推送后以 `git ls-remote origin refs/heads/fix/cross-executor-mailbox-20261216` 核对分支头与本地 HEAD 一致；最终 head hash 记录在 `lane-mailbox1318` 的 `lane_notify` done 事件中。合入 `beta` 由 merge lane 执行。

## Backtest 上线后复核

Phase 1 无运行时 endpoint，本次不需要部署/重启/配置变更。包含 schema v2 的控制面二进制上线后：

1. **部署前备份**统一 DB（`BRIDGE_DB` 或默认路径），确认磁盘空间；迁移只新增表/索引，不重写 v1 表。
2. **schema 核对**：`schema_migrations` 有 version 1（`initial_unified_schema`）和 2（`cross_executor_mailbox_v1`）；6 张 mailbox 表与 `idx_messages_due`/`idx_messages_topic`/`idx_messages_rate`/`idx_messages_dead_letter`/`idx_deliveries_due`/`idx_deliveries_lane_state`/`idx_deliveries_lease_epoch`/`idx_message_acks_lane_time`/`idx_topic_subscriptions_topic`/`idx_mailbox_cursors_channel`/`idx_lane_bindings_lease` 存在；v1 行数与 checksum 不变。
3. **回滚**：迁移 forward-only；旧二进制看到 schema 2 以 `schema_newer` 只读 degraded 打开，不删表、不写入。回滚二进制或停机恢复备份，禁止原地降级 schema。
4. **secret 抽查**：用拒收样例验证失败 send 不增加 `messages` 行；查询/日志不得打印 token 原值。
5. **功能复核**：先跑 `go test ./internal/mailbox ./internal/bridgedb`。P2 API 合并后，用两个不同 lease 绑定 lane A/B：send→poll→ack accepted；同 key 重发返回 duplicate；未 ack 再 poll 重投；同结果重复 ack 幂等、不同结果冲突；rebind epoch+1 requeue 且旧 epoch ack 被拒；TTL/retry 置 `dead_letter=1` 且保留 `expired`/`dead`；handoff 的 task_id/state_ref/branch/commit/cursor 往返一致。
6. **限流观察**：当前为滚动 60s 的 30 条/分钟上限，尚无 burst token bucket；P3 接入 429/Retry-After 时补 burst=10 与背压压测。

## 未做项 / 已知边界

- **P2 API/auth 未做**：无 HTTP `/v1/mailbox/*`、无 capability token 校验、无 token 派生 `from_lane`、无 MCP `mailbox_*` 工具。
- **P3 push/wake 未做**：无 relay 隧道 wake hint、无长轮询、无 push worker/退避/合并；poll 是唯一投递保证。
- **P4 branch-lock/交互模板未做**：设计 §2.3 的 `branch_locks` 未加入 v2（属 merge-lane 串行化阶段），未来 v3 可 additive 添加；未实现 request/response 高层模板。
- **P5 运维面未做**：无保留期清理任务、dash/metrics、独立 spool、feature flag、生产压测。
- **速率实现**：`internal/mailbox` 当前只做滚动 60s 的 30/min + pending 深度上限；设计的 burst=10 token bucket 与 429/Retry-After 留到 P3 网络层。
- **payload_ref 校验**：Phase 1 只校验 scheme/长度/secret；`git://` commit 40/64 hex、bundle/object/artifact 登记与可达性由 P2 API/接收方验证。
- **无点对点传输**：未添加 lease→lease 连接、直连 DB、dialer/listener；控制面统一 DB 仍是唯一 source of truth。

## 新问题

无阻塞性新问题；未发现数据破坏、secret 落库或 schema 迁移失败。以上“未做项/已知边界”均为已声明阶段边界，不是本轮回归。

## 回滚

本 lane 只新增 schema v2 表与 `internal/mailbox` 包，未接线任何运行时路径；回滚代码提交 `9918031` 即可恢复旧行为。已升级的 DB 可继续由旧二进制以 `schema_newer` 只读 degraded 打开，或停机恢复部署前备份；不要原地删除/降级 v2 表。
