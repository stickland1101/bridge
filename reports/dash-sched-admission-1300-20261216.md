# bridge-dash 调度准入校准修复报告（DASH-SCHED-ADMISSION-1300）

- 任务：`DASH-SCHED-ADMISSION-1300`
- lane：`lane-dashsched1303`
- 分支：`fix/dash-sched-admission-ledger-20261216`（只推送本分支，不合 `main`/`beta`）
- marker：`DASH-SCHED-ADMISSION-1300-DONE`
- 工作树：`/work/bridge-lane-dashsched1303`
- 基线：`origin/beta` `faf48f5eab15dfba517d26efcf10fd9574d11d06`
- Gate0：hostname `1b7f55cfdcf2`（非禁用 `hcss-ecs-47d5`）、`/work` 存在可写、`origin` 为 capability broker URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`、`df /work` available 约 107GiB（>=20G）；未匿名克隆，未用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对
- 约束：只改本分支，未部署/重启/改控制面配置

## 1. 根因证据

### 1.1 校准节流被“每轮新建 Manager/AdmissionLedger”绕过

- 采集入口：`internal/dash/dash.go` 的 `Refresh` → `collectSched`。
- 修前 `collectSched` 每轮执行
  `mgr := sched.NewManager(pol, sched.OpenStore(c.cfg.LeasesPath))` 后立刻 `mgr.Status()`；
  校准节流状态（`AdmissionLedger.lastRefresh`、`points`）都挂在新建的
  `Manager`/`AdmissionLedger` 实例上，下一轮全部丢弃，故每轮 `Refresh` 都满足
  `now.Sub(zero) >= calibrate_interval_s`，都输出一条
  `event=sched_admission_calibrate`。
- 观测 4h 日志 2872 行 ≈ 14400s / 5.01s：与 dash 约 5s 一轮、每轮一条完全吻合；
  若 `interval_s=15` 生效，单实例 4h 应至多约 960 行。日志里的 `interval_s=15`
  只反映策略字段，没有实际节流。
- 修后 `Collector` 在 `schedMu` 下复用同一 `sched.Manager`（并在每轮更新
  `Policy`），`AdmissionLedger.lastRefresh/points` 跨 `Refresh` 保留。相同 3 轮
  连续采集回归测试只产生 1 条校准日志，到 15s 后才产生第 2 条。

### 1.2 `pid: host` 下按 dash 容器 cgroup 过滤，宿主 adapter 被筛成 0

- `deploy/docker/compose.control.yml` 的 dash 服务为 `pid: host`，`/proc` 可见
  宿主进程；修前 `collectSched` 只能经 `Manager.Status()` 默认 `SnapshotLocal`
  按 dash 自身 cgroup 过滤进程。codeg 容器里的 adapter 不在该 cgroup，
  `local_adapters/plateau_adapters/adapters/ledger_mb` 恒为 0。
- 修前也没有任何 adapter registry 接入 dash；唯一数据源就是 `/proc` 扫描，且
  “扫描失败/源未接通/真实 0”没有显式状态，全部塌缩成 0，无法告警。

### 1.3 零值 fail-loud 缺失

- `LocalUsage` 无法区分空数据源、扫描失败、cgroup 未知降级与真实零；
  `AdmissionStatus` 也无 `adapters_status/adapters_err/scan_filter/mem_status`；
  dash `SchedState`、事件推送与数据源信封未携带这些显式状态。

## 2. 修复内容

### 2.1 调度准入口径不变，面板新增显式全机口径

- `internal/sched/probe.go`：新增 `SnapshotLocalAllProcs(cgroupPath)`，内部
  `scanProcsMode(..., forceAll=true)` 强制扫描全机 `/proc`，标
  `ScanFilter="全机（面板宿主口径）"`。原 `SnapshotLocal` 仍为同 cgroup 过滤
  语义，调度准入 `Decide/Admit` 与 CLI 状态默认路径不改。
- `internal/dash/dash.go`：Collector 复用的 dash 只读 `Manager.Usage` 使用
  `SnapshotLocalAllProcs`，对调度实际配额无写权限、不参与 enforce；仅用于面板
  展示且通过 `AdaptersScope`/`adm.ScanFilter`/数据源信封明确标注“全机（面板
  宿主口径）”。调度准入仍保持同 cgroup `SnapshotLocal` 语义。
- 校准 `interval_s` 通过复用 `Manager` 恢复；`SchedState` 新增
  `adapters_status`、`adapters_err`、`adapters_scope`、`admission`，事件推送
  `schedLive` 同步状态字段。

### 2.2 数据源显式 `ok/no_data/error/degraded` 与降级保留账本

- `internal/sched/plateau.go`：
  - 新增 `adapterSourceStatus`：扫描失败=`error`（带 `ScanErr`）；有 `ScanErr`
    cgroup 未知退回全机=`degraded`；`ScanFilter` 为空且无任何 adapter 观测
    =`no_data`；正常=`ok`。
  - 新增 `memSourceStatus`：`MemAvailMB<=0` 显式 `no_data`（`ProjectedMB/HeadroomMB=-1`，
    不伪装成有余量）。
  - `Refresh` 在 `error/no_data` 时保留上一次在途 `points` 账本、推进年龄、按
    记账值 `book` 回退，不因一次扫描失败清空为 0。
  - 校准日志显式携带 `source/source_status/source_err/scan_filter/adapters/
    plateau_adapters/ledger_mb/interval_s/mem_status`，异常分别输出
    `fallback=book/no_data/all_procs` 的 Warning；`AdmissionStatus` 暴露
    `adapters_status/adapters_err/scan_filter/mem_status`。
- `internal/dash/data_envelope.go`：新增核心数据源信封 `sched_adapters`
  （scope=全机面板口径；`ok`→ok、`degraded`/`error`→error 且带 Error、
  `no_data`→no_data），概览/状态接口透传。
- `internal/dash/page.go`：Sched 卡片 adapter 数值在非 ok 时显式显示
  `adapter Error` / `adapter No Data` / `adapter N/M（降级扫描）`，不把缺失显示为
  可信 0。

## 3. 回归测试

新增/扩展：

- `internal/sched/plateau_test.go`
  - `TestPlateauCalibrationIntervalDedupAndNonZero`：15s 窗口内连续采样只校准
    1 次，日志含 `interval_s=15`、`adapters=1`、`ledger_mb=90`；到 15s 再校准，
    证明不是永不校准。
  - `TestPlateauCalibrationFailLoudSourceStatus`：扫描失败保留在途账本并
    `error`；未接通源显式 `no_data` 且不清零；cgroup 未知降级显式 `degraded`；
    `MemAvailMB=0` 显式 `no_data/-1`。
- `internal/sched/probe_test.go`
  - `TestSnapshotLocalAllProcsUsesHostWideScope`：新全机口径 `ScanFilter` 为
    `全机（面板宿主口径）`。
- `internal/dash/sched_admission_test.go`
  - `TestCollectSchedReusesCalibrationAndNonZero`：3 轮 `Refresh` 复用 Manager，
    只 1 条校准日志，adapter/ledger 非零；
  - `TestCollectSchedDefaultSourceIsHostWide`：默认数据源为全机 `/proc`，
    `sched_adapters` 信封 ok；
  - `TestCollectSchedExplicitDegradation`：扫描失败显式 `error/no_data/-1`，
    日志 `fallback=book/source_status=error`，信封显式 Error。

已执行（`/work/bridge-lane-dashsched1303`，go1.27.5）：

```text
GOMAXPROCS=2 go test ./internal/sched ./internal/sysprobe ./internal/dash -count=1
ok  github.com/stickland1101/bridge/internal/sched     6.831s
ok  github.com/stickland1101/bridge/internal/sysprobe  0.038s
ok  github.com/stickland1101/bridge/internal/dash      13.902s

