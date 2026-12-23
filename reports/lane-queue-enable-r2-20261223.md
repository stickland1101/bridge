# lane_queue 真调度 checkpoint R2（盘点 + 接线规格 + 先失败验收）

分支：`fix/lane-queue-enable-r2-20261223`
Marker：`LANE-QUEUE-ENABLE-R2-DONE`
仓库：`bridge`
基线：`main@3bd5903`（隔离 clone）
隔离目录：`/work/bridge-lanequeuer2`；会话专属 `/tmp/lane-queue-enable-r2-20261223`
状态：checkpoint，只盘点/规格/验收草稿；不改状态机、不切流、不部署。已结算待合。

## 0. 结论

- `lane_queue` 真调度的代码链已在 main 接通：`RunScheduler` 在
  `internal/lanelledger/scheduler.go:157`，由 `internal/lanelledger/reconcile.go:312-322`
  调用，flag/env 在 `cmd/bridge/reconciler_owner.go:118-127`。
- 真实行链在临时 DB 上真跑通过：`queued -> granted(claim+lease) -> dispatched -> completed`，
  6 票全链；shadow 阶段零 `lane_queue` 写入。
- `legacy_mirror` 只读投影，不被 claim；只有满足条件的 queued 行可单向 adopt 为 native。
- 剩余缺口是运维接线，不是调度器：`status` 无 schedule 面、部署单元无 schedule env、
  lifecycle registry 未登记。规格见 `docs/lane-queue-enable-r2-wiring.md`。
- 先失败验收草稿 `scripts/lane-queue-enable-r2-acceptance.sh` 当前按预期红（rc=1）。

## 1. Gate0

| 检查 | 结果 |
|---|---|
| 租约宿主 | hostname `7cc121d05c8e`。12 位 hex 只作为线索，不单独证明沙箱；本路以隔离目录/独立 clone/会话 tmp 约束为准。 |
| `/work/bridge` 是 git 仓 | `git rev-parse --is-inside-work-tree` = `true` |
| remote 经 `insteadOf` 指向 broker | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`https://github.com/`、`git@github.com:` 均 rewrite 到 `code.stickland.top` |
| df | `/work` overlay 108G，可用 107G（≥20G） |
| clone 配方 | 未匿名直连 github.com；凭据走 capability broker；日志/报告无凭据值 |
| 隔离 | 唯一后缀目录 `/work/bridge-lanequeuer2` + 会话 tmp；未共享 checkout |

## 2. lane_queue 现状盘点

### 2.1 writer（真写 `lane_queue`）

| 路径 | 位置 | 写什么 |
|---|---|---|
| native enqueue | `internal/bridgedb/store.go:945` `EnqueueLane`，INSERT `:996` | 新票，`authority='native'`，`state='queued'` |
| claim/lease | `internal/bridgedb/store.go:1023` `ClaimLaneIn`，UPDATE `:1060` | `state='granted'`、`owner_instance_id`、`claim_token_hash`、`attempts+1`、`epoch+1`、`granted_at`、`lease_expires_at`；WHERE 限 `authority='native' AND state='queued' AND epoch=?` |
| heartbeat | `internal/bridgedb/store.go:1122/:1135`，UPDATE `:1157` | 续 `lease_expires_at`（fenced 版本校验 token/epoch） |
| terminal | `internal/bridgedb/store.go:1189` `CompleteLaneFenced` | `completed/failed/...`，epoch fence |
| owner scheduler | `internal/bridgedb/lane_schedule.go:103` adopt（UPDATE `:117`）、`:181` reclaim（UPDATE `:238`）、`:269` dispatch（UPDATE `:293`）、`:315` complete（UPDATE `:355`） | authority 迁移、lease 回收/退避、dispatch/terminal |
| legacy mirror | `internal/bridgedb/lane_import.go:44` `UpsertLaneTicket`，INSERT `:89`，authority `:125` | 旧 laneq/dispatch/lanes 投影，永远 `authority='legacy_mirror'` |
| materialize | `internal/lanelledger/materialize.go:32`，mirror upsert `:242`，snapshot 删除 `:207/:216` | owner 侧把 legacy 票、dispatch 事件、lane 快照物化成 mirror 行；不覆盖 native |
| laneq 双写 | `cmd/bridge/laneq.go:853` 写开关 | 旧 CLI 仅在 `BRIDGE_DB_WRITE=lane_queue` 时写统一 DB；旧 SQLite 仍是权威 |

