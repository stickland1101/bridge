# LANEQ-AUTO-SETTLE-DONE

- Taskbook: `LANEQ-AUTO-SETTLE-DONE` (`fix/laneq-auto-settle-20261219`)
- Repo: `github.com/stickland1101/bridge`
- Base: `origin/main` @ `9e5fba8638b73503afca37e5c48ae944168c5c5c` (not `beta`)
- Branch: `fix/laneq-auto-settle-20261219`
- Code head covered by this report: `5b05d9a`
- Host: `3722f2c6c0c1` (Gate0: hex container hostname, non-production; no production access)
- Date: 2026-12-18 (host clock; taskbook dated 20261219)
- Status: DONE
- Marker: `LANEQ-AUTO-SETTLE-DONE`

## 1. 结论

`dispatched` 票据现在由 `serve` tick 内的单一结算器自动收敛到终态，无需人工
`complete`：

- `internal/lanequeue/settle.go`：有界转录尾部解析、双快照活性判断、inbox 只读
  关联、silent-length 判据、zombie/spawn/blocked-grace 分类。
- `internal/lanequeue/dispatcher.go`：`Engine.Settler` 在 `Expire` 之后、
  `RecoverStaleDispatched` 之前、pause 判断之前运行；`TickResult.Settle` 暴露结果。
- `cmd/bridge/laneq.go`：`serve` 的阈值/转录根 flag 与 env，默认开启 `-settle`。

所有终态都走既有 `Store.CompleteFenced` / `Store.RequeueFenced`（永久），没有新增
状态机，没有新增终态写路径。

## 2. 验收项对照

| 验收项 | 实现 | 测试/证据 | 结果 |
|---|---|---|---|
| 只扫 `dispatched` | `Settler.Run` → `Store.List(ctx, StateDispatched, limit)` | 结算测试均从 dispatched 票开始；终态后 `Scanned=0` | PASS |
| 转录尾部有界读取 | `readTranscriptTail` 最多 `TailBytes`（默认 256KiB），从文件尾 `ReadAt`，首行可能残缺则丢弃 | `TestSettleNormalDoneAndTurnEndCompletes` 等；smoke `bytes=209` | PASS |
| 快照/重启安全 | 每个 ticket 的首次观察只建 baseline；大小回退/epoch 变化/external 变化重新 baseline；快照不落盘，重启最多多一个 baseline tick | `TestSettleFirstBaselineDoesNotKillOldTranscript` | PASS |
| inbox `done` + 非 silent `turn_end` → completed | `terminate("completed", "inbox+transcript")` → `CompleteFenced` | `TestSettleNormalDoneAndTurnEndCompletes`；smoke 事件 `completed ... source=inbox+transcript` | PASS |
| 正常 `turn_end` 静默超阈值、无 done → completed + `no-inbox` 注记 | `terminate("completed", "transcript_no_inbox")` | `TestSettleTurnEndWithoutInboxCompletesAfterQuiet`、`TestSettleStaleInboxBeforeDispatchIsIgnored` | PASS |
| silent length（工具后零文本、`end_turn`、pi 把 `length` 洗成 `end_turn`）→ failed `silent_length`，绝不自动重派 | `turnEvidence.silentLength`；`RequeueFenced(..., permanent=true)`；不 Requeue 回队列 | `TestSettleSilentLengthFailsWithoutRedispatch`（并断言 `Stats.Queued==0`）、`TestSettleExplicitLengthStopFails` | PASS |
| blocked inbox → grace 后 unknown | blocked 事件年龄 < grace 只观察；≥ grace 永久终态，reason 含 `unknown` | `TestSettleBlockedWithinGraceIsNotTerminal`、`TestSettleBlockedBeyondGraceBecomesUnknown` | PASS |
| zombie（转录停长超宽容阈值、无 `turn_end`）→ unknown，绝不重派 | 90m 默认；`RequeueFenced` 永久；reason 前缀 `unknown` | `TestSettleZombieBecomesUnknownAndNeverRetries`（断言状态 unknown 且不再扫描/不回队列） | PASS |
| 空壳（无 external/转录/inbox）→ failed spawn | 15m 后 `terminate("failed", "spawn")` | `TestSettleEmptyShellSpawnFailed` | PASS |
| 绑定缺失 → UNKNOWN 注记，不猜 | `settle_binding_missing` 事件去重；不终态 | `TestSettleBindingMissingAnnotatesUnknownThenSpawnGrace` | PASS |
| unknown 与 failed 严格区分，unknown 不自动重试 | failed reason 不含 `unknown`；unknown reason 含 `unknown`；两者都 `permanent=true` | silent/spawn 断言 failed；zombie/blocked 断言 unknown；`Stats.Queued==0` | PASS |
| 终止走既有 Complete/terminal 接口并触发补位 | `CompleteFenced`（自带 refill pending）或 `RequeueFenced` + `RequestRefill`；Engine 下一 tick `ClaimRefillTrigger` | smoke：ticket 1 completed 后 ticket 2 被派发；`TestEngineSettlesWhilePaused` | PASS |
| 写事件（证据来源/判据/转录字节） | completed/failed/unknown 事件 detail 含 `source`、`tail`、`stop`、`bytes`；binding 事件单独去重 | `settleEventDetails` 断言；smoke 事件原文见 §7 | PASS |
| 重复 tick / 重启幂等 | 终态票不再出现在 dispatched；事件不重复；baseline 不杀在飞票 | `TestSettleIsIdempotent`、`TestSettleFirstBaseline...` | PASS |
| 可观测（事件/CLI） | DB events + `TickResult.Settle` + `serve` 日志 `laneq settle: ...`；`-once` 打印逐票决策 | smoke 日志；`go test ... -run TestSettle` | PASS |
| 阈值全 flag/env 可调 | 见 §3 | `bridge laneq serve -h`；`go build ./cmd/bridge` | PASS |
| pause 语义：结算继续、只停派发 | `Engine.tick` 先 `Settler.Run`，后 `Paused` 判断 | `TestEngineSettlesWhilePaused` | PASS |
| 45m `dispatched` → unknown 兜底保留 | `RecoverStaleDispatched` 未改；结算在其之前 | `TestRecoverStaleDispatchedToUnknown` | PASS |

