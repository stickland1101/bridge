# Keeper 效率件集成映射表（2026-12-16）

- lane_id：`lane-keepermap0618`
- 分支：`fix/keeper-integration-mapping-20261216`
- 基线：`beta` @ `3fe85af0ef54ab317d41d9cf83b2ee5a9712f172`（收尾 `ls-remote` 核实；开工初为 `8963576`，撰写期间仅前移 `long-tmpdir` 报告，未改变 5–10 的落点判断）
- 性质：只读映射与下一 lane 拆分，不写新功能代码，不合并 `beta`/`main`，不部署
- 内部现状输入：`fix/bridge-keeper-integration-internal-20261216` @ `73c8e5242204cc35964dc24a637db6727d0a0021` 的 `docs/keeper-integration-internal-20261216.md`（该报告不在 `beta` 中，本分支从远端该分支读取）
- 开源横向结论：以任务书给定为准（报告在 keeper 侧 `hidden_files`，本租约不可见）——自研轻量，落地顺序 **5→8→7→6→9→10**
- 结论标记：`KEEPER-INTEGRATION-MAPPING-0618-DONE`

## 执行摘要

- **已合入的基座**：5379 laneq MVP 已在 `beta@5743d03`；归档/保留基座（`transcript-retention`、logrotate、tasklog/dispatch 轮转）已在 `beta@3fe85af`。
- **已 DONE 但待合/待集成**：5374 batch-tick `@ced2d68`（待合 `beta`）、9 的治理实现 `@04be934`（未合、需 rebase）、内部调研 `@73c8e52`（报告不在 `beta`）。这三项都不能按“未实现”重复派发。
- **下一 lane 顺序**：5 快照 → 8 事件唤醒 → 7 分支头缓存 → 合 5374 后做 6 回执/统计 → 9a rebase 合入 + 9b 快照接线 → 10a `prompt_ref` 瘦身 + 10b 日志索引。
- **最大协调风险**：`cmd/bridge/snapshot.go` 是 5/7/8/9b/10b 的共同落点；`internal/lanequeue/*` 是 5374 与 6a/10a 的共同落点。必须串行或先拆包，禁止并行改同一文件。

## 0. Gate0 与证据基线

- **落点正面核实（非仅靠 12 位 hex 主机名）**：
  - 执行 shell 的 `/work` 存在且可写；`df -h /work` 为 overlay `108G`、可用 `106G`（≥20G，磁盘预检通过）。
  - 容器特征：`/.dockerenv` 存在，`/work/.executor/{state.json,evidence.json,executor.snapshot.json}` 存在；`/home/collin/bridge -> /work/bridge` 是执行端映射，不是控制面主机文件系统。
  - codeg MCP `workspace_info` 返回 `control_host=hcss-ecs-47d5`、`remote_root=/work/bridge`、`remote_cwd=/work/bridge`，与执行端 `/work/bridge` 对应；本会话 shell 不在控制面主机 `hcss-ecs-47d5` 上。
  - `hostname=45b9f86ddc6c` 仅作辅助信息，不作为沙箱落点的唯一证明。
- **隔离目录**：`/work/keepermap0618-PwztY7`（仓库 `/work/keepermap0618-PwztY7/repo`）。
- **会话临时/证据目录**：`/tmp/lane-keepermap0618/`。
- **凭据与远端**：经 capability broker 的 `cred-git-helper` 访问镜像远端 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；未匿名克隆私仓，未打印 token，未使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对。
- **基线核对（本报告撰写前）**：
  - `beta` = `3fe85af0ef54ab317d41d9cf83b2ee5a9712f172`（开工初 `8963576`；撰写期间前移 3 个提交，仅新增 `reports/bridge-long-tmpdir-20261216.md`；5374/04be934/73c8e52 仍未合入）
  - `fix/bridge-keeper-integration-internal-20261216` = `73c8e5242204cc35964dc24a637db6727d0a0021`
  - `fix/bridge-lane-queue-mvp-20261216` = `2e8a0afeb2181d974b66945756ebe3d320d19f86`（已由 `5743d03` 合入 `beta`）
  - `fix/laneq-batch-tick-20261216` = `ced2d68fa53491a9a37a887c9f7103f45c7182ed`（待合 `beta`）
  - `fix/disk-memory-governance-20261216` = `04be93433b2736703f77b2c0b22f14a1aff48c1a`（未合 `beta`）
  - 目标分支 `fix/keeper-integration-mapping-20261216` 撰写前远端不存在。

