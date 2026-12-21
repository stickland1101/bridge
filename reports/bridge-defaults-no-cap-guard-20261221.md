# Bridge 默认值有限帽不变式守卫（20261221）

- Lane: `fix/bridge-defaults-no-cap-guard-20261221`
- Marker: `BRIDGE-DEFAULTS-NO-CAP-GUARD-DONE`
- 状态: **已结算待合并**（不是“已完成”，合并后才算完成）
- 隔离目录: `/work/bridge-nocap-1418`
- 会话专属 tmp: `/tmp/lane-nocap-1418`
- 基线: `origin/fix/dynamic-concurrency-no-18-cap-20261221` @ `1290d662`
  （7454 去 18 帽的已结算分支；本 lane 在其上继续，未重复实现）
- 本 lane 提交:
  - `087959b8` `fix(sched): restore omitempty on routing.dynamic so default policy omits it`
  - `395f3d24` `fix(lanequeue): make depth hard limits opt-in; add finite-cap invariant guard`
- 只推本分支；未推 `main`/`beta`。

## Gate0

| 检查 | 证据 | 结果 |
| --- | --- | --- |
| 租约宿主 | `hostname` = `82be358eead6`，不是控制面 `hcss-ecs-47d5` | PASS |
| `/work` 存在 | `/work` 存在；`df -h /work` = overlay 108G，105G 可用 | PASS |
| 目标是 git 仓 | `/work/bridge-nocap-1418` 为本 lane 独立 clone；`git rev-parse --show-toplevel` 指向自身 | PASS |
| remote 经 insteadOf 指向 broker | 全局 `url.https://code.stickland.top/.insteadOf` 覆盖 `https://github.com/`；`origin` 为 broker URL | PASS |
| 凭据面 | 未匿名直连 github.com 私仓；未在控制面执行 git；未复制任何凭据值 | PASS |
| 磁盘 | 105G 可用，远大于 20G | PASS |

## 1. 基线选择

7454 的结论（`desired 25 → effective 25`、显式硬限仍生效、历史库 revision-1 默认 18 仅在未显式设置时迁移为 0）已在该分支上结算。本 lane 直接以
`origin/fix/dynamic-concurrency-no-18-cap-20261221` 为基线（`git checkout -B fix/bridge-defaults-no-cap-guard-20261221 origin/...`，HEAD `1290d662`），只补“默认值有限帽不变式守卫”和剩余残留。

基线自带的 `internal/sched` 失败由 `087959b8` 修复：该分支合并了旧 beta，丢了 `c0b03c54` 的
`RoutingPolicy.Dynamic` `omitempty`，导致默认 policy JSON 出现 `"dynamic":null`，既有测试
`TestDynamicConfigOmittedWhenUnsetAndEffectiveDefaults` 失败。恢复 `omitempty` 后该测试通过。

## 2. 全仓扫描：默认值有限帽

扫描范围：`policy` / `declaredMax` / `dynconc` / `lanequeue` / `profile` 的默认结构体与
`Default*` 常量；用 `rg` 定位后小段精读，未整份读大文件。