## 3. 阈值、flag/env 与理由

| 阈值 | 默认 | Flag | Env | 理由 |
|---|---:|---|---|---|
| 自动结算开关 | on | `-settle` | `BRIDGE_LANE_SETTLE` | 默认开启才能让 dispatched 自动收敛；可一键回到旧行为。 |
| 正常 turn_end 静默结算 | 10m | `-settle-after` | `BRIDGE_LANE_SETTLE_AFTER` | 足够区分“慢但活着”的一轮；太长会长期占槽，太短会误判。 |
| 僵尸 unknown | 90m | `-settle-zombie-after` | `BRIDGE_LANE_SETTLE_ZOMBIE_AFTER` | 迁移/挂起 lane 可能长时间不写转录（6154）；宁可 unknown 也不 failed。 |
| 空壳 spawn | 15m | `-settle-spawn-after` | `BRIDGE_LANE_SETTLE_SPAWN_AFTER` | 无 external/转录/inbox 说明 spawn 没有产生会话；15m 后 failed 才有意义。 |
| blocked 宽限 | 60m | `-settle-blocked-grace` | `BRIDGE_LANE_SETTLE_BLOCKED_GRACE` | 给 operator 处理/恢复的时间；超时才保守转 unknown。 |
| 尾部字节 | 256KiB | `-settle-tail-bytes` | `BRIDGE_LANE_SETTLE_TAIL_BYTES` | 一轮 turn 的尾部足够判断，避免整文件读取。 |
| 每 tick 上限 | 64 | `-settle-max-tickets` | `BRIDGE_LANE_SETTLE_MAX_TICKETS` | 限制单 tick I/O，避免积压时拖住派发。 |
| 转录根 | `$CODEG_ACP_TRANSCRIPTS` → `~/.local/share/codeg/acp-transcripts` | `-settle-transcripts` | `BRIDGE_LANE_SETTLE_TRANSCRIPTS` | 与 dash/keepersnap 的转录根一致，递归解析不假设 pool 名。 |
| inbox 根 | `laneinbox.DefaultRoot()` | `-inbox-root` | （沿用 laneinbox 现有覆盖） | 与 inbox-wake 共用同一目录。 |

### 与 45m dispatched TTL 的关系

`Engine.tick` 顺序是 `Expire → settlement → RecoverStaleDispatched → RecoverStale → pause → inbox wake`。
因此：