## 1. 编号对照与优先序

任务书编号（5/6/7/8/9/10）与内部报告 §3 顺序编号（1–7）不同，本表统一以任务书编号为准：

| 任务书编号 | 效率件 | 内部报告对应位置 | 开源结论优先序 |
|---|---|---|---|
| 5 | 快照合并（复合只读快照） | §3 顺序 1 / §4.1 | 第 1（先做） |
| 6 | 批量派发（laneq 修正与闭环） | §3 顺序 4 / §4.4 | 第 4 |
| 7 | 分支头缓存 | §3 顺序 3 / §4.3 | 第 3 |
| 8 | 事件唤醒 | §3 顺序 2 / §4.2 | 第 2 |
| 9 | 磁盘/内存治理 | §3 顺序 5 / §4.5 | 第 5 |
| 10 | 瘦身归档 + 日志聚合 | §3 顺序 6–7 / §4.6–§4.7 | 第 6（最后） |

依赖关系：**5 先落核心快照；8 在 5 上增加 `--watch`；7 为 5 的 `branch_heads` 提供缓存数据面；6 先合 5374 再做回执/统计/端点缺口；9 先合已有治理分支再接入 5 的 `governance`；10 先等 5374 合入再做 `prompt_ref` 瘦身，并在 5 之后做日志索引聚合。**

## 2. 六件总映射表

