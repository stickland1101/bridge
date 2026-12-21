# lane-queue 只读核查报告（2026-12-19）

状态：**FINAL**。只读核查，未修改生产代码，未部署，未连接生产 codeg，未做真实 lane 派发；本提交只新增/更新本报告分支的内容。
最终标记：`LANE-QUEUE-VERIFY-DONE`
分支：`fix/lane-queue-verify-20261219`
报告基线 HEAD（checkpoint，最终报告提交在其上）：`7dce263369dbd37f0ce93deef09db49ce14c7e53`；本次报告提交后的远端分支头即最终 HEAD（见推送后的 `git rev-parse`/`lane_notify` done）。

## 0. 门禁与基线

- 工作副本：隔离临时 clone（`/tmp/lane-qverify-6874`，未触碰原 `/work/bridge` 的 `main@b4ce142` 与未跟踪 `.pi/mcp.json`）。
- 门禁偏差（已记录，未静默通过）：
  - 预期 hostname `hcss-ecs-47d5`；实际容器 hostname 为 `1bf6412c9aef`。生产同构性/门禁记为 **UNKNOWN/偏差**。
  - `/work` 存在；`/` 可用空间约 102G（>20G）。
- 真值基线：`origin/main` = `9e5fba8638b73503afca37e5c48ae944168c5c5c`（2026-12-19 00:18:13 +0800，Merge PR #37）。
  - 原 `/work/bridge` 检出的本地 `main` 为 `b4ce142`，落后 `origin/main` 8 个提交；本报告一律以 `origin/main` 为真值并记录该漂移。
  - `origin/beta` = `3e87197`；与 `origin/main` 分叉约 8 / 253。
- 环境限制（导致部分项必须 UNKNOWN）：
  - 容器内无 `codeg` 可执行文件、无 `~/.codeg` / `~/.claude/settings.json` 生产配置、无 `scripts/codeg_sessions.py`。
  - 因此真实 codeg 会话 spawn、真实 transcript/session 文件、在线 session 状态端点、真实 `/tmp/dispatch-lock-<project>` 行为无法在本容器验证。
- 未读取/打印真实 token 或凭据；smoke 仅使用合成测试 token 与本地 fake HTTP 端点。

## 1. 实际代码：分支血缘、实现范围、schema、护栏、owner 启动与 flags

### 1.1 分支血缘与冲突模拟

| 分支 | HEAD | merge-base | 相对 `origin/main` | 与 `origin/main` merge-tree 模拟 | 内容 |
| --- | --- | --- | --- | --- | --- |
| `origin/feat/lane-queue-live-20261217` | `6bd50c2` | `4376919a7c4c` | +2 / -38 | rc=0，无冲突，tree `c6d5556419e9…` | 仅 `cmd/bridge/laneq_live_test.go` (+87) 与 `docs/lane-queue-mvp-20261216.md` (+79)；不是实现分支 |
| `origin/fix/lane-queue-db-missing-20261218` | `c67b2d2` | `4c29f4071923` | +2 / -25 | rc=0，无冲突，tree `bad3b0e9ffff…` | 缺库只读/统一视图：`internal/dash/{dash_test,data_envelope,sqlite_observer}.go`、`internal/lanequeue/{store,unified,unified_test}.go`、报告；共约 297+/10-；未进入 `main` |
| `origin/fix/bridge-lane-queue-mvp-20261216` | `2e8a0af` | — | 已含于 main/beta（0 ahead） | — | MVP 初版 |
| `origin/fix/bridge-lane-queue-mvp-v2-20261216` | `96f93fc` | — | 已含于 main/beta（0 ahead） | — | v2 验收护栏 |
| `origin/fix/lane-queue-pause-rollback-20261216` | `0ad122b` | — | 已含于 main/beta（0 ahead） | — | pause/resume 回滚 |
| `origin/fix/bridge-lane-queue-internal-20261216` | `0cbf0ab` | — | +1 / -371 | — | 仅报告分支 |
| `64ef9ae` | — | — | 仅在 beta，不在 main | — | 未合入 main |

结论：两个未在 `main` 的候选分支均可文本无冲突模拟合并；风险在运行时语义/接口，而不是合并冲突。两个分支都没有新增常驻 owner 或真实 dispatch sink。

### 1.2 `origin/main` 上的实现范围

- 核心：`internal/lanequeue/{store.go 2286 行, dispatcher.go 993 行, control.go 485 行, unified.go 182 行, export.go 119 行}` 及测试。
- CLI：`cmd/bridge/laneq.go`（607 行）在 `cmd/bridge/main.go:74` 接线为 `bridge laneq`；`main.go:168` 声明 `BRIDGE_TASKS`。
- 只读/相邻接线：`cmd/bridge/dash.go` 的 `-lane-queue`（默认 `lanequeue.DefaultPath()`）、`db.go` 的 `import-laneq`、`backtest.go` 的 `-requests`、`tasks.go` 的 `dispatch show`、`snapshot.go`；`internal/dash` 的 keeper/snapshot/reconcile、`internal/keepersnap`、`internal/laneinbox`。
- 文档/报告：`docs/lane-queue-mvp-20261216.md`、`docs/lane-queue-*`、`docs/keeper-integration-*`、`reports/lane-queue-*`。

### 1.3 Schema、状态机、默认值与护栏