- 结算先有机会得出 completed/failed/unknown；已有结论的票不会再被 45m 兜底处理。
- 结算到 45m 仍无结论时，既有兜底把它标成 `unknown`（永远不是 failed，也永远不自动重派）。
- `settle-zombie-after` 默认 90m 大于 45m；若要让 90m 的迁移宽容真正先于兜底生效，
  部署时应把 `-dispatched-ttl` 调到 ≥ `-settle-zombie-after`。默认保持 45m 是任务书
  要求的 PASS_TO_PASS 语义，本分支没有改动它。
- 这条兜底会回收槽位但不会停止外部 agent；它只会产生 unknown，不会造成自动双跑。

## 4. 绑定契约与两条路径的接缝

### 绑定契约

1. 首选 `ticket.external_id`。
2. 仅当 ticket.external_id 为空、且 lane inbox 最新事件显式带 `external_id` 时，才用
   inbox 的 external_id；否则不猜。
3. lane_id 只用于定位 `<inbox-root>/<lane_id>/`；不会跨 lane 搜索。
4. inbox 事件必须晚于 `dispatched_at_ms`；若带 external_id 且与 ticket 不一致则忽略。
5. 转录按 `<root>/**/<external_id>.jsonl` 解析；`.jsonl.gz` 永不使用；同 id 多文件取
   mtime 最新者。
6. 绑定缺失只写一条去重的 `settle_binding_missing` 事件，并继续交给 grace/兜底；
   不会因为缺绑定就立刻终态。

### 路径 1：派发/队列

`cmd/bridge/laneq.go serve` → `lanequeue.Engine.Tick` → `Settler.Run` →
`Store.List(StateDispatched)` → `Store.CompleteFenced` / `Store.RequeueFenced`。
结算不 claim、不 dispatch、不改 `dispatched_at_ms`，只读转录尾部和 inbox 文件。

### 路径 2：终态/回执

`Settler.terminate` 只调用既有接口：

- completed：`Store.CompleteFenced`（同一事务里 `markRefillPendingTx` + `done` 事件）。
- failed/unknown：`Store.RequeueFenced(..., permanent=true)`，随后 `RequestRefill`。
  unknown 的 reason 必含 `unknown`，从而落入 `StateUnknown`；failed 的 reason 不含
  `unknown`，落入 `StateFailed`。两者都不会回到 queued。

## 5. 防误杀

1. 只处理 `StateDispatched`，不碰 queued/granted。
2. 每票首次观察只建 baseline；转录被截断/替换/epoch 变化重新 baseline。
3. 非 `turn_end`/非 `usage_update` 的尾部增长 → `live`，本 tick 绝不终态。
4. silent length 必须在同一可见 turn 内先见 tool、后见零文本；若尾部从 turn 中间开始，
   `HasTool=false`，保守判为非 silent。
5. `usage_update` 不结束 turn；只有真正的 `turn_end` 才触发 turn 规则。
6. inbox 必须晚于 dispatch 且 external 一致（若双方都有）。
7. zombie/spawn/blocked 全部用宽容阈值；unknown 永久终态，绝不自动重派。
8. blocked 在 grace 内只观察，不终态。
9. 尾部读取有界；坏行/半行跳过；`.jsonl.gz` 不参与。
10. 终态用 epoch fencing；终态后不再出现在 dispatched 列表，重复 tick 无副作用。
11. no-inbox completed 只回收队列槽位；分支真伪仍由 keeper ledger 验证。

## 6. 测试

### FAIL_TO_PASS（改前失败原文 → 改后）

改前（stub 实现，`/tmp/laneqsettle-before.txt`，rc=1）13 个测试失败：

| 测试 | 改前 |
|---|---|
| `TestSettleNormalDoneAndTurnEndCompletes` | `completed = 0, want 1` |
| `TestSettleTurnEndWithoutInboxCompletesAfterQuiet` | `completed = 0, want 1` |
| `TestSettleSilentLengthFailsWithoutRedispatch` | `failed = 0, want 1` |
| `TestSettleExplicitLengthStopFails` | `ticket ... State:dispatched ..., want failed silent_length` |
| `TestSettleZombieBecomesUnknownAndNeverRetries` | `unknown = 0, want 1` |
| `TestSettleEmptyShellSpawnFailed` | `failed = 0, want 1` |
| `TestSettleBindingMissingAnnotatesUnknownThenSpawnGrace` | `missing binding was not annotated` |
| `TestSettleLiveGrowthIsNeverTerminal` | `live = 0, want 1` |
| `TestSettleUsageOnlyGrowthFollowsTurnEndRules` | `completed = 0, want 1 after turn_end rules` |
| `TestSettleFirstBaselineDoesNotKillOldTranscript` | `second observation = ... State:dispatched, want unknown (not failed)` |
| `TestSettleStaleInboxBeforeDispatchIsIgnored` | `turn_end without inbox evidence = ... State:dispatched, want completed after quiet` |
| `TestSettleIsIdempotent` | `terminal ticket settled twice` |
| `TestEngineSettlesWhilePaused` | `pause stopped settlement: ... State:dispatched` |