| 件 | 现状 / 已落地部分（注 lane/head） | 剩余缺口 | 落点文件 | 优先序 | 下一 lane 拆分建议（分支 / marker / 验收） | 冲突面 / 避免重复派 |
|---|---|---|---|---|---|---|
| **5 快照合并** | `beta@3fe85af` 已有 `internal/dash` 的 `Snapshot/Refresh/Rev` 与 `/api/state?rev`（`internal/dash/dash.go`、`internal/dash/event_push.go`）；`bridge status` 只有人类表格（`cmd/bridge/exec.go:cmdStatus`）；`bridge tasks/queue/laneq/dispatch/sched` 与 `deploy/lane_inbox.py` 各自独立；`internal/dash/snapshot.go` 是 UI 首帧缓存，不是 keeper 快照。内部报告 `5369 DONE @73c8e52` 只完成设计，未实现 `bridge snapshot`。 | 没有非 daemon 的稳定 JSON 聚合入口；缺统一 `v/ts/rev/backends/sched/queue/tasks/dispatch/inbox/governance/branch_heads/errors` schema；缺损坏文件降级、无 secret/正文、0600、输出上限；`bridge status` 无 JSON。 | 新增 `cmd/bridge/snapshot.go`（组装只读视图）与测试；`cmd/bridge/main.go` 注册 `snapshot`；复用 `internal/tasklog`、`internal/dispatch`、`internal/taskqueue`、`internal/lanequeue.ReadView`、`internal/sessionlog`、`deploy/lane_inbox.py` 语义；不把 dash HTTP Collector 拉进 CLI。 | **1** | **`fix/bridge-keeper-snapshot-20261216`** / `KEEPER-SNAPSHOT-0618-DONE`。验收：一次 `bridge snapshot -json` 返回上述字段；未知/损坏源只进 `errors` 不整体失败；无 token/secret/完整 prompt；文件/输出遵循 0600 与体积上限；`rev` 仅在规范化内容变化时改变；本 lane 只做单次只读快照，不做 `--watch`、不做网络、不做独立缓存；`branch_heads`/`governance` 字段先按本地状态或 `unknown/stale` 占位。 | 未来 8/7/9b/10b 都会改 `cmd/bridge/snapshot.go`，必须串行或先拆只读 collector 包；不改 dash 写路径、不改 credbroker 安全判定；与 5374/5379 无文件重叠。 |
| **6 批量派发** | **5379** `fix/bridge-lane-queue-mvp-20261216@2e8a0af` 已由 `5743d03` 合入 `beta`：`internal/lanequeue/{store,dispatcher,lanequeue_test}.go`、`cmd/bridge/laneq.go`、`cmd/bridge/dash.go`/`internal/dash.LaneQueue` 只读视图、`docs/lane-queue-mvp-20261216.md`（MVP：SQLite 票据、状态机、深度 26/硬顶 512、幂等 `dispatch_id`、HTTP seam、`complete` 仅有 Store 方法）。**5374** `fix/laneq-batch-tick-20261216@ced2d68`（代码 `8f654f7`，marker `LANEQ-BATCH-TICK-0548-DONE`）**已结算待合 `beta`**：空槽递减/按空位限批/后端轮转、`ClaimTicket` 精确 claim、60s inflight 预留与失败释放、`dispatched` 45m 转 `unknown`、`laneq complete` CLI、`serve` 单实例锁。 | 5374 尚未合入 `beta@3fe85af`；自动完成回执/`receipts.jsonl`/`tasks.jsonl` 到队列 `completed` 的映射未接线；`Stats.Depth` 仍只统计 `queued`；`dispatch.Claim` 账本写入失败仍 fail-open；inflight 固定 60s 无续期/成功 `MarkDispatched` 后不立即释放；仓库内无 HTTP 派发端点接收方（`serve` fail-closed，阶段一只能 grant/list/complete）；SQLite 与 `golang.org/x/sys` 升级依赖面未拆分评审。 | `internal/lanequeue/{store,dispatcher,lanequeue_test}.go`；`cmd/bridge/laneq.go`；`docs/lane-queue-mvp-20261216.md`；`internal/dispatch/ledger.go`（只读对接）；`cmd/bridge/dash.go`、`internal/dash/dash.go`（只读）；`reports/laneq-batch-tick-20261216.md`。 | **4** | **不要新开 batch-tick/超卖修复 lane**：先合 `5374 @ced2d68` 到 `beta`。合入后再派 **`fix/laneq-receipt-accounting-20261216`** / `LANEQ-RECEIPT-ACCOUNTING-0618-DONE`：自动回执/`tasks.jsonl`→`Complete` 映射或明确外部调用契约、深度/在途统计、账本 claim fail-closed（或显式兼容开关）、inflight 续期/释放；验收含 accepted 不重发、unknown 不自动重试、`complete` 后不被 stale recovery 覆盖、统计含在途、失败/未知账本可核对。阶段二端点另开 **`fix/laneq-http-receiver-20261216`** / `LANEQ-HTTP-RECEIVER-0618-DONE`，须先有端点契约/归属，验收鉴权、`Idempotency-Key`、重放与超时 unknown 语义。 | **5374 直接修改同一组 6 个文件**：`internal/lanequeue/{dispatcher,store,lanequeue_test}.go`、`cmd/bridge/laneq.go`、`docs/lane-queue-mvp-20261216.md`、`reports/laneq-batch-tick-20261216.md`。任何新 laneq lane 必须等 5374 合入后以新 `beta` 为基线；**10a 也改这些文件，必须排在 5374 之后**。5379 已闭环，不重复派。 |
| **7 分支头缓存** | `beta@3fe85af` 已有实时 `ls-remote` 读取：`internal/credbroker/bundle.go:remoteHead`、`internal/credbroker/gitrelay.go:remoteTip/remoteHeads`；`checkAncestry` 用实时 `ls-remote` + 本地对象做零 fetch fast-forward 证明。无 TTL 缓存、无 `bridge git head` CLI、`snapshot.branch_heads` 未实现。 | 缺有界 TTL（30–60s、上限 500）缓存文件 `~/.local/state/bridge/branch-heads.json`（0600、原子替换、flock）；缺 `bridge git head <ref> [--refresh]` 显式刷新；缺 `ref/oid/observed_at/age_s/source/stale` 字段；缺缓存过期/缺失不伪造 OID 的规则。 | 新增缓存读写 helper（建议 `internal/branchheads/cache.go`）与 `cmd/bridge/githead.go`（或并入 snapshot 子命令）；`cmd/bridge/snapshot.go` 只读展示；测试覆盖 TTL/淘汰/并发/无凭据；**不改** `internal/credbroker/gitrelay.go`/`bundle.go` 的实时安全路径。 | **3** | **`fix/bridge-keeper-branch-head-cache-20261216`** / `KEEPER-BRANCH-HEADS-0618-DONE`，依赖 5 合入。验收：TTL 30–60s 可配、上限 500 淘汰、原子写 0600、无 token/凭据；过期/缺失标 `stale` 不伪造 OID；`--refresh` 显式走实时 `ls-remote`；`checkAncestry`、push 授权、`done` 最终结算仍实时验证；并发写不损坏。 | 与 5/8/9b/10b 共享 `cmd/bridge/snapshot.go`，必须等 5 后串行；**绝不能**把缓存接入 `credbroker.checkAncestry`/`remoteHead`/push/`done` 安全路径；与 5374/04be934 无文件重叠。 |
| **8 事件唤醒** | `beta@3fe85af` 已有 `internal/dash/event_push.go` 的 `stateSignatureVersion=1`、`stateSignature`、`noteStateSignature` 与 `/api/state?rev=` 全量/增量语义；已有 `tasklog`/`dispatch` 账本事件、`sessionlog`、`execstate` 死亡信号、`lane-inbox` 目录与 `deploy/lane_inbox.py` 三重降级；`internal/sched/plateau.go` 的 `AdmissionKindWake`/`DefaultWakeRateS=45`/`DefaultWakeBurst=2` 是资源准入 token bucket，不是通知队列。无 CLI 等待/唤醒接口。 | 没有跨主机“keeper 等待变化”的轻量接口；现有 keeper 仍是 900s cron 轮询；缺 `bridge snapshot --watch --since REV --timeout 25s`（2–5s 读本地状态/文件签名，变化才输出一行 JSON/JSONL，无变化超时返回空/心跳）；缺事件丢失后下一次 level 对账兜底约定。 | `cmd/bridge/snapshot.go`（在 5 上扩展 `--watch/--since/--timeout`）；复用 `internal/dash/event_push.go` 的 `rev` 语义与 `deploy/lane_inbox.py` 读者规则；测试 `cmd/bridge/snapshot_watch_test.go`；不改 dash HTTP 为必需。 | **2** | **`fix/bridge-keeper-snapshot-watch-20261216`** / `KEEPER-SNAPSHOT-WATCH-0618-DONE`，依赖 5 合入。验收：无变化时 `--timeout` 到期输出空/心跳不刷屏；有变化才输出事件且 `rev` 单调；2–5s 本地轮询不要求 dash 在线；唤醒丢失后下一次 level 对账可补齐；`done` 不因唤醒直接采信，仍走 branch/commit/收据/`tasks.jsonl` 校验；不改变 `AdmissionKindWake` 语义。 | 与 5/7/9b/10b 共享 `cmd/bridge/snapshot.go`，严格排在 5 之后；不消耗/改变 `sched/plateau.go` wake token bucket；不把 `lane_inbox` 当鉴权/事实源；与 5374/04be934 无文件重叠。 |
| **9 磁盘/内存治理** | `beta@3fe85af` 已有 `deploy/transcript-retention.py`、`docs/transcript-retention.md`、`deploy/logrotate-bridge`、`deploy/systemd/bridge-transcript-retention.*`、`deploy/cron/bridge-transcript-retention.cron`；已有 `sched/reap.go` 超时、`sched/plateau.go`、`server/capacity.go` 动态容量。**未合分支** `fix/disk-memory-governance-20261216@04be934`（marker `DISK-MEMORY-GOVERNANCE-0148-DONE`）已实现 `deploy/disk-memory-governance.py`、`deploy/provider-status-retention.py`、对应 Python 单测、cron/systemd 示例、`docs/disk-memory-governance.md`、报告与 `Makefile` 改动；其基线 `0f7dccf` 是 `beta` 祖先，当前落后 `beta@3fe85af` 25 个提交，未发现与 `beta` 改动文件重名，但未 rebase/合入，且其报告注明未跑 Go 兼容测试。 | `04be934` 尚未进入 `beta`；治理阈值/级别未进入 `snapshot.governance`；keeper 无法从统一快照读取 `disk/mem/reap` 状态；需避免治理脚本与独立 transcript-retention timer 重复跑保留工具；内存压力只告警不清理；`--apply-delete` 必须保持人工单独开关。 | `deploy/disk-memory-governance.py`；`deploy/provider-status-retention.py`；`deploy/test_disk_memory_governance.py`；`deploy/test_provider_status_retention.py`；`deploy/cron/bridge-disk-memory-governance.cron`；`deploy/systemd/bridge-disk-memory-governance.{service,timer}`；`docs/disk-memory-governance.md`；`Makefile`；`cmd/bridge/snapshot.go`（只读 `governance`）。 | **5** | 先派集成 lane **`fix/disk-memory-governance-rebase-20261216`** / `DISK-MEMORY-GOVERNANCE-MERGE-0618-DONE`：把已有 `04be934` rebase/cherry-pick 到新 `beta`，跑 `python3 deploy/test_{disk_memory_governance,provider_status_retention,transcript_retention}.py` 与 Go 兼容测试（`./internal/dispatch ./cmd/acp-remote ./cmd/bridge`），不重写功能。再派 **`fix/bridge-keeper-snapshot-governance-20261216`** / `KEEPER-SNAPSHOT-GOVERNANCE-0618-DONE`（依赖 5+9a）：`snapshot.governance` 输出 `ok/warn/critical/unknown`、磁盘/内存/reap 计数与路径；验收默认 dry-run、不传 `--apply-delete`、不重复执行保留工具、快照无 secret。 | **禁止重新派发治理实现 lane**（`04be934` 已 DONE，只做 rebase/合入与接线）；9b 与 5/7/8/10b 共享 `cmd/bridge/snapshot.go`，须排在 5 后；`Makefile` 在 rebase 时复核；与 5374/5379 无文件重叠。 |
| **10 瘦身归档 + 日志聚合** | `beta@3fe85af` 已有归档/保留基座：`deploy/transcript-retention.py` + `docs/transcript-retention.md`（`.jsonl.gz`=已结算归档、7d 压缩/30d 删除候选且 `--apply-delete` 独立）、`deploy/logrotate-bridge`（日志 weekly/20M/rotate 8）、`internal/tasklog` 8MiB 单代轮转、`internal/dispatch` ledger/receipt 8MiB、`deploy/lane_inbox.py` 摘要硬上限 4000 字符（建议 ≤400）、`docs/lane-notify-inbox.md`；`laneq` 已有 `prompt_ref` 字段与 1MiB 内联上限，但内联 `prompt` 仍会入库并随 HTTP payload 发送；仓库/控制面无 keeper PLAN 实现（keeper 在 Muse 侧）。无统一日志索引/聚合视图。 | PLAN/任务书瘦身无法在本仓单方面闭环：需 keeper 侧改模板并默认使用 `prompt_ref`；`laneq` 内联上限与示例仍偏大；`snapshot` 无日志源索引（`tasks/dispatches/receipts/sessions/audit/exec-queue/lane-queue/inbox/control-health` 的 `path/ok/size/mtime/error` 与脱敏摘要）；直接塞原始日志会放大体积和泄密面。 | `internal/lanequeue/store.go`（`prompt_ref`/内联上限）；`cmd/bridge/laneq.go`；`docs/lane-queue-mvp-20261216.md`；`cmd/bridge/snapshot.go`（日志索引字段）；`internal/tasklog/tasklog.go`；`internal/dispatch/ledger.go`；`internal/sessionlog/sessionlog.go`；`internal/credbroker/audit.go`（`Sanitize` 规则复用）；`deploy/lane_inbox.py`；`docs/lane-notify-inbox.md`；keeper 侧任务书模板（本仓外）。 | **6** | 拆两条 lane：**10a `fix/laneq-prompt-ref-slim-20261216`** / `LANEQ-PROMPT-REF-SLIM-0618-DONE`（必须在 5374 合入后）：默认/示例走 `prompt_ref`，下调内联默认上限或对超限内联告警，旧内联票据仍可读；快照/账本/inbox 不返回 PLAN 正文，只留路径/hash/mtime/size/摘要；验收新票据默认引用任务书、旧内联兼容、无大段正文。**10b `fix/bridge-keeper-log-index-20261216`** / `KEEPER-LOG-INDEX-0618-DONE`（依赖 5）：`snapshot` 聚合各日志源计数/最后时间/`path/ok/size/mtime/error` 与脱敏后最后 N 条摘要，不新建日志中心；验收损坏源只标错、任何源不出现 token/secret/正文、明细仍走现有 CLI。 | 10a 与 **5374 修改同一组 `lanequeue` 文件**，必须等 5374 合入后派；10b 与 5/7/8/9b 共享 `cmd/bridge/snapshot.go`，必须排在 5 后；归档基座已在 `beta`，不重复建归档子系统（治理触发见 9）；与 5379/04be934 无直接文件冲突。 |