- SQLite（`modernc.org/sqlite`，纯 Go，`CGO_ENABLED=0` 可构建）：默认路径 `~/.local/state/bridge/lane-queue.db`，`0600`/父目录 `0700`，WAL + `busy_timeout` + `_txlock=immediate`；自动建库/建表；`schema_version=2` 增加 `ticket_deps` 规范化依赖表，兼容旧 schema。
- 票据字段包含：`ticket_id, dispatch_id, agent_type, env_tier, lane_id, working_dir, session_tmp, max_mem_mb, max_cpu_pct, max_disk_mb, max_runtime_s, prompt_ref, prompt, model, priority, est_mb, requested_backend, task_class, depends_on, state, attempts, epoch, enqueued/deadline/granted/dispatched/finished/next_attempt_at_ms, last_error` 等。
- 状态机：`queued -> granted -> dispatched -> completed`；确定失败可回 `queued`；拒绝/超次/永久失败 → `failed`；超时/可能已送达/408/5xx/连接中断/账本已有未终结 started → `unknown`；操作取消 → `cancelled`；TTL 到期 → `expired`。`unknown` 不自动重试。
- 默认值：`DefaultMaxDepth=26`（硬顶 512）、`DefaultTTL=45m`、`DefaultGrantLease=2m`、`DefaultDispatchedTTL=45m`、`DefaultMaxAttempts=5`、`DefaultRetryBackoff=5s`、默认 `-max-batch=64`。
- 槽位护栏（`internal/lanequeue/control.go`）：`DefaultTargetSlots=13`、`DefaultHardMaxSlots=18`、`DefaultMinSlots=8`、`DefaultRefillRate=30s`；`SlotPolicy.Normalize/Effective` 将 target/hardmax/min/desired 钳制在 `[8,18]`。相关 meta：`slot_target, slot_hard_max, slot_min, slot_desired, queue_paused, pause_reason, pause_at_ms, refill_pending, refill_requested_at_ms, last_refill_at_ms, refill_deferred_req`。事件包含 `slot_policy_changed, queue_paused, queue_resumed, refill_triggered, refill_deferred, inbox_wake_refill_requested` 等。
- 补位触发：`Complete` 在同一事务中标记 `refill_pending=1`；`ClaimRefillTrigger` 首请求立即触发，30s rate window 内的后续请求保持 pending 并返回 `RateLimited`（`refill_deferred` 事件）。`Engine.Tick` 在 pending 且 rate-limited 时会先做完维护后返回（不派发）；`Engine.Refill` 仅在 trigger due 时派发。CLI `serve` 使用 `Tick` 循环，`-interval` 默认 **3s**（并非固定 30s 轮询）；30s 是补位 rate window。
- 失败分类（`dispatcher.go`）：2xx 接受（畸形非 JSON body 也按接受，不重试）；429 → `RateLimitError`（读取 `Retry-After` 并退避）；408/5xx/超时/取消/连接重置/EOF/未知传输错误 → `ErrDispatchUnknown`；其余 4xx → `ErrDispatchRejected`；确定发送前失败（DNS/拒绝连接/不可达/证书错误）可回队。`serve` 启动时 `Dispatcher.Check()` fail-closed。
- 依赖 join：入队时 DFS 环检测（循环依赖拒绝）；只有全部 `depends_on` 为 `completed` 才 ready；失败/取消不级联；运行期不可修改依赖。
- 已确认的已知边界/语义缺口：
  - `dispatch.Claim` 写 ledger 失败是 **fail-open**（只记 warning 后继续派发），与 `serve` 启动 fail-closed 的哲学不一致（文档自述为既有兼容性边界）。
  - `Stats.Depth` 只统计 `queued`；`dispatched` 无回执默认 45m 后转 `unknown`（并 best-effort 给 ledger 追加 unknown），不自动重发。
  - `laneq complete` 只收敛队列票据状态，**不写 dispatch receipt**；仓库内没有 receipt/session 自动回调到队列。
  - 仓库内没有 codeg 的 prompt-send 客户端/控制面派发接收端；只有 HTTP 契约 seam。

### 1.4 Owner 进程、启动接线与 live flags/env