GOMAXPROCS=2 go test ./cmd/bridge -run 'TestSched' -count=1
ok  github.com/stickland1101/bridge/cmd/bridge  0.294s

GOMAXPROCS=2 go vet ./internal/sched ./internal/dash
rc=0（无输出）

git diff --check
rc=0
```

## 4. 部署后回测口径（本次不部署）

1. **校准行频次（证明 interval 生效且不刷屏）**
   - 观察 90s 窗口，按 `event=sched_admission_calibrate` 计数；单 dash 进程在
     `calibrate_interval_s=15`、refresh 5~10s 下应约每 15s ≤1 条（90s 约 6 条），
     不应接近每轮 refresh 一行。
   - 逐条核对 `interval_s=15`、`source=proc`、非空 `scan_filter`、
     `source_status=ok|degraded`；若出现 `no_data/error` 必须是显式 Warning 且
     `fallback=book/no_data`，不能是静默 0。
2. **adapters 与 provider-status/relay 对账**
   - `/api/sched`（或 `/api/state` 的 `sched`）应显示
     `adapters_scope=全机（面板宿主口径）`、`adapters_status=ok`、
     `data_sources[sched_adapters].status=ok`；`local_adapters`/
     `admission.adapters`/`plateau_adapters`/`ledger_mb` 在宿主确有 adapter 时应
     非零，不再出现历史“全 0”。
   - 将 `provider-status/*.json` 的 colab `health_ok` 会话总数（故障时 4 台共
     18 sessions）与 relay/租约活跃项对照：以租约 `adapter_pid` 唯一 PID 集合 +
     `health_ok` 后端应有进程清单为期望，核对宿主 `/proc` 扫描计数/存活 starttime
     是否覆盖；合约允许一个 adapter 承载多个 session，故按 **distinct adapter
     PID** 对账而非 session 数 1:1。若有 `health_ok`/活租约却扫描不到 adapter，
     必须表现为显式 `error/no_data` 并保留旧账本，不得伪装成 0。
   - 同时确认调度 enforce 侧仍使用同 cgroup `SnapshotLocal` 配额判定；面板
     全机口径仅只读展示且已带 scope 标签。

## 5. 新问题

- 无新增阻塞性代码/测试问题。
- 环境备注（非本任务引入）：会话迁移两次导致 isolation worktree 丢失/上轮未
  落盘提交，已从最新 `origin/beta` 重建 worktree、重放修复并重新测试；已通过
  `lane_notify` 上报 milestone（lane `lane-dashsched1303`）。
