# DASH-SCHED-ADMISSION-DONE（2026-12-21 复核）

- 任务：`fix/dash-sched-admission-20261221` / marker `DASH-SCHED-ADMISSION-DONE`
- 仓库：`bridge`；只推本分支，不推 `main`/`beta`
- 基线：`origin/main` @ `d7847e40`
- 隔离目录：`/work/bridge-dash-sched-admission-1797796354`
- 会话临时目录：`/tmp/lane-20261221`

## Gate0

| 检查 | 结果 |
| --- | --- |
| hostname | `7a815abb1b37`（12 位 hex，但不是禁用主机名 `hcss-ecs-47d5`；不单独据此判沙箱） |
| `/work` | 存在，`df -h /work` 可用约 106G（≥20G） |
| 克隆 | broker `insteadOf` rewrite 已存在；隔离目录 `git clone <broker origin>`，未匿名克隆私仓 |
| 写入范围 | 仅隔离 clone 与 `/tmp/lane-20261221`，未改控制面配置、未部署 |

## 根因

`@1f6ab18`（`fix(dash): restore sched admission calibration throttle and explicit adapter source`）之后，
节流状态已经挂在复用的 `Manager->AdmissionLedger` 上，但账本仍有两个“观测口径”缺口：

1. **adapter 总数把 shim 排除在外**
   - `scanProcsMode` 对 shim 只写 `AdapterMB` 和 `AdapterProc{Shim:true}`，`AdapterCount` 不增；
   - `LedgerSnapshot.Adapters` 也在 `snapshotLocked` 里对 shim `continue`。
   - 于是远端会话活跃、控制面只有 shim 时，`adapters` 恒为 0，即使 `shims`/`shim_mb`/`ledger_mb` 非零。
     这会把“有 adapter 类进程”误读成“没有 adapter”。

2. **校准日志的身份键包含精确 RSS**
   - `calibrateLogKey` 含 `s.TotalMB`（实测 RSS 之和）。adapter RSS 每轮都会小幅变化，
     每次到校准窗口键就变，于是又打一条完整校准日志。
   - `@1f6ab18` 的 Manager 复用解决了“每轮新建账本 → 每轮一条”的旧刷屏；
     但没有解决“同一稳定状态因 RSS 抖动而反复换键”的刷屏。dash 5–10s 采集、
     多实例时，日志看起来就是约 5s 一条。

## 修复（单机制：先归一观测，再用于计数/日志身份）

`internal/sched/plateau.go`：

- adapter 总数统一为“adapter 类进程总数 = node adapter + shim”：
  - `AdmissionStatus.Adapters`、`AdmitResult.Adapters`、校准日志的 `adapters` 都使用总数；
  - 新增/保留 `node_adapters` 与 `shims` 明细，旧的名额语义（shim 不占 node adapter 名额）不变；
  - `LedgerSnapshot` 内部字段不变，避免影响预留对账。
- 校准日志身份键把 `ledger_mb` 归一到 64MB 档：小幅 RSS 漂移不再换键，
  90→140MB 这类真实阶跃仍会重新打日志。

曾尝试把抑制状态持久化到 `sched-admission.json` 做跨进程去重，但 dash 是纯观察者，
该写入触发了既有 `TestTwoPassiveDashboardsLeaveStateUntouched` 失败；
因此放弃该方案，保持 dash 只读。跨实例仍可能各留一条同状态首行，但不会每轮刷屏。

## 回归测试

新增/加强：

- `internal/sched`: `TestCalibrationLogSuppressesRSSDriftWithinBucket`
  - 877→880MB 漂移不新增完整日志，保留一条 `summary:true`；877→940MB 阶跃必须重新打。
- `internal/sched`: `TestAdmissionShimDetailCountsTowardLedger`
  - shim-only 时 `AdmissionStatus.Adapters=1`、`NodeAdapters=0`、`Shims=1`、`LedgerMB=80`。
- `internal/dash`: `TestCollectSchedShimOnlyIsNotZero`
  - 校准日志必须含 `adapters=1`、`node_adapters=0`、`shims=1`、`shim_mb=80`。

执行原文：

```text
$ go test ./internal/dash ./internal/sched -count=1
ok  github.com/stickland1101/bridge/internal/dash   21.689s
ok  github.com/stickland1101/bridge/internal/sched   6.158s

$ go vet ./internal/sched ./internal/dash
rc=0（无输出）

$ go test ./cmd/bridge -run 'Sched' -count=1
ok  github.com/stickland1101/bridge/cmd/bridge   3.113s

$ git diff --check
rc=0
```

## 冒烟（真启动 dash + 真 HTTP 接口）

模块：`internal/sched` 的 admission 观测 → `internal/dash` 采集/API。

```text
$ go build -o /tmp/lane-20261221/bin/bridge ./cmd/bridge
BUILD_RC=0

$ HOME=/tmp/lane-20261221/smoke/home BRIDGE_STATE_DIR=/tmp/lane-20261221/smoke/state \
  /tmp/lane-20261221/bin/bridge dash -listen 127.0.0.1:18991 -interval 1 -history 5 -procs 0 \
  -state '' -queue-state '' -admin-file '' -audit-file '' -logs-file '' -events-file '' -placement '' \
  -sched /tmp/lane-20261221/smoke/sched.json -leases /tmp/lane-20261221/smoke/leases.json \
  -colab-lease '' -kaggle-lease '' -modelscope-lease '' -modelscope-cn-lease '' -modelscope-ai-lease '' \
  -lease-params '' -colab-control '' -colab-health '' -tasks '' -exec-queue '' -lane-queue '' \
  -bridge-db '' -lane-ledger-db '' -relay-control '' -relay-status '' -executors '' -executor-dead '' \
  -proxy-status '' -provider-status-dir '' -agents=false
# 另起 curl：
$ curl -fsS http://127.0.0.1:18991/api/sched
$ curl -fsS http://127.0.0.1:18991/api/state
```

结果原文（宿主 adapter 数随负载变化，关键是真实非零/显式状态）：

```text
api_sched: local_adapters=12 adapters_scope=全机（面板宿主口径） adapters_status=ok admission_adapters=12 node_adapters=12 shims=0 ledger_mb=895
api_state_sched: local_adapters=12 adapters_status=ok
--- calibration lines in dash.log (约 5s，interval=1 多轮采集):
1
```

`-interval 1` 下跑多轮仍只有 1 条校准行，未复现每轮刷屏。现网部署的实际 `adapters` 值
无法在本 lane 读取生产日志/凭据，按 **UNKNOWN** 记录，不猜测。

## 新问题

- 无阻塞性新问题。
- 已知边界：跨 dash 实例的日志去重若持久化会破坏“dash 纯只读”，本次不做；
  单实例内已按状态去重，跨实例最多各留一条首行。
- 现网是否已部署本修复、部署后日志是否完全收敛 = **UNKNOWN**（本 lane 无生产日志与凭据）。