- 仓库内 owner 是 `bridge laneq serve`：打开 SQLite → `<queue>.serve.lock` 单实例文件锁（第二个进程退出 2）→ 加载 `backends.json`/router → 构造 `HTTPDispatcher` → `Engine.Tick` 循环（或 `-once`）。
- fail-closed 实测：缺 token 或缺 dispatch URL 时拒绝启动，退出码 2，且是在 claim 任何票据之前退出（但 SQLite 文件/锁已在 Check 之前创建，见新问题 6）。
- **仓库内 `deploy/` 未发现 `laneq serve` 的启动 wiring**（无 codeg 脚本；`scripts/codeg_sessions.py` 也不存在）。因此生产是否另由外部 systemd/cron/控制面常驻启动为 UNKNOWN。
- 关键 flags/env：
  - 通用：`-db`（默认 `lanequeue.DefaultPath()`，受 `BRIDGE_STATE_DIR`/`BRIDGE_DB` 等影响）、`-unified-db`（phase-1 可选；写需 `BRIDGE_DB_WRITE`/`BRIDGE_DB_DUAL_WRITE` 或 `BRIDGE_DB_ENABLE`/`BRIDGE_DB`，读需 `BRIDGE_DB_READ=lane_queue`；legacy SQLite 权威）、`-ledger`（默认 `~/.local/state/bridge/dispatches.jsonl` 或 `BRIDGE_DISPATCH_LEDGER`）、`-max-depth`、`-max-backtest-depth`、`-max-attempts`、`-json`、`-quiet`。
  - enqueue：`-dispatch-id`（必填幂等键）、`-agent`、`-dir`、`-prompt`/`-prompt-file`/`-prompt-ref`、`-model`、`-priority`、`-est-mb`、`-backend`、`-ttl`/`-deadline`、`-task-class`、`-depends-on`（重复/逗号）、`-lane-id`（env `BRIDGE_LANE_ID`）、`-env-tier`（env `BRIDGE_ENV_TIER`）。
  - serve：`-once`、`-interval 3s`、`-dispatch-url`（env `BRIDGE_LANE_DISPATCH_URL`）、`-dispatch-token-env`（默认 `BRIDGE_LANE_DISPATCH_TOKEN`）、`-dispatch-timeout 15s`、`-grant-lease`、`-retry-backoff`、`-max-batch`、`-dispatched-ttl 45m`、`-config`、`-inbox-root`、`-inbox-watermark`、`-inbox-debounce 60s`。
  - 其它：`bridge laneq inbox-wake [-poll] [-json]` 默认只读 `Peek`，`-poll` 才推进水位；`dash -lane-queue`/`snapshot` 只读。
  - `-unified-db` 与 `BRIDGE_DB`/`BRIDGE_DB_READ` 存在组合语义：显式设置 `BRIDGE_DB` 会让 phase-1 统一镜像/统一读自动启用；本报告最终 smoke 特意未设置 `BRIDGE_DB`，以 legacy SQLite 为权威。

## 2. 实际派发路径

### 2.1 调用链与 HTTP 契约

- `bridge laneq serve`（`cmd/bridge/laneq.go:426`）→ `lanequeue.Open` → 单实例锁 `<db>.serve.lock`（:445-459）→ `loadRouterConfig` + `NewHTTPDispatcher`（:461）→ `Engine{Store, Dispatcher, Capacity: &RouterCapacity{Router, Inflight: sched.LoadColabRuntimeState()}, ...}`（:474-486）→ `Engine.Tick`（:488）。
- `RouterCapacity.FreeSlots`：通过 `router.CandidatesFor(NeedSession:true, Agent, EstMB, EnvTier)` 和 `/v1/health` 缓存筛选后端，`free = FreeSessions(h) - Inflight.InflightCounts(now)[backend]`；`-model`/payload 不参与后端能力筛选（只按 `AgentType`、tier、estMB、requested_backend/working_dir 等）。
- `Engine.Tick` 顺序：`Expire` → `RecoverStaleDispatched`（45m 无回执转 unknown + ledger unknown 审计）→ `RecoverStale`（granted lease）→ paused 检查 → fail-open `pollInboxWake` → `Dispatcher.Check()` → `Capacity.Refresh` → `SlotPolicy`/`ClaimRefillTrigger` → 按预算 `PeekNextExcluding` → `Capacity.FreeSlots` → `ClaimTicket`（复核票面未变）→ `pickSlot` 轮转后端 → `dispatch.Claim`（ledger 写 started/adopted/duplicate）→ `ReserveInflight` → `Dispatcher.Dispatch` → `AppendEvent(accepted)` → `MarkDispatched`。
- HTTP 请求（`dispatcher.go:210-260`）：`POST <dispatch-url>`，`Content-Type: application/json`，`Accept: application/json`，`Authorization: Bearer <env token>`，`Idempotency-Key: <dispatch_id>`，另带 `X-Bridge-Dispatch-ID`、`X-Bridge-Ticket-ID`。请求体是 `dispatchPayload`：`ticket_id, dispatch_id, claim_token, agent_type, env_tier, lane_id, working_dir, session_tmp, max_mem_mb, max_cpu_pct, max_disk_mb, max_runtime_s, prompt_ref, prompt, model, backend, priority, est_mb, task_class, depends_on`。
- 仓库内只有 `cmd/bridge/laneq.go:461` 实例化 `NewHTTPDispatcher`，只有 `Engine.Tick` 调用；没有其他生产 Dispatcher/派发 sink。fake smoke 证明 HTTP payload 中 `model`、`agent_type`、`working_dir`、Bearer、Idempotency-Key 均实际到达端点（见 §5）。

### 2.2 模型选择（重要限制）

- 队列层：`laneq enqueue -model M` 校验/trim 后写入 `tickets.model`（schema 列 `model TEXT NOT NULL DEFAULT ''`），`Request.Model` 透传到 `dispatchPayload.Model`；fake smoke 中 A/B/C/D 分别收到 `smoke-model-A/B/C/D`。
- **下游真实链路缺口**：`cmd/acp-remote` 当前 CLI 没有 `--model` flag；模型选择依赖临时改写共享 `~/.claude/settings.json`（`defaultSettingsPath()` 优先 `ACP_REMOTE_SETTINGS`，否则 `~/.claude/settings.json`；`loadSettingsEnv`/`-settings`；代码注释明确 settings.json 为原配置，模型变量以它为准、优先于 spec 进程环境）。这是进程全局/共享文件级选择，并发 lane 会互相竞争模型配置；不能由队列 `model` 字段端到端保证每次派发独立模型。
- 结论：若控制面网关直接消费队列 HTTP payload 的 `model` 并传给执行端，模型可生效；但仓库内 `acp-remote` 入口并不支持 per-lane `--model`。要做到 per-lane/`--model`，需要执行端新增显式 `--model`/每派发环境注入或隔离 settings 文件，而不是共享重写。真实 codeg 连接/agent spawn 因环境缺失记为 UNKNOWN。

