# lane-queue enable R2 最小接线子路规格

父任务：`fix/lane-queue-enable-r2-20261223`（checkpoint，只盘点与规格，不做大改）
子路建议：`fix/lane-queue-enable-r2-wiring-20261223`，marker `LANE-QUEUE-ENABLE-R2-WIRING-DONE`
基线：`main@3bd5903`（本 checkpoint 的隔离 clone）

## 0. 为什么是“接线”而不是“再写调度器”

`lane_queue` 真调度已在 main：状态机在 `internal/bridgedb/lane_schedule.go`，
owner 循环在 `internal/lanelledger/scheduler.go:157`，已在
`internal/lanelledger/reconcile.go:312-322` 被调用，flag/env 在
`cmd/bridge/reconciler_owner.go:118-127` 接线。剩余缺口是**可运维接线**：
运行中的 owner 没有 schedule 状态可观测面，部署单元没有显式 schedule env，
lifecycle registry 没有登记。子路只补这三处，不改状态机、不切流。

## 1. 范围（只做三件小事）

### 1.1 status 可观测面（`cmd/bridge/reconciler_owner.go`）

`reconciler-owner status` 目前只输出表计数与 dynconc tick，看不到 schedule。
最小改动：在 `reconcilerOwnerStatus` 的 `out` map 增加只读字段：

| JSON key | 来源 | 语义 |
|---|---|---|
| `schedule_mode` | `f.scheduleMode` 经 `NormalizeScheduleMode` | `off|shadow|single|full` |
| `schedule_kill` | `f.scheduleKill` | kill switch 是否生效 |
| `schedule_ready` | `db.CountNativeLaneActive` + `db.ListAdoptableLaneMirrors` 的计数和（只读） | 与 tick 的 ready 同口径 |
| `schedule_cutover` | `schedule_ready >= f.scheduleReadyMin` | 是否过切流门槛 |
| `lane_queue` | `db.LaneQueueStats` 的 Total/Queued/Granted/Dispatched/LegacyMirrors | 真实行分解，不只看总行数 |

文本行同步追加 `schedule=%s ready=%d cutover=%t kill=%t`。不新增表、不写库。

### 1.2 部署单元显式 env（`deploy/systemd/bridge-reconciler-owner.service`）

在既有 `Environment=` 行旁增加，默认仍由代码保持 `off`：

```
Environment=BRIDGE_OWNER_SCHEDULE=shadow
Environment=BRIDGE_OWNER_SCHEDULE_SHADOW_LEDGER=/home/collin/.local/state/bridge/lane-schedule-shadow.jsonl
Environment=BRIDGE_OWNER_SCHEDULE_KILL=0
```

- 只允许先 `shadow`；`single/full` 必须由 keeper 在 registry 登记后另行显式设置。
- docker/compose 入口若已是 env pass-through，只补 compose 的对应条目，不改镜像。
- 回滚：删除该行或 `BRIDGE_OWNER_SCHEDULE_KILL=1`，不需要改代码。

### 1.3 lifecycle registry（`docs/lifecycle-registry.md`）

登记三个面，写清 owner、stage、退出条件：

- `owner-schedule-shadow`：shadow，默认关；退出条件 = `ready>=6`、would-claim 与真实 claim 顺序一致、连续 tick 零 native/claim/lease 增量。
- `owner-schedule-real`：single/full，默认关；kill switch `BRIDGE_OWNER_SCHEDULE_KILL`。
- `lane-mirror-adopt`：单向 `legacy_mirror -> native`；退出条件 = native 队列成为唯一 admission。

## 2. 非目标（子路明确不做）

- 不新增/修改 DDL；`lane_queue` 复用既有列与索引。
- 不改 claim/lease/epoch/backoff 语义；不复制 7859 trunk merge queue。
- 不 claim `legacy_mirror`；不删行；不改 `ticket_id`/`dispatch_id`。
- 不把旧 laneq SQLite 的 enqueue 切到 native（keeper 切流动作）。
- 不部署、不 merge beta、不推 main。

## 3. 先失败验收

草稿：`scripts/lane-queue-enable-r2-acceptance.sh`

当前 main 上预期红：status 缺 schedule 字段、systemd 缺 `BRIDGE_OWNER_SCHEDULE`、
registry 缺 `owner-schedule-shadow`。接线落地后预期：

```
$ BRIDGE_BIN=... scripts/lane-queue-enable-r2-acceptance.sh
...
RESULT=PASS

$ R2_FULL=1 BRIDGE_BIN=... scripts/lane-queue-enable-r2-acceptance.sh
RESULT=PASS   # 追加既有 true-scheduling smoke
```

## 4. 登记面清单

| 面 | 本 checkpoint | 接线子路 |
|---|---|---|
| schema | 零 DDL | 零 DDL |
| registry | 只在本文档/报告中列出待登记项 | 写 `docs/lifecycle-registry.md` |
| env/flags | 代码已有 `BRIDGE_OWNER_SCHEDULE*` | systemd/compose 显式透传 |
| 可观测性 | tick 摘要已有 schedule 计数 | `status` 增加只读 schedule 字段 |
| 双写/镜像 | 旧 laneq SQLite 仍是权威写端；mirror 只读 | 不变 |
| 冲突面 | `internal/bridgedb/store.go`、`cmd/bridge/*` | 再加 `deploy/*`、`docs/lifecycle-registry.md` |

## 5. 退出与回滚

- 出口：三处验收全绿 + 既有 smoke 全绿 + registry 登记完成。
- 回滚：`BRIDGE_OWNER_SCHEDULE_KILL=1` 或删除 env；已 claim 的票保留 lease/epoch，到期自动回收，不手工删行。