## 3. 在飞 / 待合分支与冲突面（避免重复派）

| 分支 @ head | lane / marker / 状态 | 涉及文件 | 与本次映射/后续 lane 的关系与冲突面 |
|---|---|---|---|
| `fix/bridge-lane-queue-mvp-20261216` @ `2e8a0af`（合并提交 `5743d03`） | 5379，`BRIDGE-LANE-QUEUE-MVP-DONE`，**已合入 `beta`** | `internal/lanequeue/{store,dispatcher,lanequeue_test}.go`、`cmd/bridge/laneq.go`、dash 只读视图、`docs/lane-queue-mvp-20261216.md` | 已闭环，**不要重复派发 MVP**；是 5374 的基线。 |
| `fix/laneq-batch-tick-20261216` @ `ced2d68`（代码 `8f654f7`，基线 `5743d03`） | 5374，`LANEQ-BATCH-TICK-0548-DONE`，**已结算待合 `beta`**（`beta` 当前 `3fe85af`） | `internal/lanequeue/{dispatcher,store,lanequeue_test}.go`、`cmd/bridge/laneq.go`、`docs/lane-queue-mvp-20261216.md`、`reports/laneq-batch-tick-20261216.md` | 已覆盖空槽扣减/轮转/精确 claim/dispatched TTL/`complete` CLI/单实例锁。**不要再开 batch-tick 修复 lane**；合入前不要开任何修改 laneq 的 lane（6a/10a）。截至本报告，`beta` 自 `5743d03` 的 18 个改动文件与 5374 的 6 个文件无重名，但合并前仍须按最新 `beta` 复核。 |
| `fix/disk-memory-governance-20261216` @ `04be934`（基线 `0f7dccf`） | 9 的既有实现，`DISK-MEMORY-GOVERNANCE-0148-DONE`，**未合 `beta`**（落后 25 个提交） | `deploy/disk-memory-governance.py`、`deploy/provider-status-retention.py`、对应 Python 测试、`deploy/cron/*`、`deploy/systemd/*`、`docs/disk-memory-governance.md`、`reports/disk-memory-governance-20261216.md`、`Makefile` | **不要重复派治理实现 lane**；先派 9a rebase/合入，再派 9b 快照接线。当前与 `beta` 自 `0f7dccf` 的改动文件无重名，rebase 时仍需复核 `Makefile` 与 Go 兼容测试。 |
| `fix/bridge-keeper-integration-internal-20261216` @ `73c8e52` | 5369，`BRIDGE-KEEPER-INTEGRATION-INTERNAL-0428-DONE`，**未合 `beta`** | `docs/keeper-integration-internal-20261216.md` | 内部调研报告只在分支上，不在 `beta`；本映射引用其结论，不重复派调研 lane。 |

