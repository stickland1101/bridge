# ROOTFIX-L3FIX5：连接期排队不答握手 → 60s 空壳 cancelled；批量派发全挤一条租约

日期：2026-12-02
分支：`rootfix-l3fix5-20261202`（合入 `main`）
基线：`main` @ `eb7d362`（ROOTFIX-L3FIX4 merge）

## 现象（L5R3 故障注入验收，conv 1892）

失败项 1/6：**没有可用租约时派发出空壳会话**。

- conv 1911 / 1913 / 1922 三条会话全部 `external_id=NULL`，且在整 60 秒后
  被置为 `cancelled`；同一时刻预检视图 `serviceable=2` / `min_serving_unmet`。
- 三个 60s 是精确到秒的同一数值，说明有个固定上限在起作用，而不是"慢慢失败"。

失败项 3：**批量派发不打散**。

- 探针 conv 1916–1921 共 5 条，全部落在同一条租约上：`DIST {"colab-e":5}`；
  验收要求 ≥3 条健康租约下 6 条会话至少落在 3 条上。

附带缺陷 4：`MIGRATE` 日志 `to=` 为空、`dur=0s`。

## 根因一：60s 是 codeg 的 `/acp_connect` 握手上限，桥这侧在排队期不答握手

分层定位（代码 + 文档，不是猜的）：

1. **桥这侧**：`cmd/acp-remote/main.go` 的 `runAcp` 在预检为空时进入连接期
   排队 `waitForTargets`（`main.go:1521`），预算 `dispatchWaitDefault()`
   = **10 分钟**（`main.go:1475`，`BRIDGE_DISPATCH_WAIT` 可调），每
   `dispatchRecheck()` = **15s** 重新准入（`main.go:1500`，
   `BRIDGE_DISPATCH_RECHECK`）。排队期进程活着、也在读 stdin，但
   `sessionclient` 的泵要等 `runTargets` 才启动 —— 也就是说**没有任何人
   去应答 codeg 的 `initialize` / `session/new`**。
2. **codeg 那侧**：`/acp_connect` 等 ACP 握手有自己的固定 **60s** 上限。
   仓库内证据：
   - `docs/codeg-old-session-restore.md`：`dedup_wait` 等 ACP 握手，
     `elapsed_ms=60000 outcome=timeout`，并写明 60s 到点即放弃；
   - `deploy/codeg-adapter-noresume.sh` 注释同样说明 codeg 在 `/acp_connect`
     上 60s 超时。
3. 于是：握手无人应答 → 60s 到点 codeg 放弃并取消会话 → `external_id=NULL`、
   时长精确 60s。

排除项（同样是 60s 但都不取消会话）：

- `internal/sched/colab_pool.go` 的 `InflightTTL = 60s` 是**在途预留 TTL**，
  只影响池准入打分，不取消任何会话；
- `cmd/acp-remote/migrate.go` 的 `loadBudget = 60s`（`BRIDGE_MIGRATE_LOAD_BUDGET`）
  只在迁移里用，和连接期派发无关；
- `dispatchWaitDefault()` 是 10 分钟，不是 60s —— 桥从来没在 60s 处放弃。

**修法**：把"等租约"与"握手"解耦（`cmd/acp-remote/deferred.go`，新增）。

- 一开始就没有可用租约时（`len(targets)==0 && BRIDGE_DISPATCH_DEFER!=0 &&
  budget>0`）先建延迟绑定态：本地替远端应答 `initialize`（优先用上一轮真实
  adapter 应答缓存的 profile，文件 `acp-initialize.json`）和
  `session/new`（sid 由我们生成，UUIDv4 形状、前缀 `acp-`），codeg 立刻拿到
  Connected + sessionId。
- prompt **一条字节都不裁**：仍在可重放的 stdin 日志里；排队期只记 id。
- 租约到位（还是同一套 `waitForTargets` / 任务票据 + 15s 再准入，总预算同一个
  10 分钟）后延迟绑定：推会话文件 → 新 adapter `initialize` +
  `session/load(同 sid)`（复用 L3FIX4 的 `runMigratedSession`）→ 从
  `session/new` 之后的偏移重放 stdin（prompt id 不变）。
- 绑定失败（某条租约上没建起会话，含建会话前的工件/工作区/env 步骤失败）
  → 交还在途预留、回排队态继续等，每轮都**重新跑池准入**。
