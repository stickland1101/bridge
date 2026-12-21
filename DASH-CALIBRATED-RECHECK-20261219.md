# dash calibrated 日志复消与会话数对账复核（DASH-CALIBRATED-RECHECK）

- 任务：`fix/dash-calibrated-recheck-20261219` / marker `DASH-CALIBRATED-RECHECK-DONE`
- 分支：`fix/dash-calibrated-recheck-20261219`（只推本支，不合 `main`/`beta`）
- 基线：`7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`（`origin/main`）
- 隔离仓库：`/work/bridge-dash-recheck-20261218211805-7431/repo`
- 会话临时目录：`/tmp/lane-dash-recheck-20261218211805-7431/`
- 性质：纯调查/回测取证，**未改代码**；无现网冒烟（无 dash 凭据与日志访问），仅本地单测/回测。

## 0. Gate0

| 检查 | 结果 |
| --- | --- |
| hostname | 执行端 `8694f5a398ed`（12 位 hex，≠ 禁用主机名 `hcss-ecs-47d5`）。MCP `workspace_info` 报 control_host=`hcss-ecs-47d5`，但本 lane 的命令与写入都发生在执行端 `/work`，未在控制面主机上执行。✅ |
| `/work` | 存在；`df -h /work` 可用 **107G**（≥20G）。✅ |
| `/work/bridge` | 正面核验为 git 仓，HEAD=`7d80b3e`。✅ |
| origin | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。✅ |
| insteadOf | `url.https://code.stickland.top/.../github/.insteadof https://github.com/`（及 `git@github.com:`）。✅ |
| credential.helper | `!cred-git-helper`（未读取、未回显 token）。✅ |
| 克隆方式 | 隔离目录内 `git clone <origin>`，非匿名克隆。✅ |
| 现网 dash | `https://bridge-dash.uglycat.cc/api/state` 无凭据返回 **401**（`/healthz`、`/api/version`、`/api/dash/health-ledger` 同）。lane 内无 dash 凭据、无可读生产日志，故现网数值标 **UNKNOWN**，不猜测。 |

## 1. calibrated 刷屏是否真消

### 1.1 代码触发条件

- `internal/sched/plateau.go:296` `AdmissionLedger.Refresh`：只有 `lastRefresh` 为零或距上次 ≥ `calibrate_interval_s`（默认 15s）才 `calibrate=true`；零时间戳会被归一为 `l.now()`，否则节流永不生效。
- `internal/sched/plateau.go:481` `logCalibrate`：先算稳定状态键 `calibrateLogKey`（`:472`，不含每轮变化的 `mem_available_mb`/`at`）。
  - 键未变：最多再打一条 `summary=true` 的汇总（`:487-490`、`:507`），之后同一状态静默。
  - 键变化：立即恢复完整日志，并带出此前 `suppressed` 次数（`:494-502`）。
- `internal/dash/dash.go:1657-1678`：dash 复用同一个 `sched.Manager`，校准节流状态保存在其 `AdmissionLedger` 内；若每轮新建 Manager，`lastRefresh` 永远为零，就会每轮打一条。

因此，**单进程稳定状态下**的期望不是“每 15s 一条”，而是“首条完整 + 一条汇总”，直到状态键变化。8765 `dash` 与 8767 `dash-tasks` 是两个进程（`deploy/dash-tasks-keepalive.sh`、`deploy/docker/entrypoint-dash-tasks.sh`），各自有账本；舰队范围出现两份属于双实例，不必然是同一进程重复打印。

### 1.2 `7d80b3e` 是否包含修复

在隔离仓（1693 个提交的完整历史）核验：

| 提交 | 时间（UTC） | 内容 | 是否 `7d80b3e` 祖先 | 是否 `origin/beta`（`a2abe93`）祖先 |
| --- | --- | --- | --- | --- |
| `7d61e07` | 2026-12-17 17:20 | `fix(sched): suppress unchanged admission calibration log spam` | 是 | 是 |
| `1f6ab18` | 2026-12-16 06:06 | `fix(dash): restore sched admission calibration throttle...` | 是 | 是 |
| `9bb804c` | — | shim 计入 admission 账本、聚合源失败显式报错 | 是 | 是 |

补充拓扑：`7d80b3e` 位于 `origin/main` 与 `origin/fix/canary-7d80b3e-20261219`，**不在** `origin/beta`（`a2abe93`）；但三个修复提交本身都已在 `beta` 中，故“是否在 beta”不影响本修复的代码存在性。部署的是哪个 sha/分支仍无法从本 lane 证明。

### 1.3 本地回测

| 命令 | 结果 |
| --- | --- |
| `go test ./internal/sched -run 'TestPlateauCalibration' -count=1 -v` | PASS（5 个校准测试全过） |
| `TestPlateauCalibrationSuppressesUnchangedState` | 同状态 100 个校准间隔 → ≤2 条校准日志且有 `summary:true`；状态变化后必须重新打。PASS |
| `go test ./internal/dash -run 'TestCollectSchedReusesCalibrationAndNonZero|TestRefreshReconcilesRegistryTranscriptsRelayAndCodeg|TestSessionReconciliationThreeSources|TestScanTranscriptSessionsRulesDedupeAndPools' -count=1` | PASS；其中 `TestCollectSchedReusesCalibrationAndNonZero` 断言 3 轮 `Refresh` 只产生 **1** 条 `sched_admission_calibrate`。 |
| `go test ./internal/dash ./internal/sched -count=1` | PASS（dash 14.106s，sched 3.386s） |

