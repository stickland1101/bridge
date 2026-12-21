# Settlement report — Phase 1 warm-pool lease normalization

- Lane: `lane-warmpool1333`
- Marker: `LEASE-WARM-POOL-1333-DONE`
- Branch: `fix/lease-warm-pool-20261216` (base `origin/beta` @ `faf48f5`)
- Checkout: `/work/bridge-lane-warmpool1333-uniq`
- Temp dir: `/tmp/lane-warmpool1333`
- Implementation commit: `3a764b2` (`feat(sched): add warm pool lease state machine and reset gate`)
- Merge target: `beta`；本 lane 只推送功能分支，不直推 `main`/`beta`，合入由 merge lane 执行。

## Gate0 / precheck

- Gate0 在写入前完成：`/work` 存在，overlay 剩余约 106–108 GiB（> 20 GiB）；
  主机名为 12-hex executor id，非 `hcss-ecs-47d5`；origin 为
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
- 在隔离 worktree `/work/bridge-lane-warmpool1333-uniq` 工作，分支
  `fix/lease-warm-pool-20261216` 基于开始时 `origin/beta` `faf48f5`；未改主
  worktree `/work/bridge`，未动其它 lane 的 worktree。
- 凭据只走 capability helper；无匿名 clone。检查远端历史时未做全树 blob 比较。
- 结束后 `origin/beta` 前进到 `8a2bae7`；`faf48f5..8a2bae7` 只新增
  `docs/cross-executor-interaction.md` 与两份 20261216 报告，不触碰
  `internal/sched`，与本分支无文本冲突。

## 交付范围（Phase 1 最小闭环）

在不改部署配置、不重启服务、不改健康租约默认不回收/colab 轮转策略的前提下，
实现可选的 warm pool 状态机与复用前 reset/hermetic 门禁：

1. **五态 warm pool 状态模型** — `internal/sched/warm_pool.go`（新文件）。
   - 状态：预热 `preheat`、就绪 `ready`、占用 `busy`、重置中 `resetting`、
     失效 `invalid`（`WarmPoolState` + `Valid()`）。
   - 槽位记录 `ID/Backend/LeaseID/State/Generation/AcquireCount/ResetCount/
     CurrentTask/LastTask/PreheatedAt/ReadyAt/ResettingSince/LastResetAt/
     UpdatedAt/InvalidReason/InvalidatedAt`。
   - 合法流转：`AddPreheat` → `preheat`；`CompletePreheat` →
     `ready`；`Acquire` → `busy`；`Release` → `resetting`（仅允许释放当前
     占用任务，否则 `ErrWarmTaskMismatch`）；`CompleteReset` →
     `ready` 且 `Generation++`、`ResetCount++`；`Invalidate` 任意状态 →
     `invalid`；`EvictInvalid` 返回按 ID 排序的失效快照并从池中移除。
   - ready 槽位选择按最小 ID 稳定排序；锁保护并发，竞态下只有一个 `Acquire`
     赢家。

2. **复用前 reset 未完成门禁** — 由状态机结构性保证，而非依赖调用方自觉。
   - `Release` 只能把槽位推入 `resetting`，没有直接回 `ready` 的旁路；
     只有 `CompleteReset` 能把 `resetting` 恢复为 `ready` 并推进代次。
   - 槽位处于 `resetting` 时，`CanDispatch` / `Acquire` 必须在任何候选选择
     前返回 `ErrWarmResetIncomplete`；优先级高于 `ErrWarmNotReady` /
     `ErrWarmNoReadySlot`。`invalid` 槽位不可通过 `CompleteReset` 复活。
   - 失效槽位可被 `EvictInvalid` 驱逐，驱逐后再次派发返回
     `ErrWarmNoReadySlot`。

3. **任务级 `reset` 与 hermetic 输入声明校验** — `WarmTask` / `WarmInput`。
   - `WarmTask.Validate()`：`ID` 必填；`Reset=true` 为必填声明；
     `Hermetic=true` 时 `Inputs` 不得为 `nil`（显式 `[]` 表示“无输入”）；
     非 hermetic 任务如携带 declarations 也逐项校验。
   - 输入路径规范化后校验：拒绝空路径、根路径、NUL、`..` 越界；规范化后
     重复路径拒绝；`SHA256` 允许 64-hex 或 `sha256:` 前缀形式（大小写不敏感）。
   - `CheckHermeticInputs(task, observed)`：运行时观察到的输入必须全部是对应
     任务已声明的输入（规范化后比较），未声明返回
     `ErrWarmHermeticInputUndeclared`；越界/非法路径返回
     `ErrWarmHermeticInputInvalid`；非 hermetic 任务不限制观察输入。
   - `Manager.DispatchWarmTask(task, observedInputs, now)` 先过 hermetic 输入
     声明门禁，再 `Acquire`；`Manager.WarmPool == nil` 时返回
     `ErrWarmPoolUnavailable`，绝不静默放行。