### 2.3 工作目录/仓库/能力绑定、锁、幂等、30s 与 spawn 验证

- 绑定：票据显式保存 `working_dir, agent_type, env_tier, lane_id, prompt_ref/prompt, model, requested_backend, est_mb, task_class, depends_on`；`envsep` 对 tier/laneId/workspace/session tmp 做校验与隔离（backtest 有独立内存/临时目录策略）。队列本身不 clone/管理 git repo，也不验证目标 codeg 的“能力”或仓库状态；这些需由接收端/gateway 负责。
- 锁：
  - 队列单实例：`<db>.serve.lock`（`fslock`），防两个 `laneq serve` 同时 claim/派发。
  - 队列 SQLite 事务：单连接 + WAL + `busy_timeout` + immediate 事务。
  - ledger：`dispatches.jsonl.lock` 串行化 `Claim/AppendEvent`；receipts 使用自己的 `receipts.jsonl` 锁（但 `Complete` 未写 receipt）。
  - `internal/keepersnap/keepersnap.go:261-269` 只做 stat 锁快照（含 `lane_queue: lane-queue.db.serve.lock` 等），不提供派发互斥。
  - **`/tmp/dispatch-lock-<project>` 在仓库中不存在**（`rg` 未发现）；该项只能视为外部/控制面脚本或旧实现事实，无法在本仓库验证 → UNKNOWN。
- 幂等：
  - 队列 DB 以 `dispatch_id` 唯一去重；重复 enqueue 返回原 ticket（smoke 验证）。
  - ledger `Claim` 检查同一 dispatch 的未终结 started/receipt/abandoned；已有 started 且 token 不匹配/未过期 → `ClaimDuplicate`，不派发；已有未终结 ledger started 时 enqueue 返回 `ErrDispatchConflict`（`CheckLedgerConflict`）。
  - 派发请求带 `Idempotency-Key=dispatch_id` 与随机 `claim_token`；2xx 非 JSON 仍算接受；unknown 不自动重试。
- 30s 间隔：实际 `serve` 默认 tick 间隔 3s；`DefaultRefillRate=30s` 控制 Complete/inbox wake 触发的 refill 合并节流。`Engine.Refill` 仅在 pending trigger due 时派发；`Engine.Tick` 在 pending+rate-limited 时会跳过本轮派发（维护仍执行），直到窗口过或 pending 被消费。smoke 观察到 `refill_triggered`、`refill_rate_limited` 两个状态。
- spawn 验证：本容器没有 `codeg` 可执行文件/配置，无法验证真实 `acp-remote`/codeg session spawn、冷启动、60s `/acp_connect` 超时与空壳会话。代码静态核到 ACP 方法 gate（`cmd/acp-remote/main.go:939`）及 settings/env 逻辑，但不计为运行验证。

## 3. 结算检测与存活/取消/僵尸处理

### 3.1 Inbox/事件

- `internal/laneinbox` 是仓库内唯一的 wake 事件源：读取 lane inbox 目录事件，**只有 `done`/`blocked` 会触发 wake**；`start`/`milestone` 等未知 kind 仅静默推进水位；首轮无水位时以当前最大 seq 建基线（避免历史事件重放）。
- wake 后水位原子推进并持久化（tmp+rename `0600`）；pending wake 时 freeze 水位，保证 crash/CLI 一次轮询可重新发现，保留原始 debounce 时钟。`Peek` 只读，`-poll` 才消费。所有 inbox 缺失/损坏/不可读/水位写失败均 fail-open（只写 `Status.Errors`，不阻塞派发）。
- 队列 `engine.Tick` 每 tick 调 `InboxWake.Poll()`；若 `Woken` 则 `Store.RequestRefill`（与 Complete 相同的 pending trigger/30s 节流），并写 `lane-inbox-wake.json`。smoke 中空 inbox 未产生错误（水位文件已创建）。

### 3.2 Transcript/双快照、codeg 状态与静默/僵尸/取消

- 仓库内没有 codeg session 状态端点消费者（`rg` 只发现注释，如 `cmd/bridge/agent.go:18` 提到 `acp_list_connections` 会漏报）；因此不能依赖 codeg 在线状态作为唯一结算真值。
- `internal/dash` 的 keeper/session reconcile（`keeper.go` / `session_reconcile.go`）按独立来源观测：session transcript 的新鲜度阈值 `transcriptFreshAfter=15m`；缺失/不可读与 0 区分，不把多个来源相加；压缩归档 `*.jsonl.gz` **不计数**。`internal/keepersnap` 只 stat 锁，不读 transcript 内容。
- 结算回执语义（文档与代码）：完成应以 transcript 为准而非进程退出码；`acp-remote` 冷启动 `/acp_connect` 60s 超时会产生空壳会话（`external_id=NULL` 等）并可能表现为 `cancelled`，deferred binding 是缓解手段；这些真实分支在本容器无 `codeg`/脚本可运行，**只能 UNKNOWN**。
- 队列侧能确定处理的部分：
  - 2xx、429、4xx、408/5xx/传输错误的分类（见 §1.3）；
  - `dispatched` 超过 `-dispatched-ttl`（45m）无回执 → `unknown`，追加 ledger unknown 审计，不自动重发；
  - `-once`/normal `Complete` 只改队列票据并写 done/refill 事件，不自动从 transcript 推导完成；
  - 失败/取消不会级联 `depends_on` 下游。