改后：`go test ./internal/lanequeue -run 'TestSettle|TestEngineSettlesWhilePaused' -v`
共 17 个结算测试全部 PASS（13 个 FAIL_TO_PASS + blocked-within-grace/cancelled-growth
两个改前即通过的守卫 + 改后补充的 foreign-inbox/blocked-beyond-grace 两个守卫）。
UNKNOWN 从不计为 PASS：zombie/blocked 测试是断言“产品状态为 unknown”的测试本身 PASS。

### PASS_TO_PASS

| 命令 | 结果 |
|---|---|
| `go test ./internal/lanequeue` | `ok ... 4.367s` |
| `go test ./internal/laneinbox` | `ok ... 0.036s` |
| `TestPauseBlocksDispatchAndResumeRollsBack` | PASS |
| `TestRecoverStaleDispatchedToUnknown` | PASS |
| `TestPauseLandingMidTickStopsNewDispatch` | PASS |
| laneinbox watermark/fail-open 全量（含 `TestRestartWatermarkNoReplay`、`TestPollMissingDirectoryFailOpen`、`TestCorruptWatermarkFailOpen`） | 10/10 PASS |

## 7. Smoke（真跑 `bridge laneq`）

环境：临时 DB/ledger、fake dispatch+health HTTP 服务、假 inbox 与转录目录；
capacity=1，确保 ticket 1 结算后 ticket 2 才补位。

命令（完整可复现脚本见 `reports/laneq-auto-settle-20261219-smoke.sh`）：

```
bridge laneq enqueue -db /tmp/.../q.db -ledger /tmp/.../dispatch-ledger.jsonl \
  -dispatch-id d-smoke-1 -agent pi -dir /tmp -lane-id lane-smoke -prompt 'smoke first'
bridge laneq enqueue ... -dispatch-id d-smoke-2 ...
bridge laneq serve -db /tmp/.../q.db -ledger /tmp/.../dispatch-ledger.jsonl \
  -config /tmp/.../backends.json -dispatch-url http://127.0.0.1:PORT/dispatch \
  -interval 1s -max-batch 4 -inbox-root /tmp/.../inbox \
  -inbox-watermark /tmp/.../state/inbox-watermark.json \
  -settle-transcripts /tmp/.../transcripts -settle-after 5s \
  -settle-zombie-after 10m -settle-spawn-after 10m -settle-blocked-grace 10m
```

原始输出节选（完整输出保存在 `/tmp/laneqsettle-smoke.out`）：

```
--- enqueue #1 ---
ticket: lq-20261218-422bec8cf2d5a1df
dispatch_id: d-smoke-1
state: queued
position: 1
depth: 1/26
rc=0
--- enqueue #2 ---
ticket: lq-20261218-b7ee6d0f53d41220
dispatch_id: d-smoke-2
state: queued
position: 2
depth: 2/26
rc=0
--- d-smoke-1 dispatched; writing transcript+inbox ---
--- d-smoke-1 auto-settled completed ---
--- d-smoke-2 dispatched by refill; writing transcript+inbox ---
--- d-smoke-2 auto-settled completed ---
```

serve 日志原文：