### 1.4 现网日志窗口

- 任务背景：2026-12-19 05:00 日志审查，dash/dash-tasks 自 01:00 各 1 条；上一轮约 83/26min 双份。
- 但 `7d80b3e` 的提交时间是 **2026-12-19 03:16:15 +0800**（= 2026-12-18 19:16:15Z）。01:00–05:00 窗口跨越合并时间，至少 01:00–03:16 属于合并前；没有部署时间戳，不能把这 4 小时的计数归因于 `7d80b3e` 部署后。
- 无法读取现网日志，也没有 dash 凭据。**结论：代码级 PASS；部署后日志是否真消 = UNKNOWN。** 需要用部署时间之后的、按 dash/dash-tasks 分开的 `sched_admission_calibrate` 行数与时间戳复核。

## 2. dash 会话数与实活对账

### 2.1 各“sessions”口径与分母

| 口径 | 代码位置 | 计数含义 | 分母/上限 | 与实活差异 |
| --- | --- | --- | --- | --- |
| `overview.sessions`（registry 已知） | `internal/dash/overview.go:285-303, 364` | 各池 `SessionRegistry.LiveByPool` 之和 = 事件 live ∪ 新鲜转录新增（按 UUID 去重） | 无统一分母；池上限另看 `max_sessions` | 这是 live 并集，不含 stale/ended/lost |
| `overview.sessions`（registry 未知） | `overview.go:518-529` | 卡片 `registryCardSessions`：优先 `b.Sessions`，否则 `max_sessions - free_sessions` | 卡片 `max_sessions` 之和 | 可能来自 provider `/v1/health` 的 active，是估计值 |
| provider status 的 sessions | `internal/dash/provider_status.go:488-490` | `sessions.active` / `sessions.max` | 每个 backend 自报 max | registry 已知时会被概览覆盖；不代表转录实活 |
| 统一 DB `sessions` 表 | `internal/dashcollect/collect.go:467-499`；`internal/bridgedb/dash_sources.go:454-529` | 从 `sessions.jsonl` 尾部 4096 事件做 `BuildSessionsAt` 的**生命周期快照** | 行数 = 所有聚合出的会话（含 ended/lost/stale→active） | 不是 live；含已结束，且缺转录独有会话 |
| dash 从 DB 回读 | `internal/dash/unified_sources.go:69-77, 164, 181` | 只有设置了 `BridgeDBPath` 且 `BRIDGE_DB_READ` 启用对应域才读；事件查询上限 5000 行 | DB 行 | 默认 dash 不直连 DB；采集入 DB ≠ 概览会显示 |
| 磁盘转录实活 | `internal/dash/session_reconcile.go:321-448` | `.jsonl`、mtime 15m 内、尾部非 `turn_end`/仅 `usage_update`、按会话 UUID 去重、排除 stale SID；`.jsonl.gz` 永不计数 | 无 | 是“增长”启发式，不是进程存活证明 |
| codeg 连接 | `session_reconcile.go`（CodegConnections） | ACP 连接 API 按 UUID 去重 | API 返回 | 只用于对账，**不与会话数相加** |
| relay agents | `buildSessionReconciliation` | `relay-status.json` 的 `groups[].agents` | 无 | 仅存在性对账，口径不同 |

关键点：**这些数不是同一个分母**。概览的 `sessions` 是 live 并集；DB 的 `sessions` 是生命周期快照；provider 的 `sessions.active` 是后端自报；`codeg_connections`/relay agents 是另外的连接/代理口径。把任意两个直接相等比较都会得出错误的“丢数据”结论。

### 2.2 历史“sessions 24”如何归因

- 若当时 registry 已知：24 = `LiveByPool` 之和（事件 live + 转录新增）。
- 若 registry 未知/事件文件不可读：24 = 卡片 `b.Sessions` 或 `max-free` 之和（可能正是 provider 自报）。
- 回测中 `TestRefreshReconcilesRegistryTranscriptsRelayAndCodeg` 的 provider fixture 每池 `active=9, max=10`，但概览断言 `sessions=3`（1+1+1），说明 registry 已知时 provider 的 9 不会进入概览会话数。
- 无当时 `/api/state` 快照/DB 行，**24 具体来自哪一路 = UNKNOWN**，不能从现有文字反推。

### 2.3 为什么“采集入 DB”与概览对不上