### 2.2 reader（读 `lane_queue`）

| 路径 | 位置 |
|---|---|
| claim 候选 / adoptable / native active / expired lease | `internal/bridgedb/lane_schedule.go:33/:67/:373/:409/:425` |
| 通用查询 / 单票 / 统计 | `internal/bridgedb/lane_import.go:153/:195/:245` |
| owner tick/status 摘要 | `cmd/bridge/reconciler_owner.go:262-271/:380-413` |
| dash 只读 | `internal/bridgedb/dash_sources.go:906` |
| lanequeue mirror 视图 | `internal/lanequeue/unified.go:174/:203` |
| lanelledger 队列视图 | `internal/lanelledger/queue.go:14/:19` |
| dynconc 需求 | `internal/dynconc/demand.go:143` |
| CLI 读门 | `cmd/bridge/laneq.go:471`；`cmd/bridge/db.go:299/:317` |

### 2.3 legacy_mirror 口径

- 所有 mirror 写入都走 `UpsertLaneTicket`，authority 固定 `legacy_mirror`；`ON CONFLICT` 带
  `WHERE lane_queue.authority=excluded.authority`，不能覆盖 native 行。
- `lane-snapshot:` 是 lane 展示投影，不是可 claim 票；统计用
  `instr(dispatch_id, 'lane-snapshot:') <> 1` 排除。
- `ClaimLaneIn` 只选 `authority='native'`；scheduler 绝不直接 claim mirror。
- adopt 只对 `state='queued'`、无 token/lease、未过期、非 snapshot 的行改 authority，
  不删行、不改 identity（`lane_schedule.go:103-149`）。
- `LaneQueueStats` 同时给出 Total/Queued/Granted/Dispatched/Completed/... 与 LegacyMirrors。

### 2.4 queued/claimed 真行证据（临时 DB，真二进制）

既有 smoke 的断言原文：

```
rows_after_enqueue=(6, 6, 6)          # 6 行 / 6 legacy_mirror / 6 queued
before_shadow=(6, 0, 0, 0, 0)
after_shadow=(6, 0, 0, 0, 0)          # shadow 零 native/token/lease/推进
shadow_actions={'would_adopt': 6, 'would_claim': 6}
rows_after_claim=(6, 6, 6, 6, 6, 6, 6)  # 6 行 / 6 native / 6 granted / attempts=6 / 6 token hash / 6 lease / 6 owner
rows_after_dispatch=(6, 6, 6, 6)         # 6 行 / 6 dispatched / 6 backend / 6 dispatched_at
rows_after_complete=(6, 6, 6, 6)         # 6 行 / 6 completed / 6 finished_at / attempts=6
```

限制：本机没有生产 `bridge.db`，以上是临时 DB 的真实行，不等于生产行数；不伪称生产复测。

## 3. 冒烟（模块 / 确切命令 / 结果 rc）

模块：`internal/bridgedb`、`internal/lanelledger`、`internal/lanequeue`、`cmd/bridge`（真实 owner/laneq CLI）。

```
$ cd /work/bridge-lanequeuer2
$ go test ./internal/bridgedb ./internal/lanelledger ./internal/lanequeue -count=1
ok  github.com/stickland1101/bridge/internal/bridgedb     13.462s
ok  github.com/stickland1101/bridge/internal/lanelledger   5.172s
ok  github.com/stickland1101/bridge/internal/lanequeue    14.943s
rc=0
```

```
$ go build -o /tmp/lane-queue-enable-r2-20261223/bridge ./cmd/bridge
rc=0

$ BRIDGE_BIN=/tmp/lane-queue-enable-r2-20261223/bridge \
  TMPDIR=/tmp/lane-queue-enable-r2-20261223 \
  bash scripts/lane-queue-true-scheduling-smoke.sh
CMD[shadow]: bridge reconciler-owner serve -once ... -schedule-mode shadow -schedule-shadow-ledger ...
reconciler-owner shadow tick: ... errors=0 mode=shadow schedule=shadow ready=6 cutover=true adopted=0 claimed=0 ...
CMD[real1]: bridge reconciler-owner serve -once ... -schedule-mode full -schedule-ready-min 6
reconciler-owner shadow tick: ... errors=0 mode=shadow schedule=full ready=6 cutover=true adopted=6 claimed=6 ...
CMD[real2]: ... -schedule-mode full -schedule-ready-min 6
reconciler-owner shadow tick: ... errors=0 ... dispatched=6 ...
CMD[real3]: ... -schedule-mode full -schedule-ready-min 6
reconciler-owner shadow tick: ... errors=0 ... completed=6 ...
RESULT=PASS lane_queue_true_scheduling tickets=6 shadow_writes=0 chain=queued->granted->dispatched->completed
rc=0
```