- Inflight 与 live-session 账本差异：
  - `ColabRuntimeState` 将预留持久化到首个 lease 旁的 `colab-inflight.json`（`version:2`，`ReserveInflightMB`/`ReleaseInflight`），TTL `InflightTTL=60s`；`RouterCapacity` 同时把 `/v1/health` 的 `free_sessions` 减去 `InflightCounts(now)`。
  - 意图是“执行端还没在健康接口中反映新会话前先占位”；但 laneq 成功派发后**没有绑定/成功回调释放预留**，只在确定失败时 `ReleaseInflight`；`Complete` 也不释放。于是 60s 内预留既可能继续扣减，又可能与 health 已上报的活跃会话重复扣减（若真实 `/v1/health` free_sessions 已随活跃会话下降）。仓库内无法验证真实后端 health 时序；但“无成功/完成释放路径”是代码事实（见新问题 1）。

## 4. 与当前 `main` 的距离、依赖接口

- 真值 `origin/main=9e5fba8` 已包含 lane queue 主体与 pause/db 兼容等基础；本地旧 `main=b4ce142` 缺 8 个提交。
- 候选分支：
  - `feat/lane-queue-live-20261217` 只加 live test + 文档，可无冲突合并，但不提供新的运行 owner/sink。
  - `fix/lane-queue-db-missing-20261218` 改 `internal/dash`/`internal/lanequeue` 以处理缺库/只读/统一视图，可无冲突合并；未进入 main，因此 main 上缺库路径行为需在集成时一并验证。
- 依赖接口/语义变更点（不是文本 conflict，而是修复必须触碰的接口）：
  - `internal/lanequeue/dispatcher.go`：`InflightReserver`、`RouterCapacity.ReserveInflight/ReleaseInflight`、`Engine.Tick` 成功/完成释放语义；以及 pending refill 的全局节流行为。
  - `internal/lanequeue/store.go`：`Complete`、stale recovery、`CheckLedgerConflict`、unified mirror；若写 receipt/自动结算需新增接口。
  - `internal/dispatch/ledger.go` + `internal/dispatch/receipt.go`：`Claim` 的 PID 存活判定与 `reapStaleLocked` 对 accepted/已完成行的生命周期；receipt 写入与 `Complete` 映射。
  - `internal/sched/colab_pool.go`：60s `InflightTTL`、Reserve/Release 语义与执行端绑定回调。
  - `cmd/acp-remote/main.go`：无 `--model`、共享 `settings.json` 重写；需要 per-lane 注入/隔离。
  - `deploy/` / 仓库外常驻启动：缺 `laneq serve` owner wiring。
- 结论：两候选分支文本可合，但直接合入当前 `main` 无法自动解决运行时 inflight/ledger/model/settlement 接口问题；需要小范围接口修复而非重写队列核心。

## 5. 实测验证

### 5.1 构建与定向测试

在隔离 clone `/tmp/lane-qverify-6874`（`go1.27.5 linux/amd64`）执行：

```sh
CGO_ENABLED=0 go build ./cmd/bridge
# rc=0

go test -count=1 ./internal/lanequeue ./cmd/bridge ./internal/dash ./internal/laneinbox ./internal/keepersnap ./internal/dispatch ./internal/sessionclient
# rc=1
# ok: internal/lanequeue, internal/dash, internal/laneinbox, internal/keepersnap, internal/dispatch, internal/sessionclient
# 仅 cmd/bridge 的 TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable 失败：
#   sh: 0: cannot open .../entrypoint-relay.sh: Permission denied
#   healthcheck must reject inaccessible policies before probing ports: exit status 2
```

该失败是容器 root/文件权限环境 artifact（与本队列无关），不作为 lane queue 回归失败；其余相关包均通过。最终报告 smoke 二进制：`/tmp/laneq-qverify-runs/bridge`（在 clone 重建，`CGO_ENABLED=0`）。

### 5.2 非生产 CLI smoke（fake HTTP endpoint，完成→补位→限速→TTL→pause/resume）

- 隔离目录：`/tmp/laneq-qverify-smoke2-X47cCi`（最终一轮；`BRIDGE_DB` 未设置，legacy SQLite 权威）。
- fake server：`/tmp/laneq-qverify-runs/fake2.py`，监听 `127.0.0.1:46707`；`GET /v1/health` 返回 `ok, name=fake-exec, session=true, sessions=0, max_sessions=2, free_sessions=2, queued=0, active=0, max_jobs=2, host=fake-local-not-prod`；`POST /dispatch` 记录字段并返回 `external_id=fake-ext-<dispatch_id>`。未连接任何生产 codeg/端点。
- 每条命令通过 `env -i` 隔离 `HOME/BRIDGE_STATE_DIR/BRIDGE_*`，仅设置合成测试 token env（不打印值）；`commands.log` 与 `*.out/*.err/*.rc` 保留在该目录。公共队列参数：`-db /tmp/laneq-qverify-smoke2-X47cCi/q.db -ledger .../ledger.jsonl -max-depth 2`。

