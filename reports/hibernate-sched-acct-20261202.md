# HIB-SCHED-ACCT — bridge 准入记账平台期化

- 任务：hibernate-wake 调度 Phase 2 的 bridge 部分（HIB-SCHED-ACCT）
- 分支：`feat/hibernate-sched-acct-20261202`
- 基线：`main @ 34fec3e368e8878b725986d0fd6eeaad4c5db9df`
- 代码 head（报告提交前，已用 `git ls-remote` 自证）：
  `ef98aa93a338e05d5a3dcac81206752e25e0acd5`
  （本报告提交仅改文档，会使 head 前移一次；最终以分支 `git ls-remote`
  输出为准）
- 结论：`HIB-SCHED-ACCT-DONE`

## 1. 目标与口径

acp-remote adapter 启动后 1–3 分钟有约 100MB 的平台期，随后回落到 9–16MB。
旧准入按稳态估算，多个平台期重叠时会突破 184MB headroom 门。本实现把
adapter 年龄纳入成本模型：

| 参数 | 默认 | 含义 |
|---|---:|---|
| `plateau.plateau_cost_mb` (P) | 100 | 年龄 < W 的在途成本 |
| `plateau.plateau_window_s` (W) | 180 | 平台期窗口；`age < 180s` 才算平台期 |
| `plateau.steady_cost_mb` (S) | 16 | 年龄 ≥ W 的稳态成本 |
| `plateau.headroom_gate_mb` | 184 | 与现行 adapter 门同口径，未改 |
| `plateau.calibrate_interval_s` | 15 | 实测 RSS 校准间隔 |
| `plateau.wake_rate_s` | 45 | 唤醒令牌补充周期（1 个 / 45s） |
| `plateau.wake_burst` | 2 | 唤醒令牌桶深度 |
| `plateau.enabled` | true | false 时退回旧口径 |

核心公式（实现于 `internal/sched/plateau.go`）：

```text
projected = MemAvailable − local.mem_reserve_mb − Σ in-flight cost
admit  ⇔  projected − this_cost ≥ 184MB
```

`this_cost`：新派发 = P；恢复会话（`Request.Resume`）= S；唤醒 = P。
`Σ in-flight` 由两部分组成：

1. **实时 adapter**：每次决策复用 `SnapshotLocal`/`scanProcs` 的 `/proc`
   扫描结果，按进程 starttime 算年龄；年龄 < W 记 P，否则记 S。
2. **在途预留**：刚准入、进程还没出现在 `/proc` 的派发/唤醒。写入
   `sched-admission.json`，TTL = `max(2 × calibrate_interval, 10s)`（默认
   30s）。没有这层的话，同一瞬间的多个派发会各自扫到空账本、同时放行。

### 校准与回退

- 每 15s 用实测 RSS 校准一次；窗口内按年龄→成本记账。
- 单个 adapter RSS 采样失败：该条回退年龄记账值，并记
  `event=sched_admission_calibrate, fallback=book`。
- 整个 `/proc` 扫描失败（`LocalUsage.ScanFailed`）：保留上次账本、年龄
  前进、成本回退记账值，同样记 fallback 日志。cgroup 口径回退只记
  `ScanErr`，不触发账本回退。
- 状态文件损坏/写失败：准入 **fail-open**（避免 I/O 故障卡死全部派发），
  但记 `event=sched_admission_state` / `sched_admission_reservation` 日志。

### 唤醒令牌桶

- 持续 1 个 / 45s，桶深 2；状态与预留同文件，`flock` + 原子 rename 串行化。
- 无令牌：`Admitted=false, Queue=true, WaitReason=token_bucket`，
  `Wait≈到下一个令牌的时间`；调用方沿用现有 taskqueue 排队后重试。
- 有令牌：在同一个 flock 事务里“判账本 + 扣令牌 + 写预留”，不会出现
  两个进程同时拿到最后一个令牌。
- 派发不受令牌桶限制，但与唤醒共用同一账本/预留。

### 在途预留的释放

`Decide` 在 `newDecideState` 里完成账本准入并写预留；最终决策不是
`local`/`remote`、或复用了活跃租约时，立即 `ReleaseReservation`。这样：

- 排队/失败不会留下幽灵预留；
- 活跃租约接续不会重复计入；
- 真正派发的预留靠 TTL 自动过期，之后由实时 `/proc` 账本接管。