| 面 | 默认值 | 判定 |
| --- | --- | --- |
| `lanequeue.SlotPolicy` | `Target=13`、`Min=8`、`Desired=13`、`HardMax=0` | 13 是 setpoint，8 是低水位告警（不是地板），`HardMax=0` 不限 |
| `lanequeue.Options` | `MaxDepth=0`、`HardMaxDepth=0`（原 512）、`MaxBacktestDepth=0`、`HardMaxBacktestDepth=0`（原固定 64） | 0=不限；正的硬限只在显式配置时生效 |
| `dynconc.Policy` | `Baseline=13`、`Min=8`、`UserMin=0`、`HardMax=0`、`UserMax=0` | 基线/水位不是帽；`0` 不限 |
| `dynconc` 外部帽 | `SubqLimit=10`、`DS2Limit=2` | 外部 provider/部署契约，登记来源后保留 |
| `dynconc` 非帽字段 | `CanaryReserve=1`、`BacktestShare=2`、`AIMDDecreaseMin=2` | 预留/份额/AIMD 步长，不是并发帽 |
| `executor.Policy` | `MaxConcurrent=0` | 不限；bootstrap `vm-systemd`/`kernel-blocking`/`docker`/`windows` 无并发帽 |
| `sched.Policy` | `Dynamic.Capacity=0`；stable model in-flight/hard cap 默认 0 | 不限；breaker 的 window/min-samples/ratio/cooldown 是实测触发参数，不是并发帽 |
| `config` / `server` | `SessionMaxCeiling=0`、`SessionMin=0`、`MaxJobs=0`、`MaxSessions=0` | 不限 |
| `declaredMax`（dash） | `Backend.MaxSessions` 默认 0；仅由显式 backends.json 或实测 health `max_sessions` 提供 | 无代码常量帽 |
| `mailbox` / `backtest` / `relay` / `channelhealth` | `DefaultPollLimit=0`、`DefaultMaxAttempts=0`、`DefaultMaxPendingPerLane=0`、`DefaultActionCacheMaxEntries=0`、`DefaultMaxConns=0`、`DefaultStableInFlightMax=0`、`DefaultStableHardCap=0` | 不限 |
| `profile` | sched mem profile 的 MB 值是 RSS p90 估值，不是容量帽 | 非帽 |

扫描后残留的**默认并发帽**只有 `lanequeue` 的 512/64 深度硬限；`dynconc` 的 10/2 是外部契约。

## 3. 先失败夹具（红）

新增 `internal/capinv`：`Registry` 是有限帽的唯一真相源（每条含 area/name/value/kind/source），
`Check` 规定 `0` 永远合法、负数非法、正数必须有登记且值不得漂移。守卫测试包括：

- `TestDefaultConcurrencyCaps`：反射遍历默认 policy 结构体，列出未登记的有限帽字段。
- `TestDefaultConcurrencyCapConstants`：全仓 Go 源码 AST 扫描 `Default*Max*(Depth|Sessions|Jobs|Slots|Concurrent|Conns|Inflight|Capacity)` 常量，非 0 即残留。
- `TestRegisteredCapsMatchCode`：登记值与代码常量对齐。
- `TestZeroMeansUnlimitedExplicitCapPreserved`：`desired 25 → 25`；显式 `HardMax=20` 仍截到 20；`max-depth 600` 在默认硬限下可打开；显式 `HardMaxDepth=600` / `HardMaxBacktestDepth=64` 仍拒绝越界。
- `TestDefaultCapsAreUnlimited`：mailbox/backtest/relay/channelhealth/config 的默认帽为 0。

在未改 `store.go` 常量时运行：

```
$ go test ./internal/capinv -run TestDefaultConcurrencyCapConstants -count=1
--- FAIL: TestDefaultConcurrencyCapConstants (4.03s)
    invariant_test.go:122: finite Default* concurrency caps in source (0 = unlimited):
          internal/lanequeue/store.go: DefaultHardMaxDepth = 512
          internal/lanequeue/store.go: DefaultHardMaxBacktestDepth = 64
FAIL
```

## 4. 最小修复（绿）

- `internal/lanequeue/store.go`
  - `DefaultHardMaxDepth: 512 → 0`，`DefaultHardMaxBacktestDepth: 64 → 0`。
  - `Options` 新增显式 `HardMaxBacktestDepth`（0=不限）；`normalizeOptions` 只把负值归 0，不再回填常量。
  - `Open` 只在硬限 `> 0` 时校验 `MaxDepth` / `MaxBacktestDepth`，显式正硬限仍生效。
- `internal/lanequeue/envsep_test.go`：更新为“默认允许 65；显式 `HardMaxBacktestDepth=64` 时 65 被拒”。
- `internal/capinv`：登记 `dynconc.SubqLimit=10`（subq 官方并发上限）、`dynconc.DS2Limit=2`（DS2 部署硬限）、`lanequeue.DefaultMaxAttempts=5`（重试预算，非并发帽），并加上述守卫。
- `internal/sched/policy.go`：恢复 `routing.dynamic` 的 `omitempty`（基线合并丢失，见第 1 节）。