补充：`fix/share-bundle-backend-20261216` 等分支不涉及 5–10 的落点文件，不作为本轮冲突面；如后续有新的 `beta` 合入修改 `cmd/bridge/snapshot.go`、`internal/lanequeue/*`、`deploy/disk-memory-governance*`，开工前必须重新 `ls-remote` 与文件级比对。

## 4. 建议派发顺序（下一 lane 汇总）

| 顺序 | 对应件 | 建议分支 | 建议 marker | 依赖 / 前置 | 主要冲突面 |
|---|---|---|---|---|---|
| 0 | 6（待合） | 不新开分支：集成合入 `fix/laneq-batch-tick-20261216@ced2d68` | 沿用 `LANEQ-BATCH-TICK-0548-DONE` | 无（尽快合入 `beta`） | 只合 5374，不改写其实现；合入后 `beta` 头变化需通知后续 lane |
| 1 | 5 | `fix/bridge-keeper-snapshot-20261216` | `KEEPER-SNAPSHOT-0618-DONE` | 无（建议先做） | `cmd/bridge/snapshot.go` 为后续共享文件；不改 dash/credbroker 安全路径 |
| 2 | 8 | `fix/bridge-keeper-snapshot-watch-20261216` | `KEEPER-SNAPSHOT-WATCH-0618-DONE` | 5 合入 | 共享 `cmd/bridge/snapshot.go`；不改 plateau wake 语义 |
| 3 | 7 | `fix/bridge-keeper-branch-head-cache-20261216` | `KEEPER-BRANCH-HEADS-0618-DONE` | 5 合入 | 共享 `snapshot.go`；不改 `credbroker` 实时判定 |
| 4 | 6 | `fix/laneq-receipt-accounting-20261216`（阶段二端点另开 `fix/laneq-http-receiver-20261216`） | `LANEQ-RECEIPT-ACCOUNTING-0618-DONE`（端点：`LANEQ-HTTP-RECEIVER-0618-DONE`） | 5374 已合入 `beta`；端点 lane 另需端点契约/归属 | 与 5374 同文件，必须排其后；与 10a 互斥同文件 |
| 5a | 9 | `fix/disk-memory-governance-rebase-20261216` | `DISK-MEMORY-GOVERNANCE-MERGE-0618-DONE` | 无（可尽早，与 5 可并行） | 只 rebase/合入 `04be934`，不重写功能；复核 `Makefile` |
| 5b | 9 | `fix/bridge-keeper-snapshot-governance-20261216` | `KEEPER-SNAPSHOT-GOVERNANCE-0618-DONE` | 5 + 9a | 共享 `snapshot.go`；不重复跑保留工具 |
| 6a | 10 | `fix/laneq-prompt-ref-slim-20261216` | `LANEQ-PROMPT-REF-SLIM-0618-DONE` | 5374 已合入 `beta` | 与 5374/10a 的 laneq 文件冲突面；keeper 侧模板为仓外依赖 |
| 6b | 10 | `fix/bridge-keeper-log-index-20261216` | `KEEPER-LOG-INDEX-0618-DONE` | 5 合入 | 共享 `snapshot.go`；必须复用脱敏规则，不新建日志中心 |