## 2. 变更面（仅这些文件）

| 文件 | 变更 |
|---|---|
| `internal/sched/plateau.go` | 新增：`PlateauPolicy`、年龄→成本、账本、`Admit`/`AdmitResult`、`AdmissionStatus`、Manager 集成与 `ReleaseReservation` |
| `internal/sched/plateau_bucket.go` | 新增：令牌桶 + 在途预留的持久化/原子事务、`ReleaseReservation` |
| `internal/sched/plateau_test.go` | 新增：边界/重叠/令牌桶/校准回退/配置覆盖/在途预留/状态字段测试 |
| `internal/sched/policy.go` | `Policy` 增加可选 `plateau` 段（指针 + `omitempty`，未配置时输出不变）；`plateau()` 生效值访问器；normalize |
| `internal/sched/probe.go` | `LocalUsage` 增加 `Adapters` 明细与 `ScanFailed`；`scanProcs` 采集 adapter 年龄/RSS；新增 `procAgeSeconds` |
| `internal/sched/decide.go` | enforce 下把账本纳入 `adapterFits`；新增 `plateau_budget`/`token_bucket`/`headroom_gate` 原因码；queueGate/queueReason 增加平台期分支；`Status.Admission`；释放幽灵预留 |
| `cmd/bridge/sched.go` | `sched status` 增加 `admission:` 行（账本合计、平台期 adapter 数、投影可用、令牌余量、门限、预留回退数）和 `queue:` 行（队列长度） |

未改动：`pump.go`、`dash`/`relay`、`internal/sched/colab_pool.go` 的池准入
打分与 `ColabAdmissionForPool*`、现有队列降级分支及其文案（只新增了
平台期原因分支，旧分支条件逐字保留）。

## 3. 兼容性

- **队列/Pool 准入**：`localGate` 只在旧 `adapter_budget` 条件不成立时
  才返回平台期原因码；旧条件成立时仍返回 `adapter_budget`，文案不变。
  `ColabAdmissionForPool`、`poolScore`、`poolDecide` 未改。
- **observe/off**：平台期账本只在 `mode=enforce` 参与拒绝；`observe` 仍
  只预测，`off` 直接返回。`sched why` 强制 observe，不会写预留。
- **配置输出**：`Policy.Plateau` 是 `*PlateauPolicy` + `omitempty`。没有
  显式配置时 `json.Marshal(DefaultPolicy())` 不出现 `plateau` 键，既有
  `sched.json` 生成器输出（含 `local.mem_reserve_mb`）逐字不变；生产
  配置里的 150MB 预留未被修改。显式写入 `plateau` 段才落盘该段。
- **默认值**：`DefaultPolicy` 的 `Local.MemReserveMB` 仍为 300；线上
  `sched.json` 的 `mem_reserve_mb=150` 不受影响。184MB 门是独立参数，
  不随 `adapter_cost_mb` 变化。
- **观测**：`sched status` 只增行，不改既有行；新增原因码只增枚举，不改
  旧 `WaitReason` 取值。

## 4. 测试

执行环境：`go1.27.4 linux/amd64`，模块缓存/构建缓存均在 `/tmp`。

```text
go test ./internal/sched/ -count=1
ok  	github.com/stickland1101/bridge/internal/sched

go test ./...
EXIT=0        # 0 个 --- FAIL
```

`go vet ./internal/sched/ ./cmd/bridge/` 通过。

新增测试覆盖：

- `TestPlateauCostAgeBoundaries`：0/179s/180s/181s/10min，180s 整已按 S。
- `TestPlateauBurstOverlapProjection`：1 个平台期可准入；4 个重叠时
  `projected=250MB`、再减本次 100MB < 184MB → `plateau_budget`；10 个
  老 adapter 只记 160MB，不被误判。
- `TestPlateauInflightReservationBlocksBurst`：两个派发同时扫到空 `/proc`，
  第二个被在途预留挡住；31s 后预留过期恢复。
- `TestPlateauWakeTokenBucket`：2 个立即通过，第 3 个排队 45s；44s 不够、
  45s 补 1 个；跨新账本实例仍能读到持久化令牌。