修复后同一先失败命令：`ok github.com/stickland1101/bridge/internal/capinv 1.742s`。

## 5. 测试与整树门

```
$ go test ./internal/capinv ./internal/lanequeue ./internal/dynconc ./internal/sched \
    ./internal/config ./internal/executor ./internal/server ./internal/mailbox \
    ./internal/backtest ./internal/channelhealth ./internal/relay ./internal/dash \
    -count=1 -timeout=900s
ok  capinv / lanequeue / dynconc / sched / config / executor / mailbox / backtest /
    channelhealth / relay / dash
ok  server（第一次运行偶发失败；同命令重跑通过，见“新问题”）
$ go build ./...     # rc=0
$ go vet ./...       # rc=0
```

## 6. 冒烟（真 CLI，非 unit/build）

`go build -o /tmp/lane-nocap-1418/bin/bridge ./cmd/bridge`（rc=0）后真跑：

```
$BIN laneq slots -db SM/q.db -ledger SM/d.jsonl
slots: target=13 hard_max=0 min=8 desired=13 effective=13 watermark=8 watermark_low=false
RC=0

$BIN laneq slots ... -slot-desired 25 -slot-hard-max 0
slots: target=13 hard_max=0 min=8 desired=25 effective=25 watermark=8 watermark_low=false
RC=0

$BIN laneq slots ... -slot-desired 30 -slot-hard-max 25
slots: target=13 hard_max=25 min=8 desired=25 effective=25 watermark=8 watermark_low=false
RC=0

$BIN laneq enqueue ... -dispatch-id smoke-depth-600 -agent pi -dir /tmp/lane-nocap-1418 \
  -prompt 'cap guard smoke' -max-depth 600
ticket: lq-20261221-cc0dcec966ec85d8
dispatch_id: smoke-depth-600
state: queued
position: 1
depth: 1/600
RC=0

$BIN laneq list ... -limit 5
depth: 1/0  queued=1 granted=0 dispatched=0 failed=0 unknown=0 expired=0
RC=0

$BIN dynconc demo -dir SM/demo
PASS heavy_backlog_headroom       want=clamped>13 with backlog_heavy+supply_headroom got=clamped=14 desired=14
PASS heavy_beyond_18              want=desired>18, clamped==desired, no 18 cap got=clamped=21 desired=21
PASS model_429_decreases          want=clamped<13 with model_429 + open breaker got=clamped=9 desired=9
PASS memory_tight_decreases       want=clamped<13 with mem_below_hard_floor got=clamped=9 desired=9
PASS no_backlog_baseline          want=clamped==13 with backlog_none got=clamped=13 desired=13
PASS stale_supply_never_raises    want=clamped==13 with supply_unknown_no_raise got=clamped=13 desired=13
PASS escape_switch_13             want=clamped==13 with escape_switch got=clamped=13 desired=13
dynconc demo: 7 fixtures passed
RC=0

$BIN dynconc status -db SM/dynconc.db -limit 5
dynconc: SM/dynconc.db
No Data
RC=0

$BIN dynconc policy -db SM/dynconc.db -show
  "hard_max": 0,
  "user_max": 0,
  ...
  "subq_limit": 10,
  "ds2_limit": 2,
RC=0

$BIN sched status
mode: observe
... budget: max_local_cli=0 reserve=0MB safety=0MB adapter_cap=memory-only (max_local_adapters=0 ignored)
RC=0

$BIN sched policy -json
{"config":"...","ok":true,"policy":{"mode":"observe",...}}
RC=0
```

`bridge sched policy -show` 不是合法参数组合（rc=2，flag 解析拒绝），未计入冒烟；改用 `-json`（rc=0）。
`dynconc demo` 的 `model_429_decreases` 同时证明实测熔断仍生效：429 + open breaker 把目标压到 9，而不是被“去帽”一起删掉。

