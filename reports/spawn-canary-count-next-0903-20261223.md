# SPAWN-CANARY-COUNT-NEXT-0903 结算

- Lane: `fix/spawn-canary-count-next-0903-20261223`
- Marker: `SPAWN-CANARY-COUNT-NEXT-0903-DONE`
- Repo: `bridge`
- 隔离目录: `/work/bridge-spawn-canary-count-next-0903-0903`（独立 clone；会话临时目录 `/tmp/spawn-canary-0903`）
- 基线: `main@02af4fc3`（当时 `beta@b30a096e`，与本基线同树内容）
- 合入目标: `beta`（merge 类推 beta）。本 lane 只推自有分支与报告，未推 `beta`/`main`，未删分支。
- 结论: **计数通路已补齐并可复算；代码/测试/真实接口冒烟 PASS。部署后现网连续 20 路判定为 UNKNOWN（本租约不部署、不接触生产 DB）。**

## Gate0

| 检查 | 证据 | 结论 |
| --- | --- | --- |
| 执行端 | `hostname=6e4bc90348a5`（会话迁移后的容器；前一 turn 为 `69b2d65de601`），非控制面 `hcss-ecs-47d5` | PASS |
| `/work` | 存在；隔离 clone 在 `/work/bridge-spawn-canary-count-next-0903-0903` | PASS |
| 磁盘 | `df -h /work` → `overlay 108G 3.1G 105G 3% /`（≥20G） | PASS |
| broker insteadOf | `https://github.com/` / `git@github.com:` → `https://code.stickland.top/v1/cred/v1/git/git/github/`（cnb 同理）；clone 走 broker remote | PASS |
| 禁止项 | 未匿名直连 GitHub 私仓；未读/复制凭据；未用 `--no-filter`/`--unshallow`/`--find-object`；未直推 main/beta；未删保护分支 | PASS |

会话迁移说明：上一 turn 网关错误后容器迁移，原 clone 丢失。本 turn 按磁盘现状重新 clone，没有重做已不存在的代码改动（此前尚无代码落盘）。

## 1. 现有计数通路与缺口

| 通路 | 现状（基线 `02af4fc3`） | 缺口 |
| --- | --- | --- |
| dash / DB 读模型 | `GET /api/lane-ledger` 的 Snapshot 只有 `interrupt_reconciliation`（interrupt rate / disposition latency）；`/api/keeper/snapshot` 只有磁盘、inbox、supply 等 | 没有“连续 N 路 spawn 零 cancelled”的窗口、streak、pass/hold/fail；没有 cancelled 无 ext / 有 ext 分型 |
| DB | `lanes` 有 `state/external_id/failure_class/evidence_json/spawn 时间戳`；`lane_events` 有事件 | 数据齐全，但没有一个统一查询把这些字段解释成可复算的 canary 计数 |
| keeper 人工 | artifact-spawn 结算只写 `PENDING-KEEPER`；keeper 靠日志/人工表格判断 20 路 | 不可复算、无单一真相源，也无法区分“无 external 的 spawn 取消”和“已有 external 后取消” |

相关既有机制只在 `internal/lanelledger/reconcile.go`：`spawn_no_ext` 分类（要求无 external、无 transcript、有取消/仓库探测证据）用于 **重派 requeue**，不是连续窗口计数；`deriveCountsFromRows` 只做单 tick 的 `no_external` 计数。

## 2. 计数语义（单一真相源）

真相源固定为统一 DB `lanes` 表（`source=bridge.db:lanes`），不解析 dash 日志、`dispatch-decision.log` 或人工表格。

- spawn 顺序：`dispatched_at` → `queued_at` → `created_at`（降序，同毫秒按 `lane_id`）。
- 窗口起点：`since`（部署/开始时刻，Unix ms 或 RFC3339）；早于它的 lane 不是部署后证据。
- 窗口：默认 20，可显式传 `window`；SQL 不设隐藏 LIMIT。
- 终态分型：