命令、退出码与输出（关键/完整 stdout 摘录）：

| 命令（省略共同前缀 `/tmp/laneq-qverify-runs/bridge laneq -db ... -ledger ... -max-depth 2`） | rc | 输出/结果 |
| --- | --- | --- |
| `serve -once -json ... -dispatch-token-env SMOKE_MISSING_TOKEN_ENV` | 2 | `bridge laneq serve: 拒绝启动（fail-closed）: lanequeue: dispatcher is not configured: dispatch token is empty (set env SMOKE_MISSING_TOKEN_ENV)` |
| `serve -once -json ... -dispatch-url ""` | 2 | `... dispatch URL is empty (set -dispatch-url or BRIDGE_LANE_DISPATCH_URL)` |
| `enqueue -dispatch-id smoke-A -agent pi -dir /work -prompt 'smoke A' -model smoke-model-A` | 0 | `ticket: lq-20261218-ef0cb9c116cad9f9; state: queued; position: 1; depth: 1/2` |
| `enqueue -dispatch-id smoke-B ...` | 0 | `ticket: lq-20261218-61d661266f83b4c3; depth: 2/2` |
| `enqueue -dispatch-id smoke-C ...` | 3 | `bridge laneq enqueue: queue full (429): tier=prod depth=2 max_depth=2 retry_after=5s` |
| 重复 `enqueue -dispatch-id smoke-A ...` | 0 | 原 ticket `lq-20261218-ef0cb9c116cad9f9（已存在，返回原票）` |
| `pause -pause-reason smoke-pause` | 0 | `pause: paused=true reason=smoke-pause` |
| `serve -once -json ...`（paused） | 0 | `{"ts_ms":1797612888986,...,"free_slots":0,"attempted":0,"paused":true}`（无 dispatched） |
| `resume -resume-reason smoke-resume` | 0 | `resume: paused=false reason=-` |
| `serve -once -json ...`（resume 后） | 0 | `free_slots=2, attempted=2, active_slots=2, slot_limit=13`，派发 A/B：models `smoke-model-A/B`，external `fake-ext-smoke-A/B` |
| `enqueue smoke-C` / `enqueue smoke-D` | 0 / 0 | 各 `depth 1/2`, `2/2` |
| `complete smoke-A -detail 'smoke complete A'` | 0 | `completed: lq-20261218-ef0cb9c116cad9f9 state=completed dispatch_id=smoke-A` |
| `serve -once -json ...`（complete A 后立即） | 0 | `free_slots=0, attempted=0, active_slots=1, refill_triggered=true`；`colab-inflight.json` 仍有 A/B 两笔未过期预留；C/D 未派发 |
| `complete smoke-B -detail 'smoke complete B'` | 0 | `completed: lq-20261218-61d661266f83b4c3 state=completed dispatch_id=smoke-B` |
| `serve -once -json ...`（30s 窗口内） | 0 | `free_slots=0, attempted=0, refill_rate_limited=true` |
| 等待到初始派发 64s 后，`serve -once -json ...` | 0 | `free_slots=2, attempted=2, active_slots=2, refill_triggered=true`，派发 C/D（`smoke-model-C/D`，`fake-ext-smoke-C/D`） |
| `list -json` | 0 | `path=.../q.db`; `stats: total=4, queued=0, dispatched=2, completed=2, depth=0, max_depth=2`; A/B completed, C/D dispatched |

- fake 端点 `dispatch-requests.jsonl` 确认四票均带 `model`、`backend=fake-exec`、`agent_type=pi`、`working_dir=/work`、`auth_bearer_present=true`、`idempotency_key=smoke-A/B/C/D`。
- `ledger.jsonl` 确认每票 `started` + `accepted`，但随后下一进程（C/D tick）因自动 stale-owner 清理对 A/B 写入：
  - `smoke-A ... kind=abandoned ... detail=stale-owner pid=94468 seq=1（持有进程已不在，自动过期）`
  - `smoke-B ... kind=abandoned ... detail=stale-owner pid=94468 seq=1（持有进程已不在，自动过期）`
  （详见新问题 2；即使队列票据已完成，ledger 仍无 receipt 且被下一进程标 abandoned。）
- pause 验证：paused 时无 HTTP dispatch；resume 后可派发；完整 done→refill 因 60s 在途预留 TTL 延迟而非 30s 限速窗口内立即补位。
- 未做的范围：真实 codeg 会话、真实 agent spawn、真实生产 dispatch/端点、真实 receipt/transcript 自动结算。

### 5.3 分项 PASS/FAIL/UNKNOWN 表