```
2026-12-18T18:01:32Z laneq: laneq tick: dispatched=1 expired=0 recovered=0 requeued=0 failed=0 free_slots=1
2026-12-18T18:01:33Z laneq: laneq settle: scanned=1 completed=0 failed=0 unknown=0 baseline=1 live=0 annotated=0
2026-12-18T18:01:34Z laneq: laneq settle: scanned=1 completed=1 failed=0 unknown=0 baseline=0 live=0 annotated=0
2026-12-18T18:01:34Z laneq: laneq settle: lq-20261218-422bec8cf2d5a1df completed inbox+transcript tail=turn_end bytes=209 source=inbox+transcript seq=1 tail=turn_end stop="end_turn" bytes=209
2026-12-18T18:02:32Z laneq: laneq tick: dispatched=1 expired=0 recovered=0 requeued=0 failed=0 free_slots=1
2026-12-18T18:02:33Z laneq: laneq settle: scanned=1 completed=0 failed=0 unknown=0 baseline=1 live=0 annotated=0
2026-12-18T18:02:34Z laneq: laneq tick: inbox-wake events=1 lanes=lane-smoke refill_triggered=true refill_rate_limited=false
2026-12-18T18:02:34Z laneq: laneq settle: scanned=1 completed=1 failed=0 unknown=0 baseline=0 live=0 annotated=0
2026-12-18T18:02:34Z laneq: laneq settle: lq-20261218-b7ee6d0f53d41220 completed inbox+transcript tail=turn_end bytes=209 source=inbox+transcript seq=1 tail=turn_end stop="end_turn" bytes=209
```

最终状态：`queued=0 granted=0 dispatched=0 completed=2 failed=0 unknown=0`（两张票均
completed；ticket 2 的 `granted_at_ms` 晚于 ticket 1 的 `finished_at_ms`，证明是结算后补位）。

事件原文：

```
('lq-20261218-422bec8cf2d5a1df', 'enqueued', ...)
('lq-20261218-422bec8cf2d5a1df', 'granted', 'attempt=1 epoch=1 exact')
('lq-20261218-422bec8cf2d5a1df', 'dispatched', 'epoch=1 backend=fake external_id=ext-d-smoke-1 fake dispatch accepted')
('lq-20261218-422bec8cf2d5a1df', 'completed', 'epoch=1 settle: source=inbox+transcript seq=1 tail=turn_end stop="end_turn" bytes=209')
('lq-20261218-422bec8cf2d5a1df', 'done', 'refill trigger queued')
('', 'refill_triggered', 'requested_at_ms=... last_refill_at_ms=0 rate_ms=30000')
('lq-20261218-b7ee6d0f53d41220', 'granted', 'attempt=1 epoch=1 exact')
('lq-20261218-b7ee6d0f53d41220', 'dispatched', 'epoch=1 backend=fake external_id=ext-d-smoke-2 fake dispatch accepted')
('lq-20261218-b7ee6d0f53d41220', 'completed', 'epoch=1 settle: source=inbox+transcript seq=1 tail=turn_end stop="end_turn" bytes=209')
('lq-20261218-b7ee6d0f53d41220', 'done', 'refill trigger queued')
```

`SMOKE_OK`，`SMOKE_RC=0`。

## 8. 新问题与残余风险

1. **45m 兜底仍可能先于 90m 僵尸判据**：这是保留的既有语义，不是本分支引入。它只会
   产生 unknown，不会 failed、不会自动重派；但会回收槽位。若要真正获得 90m 迁移宽容，
   需把 `-dispatched-ttl` 调大。
2. **内存快照**：重启/`serve -once` 的第一次观察是 baseline，因此单次 `-once` 不会结算；
   这是有意的重启安全，不是漏结算。
3. **inbox 事件可能没有 external_id**：laneinbox 的 `Event` 结构没有该字段。此时只能靠
   ticket 自带的 external_id 关联转录；缺绑定时只注记 + 走 grace/兜底，绝不猜。
4. **转录目录歧义**：同 UUID 多文件时取 mtime 最新；极端情况下可能选错会话，但只会导致
   “看不到 turn_end” 的保守结果，不会把活票误判为 completed。
5. **未接触真实生产转录/inbox**：按 guardrail 只用 fixture 与 fake HTTP 服务；真实
   codeg 转录格式若有未覆盖的 stopReason 变体，会落到保守的“非 silent/非 normal”路径。

## 9. 复现

```
export GOCACHE=/tmp/laneqsettle-gocache
go test ./internal/lanequeue ./internal/laneinbox -count=1
go vet ./internal/lanequeue ./cmd/bridge
go build -o /tmp/laneqsettle-bridge ./cmd/bridge
BR=/tmp/laneqsettle-bridge reports/laneq-auto-settle-20261219-smoke.sh
```

LANEQ-AUTO-SETTLE-DONE
