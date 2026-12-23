# Lane ledger（实时 lane 账本 + 结算自动评估）

真相源是统一 DB `lanes` / `lane_evaluations` / `lane_inbox`（bridge.db，schema V6；集成批2最终 schema 为 V7）。
`internal/lanelledger` 只依赖 unified DB，不修改旧 schema V1-V4；V6 重建 `lanes`
以扩宽状态 CHECK（兼容旧值 active/draining/completed/failed/cancelled/unknown，
经 `CanonicalState` 归一到 queued/dispatching/running/stalled/blocked/settled/merged/
deployed/abandoned），并新增评估表 `lane_evaluations`。

## CLI / JSON（keeper 可直接调用）

```sh
bridge lane-ledger register -lane-id ID -state running -branch B -marker M \
  -repo R -folder DIR -model MODEL -task-class CLASS -transcript PATH
bridge lane-ledger show <lane_id> [-json]
bridge lane-ledger list [-state S] [-model M] [-task-class C] [-json]
bridge lane-ledger scan [-interval 3s] [-transcript-root DIR] [-inbox-root DIR] \
  [-stall-after 10m] [-verify-remote] [-json]
bridge lane-ledger settle <lane_id> [-marker M] [-head SHA] [-verify-remote] [-json]
bridge lane-ledger eval [<lane_id>] [-force] [-json]
bridge lane-ledger snapshot [-json]              # 含 by_model / by_task_class 聚合
bridge lane-ledger sync-queue [-legacy-db PATH] [-json]
bridge lane-ledger backfill [-since 168h] [-codeg-db PATH] [-json]
bridge lane-ledger reconcile [-plan PLAN.md] [-json]
```

- `laneq serve` 在统一 DB 写入启用时（`BRIDGE_DB_WRITE`/`DUAL_WRITE`）随派发
  tick 周期跑 ledger scan（inbox → 转录 bytes+mtime 心跳 → turn_end 自动结算 →
  评估），失败只记日志（fail-open）。
- `reconcile` 的 PLAN 路径取 `-plan`，默认读 `BRIDGE_PLAN_PATH`/`PLAN_PATH`；
  文件缺失返回 `plan_available=false` 空态。
- `backfill` 只读近 7 天 codeg DB + 转录 + inbox，幂等写入并评估；源缺失
  `available=false`，不报错不建源。

## HTTP（dash，只读，沿用 dash 鉴权）

- `GET /api/lane-ledger` 或 `/api/lane-ledger/snapshot`：完整 Snapshot。
- `GET /api/lane-ledger/lanes?state=&model=&task_class=&limit=`：lane 列表。
- `GET /api/lane-ledger/lane?id=<lane_id>`（或 `/lanes/<id>`）：lane + 评估。
- `GET /api/lane-ledger/evaluations?limit=`：评估列表。
- `GET /api/lane-ledger/spawn-canary?since=<unix_ms>&window=20`：可复算 spawn canary
  计数（同一 `lanes` 真相源；`/api/lane-ledger` Snapshot 也内嵌默认窗口结果）。
- DB 未创建/为空时返回 200 空态（`empty:true`），不 500。

## Spawn canary 计数（部署后连续 20 路零 cancelled）

单一真相源是统一 DB `lanes` 表；不从 dash 日志、dispatch-decision 文本或人工表格另算。
每个 lane 以 spawn 时间（`dispatched_at` → `queued_at` → `created_at`）排序，`since` 是
部署/窗口起点。终态分型：

| 分型 | 判定 |
| --- | --- |
| `success` | settled/merged/deployed 且有 external id |
| `cancelled_no_ext` | abandoned 且从未有 external id |
| `cancelled_with_ext` | abandoned 但已有 external id |
| `no_external` | 其它终态但没有 external id |
| `pending` | 非终态（含 blocked），未判定 |

`streak` 是终态序列里从最新往前的连续 `success` 数；`pass` 还要求最新窗口内没有
`pending`（未判定的路不能提前算通过）。`counts` 是 since 起全量，`window_counts` 是
最新 `window` 路，二者分开，避免旧取消混淆窗口判定。`verdict` 为
`pass|hold|fail|unknown`；缺 DB/旧 schema 是 `unknown`，不是 0 或 PASS。

```sh
bridge lane-ledger spawn-canary -db PATH -spawn-canary-since 2026-12-23T00:00:00Z -spawn-canary-window 20 -json
bridge snapshot -bridge-db PATH -spawn-canary -spawn-canary-since <unix_ms> -json
```

`bridge snapshot` 默认不打开 DB（被动快照保持零写）；`-spawn-canary` 显式开启。

## 接缝与待上线

- 与 `feat/lane-queue-live-20261217` 共用 `lanes`/`lane_queue`：本分支不改
  `lane_queue` 定义，队列镜像只新增/更新 `lanes` 字段；旧 lanequeue SQLite
  仍可经 `sync-queue` 读取。
- 本分支只提交代码与测试；线上 DB V7 迁移（V5=deploy_canary_results，V6=executor_memory_telemetry；集成批E将 lane_ledger_evaluations 顺延为 V7）、dash 服务重启、`laneq serve`
  ledger scan 启用需部署窗口执行（未部署）。