| 项 | 状态 | 证据 |
| --- | --- | --- |
| 1 分支血缘/实现范围/schema/状态机/护栏/fail-closed 启动 | **PASS**（运行接线有限定） | ancestry/merge-tree 无冲突；schema v2/依赖环/槽位限制/状态转换代码核到；`serve` 缺 URL/token rc=2；deploy 中无 owner wiring 记 UNKNOWN/集成缺口 |
| 2 实际 HTTP 派发路径/API 契约/幂等头/失败分类 | **PASS** | 代码逐条核到；fake endpoint smoke 验证 POST、Bearer、Idempotency-Key、model/agent/workdir、A/B/C/D 与 2xx 接受；真实生产接收端不在仓库 |
| 2b 真实 codeg session spawn/真实 `/tmp/dispatch-lock-<project>` | **UNKNOWN** | 容器无 codeg/`~/.codeg`/`scripts/codeg_sessions.py`；仓库无 `/tmp/dispatch-lock` 字符串 |
| 2c 模型选择端到端 per-lane/`--model` | **FAIL（部分）** | 队列 `model` 到 HTTP payload 已验证；`cmd/acp-remote` 无 `--model`，仍靠共享 `~/.claude/settings.json` 重写，不能保证并发 per-lane 隔离 |
| 3a Inbox wake/水位/失败降级/依赖 join/取消边界 | **PASS（静态+空 inbox）** | `internal/laneinbox` 代码核到 done/blocked 触发、首轮基线、原子水位、fail-open；空 inbox tick 无错误；真实 done/blocked 生产事件未连接 |
| 3b codeg 状态不可靠/转录双快照/僵尸/取消/静默长度处理 | **UNKNOWN** | 仓库只有 reconcile 独立观测/15m 新鲜度/`.jsonl.gz` 排除/无 codeg 状态消费者的静态证据；无真实 codeg 运行验证 |
| 3c 自动结算/回执到队列、inflight vs live-session | **FAIL** | `Complete` 不写 receipt、无自动回调；成功/完成不释放 inflight；60s TTL 阻塞 done→refill，且可能与 health 活跃扣减叠加（smoke 与代码证据） |
| 4 与 `origin/main` 距离/merge-tree/依赖接口 | **PASS（合并模拟）/ FAIL（语义接口待修）** | main=`9e5fba8`；两分支 tree 模拟 rc=0 无冲突；依赖接口（inflight 生命周期、ledger PID reaper、model、receipt、deploy）需改 |
| 5a 构建/定向测试 | **PASS（核心）/ FAIL（环境单测）** | build rc=0；lanequeue/dash/inbox/keepersnap/dispatch/sessionclient ok；仅容器 root 权限 artifact 测试失败，与队列无关 |
| 5b smoke 功能（满队/幂等/pause/resume/429/refill/TTL） | **PASS** | 见 §5.2 命令与 rc；`serve-after-complete-A` 暴露高优先级缺陷 |
| 6 总体裁决 | **B（可修复后集成）** | 核心可用且可无冲突合并，但存在局部高优先级生命周期/幂等/结算缺陷，需要接口修补而非推倒重写 |

## 6. 裁决与三个最硬理由

**裁决：B（repairable，不建议直接原样集成）。**

1. **核心队列能力真实存在且可运行**：纯 Go 构建成功、无可合并冲突，fake HTTP smoke 实测了 enqueue→满队 rc3、dispatch_id 去重、fail-closed rc2、pause/resume、2xx accepted、Bearer/Idempotency-Key/model payload、满槽预算与 30s refill 限速，说明不需要 C（redesign）。
2. **不能判 A（直接集）**：成功派发/`Complete` 没有释放 60s inflight 预留，`serve-after-complete-A` 实测 `free_slots=0, attempted=0`，完成后的补位被卡到 TTL 过期；且预留与真实 `/v1/health` 活跃会话可能重复扣减，影响单槽/短会话吞吐。
3. **共享 ledger 与生命周期存在集成级幂等风险**：laneq 用 bridge serve 进程 PID 写 `dispatch.Claim`，而 `internal/dispatch` 在下一进程 `Claim` 时自动把死 PID 的 started 行补成 `abandoned`。`serve -once`/服务重启后，已完成/已接受的 A/B 在 ledger 被标 abandoned（smoke 实测），破坏“已接受永不自动重发”的跨进程幂等叙述；同时 `Complete` 不写 receipt、无自动 settlement，下游 `acp-remote` 也没有 per-lane `--model`。这些问题都局部可修，故为 B 而非 C。

## 7. 新问题（按严重度）

1. **[高] Inflight 预留生命周期错误：成功/`Complete` 不释放，60s TTL 阻塞补位且可与 health 双重扣减**
   - 位置：`internal/lanequeue/dispatcher.go`（`RouterCapacity.ReserveInflight/ReleaseInflight`、`DefaultInflightTTL=60s`、`Tick` 成功路径）、`internal/lanequeue/store.go`（`Complete`）、`internal/sched/colab_pool.go`（预留 TTL）。
   - 证据：`Tick` 只在确定失败调用 `ReleaseInflight`；成功 `MarkDispatched` 后无释放；`Complete` 只更新队列票据；smoke 中 `complete A` 后立即 tick 得到 `free_slots=0 attempted=0 refill_triggered=true`，等待 >60s 才派发 C/D。
   - 影响：短于 60s 的 done→refill 不满足预期吞吐/验收；若真实 `/v1/health` 已扣减活跃会话，`free_sessions - InflightCounts` 还会二次扣减。最小方向：明确释放契约（执行端绑定成功回调/派发成功后的释放或由 `Complete`/receipt 释放），缩短 TTL 或改为可续期并避免与 health 双重计数；不可仅靠改常量掩盖。