## 5. 验收与闭环依据

- 本映射表覆盖 5/6/7/8/9/10 六件，每件均给出「现状/已落地（含 lane/head）」「剩余缺口」「落点文件」「优先序」「下一 lane 分支/marker/验收」与冲突面。
- 已闭环/已落地部分的依据：
  - 5379 MVP：`fix/bridge-lane-queue-mvp-20261216@2e8a0af` 已由 `beta@5743d03` 合入。
  - 5374 批量 tick：`fix/laneq-batch-tick-20261216@ced2d68`，代码 `8f654f7`，报告 marker `LANEQ-BATCH-TICK-0548-DONE`，待合 `beta`（本映射不把它误记为已合入）。
  - 9 的既有实现：`fix/disk-memory-governance-20261216@04be934`，marker `DISK-MEMORY-GOVERNANCE-0148-DONE`，未合 `beta`，下一 lane 为 rebase/合入而非重写。
  - 归档基座：`deploy/transcript-retention.py` 与 `docs/transcript-retention.md` 已在 `beta@3fe85af`；10 不再新建归档子系统。
  - 内部调研：`fix/bridge-keeper-integration-internal-20261216@73c8e52` 的 `docs/keeper-integration-internal-20261216.md` 已读；开源结论按任务书 5→8→7→6→9→10。