- `TestPlateauCalibrationFallback`：实测 RSS=90 覆盖记账 100；RSS 采样失败
  回退 100 并记 `fallback=book`；整机扫描失败保留账本并按年龄前进。
- `TestPlateauReservationReconciledWithLiveScan`：预留对应的 adapter 出现在
  `/proc` 后，预留按 FIFO 抵消，不再“实时 100MB + 预留 100MB”重复计费；
  第二个派发在 600MB 可用内存下仍可准入。
- `TestPlateauConfigDefaultsAndOverride` / `TestPlateauConfigOmittedWhenUnset`：
  默认值、`sched.json` 覆盖、未配置时输出不含 `plateau`。
- `TestPlateauDispatchEnforceAndObserve`：enforce 下 4 个平台期导致
  `DecisionQueue + WaitReason=plateau_budget`；排队后不留幽灵预留；observe
  不因平台期拒绝。
- `TestPlateauAdmissionStatus`：`LedgerMB/PlateauAdapters/ProjectedMB/Tokens/
  GateMB/ReserveMB` 字段。

## 5. 部署说明

1. 默认行为无需改配置：账本/令牌桶自动生效（`plateau.enabled` 默认 true）。
2. 需要调参时在 `sched.json` 加可选段（未加则完全不落盘）：

```json
{
  "mode": "enforce",
  "local": { "mem_reserve_mb": 150 },
  "plateau": {
    "enabled": true,
    "plateau_cost_mb": 100,
    "plateau_window_s": 180,
    "steady_cost_mb": 16,
    "headroom_gate_mb": 184,
    "calibrate_interval_s": 15,
    "wake_rate_s": 45,
    "wake_burst": 2
  }
}
```

3. 状态文件默认与 `leases.json` 同目录：`sched-admission.json`（0600，
   `sched-admission.json.lock` 用于 flock）。测试/多实例可用
   `BRIDGE_ADMISSION=/path/to/sched-admission.json` 覆盖。
4. `bridge sched status` 新增输出示例：

```text
admission:   enabled=true ledger=116MB plateau_adapters=1 projected=384MB tokens=2.00/2 gate=184MB reserve=150MB fallback=0
queue:       waiting=0 path=/home/bridge/.local/state/bridge/exec-queue.json
```

5. 唤醒接入点：`sched.Manager.AdmitWake(now)`（或
   `AdmissionLedger.Admit(AdmitRequest{Kind: AdmissionKindWake, ...})`）。
   `Queue=true` / `WaitReason=token_bucket` 时走现有 taskqueue 等待后重试；
   若最终没有真正唤醒，调用 `ReleaseReservation(res.ReservationID)`。
   Phase 2 的唤醒执行器尚未在本分支落地，本 PR 只提供可复用的准入 API。
6. 回滚：把 `plateau.enabled` 置 false，或整体回退本分支；状态文件可
   直接删除（不存在时按满桶/无预留处理）。

## 6. 已知边界

- `procAgeSeconds` 用 Linux `USER_HZ=100`（`/proc/<pid>/stat` starttime
  单位）换算；非 Linux 或读数失败时年龄回退为 0（保守按平台期）。
- 账本的在途成本是“预留口径”，与 `MemAvailable` 的实时值叠加，属于
  有意保守；184MB 门未因成本模型调整。
- 预留 TTL 默认 30s。若某次派发从准入到进程可见超过 30s，预留会先过期，
  极端情况下并发门会短暂放宽；实时 `/proc` 扫描是第二道兜底。
- 预留与实时扫描的抵消用“最老预留的 BaseAdapters + FIFO”近似：如果
  adapter 数量下降后又被无关进程补上，可能提前抵消一条预留（少算成本、
  偏保守的反面）。预留本身仍有 TTL，且实时扫描是主账本。
- 令牌桶状态写失败时 fail-open，仅节流能力降级，账本门仍然生效。

## 7. 提交与自证

- `959b386` feat(sched): plateau-aware admission ledger + wake token bucket
- `5726e37` fix(sched): serialize in-flight reservations with wake token bucket
- `ef98aa9` fix(sched): reconcile reservations with live adapter scan
- 远端分支：`origin/feat/hibernate-sched-acct-20261202`
- 代码 head（报告提交前）`git ls-remote` 自证：
  `ef98aa93a338e05d5a3dcac81206752e25e0acd5`

HIB-SCHED-ACCT-DONE