- 预算耗尽 → 显式终局：给每个未应答 `session/prompt` 回
  `-32000` JSON-RPC error + 会话级错误通知 + 非 0 退出，
  `error_code=dispatch_queue_exhausted`，绝不静默等对方 60s。
- 开关 `BRIDGE_DISPATCH_DEFER=0` 一键回退老语义；`BRIDGE_DISPATCH_BIND_TIMEOUT`
  调绑定阶段 `session/load` 预算（默认 60s，与迁移 loadBudget 同量级）。

## 根因二：准入门非原子 + 打分期忽略在途 → burst 羊群

`internal/preflight/preflight.go` 的 `colabPoolTarget` 原本是三步：
`InflightCounts()` 读 → `poolScore` 打分 → `ReserveInflight` 写。N 个并发
一次性 `acp-remote` 进程都读到 0 在途，都挑中同一条最优租约（羊群）。
更糟的是 `poolScore` 在租约**没有容量信号**时（`MaxSessions`/`FreeSessions`
都是 0 —— 正是 colab-e/f/g 的形态）完全不看 inflight，即使预留写进去了
也不影响排序。

修法（`internal/sched/colab_pool.go`）：

- 新增 `Manager.ColabAdmissionForPoolClaim(cands, now, sessionSlots)`：把
  "读在途 + 打分 + 记预留"整段放进 `updateJSON` 的文件锁内（`internal/sched/colab.go:891`），
  一次 Choose 一笔预留，burst 严格串行化；
- `poolScore` 无容量信号分支改为
  `1.0 / ((1.0+loadPerCPU) * (1.0+inflight))`，在途永远影响排序；
- 新增 `RenewInflight` / `Manager.RenewColabInflight`：一次派发在绑定前
  （工件下发 + 工作区推送 + env 上传，实测可超 60s）**续期自己的预留**，
  保住计数；`cmd/acp-remote/inflight.go` 每个持有租约一条续期协程
  （周期 = TTL/3），交还前先停协程，避免回收别家的预留。

## 附带缺陷：MIGRATE 日志 to= / dur= 空

`migrateEvent` 原来在 `phase=start` 时于选租约之前就写日志，`to=""`、`dur=0`。
现在：`start` 推迟到第一条租约选定（`to` = 真目标、`dur` = 选租约耗时），
一条没选到写 `to=-`；`exhausted` 带实际最后尝试的租约与真实耗时；
`takeover-retry`/`degraded`/`resume` 的 `dur` 全部改为实测；`migrateEvent`
兜底把空 `from`/`to` 写成 `-`。

## 顺带修：`session_sync` 的 Puller 数据竞争（-race 实测，L3FIX4 遗留）

`internal/sessionfile.Puller` 字段以前只靠 `sessionSyncer.mu` 保护指针，不覆盖
`Pull` 本身；`rebind()` / `pushSession()` / `putSessionFile()` 与同步 worker 的
`Pull` 并发读写 `off`/`remote`（`go test -race ./cmd/acp-remote/` 直接报）。
新增 `sessionSyncer.pullMu` 串行化全部 Puller 字段访问（该包文档本身就写明
"并发调用由调用方串行化"，这里就是那个调用方）。基线 `eb7d362` 上同样报，
本次一并修掉。

## 改动文件

- `cmd/acp-remote/deferred.go`（新增）：延迟绑定/连接期本地握手/显式预算耗尽。
- `cmd/acp-remote/deferred_test.go`（新增）：排队绑定、预算耗尽、绑定失败重排、
  MIGRATE 日志真值、开关语义、在途续期等用例。
- `cmd/acp-remote/main.go`：`runAcp` 建 runner 后按需开延迟绑定并走
  `runQueuedDispatch`；`setupIO` 的 `OnRawLine`/`Transform` 在延迟绑定下跳过
  `sessionHook`/MCP 就绪门（排队期无 client）；`runTargets` 延迟绑定分支调
  `runDeferredSession`，失败换下一个/回排队；`handleStepError` 延迟绑定下只判
  "这条租约不行"；新增 `recordStepNext`；`handleSessionResult` 全远端失败在
  延迟绑定下改为回排队（不 `endTask`）；任务记录落点用真实绑定的租约。