| 分型 | 定义 |
| --- | --- |
| `success` | settled/merged/deployed 且有 external id |
| `cancelled_no_ext` | abandoned 且从未有 external id |
| `cancelled_with_ext` | abandoned 但已有 external id |
| `no_external` | 其它终态但没有 external id |
| `pending` | 非终态（含 blocked），尚未判定 |

- `streak`：终态序列中从最新往前的连续 `success` 数。
- `verdict`：`pass` 需要 `streak >= window` 且最新窗口内无 `pending`；窗口内有取消/无 external → `fail`；不足或有 pending → `hold`；DB/旧 schema 缺失 → `unknown`。
- `counts` 是 since 起全量；`window_counts` 是最新 `window` 路。二者分开，旧取消不会混淆窗口判定。
- 缺失/空/旧版绝不合成 0 或 PASS。

## 3. 实现

| 文件 | 变更 |
| --- | --- |
| `internal/lanelledger/spawncanary.go`（新） | 纯函数 `ComputeSpawnCanary`、`Ledger.SpawnCanary`（无隐藏 LIMIT 的 `lanes` 查询）、`ReadSpawnCanary`（只读打开，缺 DB/旧 schema → UNKNOWN）、`UnknownSpawnCanary` |
| `internal/lanelledger/spawncanary_test.go`（新） | 先失败验收：20 连成功、无 ext/有 ext 取消、19+1、since 截断、pending 阻止 PASS、无 external 终态、spawn 顺序、空账本、真实 DB 读取、缺 DB UNKNOWN |
| `internal/lanelledger/eval.go` / `types.go` | Snapshot 增加 `spawn_canary`（dash 自动获得） |
| `cmd/bridge/lanelledger.go` | `lane-ledger spawn-canary [-spawn-canary-since RFC3339\|ms] [-spawn-canary-window N] [-json]` |
| `internal/dash/dash.go` / `lane_ledger.go` | `GET /api/lane-ledger/spawn-canary?since=&window=`；缺 DB 时与 Snapshot 均返回显式 UNKNOWN |
| `internal/keepersnap/keepersnap.go` | keeper Snapshot 可选 `spawn_canary`；默认关闭以保持被动快照零写，`-spawn-canary` 显式开启 |
| `cmd/bridge/snapshot.go` | `bridge snapshot -spawn-canary -spawn-canary-since ... -spawn-canary-window ...` |
| `internal/dash/lane_ledger_spawncanary_test.go`（新） | dash 端点、Snapshot 内嵌、since 过滤、缺 DB UNKNOWN |
| `internal/keepersnap/spawncanary_test.go`（新） | keeper opt-in/opt-out、缺 DB UNKNOWN |
| `docs/lane-ledger.md` | 记录口径、分型与命令 |

## 4. 先失败验收（然后转绿）

命令（实现前，仅测试 + 空壳）：

```text
$ go test ./internal/lanelledger -run 'TestComputeSpawnCanaryWindowAndSplit|TestReadSpawnCanaryFromUnifiedDB' -count=1
--- FAIL: TestComputeSpawnCanaryWindowAndSplit
    --- FAIL: .../twenty_consecutive_successes_pass
        spawncanary_test.go:120: verdict= streak=0 want verdict=pass streak=20 reason=
    --- FAIL: .../newest_cancelled_without_external_breaks_at_zero
        spawncanary_test.go:120: verdict= streak=0 want verdict=fail streak=0 reason=
    --- FAIL: .../cancelled_with_external_is_a_separate_class_but_still_a_break
    --- FAIL: .../pending_newest_blocks_pass_without_being_called_cancelled
--- FAIL: TestReadSpawnCanaryFromUnifiedDB
    spawncanary_test.go:168: got {Source: SinceMS:0 Window:0 Verdict: Pass:false ...}
FAIL
FAIL	github.com/stickland1101/bridge/internal/lanelledger	0.314s
RC=1
```

实现后同一命令：`ok github.com/stickland1101/bridge/internal/lanelledger 0.120s`（rc=0）。

## 5. 整树门