2. **[高] `laneq serve` 把短命 bridge 进程 PID 写入共享 dispatch ledger，下一进程自动 stale-owner 将已接受/已完成票据标 abandoned**
   - 位置：`internal/lanequeue/dispatcher.go:780`（`ClaimRequest{PID: os.Getpid()}`）、`internal/dispatch/ledger.go`（`Claim` 内 `reapStaleLocked`、`startedLiveAt`、`terminal`）。
   - 实测：`serve -once` 退出后，下一 tick 为派发 C/D 调用 `Claim`，对旧 A/B 追加 `kind=abandoned` 行（`stale-owner pid=94468 seq=1（持有进程已不在，自动过期）`）；A/B 队列已是 completed，ledger 既无 receipt 也无持久 owner。
   - 影响：`serve -once`/重启后共享账本把所有历史 accepted claim 误判 abandoned，削弱跨进程幂等（accepted 永不重发）并使 `dispatch show`/运维误判；与队列“完成不写 receipt”叠加放大。最小方向：ledger claim 的所有权不能绑定在队列进程的短命 PID（或对 accepted 行不自动 reap，由明确的外部 binding/receipt 终结），并在 `Complete`/成功结算时写 receipt/终结记录；需与 HIB-WAKE-FIX 语义一起评审。
3. **[中] 自动结算/receipt 未接入，队列完成仅靠人工/外部 `complete`**
   - 位置：`cmd/bridge/laneq.go` `laneqComplete` → `Store.Complete`；`internal/dispatch` 已有 receipt 接口但无 laneq 写入/读取映射；`dispatched` 45m 超时只转 unknown。
   - 影响：无法从真实 transcript/session 自动收敛，`Complete` 后 ledger 仍是未终结 accepted，运维/幂等状态不一致。建议增加 receipt→queue 的结算接口和 transcript 判据测试，同时在未接入前明确显式 `complete` 为操作前提。
4. **[中] Deploy/owner 与外部锁、session 脚本未在仓库接线（集成缺口/UNKNOWN）**
   - `deploy/` 无 `laneq serve` systemd/cron/启动 wiring；仓库无 `scripts/codeg_sessions.py`、无 `/tmp/dispatch-lock-<project>`。若生产存在外部启动/锁脚本，需补文档/集成测试；否则需要提供常驻 owner 部署清单和单实例锁路径约定。
5. **[中] per-lane 模型未端到端：`cmd/acp-remote` 无 `--model`，共享 `settings.json` 重写存在并发串模风险**
   - 队列 HTTP payload 透传 model，但下游设置文件是进程全局 `~/.claude/settings.json`（或 `ACP_REMOTE_SETTINGS`），多 lane 并发改写/继承不可安全隔离。建议给 acp-remote/执行包装器增加显式 `--model` 或 per-dispatch env/temp settings，队列优先透传并加并发测试；若由控制面网关消费 payload，则需在接收端实现并验证。
6. **[低] fail-closed 检查发生在打开 SQLite/创建文件之后**
   - 位置：`laneqServe` 先 `lanequeue.Open`（建库/可能写 WAL）再 `HTTPDispatcher.Check()`；缺 URL/token 时虽 rc=2 拒绝，但已创建 `q-*.db`/WAL/锁文件。建议将 dispatcher 配置预检放在创建/写库前（或文档明确）。
7. **[环境] 定向测试 `TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable` 在 root 容器失败**
   - 现象：`sh: 0: cannot open .../entrypoint-relay.sh: Permission denied`，导致 `cmd/bridge` rc=1；与 lane queue 代码无关，隔离环境/权限 artifact。非 lane queue 引入的新问题，报告保留以免掩盖测试 rc=1。
8. **未发现**其他由报告性检查引入的生产改动或部署变更；未推送 main/beta，未在真实生产派发。

## 8. 下一步（建议顺序）

1. **修 inflight 生命周期**（阻塞项）：定义成功绑定/`Complete` 的释放接口，避免 60s TTL 卡补位与 health 双重扣减；补单槽、并发、短/长会话、done→refill 测试。
2. **修 ledger owner/幂等语义**（阻塞项）：解除 `Claim` PID 与短命 `laneq serve` 进程寿命的绑定；确保 accepted-未 receipt 不被下一进程自动 abandoned；补 `serve -once`/重启/并发 claim/重复 dispatch 测试；`Complete`/成功结算写入明确的 receipt/终结事件。
3. **打通自动结算**：把 fake/真实 transcript 检测（15m 新鲜度、`.jsonl.gz` 排除、cancelled/空壳、长度/僵尸）产生的完成信号映射到 queue completion/refill，且区分 unknown/failed，不伪造 receipt。
4. **补 per-lane model**：给 `cmd/acp-remote`/执行端增加显式 `--model` 或 per-dispatch 环境/隔离 settings；停止共享 `settings.json` 重写，并做多 lane 并发模型隔离测试。
5. **补 deploy owner 与 lock 文档/脚本**：在 `deploy/` 明确 `bridge laneq serve` 常驻启动、健康/重启、单实例锁与 `/tmp/dispatch-lock-<project>`（如仍由外部使用）契约；在具备真实 codeg/hostname 门禁的非生产环境做 spawn/session smoke。
6. **集成顺序**：以 `origin/main=9e5fba8` 为基线，纳入 `fix/lane-queue-db-missing-20261218` 与 `feat/lane-queue-live-20261217` 的测试/文档（解决上述接口后再评估合入），重跑全量测试与本节 smoke；本报告只推报告分支，不合入 main/beta。

LANE-QUEUE-VERIFY-DONE