- `cmd/acp-remote/inflight.go`：在途预留续期（每租约一条协程，交还前停）。
- `cmd/acp-remote/migrate.go`：`MIGRATE` 事件 `to=` / `dur=` 真值。
- `cmd/acp-remote/session_sync.go`：`pullMu` 修数据竞争。
- `internal/sched/colab_pool.go`：原子 claim、inflight 参与打分、预留续期、
  `LiveLeasesForPool` 排序稳定。
- `internal/sched/colab_pool_test.go`：burst 打散、羊群控制组、无容量信号下的
  inflight 计分、续期语义（含既有用例按新语义修正）。
- `internal/preflight/preflight.go`：`colabPoolTarget` 改用原子 claim。
- `internal/preflight/preflight_pool_burst_test.go`（新增）：真实 `Choose`
  并发 6 次打散到 ≥3 条租约的准入级验收。

## 测试

```
go build ./...                                   # OK
go test ./... -count=1                           # 全绿
go test ./cmd/acp-remote/ -count=1               # ok 27.7s
go test -race ./cmd/... ./internal/sched/ ./internal/preflight/ \
     ./internal/sessionclient/ ./internal/sessionlog/ ./internal/tasklog/
                                                 # 全绿（cmd/acp-remote 62.1s）
```

`-race ./...` 唯一失败是既有 `internal/relay.TestRelayDisconnectLogsLiveStreams`
（3s 时间窗，`-race` 下在基线 `eb7d362` 上同样失败，与本次改动无关；
`internal/relay` 不在本次文件域内）。`TestNewRelayGroupErrors` 亦为既有豁免项。

关键用例：

- `TestDeferredHandshakeBindsWhenLeaseAppears`：前 14 次准入为"无容量"，
  排队期 `initialize`/`session/new` 秒级应答；租约出现后绑定重放，prompt id
  保持、`turn_end` 正常；任务记录落点 = 真实租约；`cancelled` 不再出现。
- `TestDeferredQueueExhaustedIsExplicit`：700ms 预算耗尽 → `-32000` 显式错误
  + `error_code=dispatch_queue_exhausted` + 非 0 退出（远快于 60s）。
- `TestDeferredBindFailureRequeues`：绑定失败回排队，预算到点才收场。
- `TestRebaseAfterSessionStartKeepsPrompts`：只裁握手帧，prompt 全留。
- `TestInflightKeepaliveHoldsReservation`：TTL 过后计数不掉、交还后不复活。
- `TestMigrateEventFillsToAndDur`：`to=`/`dur=` 真值（空写 `-`）。
- `TestChooseBurstSpreadsAcrossLeases`：3 条无容量信号健康租约、6 个并发
  真实 `Choose`，落点 `DIST {colab-e:2 colab-f:2 colab-g:2}`（≥3 条）。

## 打散验收的验证方法与结果

- 方法：`internal/preflight/preflight_pool_burst_test.go` 用**真实** `Choose`
  → `colabPoolTarget` → `ColabAdmissionForPoolClaim` 路径，3 条
  `MaxSessions`/`Sessions`/`FreeSessions` 全 0 的健康租约（与线上
  colab-e/f/g 同形），6 个 goroutine 同时准入；断言
  `plan.Target.Lease.Backend`（真实租约，`Target.Backend` 只是
  `backends.json` 的池入口行）落在 ≥3 条上，且每条派发的预留句柄等于自己的
  落点租约、结束后全部交还。
- 结果：`DIST {colab-e:2 colab-f:2 colab-g:2}`，`-count=3` 稳定复现；
  改动前的非原子路径在同仓 `TestPoolAdmissionReservedHerdsUnderBurst`
  里作为控制组稳定羊群（6 条全落一条）。

## 未做/边界

- 未做任何 ops 动作：没有 Docker 拉取、没有重启容器、没有重新部署
  acp-remote、没有杀生产租约（故障注入属 L5R4）。
- codeg 运行期日志在本机不可得（无 `/tmp/.local/share/codeg`、无 codeg.db），
  60s 机制以仓库内代码 + 文档（`docs/codeg-old-session-restore.md`、
  `deploy/codeg-adapter-noresume.sh`）定位；桥侧分层明确排除在同名的三个
  60s 常量之外。
- 延迟绑定的 `initialize` 应答优先复用真实 adapter 的 profile 缓存；该
  adapter/agent 第一次就撞上排队窗口时退回最小静态 profile
  （`protocolVersion=1` + `loadSession`），并记 `DISPATCH-DEFER-INIT-STATIC`。