- 本分支只新增本映射文档，不写功能代码、不改测试/运行时代码、不合 `beta`/`main`、不部署；推送后以 `ls-remote` 核实 `fix/keeper-integration-mapping-20261216` 头（见 `/tmp/lane-keepermap0618/ls-remote-after.txt` 与结算记录）。

## 6. 新问题

1. **内部调研报告不在 `beta`**：`docs/keeper-integration-internal-20261216.md` 仅存在于 `fix/bridge-keeper-integration-internal-20261216@73c8e52`，`beta@3fe85af` 无此文件。影响：keeper/后续 lane 只看 `beta` 会找不到内部现状依据，可能重复调研。建议：由集成方决定把内部报告与本映射一起合入 `beta`，或至少在任务书/交接中保留分支与 head 指针。
2. **多个已 DONE 分支仍未合入 `beta`，存在“已完成但不可用”的认知偏差**：5374 `@ced2d68`、9 的 `04be934`、5369 `@73c8e52` 均已有 marker 但不在 `beta@3fe85af`。影响：若后续 lane 直接按 `beta` 判断“未实现”，会重复派发 5374/04be934 的工作。建议：把合入 5374 与 04be934 rebase/合入作为独立集成 lane，并在任务书中明确“以收尾 `ls-remote` 的 `beta` 头 + 合入状态为准”；本映射撰写期间 `beta` 已从 `8963576` 前移到 `3fe85af`（仅新增 long-tmpdir 报告），再次说明不能按开工头判断合入状态。
3. **`cmd/bridge/snapshot.go` 是 5/7/8/9b/10b 的共同冲突热点**：五条后续 lane 都需要扩展同一个 CLI/schema 文件。影响：并行派发会产生频繁合并冲突和 schema 不一致。建议：5 的下一 lane 先考虑把只读采集器拆到独立包/文件（如 `internal/snapshot` 或按源分文件），并在派发 8/7/9b/10b 时要求基于同一 `snapshot` schema 版本串行提交。
4. **任务书编号与内部报告顺序编号不一致**：任务书 5/6/7/8/9/10 对应内部报告 §3 顺序 1/4/3/2/5/6-7，且内部报告同时使用“P1/P2/P3”阶段名。影响：后续任务书若混用两套编号，可能把“6 批量派发”和内部顺序 6“PLAN 瘦身”混淆。建议：后续任务书统一引用“任务书编号 + 内部 §4.x”双标识（本表已给出对照）。
5. **本迁移沙箱的 `check_user_feedback` 不可用**：调用返回 `broker round-trip failed: No such file or directory (os error 2)`；同环境 `lane_notify` 正常（start/milestone 已落盘）。影响：lane 运行中无法读取委派者中途反馈；本次未阻塞文档产出。建议：会话迁移后刷新 codeg MCP parent-connection/socket，或让该工具在 broker 缺失时返回明确的“迁移后不可用”并自动重建连接。
6. **10 的 PLAN 瘦身存在仓外依赖**：bridge 仓与控制面未发现 keeper/PLAN 实现（`docs/lane-notify-inbox.md` §8 明确 keeper 是 Muse 侧 cron）。影响：即使 bridge 侧完成 `prompt_ref`/摘要约束，keeper 若继续把长 PLAN 内联进任务书/prompt，瘦身目标仍无法闭环。建议：10a 的验收只承诺 bridge 侧 schema/默认值/兼容性，同时由 keeper 侧另派任务书模板瘦身 lane（不在本仓）。

---

KEEPER-INTEGRATION-MAPPING-0618-DONE