4. **可选接入，既有路径零行为变化** — `internal/sched/decide.go`。
   - `Manager` 新增可选字段 `WarmPool *WarmPool`（默认 nil 表示不启用）。
   - 未启用时，现有 colab lease 默认回收/轮转、健康租约不回收策略完全不变；
     只有显式构造并注入 `WarmPool` 并调用 `DispatchWarmTask` 的路径使用新门禁。

5. **单测** — `internal/sched/warm_pool_test.go`（新文件，373 行）。
   - 覆盖五态正常流转与非法流转、`Release` 任务归属错误、reset 期间
     `Acquire/CanDispatch` 返回 `ErrWarmResetIncomplete`、`CompleteReset`
     代次/次数递增、稳定槽位选择、并发单赢家、`Invalidate`/`EvictInvalid`、
     `WarmTask`/`WarmInput` 声明的成功与失败矩阵、hermetic 未声明/越界输入、
     `Manager.DispatchWarmTask` 的 nil-pool 拒绝与完整门禁闭环。

## Verification commands and results

均在本 worktree 最终工作树上执行（固定 `GOMAXPROCS=2`，隔离
`/tmp/lane-warmpool1333/{gocache,gotmp,gopath}`）：

- `go test ./internal/sched -run 'TestWarm|TestManagerDispatchWarm' -count=1 -v`
  → **PASS**（5 个新测试函数及全部子测试通过，`ok .../internal/sched`）。
- `go test ./internal/sched/... -count=1`
  → **PASS**（`ok github.com/stickland1101/bridge/internal/sched 5.506s`）。
- `go test ./internal/preflight/... ./internal/executor/... ./internal/execstate/... -count=1`
  → **PASS**（三个包均 `ok`；`preflight` 19.880s、`executor` 0.194s、
  `execstate` 2.801s）。
- `go test -race ./internal/sched -run 'TestWarm|TestManagerDispatchWarm' -count=1`
  → **PASS**（`ok .../internal/sched 1.451s`）。
- `go vet ./internal/sched/...` → **PASS**（exit 0）。
- `gofmt -w internal/sched/warm_pool.go internal/sched/warm_pool_test.go`；
  `git diff --check` → **PASS**（无空白错误）。
- 分支推送后以 `git ls-remote origin refs/heads/fix/lease-warm-pool-20261216`
  核对分支头确实存在（实现提交 `3a764b2`，本报告提交在其上）。

## 明确未做 / 非目标

- 未修改 `deploy/` 下任何部署配置，未重启或替换任何服务/进程。
- 未改变健康租约默认不回收、colab 默认回收/轮转与既有 admission 逻辑；
  `WarmPool` 默认 nil 不启用。
- 未把 warm pool 接入生产常驻调度循环、CLI 或持久化状态文件；Phase 1 交付的是
  可复用的内存状态机、可选 Manager 门禁与单测闭环。接线与持久化留待后续阶段。
- 未做部署后的 warm 复用压测/回测（属于后续部署后验证，不在本 lane 声称）。
- 未合入/推送 `beta` 或 `main`；仅推送功能分支，合入由 merge lane 执行。

## 新问题

1. **MCP `lane_notify` 在本沙箱不可用，且迁移后旧 HOME 状态丢失。**
   本 lane 的执行环境只有 bash/edit/read/write 工具，`/home/collin/.local/state`
   不存在（`/home/collin` 只有 `bridge -> /work/bridge` 符号链接），
   上一沙箱的 start 事件无法复用。已用仓库内 `deploy/codeg-mcp-workspace.py`
   的 `lane_notify` 同一实现写入当前 HOME 的收件箱
   `/tmp/.local/state/bridge/lane-inbox/lane-warmpool1333/`（start / milestone /
   done，external_id 使用 `BRIDGE_TRACE_ID=ebe0d2c3`），并在报告中留痕。
   建议：修复 MCP `lane_notify` 工具暴露，并让迁移保留或重放旧 lane 收件箱。
2. **当前分支为浅克隆状态，提取远端 beta 新头时引入了浅边界记录。**
   `git fetch --depth=1 origin beta` 把 `8a2bae7` 标记为 shallow boundary，
   而当前分支自身提交链包含完整 1188 个可达提交，未做 `--unshallow` /
   `--no-filter` / 全树比较。推送功能分支若被 broker receive-pack 拒绝，按既有
   报告的新问题处理；本报告不声称已在 beta 头部完成集成。建议后续 merge lane
   在完整历史 checkout 中做 beta 集成与推送。