```text
$ go build ./...                          GO_BUILD_RC=0
$ go vet ./...                            GO_VET_RC=0
$ go test ./internal/lanelledger ./internal/keepersnap ./internal/dash ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/internal/lanelledger       5.350s
ok  github.com/stickland1101/bridge/internal/keepersnap        0.643s
ok  github.com/stickland1101/bridge/internal/dash              18.626s
ok  github.com/stickland1101/bridge/cmd/bridge                 67.841s
TEST_RC=0
$ python3 scripts/validate-lifecycle-registry.py
GREEN registry=docs/lifecycle-registry.md rows=111 cap=42 dead-code=7 dual-write=15 kill-switch=24 shadow=15 workaround=8
REGISTRY_RC=0
```

## 6. 冒烟（真实二进制 / 真实接口，不是 unit/build）

二进制：`go build -o /tmp/spawn-canary-0903/bridge ./cmd/bridge`（rc=0）。真实 SQLite `bridge.db` 由真实 `bridge lane-ledger register` 命令写入。

### 6.1 lanelledger CLI（`cmd/bridge`）

```text
$ bridge lane-ledger spawn-canary -db keeper.db -spawn-canary-since 1797990872971 -spawn-canary-window 20 -json
pass_rc=0
{'verdict': 'pass', 'pass': True, 'streak': 20, 'window': 20, 'remaining': 0,
 'pending_in_window': 0, 'counts': {'success': 20}, 'window_counts': {'success': 20},
 'reason': '20/20 consecutive spawns without cancellation'}

$ bridge lane-ledger spawn-canary -db bridge.db -spawn-canary-window 20 -json
default_rc=0
{'verdict': 'fail', 'pass': False, 'streak': 0, 'window': 20, 'remaining': 20,
 'counts': {'cancelled_no_ext': 2, 'cancelled_with_ext': 1, 'success': 20},
 'window_counts': {'cancelled_no_ext': 1, 'success': 19},
 'reason': 'spawn canary broken at new-cancel: cancelled_no_ext (streak=0/20)'}

$ bridge lane-ledger spawn-canary -db bridge.db -spawn-canary-since <future> -spawn-canary-window 20 -json
future_rc=0
{'verdict': 'hold', 'pass': False, 'streak': 0, 'window': 20, 'remaining': 20,
 'counts': {}, 'window_counts': {}, 'reason': 'no spawn routes at or after since_ms'}
```

同一 DB 中旧的无 ext 取消与有 ext 取消分别计入 `cancelled_no_ext` / `cancelled_with_ext`。

### 6.2 keeper（`bridge snapshot`）

```text
$ bridge snapshot -bridge-db keeper.db -spawn-canary -spawn-canary-since <ms> -spawn-canary-window 20 \
    -state-dir ... -disk-path ... -transcripts ... -inbox ... -json
keeper_rc=0
keeper: {'verdict': 'pass', 'pass': True, 'streak': 20, 'window': 20,
         'counts': {'success': 20}, 'window_counts': {'success': 20},
         'reason': '20/20 consecutive spawns without cancellation'} errors=[]

$ bridge snapshot -bridge-db keeper.db ... -json    # 不带 -spawn-canary
disabled has spawn_canary: False errors: []
```

### 6.3 dash HTTP（真实 `bridge dash` 启动 + curl）

```text
$ bridge dash -listen 127.0.0.1:18767 -lane-ledger-db keeper.db -bridge-db keeper.db \
    -auth admin:pw -config .../backends.json ... > dash3.log 2>&1 &
dash_health=1
$ curl -u admin:pw 'http://127.0.0.1:18767/api/lane-ledger/spawn-canary?since=<ms>&window=20'
dash_curl_rc=0
{'verdict': 'pass', 'pass': True, 'streak': 20, 'window': 20,
 'counts': {'success': 20}, 'window_counts': {'success': 20},
 'reason': '20/20 consecutive spawns without cancellation'}
```

`GET /api/lane-ledger` 同样内嵌该 `spawn_canary`；缺 DB 时两者都返回 `verdict=unknown`（测试覆盖）。