## 7. 7483 merge-FM 冲突检查

在本 clone 可见的远端分支/提交/标签里没有找到 7483 或 `merge-FM` 标识
（`git branch -r | grep -i '7483\|merge'` 只有既有 merge-batch 分支；`git log --all --grep=7483`、`git tag` 均无命中）。
因此**无法做文件级冲突判定**，没有点名到具体冲突文件。本 lane 触及：
`internal/lanequeue/store.go`、`internal/lanequeue/envsep_test.go`、`internal/sched/policy.go`、
`internal/capinv/*`。若 7483 分支随后出现，合并前需按此清单复核。

## 8. 全流程：资源、缺失处置与欠账

| 资源 | 本次使用 | 不存在时怎么办 |
| --- | --- | --- |
| `/work/bridge-nocap-1418` | 本 lane 独立 clone（原不存在，已从 broker URL clone） | 按 Gate0 重新 clone；不得借用他人 checkout |
| `/tmp/lane-nocap-1418` | 会话 tmp：先失败日志、冒烟 DB/ledger、二进制 | `mkdir -p`；所有临时 DB/账本都放这里，不碰真实状态 |
| broker remote | `origin` 经 insteadOf 指向 `code.stickland.top` | 检查全局 `insteadOf`；缺凭据时走 capability broker，绝不匿名直连私仓 |
| Go 工具链/模块缓存 | go1.27.5、`/tmp/go/pkg/mod`、`/tmp/.cache/go-build` | 缓存缺失时 `go mod download` / 重新编译；不写凭据 |
| `/tmp/lane-nocap-1418/bin/bridge` | 冒烟二进制 | 重新 `go build -o ... ./cmd/bridge` |
| 报告 | 本文件 | 缺失即重写并在结算前补齐 |
| PLAN 文件 | 本 checkout 内不存在（`find -iname 'PLAN*'` 只命中 `internal/lanelledger/plan.go` 与历史证据） | 无法直接写入控制面 PLAN；以下欠账须在结算时回填控制面 PLAN |

欠账（入 PLAN）：

1. **7454 合并基线偏移**：本 lane 的基线 7454 分支缺 beta 的 `c0b03c54`；本 lane 已恢复
   `routing.dynamic` `omitempty`。7454 合并时须确认该行不被旧合并再次覆盖。
2. **深度硬限 CLI 缺口**：`Options.HardMaxDepth` / `HardMaxBacktestDepth` 目前只有程序化入口，
   `bridge laneq` 没有对应 flag；若运维需要显式硬限，应加 flag 并登记来源。
3. **范围外有限帽**：`credbroker.MaxLeaseGrants=16`/`MaxLeaseRenews=48`、`laneinbox.DefaultMaxRecent=50`、
   `docbundle.DefaultMaxFiles=128` 等属于租约/展示/输入安全界，不在本次并发帽家族；若活动扩展到这些面，需纳入 registry。
4. **server 测试偶发失败**：一次 `internal/server` 失败，同命令重跑通过；未定位，复发时需固定。
5. **7483 冲突复核**：分支不可见，合并前按第 7 节文件清单复核。
6. **deploy JSON 默认值**：本守卫只扫 Go 源码与默认结构体；`deploy/**` JSON 里的
   `max_concurrent` 是显式部署配置（如 canary=4），若要求全仓 JSON 扫描，需另加 scanner。

## 9. 新问题

- **N1（已修）**：基线 7454 分支的 `RoutingPolicy.Dynamic` 丢了 `omitempty`，默认 JSON 出现
  `"dynamic":null`，既有 sched 测试失败。修复 `087959b8`；这是合并漂移，不是 7454 帽逻辑本身的问题。
- **N2（未修）**：`internal/server` 测试一次失败、重跑通过；缺少失败用例名，按偶发处理，未在本 lane 扩大范围。