先失败验收草稿（预期红，证明接线缺口真实存在）：

```
$ BRIDGE_BIN=/tmp/lane-queue-enable-r2-20261223/bridge \
  bash scripts/lane-queue-enable-r2-acceptance.sh
== 1. schedule flags are wired on the resident CLI ==
PASS: reconciler-owner serve exposes -schedule-mode
== 2. status exposes schedule state without reading tick logs ==
CMD: bridge reconciler-owner status -db <tmp>/bridge.db -json ; rc=0
FAIL: status json missing ['schedule_mode', 'schedule_ready', 'schedule_cutover', 'schedule_kill'] (have ['max_age', 'mode', 'path', 'status'])
== 3. deploy unit passes the schedule env explicitly ==
FAIL: systemd unit has no BRIDGE_OWNER_SCHEDULE= line
== 4. lifecycle registry has the shadow surface ==
FAIL: registry has no owner-schedule-shadow entry
RESULT=FAIL (expected before the wiring sub-lane lands)
rc=1
```

## 4. 最小接线子路规格（摘要）

完整规格：`docs/lane-queue-enable-r2-wiring.md`。建议子路
`fix/lane-queue-enable-r2-wiring-20261223`，只做三处：

1. `reconciler-owner status` 增加只读 `schedule_mode/ready/cutover/kill` 与
   `lane_queue` 分行统计（native/mirror/queued/granted/dispatched）。
2. `deploy/systemd/bridge-reconciler-owner.service` 显式传
   `BRIDGE_OWNER_SCHEDULE=shadow`（可回 off）、shadow ledger 路径、kill switch；
   compose 若已 pass-through 只补条目。
3. `docs/lifecycle-registry.md` 登记 `owner-schedule-shadow`、
   `owner-schedule-real`、`lane-mirror-adopt`。

非目标：零 DDL、不改 claim/lease/epoch、不 claim mirror、不删行、不切旧 enqueue、不部署。

## 5. 登记面清单

| 面 | 状态 |
|---|---|
| schema | 本 checkpoint 零 DDL；接线子路也零 DDL。复用 `lane_queue` 既有列/索引（`schema.go:138/:167-171/:687/:898`）。 |
| registry | 待接线子路写：`owner-schedule-shadow`、`owner-schedule-real`、`lane-mirror-adopt`。 |
| env/flags | 代码已有 `BRIDGE_OWNER_SCHEDULE*`（`reconciler_owner.go:118-127`）；部署单元尚未显式设置。 |
| 可观测性 | tick 摘要已有 schedule 计数；`status` 尚无 schedule 字段（验收草稿第 2 项红）。 |
| 双写/镜像 | 旧 laneq SQLite 仍是权威写端；owner 只 mirror/adopt；`lane-snapshot:` 不是票。 |
| 冲突面 | `internal/bridgedb/store.go`、`cmd/bridge/*`；接线再加 `deploy/*`、`docs/lifecycle-registry.md`。 |

## 6. 新问题

- 会话迁移把隔离 clone `/work/bridge-lanequeuer2` 与 `/tmp` Go module cache 清掉了；
  已从 broker 重新 clone、重建分支并重新下载模块/构建。不是代码问题，记录以免误判重做。
- 本机无生产 `bridge.db`，无法独立复测生产 `lane_queue` 行数与 authority 分布；
  建议有 DB 的 executor 只读跑 `LaneQueueStats` 并按 queued/granted/dispatched/legacy_mirror 分行登记。
- 任务提到的 8064 静默 7.78MB 远端支缺失：本路未整读任何大文件；当前树
  `find -size +7M -size -9M` 无命中，未把该产物当输入。

## 7. 结算

已结算待合。checkpoint 分支只含本报告、接线规格、先失败验收草稿，不切流、不部署。

LANE-QUEUE-ENABLE-R2-DONE