## 7. 登记面清单

| 项目 | 结论 |
| --- | --- |
| registry 行 | **无新增/修改**。这是 `lanes` 上的只读派生读模型，没有新的生命周期资源、双写、kill switch 或有限帽；`validate-lifecycle-registry.py` rc=0。 |
| env 登记 | **无**。没有新增/修改环境变量；只有 CLI flag 与 `keepersnap.Config` 字段。 |
| 双写面 | **无**。只读派生；不写 `lanes`/`lane_events`/生产配置。 |
| 与在飞/已结算未合支冲突面 | 远端存在旧 `fix/spawn-canary-20261220-*`、`fix/spawn-canary-20261221-*` 等分支；按禁令未在控制面做全量取回比对，内容冲突为 **UNKNOWN**。本支只改 `internal/lanelledger`、`internal/dash`、`internal/keepersnap`、`cmd/bridge`、`docs/lane-ledger.md`；合 beta 前须用 `merge-tree` 复核。`beta` 是移动目标，合并时重新 pin。 |
| schema/表登记 | **无新表/新迁移/schema 版本**。复用 `lanes`（只读）；不新增列。 |

## 8. 全流程 / READINESS 轻表

| 资源/输入 | 碰到的行为 | 不存在/空/旧版时 |
| --- | --- | --- |
| 统一 DB `lanes` | 唯一计数真相源；since 过滤 + spawn 时间排序 | 文件缺失 → `unknown`（不报错、不合成 0/PASS）；空表 → `hold`，`remaining=window`；旧 schema 无 lane 表 → `unknown` 且不污染 keeper errors（既有旧 schema 测试保持绿） |
| 历史规模 | SQL 无隐藏 LIMIT；窗口只限制输出 rows | 大库由 `since` 收窄；未给 since 时全量扫描但只输出窗口行 |
| pending / blocked | 未判定，不冒充成功 | 最新窗口有 pending → `hold`，即使已有 20 个旧成功也不提前 PASS |
| cancelled 无 ext / 有 ext | 分别计数，均为窗口 break | `window_counts` 明确显示是哪种 |
| keeper 被动快照 | 默认不打开 DB | `spawn_canary` 字段省略，保持零写；显式 `-spawn-canary` 才读 |
| dash 端点 | 真 HTTP 200 | 缺 DB → `unknown`；非法 `since` → 400；其它读错误 → 500 |
| P0 冷启形态 | 真实二进制 + 真实 SQLite + 真实 CLI/HTTP 已跑（§6） | 现网 20 路实况：**UNKNOWN**（本租约无生产 DB；容器仍为任务所述 `sha-493e724` 待部署，未自行验证生产） |

## 9. 新问题

1. **会话迁移丢失工作目录**：上一 turn 网关错误后容器迁移，原隔离 clone 消失；本 turn 重新 clone。此前没有代码改动落盘，因此无代码丢失。
2. **`-since` 与既有 backfill duration flag 重名**：`lane-ledger` 已有 `-since`（backfill 时间窗），spawn canary 使用 `-spawn-canary-since`，避免歧义；不是用户可见回归。
3. **keeper 被动快照与 WAL sidecar**：只读打开 WAL DB 仍会触碰 `-shm`，会破坏“被动观察零写”验收。因此 keeper 集成默认关闭，必须显式 `-spawn-canary`；dash 的按需端点不受此默认影响。

## 10. 未完成 / UNKNOWN（不是 PASS）

- **部署后现网连续 20 路**：UNKNOWN。本 lane 不部署、不改生产配置、不接触生产 DB；计数器已就绪，部署后由 keeper 用真实 `since` 运行。
- **合入 beta**：待 merge lane。本 lane 已推自有分支与报告；不直推 `beta`/`main`。
- **与旧在飞 spawn-canary 分支的内容冲突**：UNKNOWN，合前用 `merge-tree` 复核。

`SPAWN-CANARY-COUNT-NEXT-0903-DONE`