1. **源不同**：`collect-dash` 只从 `sessions.jsonl` 生成 DB 行（`internal/dashcollect/collect.go:449-499`）；概览 live 还并入了磁盘转录新增（`internal/dash/dash.go:1137-1160`）。转录独有会话不会进 DB。
2. **语义不同**：DB 行是 `BuildSessionsAt` 的生命周期快照；`success`/`failed` 等映射为 `ended`，`stale` 映射为 `active`（`collect.go:471-479`）。概览 live 只算 running 并集（`internal/sessionlog/live.go:35`）。DB 的 `active` 也可能包含概览已排除的 stale。
3. **窗口不同**：dash 事件 registry 默认读尾部 **500** 条（`internal/dash/dash.go:1104-1108`，`Config.SessionEventsN`）；`collect-dash` 读尾部 **4096** 条（`collect.go:459`）；dash 从 DB 回读事件上限 **5000** 行（`unified_sources.go:181`）。三者覆盖范围不同。
4. **快照会修剪**：`SyncDashSessions` 每次替换快照并删除不在本次集合中的行（`dash_sources.go:503`）。空 `sessions.jsonl` 会把 DB 修到 0 行（`TestCollectOnceExistingEmptySourcesPublishObservedEmpty` PASS）。
5. **缺文件不落地**：`sessions.jsonl` 不存在时 importer 记 `skipped`，不调用 `SyncDashSessions`（`cmd/bridge/db_dash_import.go:78-89`；`collect.go:120-126`），旧快照可能原样保留。
6. **默认不回读**：dash 的 `-bridge-db` 默认“不直连”，DB 读还需 `BRIDGE_DB_READ`（`internal/dash/unified_sources.go:69-77`）。所以“采集入 DB 未落地”也可能只是概览根本没读 DB，而不是 DB 写入失败。

### 2.4 建议的控制面只读对账（需有 dash 凭据/日志权限的人执行）

1. 先确认部署事实：`7d80b3e` 的部署时间、实际二进制 sha、运行的是 main/canary 还是 beta。
2. 用现有 0600 dash auth 文件经 stdin 配置请求 8765/8767 的 `/api/state?full=1`，只落临时文件并 `jq` 取：`.overview.sessions`、`.overview.pools[] | {pool,sessions,live_sessions,sessions_status,max_sessions}`、`.session_registry`、`.session_transcripts`、`.session_reconcile`、`.data_sources`。
3. 部署时间之后按进程分别统计 `sched_admission_calibrate` 行数；同时看 `summary` 与 `suppressed`，不要只 grep 总数。
4. DB 侧按 state 分组（`active`/`ended`/`lost`）并读 `source_observations` 的 row_count/updated_at；不要把 DB 总行数直接与概览 live 比。
5. 同口径对比顺序：`overview.sessions` ↔ `session_registry.live`；`session_registry.live` ↔ `codeg_connections.count`；`provider.sessions.active` 单独列；转录 `live` 单独列。relay agents 只做存在性对账。

## 3. 三态结论

| 检查项 | 结论 | 证据 |
| --- | --- | --- |
| `7d80b3e` 含 calibrated 抑制与 Manager 复用 | **PASS** | `7d61e07`、`1f6ab18` 均为其祖先；代码含 `calibrateLogKey`/`calSummary`；定向测试与全包测试 PASS |
| 部署后 calibrated 刷屏是否真消 | **UNKNOWN** | 无部署时间、无现网日志、无 dash 凭据；01:00–05:00 窗口跨越 03:16 合并时间 |
| `7d80b3e` 是否就是现网运行 sha | **UNKNOWN** | 无法访问控制面进程/镜像清单；`main=7d80b3e`，`beta=a2abe93`（不含该 merge，但含三个修复提交） |
| 概览 sessions 来源/分母可解释 | **PASS** | `overview.go` 的 registry 覆盖与卡片回退、`provider_status.go`、`sessionlog/live.go` 代码路径 |
| 历史 sessions=24 与 DB/实活的对账 | **UNKNOWN** | 无当时快照、DB 行、转录目录与 provider 状态，不能反推 24 的来源 |
| DB 会话快照与概览 live 是不同口径 | **PASS** | `BuildSessionsAt` 生命周期 vs `LiveSessionsAt` running 并集；尾部窗口 500/4096/5000；`SyncDashSessions` 修剪 |

## 4. 新问题

1. **现网复核缺凭据与日志访问**：本 lane 只能证明代码与本地回测；`/api/state` 无凭据 401，无法确认部署后日志与会话数。需要控制面持凭据者按 §2.4 执行，且先给出部署时间。
2. **三种事件尾部窗口 + live/lifecycle 双语义**：dash 概览 500 条、collect-dash 4096 条、dash 回读 DB 5000 行；DB 行含 ended、stale 又映射为 active。会话数天然不可直接对账，容易被误判为“采集丢数据”。建议统一窗口或在 UI/报告中显式标注各自口径。
3. **日志审查时间窗跨越合并点**：01:00–05:00 含 03:16 之前的时段；在拿到部署时间前，“自 01:00 各 1 条”不能作为 `7d80b3e` 修复生效的证据。

## 5. 改动与验证

- 改动：仅本报告文件；未改生产代码、未改部署配置、未重启任何服务。
- 验证：上述定向单测与 `go test ./internal/dash ./internal/sched`、`./internal/dashcollect ./internal/bridgedb` 定向测试均 PASS；无现网冒烟（无凭据/日志）。
