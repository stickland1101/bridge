# Bridge 集成 Keeper 效率件可行性调查（2026-12-16）

- 分支：`fix/bridge-keeper-integration-internal-20261216`
- 基线：`beta` @ `5743d0325a6fce5bff6d6edd5fddf7b0538687bb`（调查期间由 `0037a68` 前进，合入了 laneq MVP）
- 性质：只调查与给出落地方案，不改运行时代码、不合 `beta`、不部署
- 隔离：执行端 worktree `/work/lane0428-07-3f5c3028/repo`；临时目录 `/tmp/lane0428-07`
- 结论标记：`BRIDGE-KEEPER-INTEGRATION-INTERNAL-0428-DONE`

## 0. 结论速览

1. **轻量自研、不引入新平台**：不新增常驻 daemon、不引入消息队列/数据库服务。keeper 需要的六件效率能力，全部落在现有 `bridge` 二进制的新只读子命令 + 现有 `laneq` 修正上。
2. **推荐落地顺序**：复合快照 → 事件驱动唤醒 → 分支头缓存 → 批量派发 → 磁盘/内存治理接线 → PLAN 瘦身；lane/lease 日志聚合作为快照的数据面，不单独建日志中心。
3. **laneq MVP 已经合入 `beta`（`5743d03`）**，但仍是“派发许可/记录”MVP，不能直接作为 keeper 的唯一派发器：
   - 单 tick 批量循环不扣减空槽、不做 `ReserveInflightMB` 预留，`slot := eligible[0]` 会把一批票打到同一后端（与 ROOTFIX-L3FIX5 的批量不 sharding 是同一类问题）；
   - `PeekNext` 与 `ClaimNext` 分开，可能拿到另一张票，只复核了 `RequestedBackend`，未复核 agent/EstMB；
   - 没有完成回执接线（`Store.Complete` 无 CLI/调用方），`dispatched` 不会过期，深度只统计 `queued`；
   - 仓库内没有 HTTP 派发端点接收方，`serve` 只提供 seam。
4. **分支头缓存不能进入安全路径**：只给 keeper 的观测/轮询用有界 TTL 缓存；push 的 ancestry 判定与 `done` 结算必须继续用实时 `ls-remote`/对象校验（`internal/credbroker/gitrelay.go` 的零 fetch FF 证明就是现成实现）。
5. **事件驱动唤醒只做“提示 + 周期对账”**：复用 `/api/state?rev`、`tasklog`/`dispatch` 账本事件、`execstate` 死亡信号与 lane inbox；事件不是事实，`done` 仍按 `deploy/lane_inbox.py` 的三重降级规则验分支/收据/`tasks.jsonl`。
6. **治理与瘦身是“接线/约定”而非新子系统**：磁盘/内存治理脚本分支 `04be934` 尚未合入；PLAN 瘦身主要靠队列/账本只存 `prompt_ref` 与摘要，仓内没有可改的 keeper/PLAN 实现（keeper 在 Muse 侧）。
7. 全量测试在 `5743d03` 上通过：`go test -count=1 -p=2 ./...`，59 个包 `ok`、8 个无测试包、0 FAIL。测试工具链装在 `/tmp/lane0428-07/tools/go`（go1.27.1），未改系统。

## 1. 范围、方法与事实基线

- 执行 shell 是 Colab VM（hostname `2cf0bb60337e`，PID 1 为 `/sbin/docker-init`），控制面是 `hcss-ecs-47d5`；两者文件系统分离。执行端 `/home/collin` 只有 `bridge -> /work/bridge` 符号链接，控制面文件通过 codeg MCP workspace 只读查看。
- 仓库经能力代理镜像克隆：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`，只做单分支、显式 refspec、浅克隆；未匿名克隆，未读取/打印真实 secret。
- 已核对同一仓库的相邻交付：
  - `fix/bridge-lane-queue-internal-20261216` @ `0cbf0ab`：`docs/lane-queue-internal-20261216.md`（设计调查，结论为控制面 `bridge laneq`、深度 2× 目标并发、tick 回填、入队不建会话）；
  - `fix/bridge-lane-queue-mvp-20261216` @ `2e8a0af`，已由 `5743d03` 合入 `beta`：`internal/lanequeue` + `cmd/bridge/laneq.go` + dash 只读视图 + 6 个测试；
  - `fix/disk-memory-governance-20261216` @ `04be934`：治理脚本与文档，未合入 `beta`；
  - `reports/cred-investigate-refallow-20261216.md`：`846a556` 已把默认 `ref_allow` 扩到 `investigate/*`，但生产租约的显式条目/声明未更新。
- 先前会话 `5339` 无法读取（`get_session_info` 报 broker round-trip `No such file or directory`），因此没有把其结论当已落地事实；本报告只以当前仓库/远端/收件箱可核证据为准。
- 控制面与仓库内没有发现 keeper/supervisor 实现：`docs/lane-notify-inbox.md` §8 明确 keeper 是 Muse 侧 cron，本仓只交付约定与参考读者；控制面 crontab 只有 keepalive、`sched reap`、会话备份与同步。故本文的“集成”指 bridge 提供稳定接口，keeper 侧改调用方式，不在本仓改 keeper。

## 2. 现状：派发链与 keeper 位置

```text
codeg-server ──/acp_connect(60s 握手硬上限)──▶ pi-acp ──▶ bridge shim（pi 原生路径）
                                                   └──▶ acp-remote（custom agent 路径）
                                                          │ sched.Decide / preflight
                                                          ▼
                                                   bridge relay（控制面转发）
                                                          ▼
                                                   bridge serve（执行端槽位/动态容量）
```

关键事实（均有仓内证据）：

- `cmd/acp-remote/deferred.go`：无租约时先本地应答 ACP 握手，prompt 留在可重放 stdin 日志，租约到了再绑定；默认等待 10 分钟（`BRIDGE_DISPATCH_WAIT`），再准入 15 秒（`BRIDGE_DISPATCH_RECHECK`）。
- `cmd/bridge/shim.go`：`mode=queue` 只有默认 30 秒短等（`queue_wait_s`），超时回落本地或失败；与 acp-remote 的长排队语义不对称。
- `reports/rootfix-l3fix5-20261202.md`：无租约派发在 60 秒被 codeg 取消为空壳（`external_id=NULL`）；批量探针 6 个会话全落 `colab-e`，未满足 ≥3 后端分片；根因是 `runAcp` 在等待租约时没人应答握手，以及批量派发未按空位分片。
- `reports/rootfix-l3fix4-20261202.md`：32KB 帧切分导致 `session/load` 超时；`runMigratedSession` 在 `Rebase` 后重取 `mcpServers` 得到 `ErrTrimmed` 导致 `-32602`；迁移成功判定与 takeover 失败信号不一致。
- `internal/server/capacity.go` 与 health：动态容量由内存/cgroup 余量推导，健康暴露 `free_sessions`、`queued`、`max_sessions_cap`；`internal/sched/colab_pool.go` 已有 `InflightTTL=60s` 与 `ReserveInflightMB` 先例。
- `internal/sched/reap.go`：ACP 残留/排队超时（`defaultReapQueuedTimeout=600s`、`defaultReapRemoteQueuedTimeout=1800s`、`defaultReapMinAge=300s` 等），只扫 codeg 连接/adapter 进程，扫不到纯队列票据。
- `internal/dispatch/ledger.go`：`dispatches.jsonl`/`receipts.jsonl`，append-only + flock，`started/duplicate/accepted/turn_retry/turn_end/receipt/unknown/abandoned`，同一 `dispatch_id` 单 started、收据不可变、accepted 不自动重发、not-accepted 可安全重发。
- `internal/tasklog/tasklog.go`：`tasks.jsonl` 0600、8MiB 轮转 `.1`，`start/end` 按 trace 合并；`cmd/bridge/tasks.go` 提供 `bridge tasks list/show` 与 `bridge dispatch show`。
- `internal/sessionlog/sessionlog.go`：`sessions.jsonl`，按 shim PID+starttime 判活。
- `internal/credbroker/bundle.go`：`remoteHead` 用 `ls-remote` 读 tip；`gitrelay.go` 的 `checkAncestry` 先 `ls-remote` 取上游 tip，再只用本地对象判定 fast-forward，FF 零 fetch。
- `internal/credbroker/audit.go`：`audit.jsonl`，字段全部经 `Sanitize`（`cbt_/cbk_/cba_` token、`ghp_`、`github_pat_`、`sk-`、URL userinfo 等脱敏）。

## 3. 横向顺序映射表

| 顺序 | keeper 效率件 | 现有 bridge 基座（证据） | 缺口 | 建议落点 | 验收口径 |
|---|---|---|---|---|---|
| 1 | 复合快照 | `internal/dash` 的 `Snapshot/Refresh/stateSignature/Rev`；`bridge status`（含 host 画像）、`sched status`、`tasks list`、`dispatch show`、`queue list`；`tasklog`/`sessionlog`/`execstate`/`relayctl`/`taskqueue` | 没有一个非 daemon 的稳定 JSON 聚合入口；`bridge status` 只有人类表格；dash `/api/state` 需 HTTP/鉴权且面向 UI | 新增 `bridge snapshot --json`（cmd 层组装，只读、0600、无 secret/正文），复用现有读取器；dash 继续服务 UI，不互相依赖 | 一次调用返回 `v/ts/rev/backends/sched/queue/tasks/dispatch/inbox/governance/branch_heads/errors`；未知/损坏文件不使整体失败；无 token/secret 字段；`--watch --since REV` 仅在变化时输出 |
| 2 | 事件驱动唤醒 | `/api/state?rev=` 的 `stateSignature`（`internal/dash/event_push.go`）；`tasklog`/`dispatch` 的 `turn_end/receipt`；`execstate` 死亡信号；`lane_inbox` 事件目录；`plateau` 的 wake token bucket（仅资源准入，不是通知） | 没有跨主机“keeper 等待变化”的轻量接口；现有 cron 900s 轮询；inbox 只是线索 | `bridge snapshot --watch --since REV --timeout 25s`（或 `bridge wake wait`）：2–5s 读本地状态/文件签名，变化输出一行 JSON；keeper 另保留 5–15 分钟 level 对账 | 无变化时超时返回空事件（不刷屏）；有变化时 `rev` 单调；唤醒丢失后下一次对账能补齐；`done` 不因唤醒直接采信 |
| 3 | 分支头缓存 | `credbroker.remoteHead`（`ls-remote` tip）；`checkAncestry` 的“ls-remote + 本地对象”零 fetch FF 证明；`bundle.go` 的显式单 ref fetch | keeper 每轮对每个分支 `ls-remote`；没有通用 TTL 缓存；缓存若进入 push 判定会破坏安全 | 在 `snapshot` 中增加 `branch_heads`（`ref/oid/observed_at/age_s/source/stale`），TTL 30–60s、上限 500、原子写 0600；新增 `bridge git head <ref>` 做显式刷新；**不缓存** `gitrelay.checkAncestry` 与最终结算 | 缓存过期/缺失标 stale；`done` 结算与 push 仍走实时 `ls-remote`；缓存文件无凭据；并发写不损坏 |
| 4 | 批量派发 | `internal/lanequeue` 的 `Engine.Tick`/`RouterCapacity`；`sched/colab_pool.go` 的 `ReserveInflightMB`/`InflightTTL`；`internal/dispatch` 幂等账本；ROOTFIX-L3FIX5 的分片要求 | `laneq` tick 不扣空槽、不预留 inflight、始终选 `eligible[0]`；`PeekNext`/`ClaimNext` 间有票不一致窗口；无完成回执；无仓库内 HTTP 端点 | 先修 `laneq`：按后端快照递减空槽 + `ReserveInflightMB`，按空位总数批量放行并轮转后端；claim 后复核完整票面；失败/重复/unknown 语义对齐账本；用账本 `turn_end/receipt` 或 `bridge laneq complete` 收敛 dispatched；阶段一可只发 grant 不建会话 | 多后端同时释放 N 个空位时，N 张票分布到不同后端且不超卖；并发 claim 不串票；accepted 不重发；unknown 人工可核对；单 tick 结束有完整 `dispatched/requeued/failed` 账 |
| 5 | 磁盘/内存治理 | `deploy/disk-memory-governance.py` + `provider-status-retention.py`（`04be934`，未合入）；`sched/reap.go` 排队/残留超时；`sched/plateau.go` 的 plateau/headroom/`AdmissionKindWake`；`server/capacity.go` 动态容量；`credbroker` 的存储/审计 | 治理分支未合入；阈值状态没有进入 bridge 统一快照；reap/plateau 与磁盘清理各自为政 | 评审合入 `04be934` 的独立脚本/文档（不改 Go 核心）；`snapshot` 暴露 `governance.disk/mem` 与 `reap` 计数；准入仍走现有 sched/router，不在 keeper 重复做阈值判断 | 默认 dry-run；磁盘到线才触发固定两个保留工具且不带 `--apply-delete`；内存只告警；快照能区分 `ok/warn/critical/unknown`；不重复跑保留脚本 |
| 6 | PLAN 瘦身 | `tasklog` 的 trace 级摘要、`dispatch` 的 ledger/receipt、`lane_inbox` 的 ≤400 字 summary、`laneq` 的 `prompt_ref` 字段与 1MiB 上限 | 仓内没有 keeper 的 PLAN/任务书实现；`laneq` 仍允许把 1MiB prompt 内联并随 HTTP 请求发送；keeper 若把长 PLAN 反复塞进 prompt/摘要，会放大存储与上下文 | 约定任务书放文件，队列/账本只存 `prompt_ref`（可加 sha256/mtime）；`snapshot` 只返回任务书路径/hash/摘要，不返回正文；keeper 的 PLAN 正文迁回任务书，inbox/账本只留结论字段 | 新票据默认/示例用 `prompt_ref`；快照/账本/inbox 不含大段 PLAN 正文；任务书变更可通过 hash 发现；旧内联票据仍可读 |
| 7 | lane/lease 日志聚合 | `tasks.jsonl`、`dispatches.jsonl`/`receipts.jsonl`、`sessions.jsonl`、`audit.jsonl`、`exec-queue.json`、`lane-queue.db`、lane-inbox、`colab-health/control/affinity.json`、relay status | 文件分散、格式各异；没有统一“新鲜度/计数/解析错误”视图；直接把原始日志塞进快照会放大体积与泄密面 | `snapshot` 只聚合计数、最后时间、文件路径/大小/mtime/解析错误与脱敏后的最后 N 条摘要；明细继续用 `bridge tasks`、`dispatch show`、`sched leases`、`cred doctor`；不新建日志中心 | 所有源都有 `path/ok/size/mtime/error`；任何 secret 不出现；损坏文件只标错不阻塞；按 trace 可跳转明细 |

## 4. 分件落地方案

### 4.1 复合快照（顺序 1）

- **入口**：`bridge snapshot [-json] [-config PATH] [-tasks PATH] [-queue PATH] [-lane-queue PATH] [-since REV] [-watch] [-timeout 25s]`。默认输出 JSON；`-json` 仅为兼容显式指定。人类可读表格可选，不作为 keeper 契约。
- **组装层**：放 `cmd/bridge/snapshot.go`，调用现有包读取器；不把 `internal/dash` 的 HTTP Collector 拉进 CLI（dash 依赖 probe/UI，CLI 应可离线只读）。需要与 dash 的 `Snapshot` 字段命名对齐时，只共享 schema 文档，不共享写路径。
- **内容**：`v/ts/rev/host`；`backends`（health 摘要、free/queued/sessions、updated/age）；`sched`（admission、leases、queue 深度、colab 状态）；`tasks`（active/recent 计数、最后 trace）；`dispatch`（ledger/receipts 计数、最后事件）；`inbox`（unseen、seq-gap、duplicate-seq 计数，不读正文）；`governance`（磁盘/内存级别、reap 计数）；`branch_heads`（带 TTL 的缓存条目）；`errors`（每源错误）。
- **不变量**：只读；不 `stat` 执行端工作目录；不输出 token/secret/完整 prompt/transcript；单个源损坏只进入 `errors`；`rev` 是规范化内容哈希（或复用 dash 的 `stateSignature` 算法），只在内容变化时改变；输出体积有上限（例如 ≤256KiB，超限截断明细并标记 `truncated`）。
- **安全**：文件 0600；遵循现有 `BRIDGE_STATE_DIR`/默认路径；不跟随符号链接写；不执行任何清理动作。

### 4.2 事件驱动唤醒（顺序 2）

- **不是新协议**：`--watch` 在进程内循环读取快照，间隔 2–5 秒；只输出 `rev` 变化的事件行（JSONL），无变化时 `--timeout` 到期返回空结果/心跳。keeper 用一次长连接/一次 SSH 调用替代 900 秒轮询。
- **数据源优先级**：dash 已在跑时可用 `/api/state?rev=`（`internal/dash/event_push.go` 的 `stateSignatureVersion=1`、`noteStateSignature`、`/api/dash/probe-stats` 的 `state_pushes` 计数）；无 dash 时直接读本地状态文件。两者共用同一套 `rev` 语义。
- **资源准入不要混用**：`internal/sched/plateau.go` 的 `AdmissionKindWake` + `DefaultWakeRateS=45`/`DefaultWakeBurst=2` 是内存准入 token bucket，不是事件投递队列；唤醒通道不应消耗/改变它的语义。
- **语义**：事件是 hint。唤醒后 keeper 仍做 level 对账；`lane_notify` 的 `done` 只触发“去验”，不直接标完成；缺号/重复按 `deploy/lane_inbox.py` 规则告警。参考读者已实现 `done` 三重降级（缺 branch/commit ⇒ unknown；`tasks.jsonl` 有 error_code ⇒ blocked；`phase=end` 非零 exit_code ⇒ blocked）。

### 4.3 分支头缓存（顺序 3）

- **缓存位置**：`~/.local/state/bridge/branch-heads.json`（0600、原子替换、flock），条目 `{repo, ref, oid, observed_at, source}`；上限 500，超限按 LRU/时间淘汰；默认 TTL 45s（可配 30–60s）。
- **读取**：`snapshot` 只返回缓存和 `age_s/stale`，不在默认快照里触发网络；`bridge git head <ref> [--refresh]` 显式刷新并更新缓存。缓存未命中/过期时标 stale，不伪造 OID。
- **安全边界**：`internal/credbroker/gitrelay.go` 的 `checkAncestry`、`bundle.go` 的 `remoteHead` 与 push/merge 授权继续实时 `ls-remote`；`done` 最终结算必须实时验证 `branch`+`commit` 存在（`deploy/lane_inbox.py` 语义）。缓存只用于看板/补派轮询的预筛，不能作为合并/部署依据。
- **收益**：keeper 每轮从 N 次 `ls-remote` 降为 1 次缓存读；注意 `ls-remote` 本身很轻，若实现成本高于收益，可先只把现有 `remoteHead` 结果写进 snapshot，不做独立缓存子系统。

### 4.4 批量派发（顺序 4）

当前 `laneq` 已合入 `beta`，但 `internal/lanequeue/dispatcher.go:493-541` 的 tick 循环中：

- 每轮 `FreeSlots` 读的是本 tick 开头 `Refresh` 后的缓存健康；成功派发后既没有把 `slot.Free` 减一，也没有调用 `ReserveInflightMB`；
- 总是 `slot := eligible[0]`，`MaxBatch` 默认 64，因此一个空位可能被同一 tick 连续使用 64 次，全部落到同一后端；
- `PeekNext`（`:497`）后 `ClaimNext`（`:533`）可能取到另一张票，当前只复核 `RequestedBackend`（`:544`），未复核 `AgentType`/`EstMB`/`WorkingDir`；
- 账本 `dispatch.Claim` 出错时只记 warning 仍继续派发（`:559-561`），与“幂等账本”目标有张力；`unknown` 留 started 行不重发是对的；
- `Store.Complete`（`store.go:831`）没有 CLI/调用方，`RecoverStale` 只处理 `granted`，`dispatched` 不会过期；`Stats.Depth` 只统计 `queued`（`:648`），文档已把“完成回执未接线”列为已知边界。

建议修正后再给 keeper 用：

1. 每 tick 先对每个后端取一次容量快照（`free_sessions`/`queued` 与 router 过滤结果），维护本地 `remaining`；每次成功 claim 前检查并扣减对应后端，再调用现有 `ReserveInflightMB`/`InflightTTL` 先例（或在 `laneq` 内实现等价预留）防止探测后槽位被抢。
2. 批量放行上限 = 当前 tick 可用空位总数（不是固定 64）；按后端轮转选择 `slot`，不要总选 `eligible[0]`；并发 `laneq serve` 进程要有单实例锁或原子预留，避免多进程重复使用同一空位。
3. 先 `ClaimNext` 再按票据完整字段查容量；若容量不匹配则 `Requeue`，不要用上一张票的容量为另一张票选后端。或者把 claim+容量检查做成存储层原子操作。
4. `dispatch.Claim` 账本错误默认 fail-closed（至少对 `started` 写失败不派发）；如果坚持 fail-open，需要显式开关并把风险写进 `unknown` 语义，不能让 keeper 误以为幂等有保证。
5. 接完成回执：从 `receipts.jsonl`/`tasks.jsonl` 的 trace 映射调用 `Store.Complete`，或提供 `bridge laneq complete <ticket|dispatch_id>`；`dispatched` 超过合理时限转 `unknown`（人工核对），不能无限堆积也不自动重发。
6. 阶段一（最小风险）可以只做“grant 票据 + keeper 建会话”：`laneq` 不直接 POST 派发，只写 grant 状态供 keeper 读取；这符合 `docs/lane-queue-internal-20261216.md` 的分阶段建议，也绕开当前无接收端的问题。

**HTTP seam 现状**：`internal/lanequeue/dispatcher.go` 的 `HTTPDispatcher` 向 `BRIDGE_LANE_DISPATCH_URL` POST JSON（Bearer + `Idempotency-Key` + `X-Bridge-Dispatch-ID`/`X-Bridge-Ticket-ID`），但仓库内没有该端点的接收实现，控制面也没有现成网关契约。没有端点时 `serve` 按设计退出码 2 fail-closed，因此当前 `laneq` 只能做队列/许可，不能独立完成派发。

### 4.5 磁盘/内存治理（顺序 5）

- `04be934` 的 `docs/disk-memory-governance.md` 已给出默认线：磁盘 warn `<=12GiB`、critical `<=8GiB`；内存 warn `<=512MiB`、critical `<=256MiB`；环境变量 `BRIDGE_GOVERNANCE_DISK_WARN_GIB`/`BRIDGE_GOVERNANCE_DISK_CRITICAL_GIB`/`BRIDGE_GOVERNANCE_MEM_WARN_MIB`/`BRIDGE_GOVERNANCE_MEM_CRITICAL_MIB`；磁盘到线且 `--apply` 时只按固定顺序调用 `deploy/transcript-retention.py --apply`（不带 `--apply-delete`）与 `deploy/provider-status-retention.py --apply`；内存压力只告警。
- 该分支未合入 `beta`，且基线较旧（父 `0f7dccf` 不是 `beta` 祖先），合入前需 rebase/复跑其 Python 单测。
- bridge 侧不重复实现阈值判断：`snapshot` 只读 `governance` 状态（可调用脚本 `--json` 或读其结果文件），准入继续用 `sched/plateau.go` 与 `server/capacity.go`；`sched/reap.go` 的排队超时与 ACP 残留清理保持现有职责。避免“治理脚本清磁盘”和“reap 杀进程”各自判断造成重复动作。
- 控制面当前 crontab 已有每分钟 `sched reap -quiet` 和 keepalive；治理 timer 示例是 15 分钟 dry-run，默认不安装、不执行清理，符合“先观察一周再 `--apply`”的文档建议。

### 4.6 PLAN 瘦身（顺序 6）

- **事实**：仓库与控制面没有发现 keeper 的 PLAN 实现或 PLAN 文件；`docs/lane-notify-inbox.md` §8 明确 keeper 是 Muse 侧 cron。故 bridge 能做的是约束数据形状，而不是替 keeper 改 PLAN：
  - `laneq` 的 `prompt_ref` 已有字段，但 `Store.Enqueue` 仍允许 1MiB 内联 prompt 并把它存入 SQLite、随 HTTP payload 发送；建议把“默认/示例使用 `prompt_ref`，内联正文仅作小任务快捷方式”写入契约，必要时把默认内联上限调小（保留兼容读取旧票）。
  - `snapshot` 只返回任务书 `path/sha256/mtime/size` 与任务摘要，不返回 PLAN 正文；inbox 继续只留 ≤400 字建议摘要（硬上限 4000 字符），`tasklog`/`dispatch` 只留 trace/结果字段。
  - keeper 侧任务书模板瘦身为“目标/验收/分支/交付/禁止项”机读字段，长背景放仓库文档按引用读取；这需要 keeper 仓/任务模板单独改，不在本分支。
- **验收**：新票据、快照、账本、inbox 均不携带大段 PLAN 正文；旧内联票据仍可派发/查询；keeper 可通过 `prompt_ref`+hash 判断任务书是否变化。

### 4.7 lane/lease 日志聚合（顺序 7）

不新建日志中心。`snapshot` 做“索引 + 摘要”：

| 源 | 路径（默认） | 快照字段 | 明细命令 |
|---|---|---|---|
| 任务历史 | `~/.local/state/bridge/tasks.jsonl` | 最近 trace、活跃/失败计数、mtime/size | `bridge tasks list/show` |
| 派发账本/收据 | `~/.local/state/bridge/dispatches.jsonl`、`receipts.jsonl` | started/accepted/receipt 计数、最后事件 | `bridge dispatch show <id>` |
| 会话 | `sessions.jsonl` | 活跃/丢失计数、最后心跳 | `bridge status`/dash |
| 凭据审计 | `~/.local/state/bridge/audit.jsonl` | 最近 decision 计数、文件新鲜度（已脱敏） | `bridge admin audit` / `cred doctor` |
| 票据队列 | `exec-queue.json` | 深度、队首 trace | `bridge queue list` |
| lane 队列 | `lane-queue.db` | queued/granted/dispatched/unknown 计数（只读） | `bridge laneq list` |
| lane 收件箱 | `~/.local/state/bridge/lane-inbox/<lane>/` | unseen/seq-gap/duplicate 计数 | `deploy/lane_inbox.py --json` |
| 控制面健康 | `colab-health.json`、`colab-control.json`、`affinity.json` | 租约/健康/亲和摘要 | `bridge sched status/leases` |

- 所有源统一带 `path/ok/size/mtime/error`；读取失败不阻塞其它源。
- 审计与错误摘要必须先经过 `internal/credbroker/audit.go` 的 `Sanitize` 同类规则；快照不输出 token、Authorization、URL userinfo、完整 prompt。
- 明细仍走现有 CLI，避免把大 JSONL 塞进每次 keeper 轮询。

## 5. 落地路径与阶段

### P0（本报告）

- 只交付本调查文档；不修改运行时、不合 `beta`。分支只推 `fix/bridge-keeper-integration-internal-20261216`，由 keeper/合并身份决定后续合入。

### P1（建议下一实现分支，低风险）

1. `cmd/bridge/snapshot.go` + 必要的只读读取函数：
   - `bridge snapshot -json`：聚合 backends/sched/queue/tasks/dispatch/inbox/governance/branch_heads/errors；
   - `bridge snapshot -watch -since REV -timeout 25s`：2–5s 轮询，变化才输出一行 JSONL；
   - 复用 `taskqueue.Open(...).Snapshot()`、`tasklog.Read`、`dispatch` 读取、`sessionlog.ReadTail`、`sched.Manager`/`Router` 的只读状态；不启动 probe/不写状态。
2. 单测：schema 版本、空/损坏文件降级、无 secret 字段、`rev` 只在内容变化时改变、watch 超时无输出、输出上限截断。
3. 与 keeper 约定：每轮先 `snapshot -watch`，再 `lane_inbox.py --json`；`done` 走三重校验；分支头只作为 stale 提示。
4. 验收：`go test ./cmd/bridge ./internal/dash ./internal/tasklog ./internal/dispatch ./internal/taskqueue`；真实控制面只读 dry-run（不写状态）对比现有 `bridge status`/`sched status` 字段一致。

### P2（laneq 修正，必须在 keeper 依赖它之前）

1. 按 §4.4 修批量空槽递减/预留/轮转、完整票面复核、账本 fail-closed、dispatched 完成回执/超时。
2. 增加测试：多后端 N 空位分布、并发 tick/claim、单后端多空位不超卖、accepted 不重发、unknown 不自动重试、complete/超时、`MaxDepth` 边界、`ReadView` 与 SQLite 锁。
3. 若阶段一先不直派：实现 grant 文件/CLI 读取（或只保留 `laneq list -json` 给 keeper），不接 HTTP 端点也能落地；HTTP 端点作为阶段二单独评审。
4. 评估 SQLite 依赖：`modernc.org/sqlite` 纯 Go、`CGO_ENABLED=0` 可构建，但显著增加二进制/依赖面；若坚持仓库既有 JSONL+flock 范式，可在新分支替换存储层并保留接口/测试。无论选哪种，都要单独拆分 `golang.org/x/sys` v0.48→v0.49 的无关升级。

### P3（治理与约定）

1. 评审并 rebase 合入 `04be934` 的 `deploy/disk-memory-governance.py`、`provider-status-retention.py`、systemd/cron 示例与文档；先 dry-run，不自动安装。
2. 把治理状态接入 `snapshot.governance`；确认不重复调用保留工具。
3. 更新 keeper 侧任务书模板与 `prompt_ref` 约定；bridge 侧只保证 schema 不存大正文。

### 合入/推送约束

- 只推 `fix/bridge-keeper-integration-internal-20261216`；不推 `main`/`beta`（本环境 beta 推送依赖控制面身份，且已有 403 历史问题）。
- 多分支都基于旧 `beta` 时不要并行合入：`5743d03` 已合入 laneq；`04be934` 仍需 rebase；每次合入前 `ls-remote` 核对远端头，再按 keeper 的原子 push/合并流程走。
- 推送后必须 `ls-remote` 验证分支头；`lane_notify done` 只在推送+验证+测试通过后发送。

## 6. 验收测试记录

环境：`/tmp/lane0428-07/tools/go/bin/go`（`go version go1.27.1 linux/amd64`；宿主原无 Go）；`GOTOOLCHAIN=local`，`GOMAXPROCS=2`，`-p=2`；模块缓存/构建缓存均在 `/tmp/lane0428-07`。

1. 新 `beta` 上的全量重跑（不缓存）：

```text
$ go test -count=1 -p=2 ./...
RC=0
ok 包数: 59
无测试文件包: 8
FAIL 行: 0
real 2m41.222s
```

2. 相关包（含新增 laneq、dash、cmd/bridge）在 `5743d03` 上首次运行：

```text
$ go test -p=2 ./internal/lanequeue ./internal/dash ./cmd/bridge
ok  github.com/stickland1101/bridge/internal/lanequeue  0.231s
ok  github.com/stickland1101/bridge/internal/dash       9.282s
ok  github.com/stickland1101/bridge/cmd/bridge          26.013s
```

3. 旧 `beta` `0037a68` 上的基线全量（调查早期，对比用）：

```text
$ go test -p=2 ./...
RC=0
ok 包数: 58
无测试文件包: 8
FAIL 行: 0
real 3m52.486s
```

4. 会话迁移后复核（2026-12-15T21:39Z，分支 `a880706`，工作树从远端重建）：

```text
$ go test -count=1 -p=2 ./internal/lanequeue ./internal/dash ./cmd/bridge
ok  github.com/stickland1101/bridge/internal/lanequeue  0.239s
ok  github.com/stickland1101/bridge/internal/dash       9.503s
ok  github.com/stickland1101/bridge/cmd/bridge          24.861s
RC=0
real 2m16.996s
```

结论：`5743d03` 上测试通过，无 FAIL；迁移后复核 `RC=0`。本报告只新增文档，不改变 Go 源码/测试。

## 7. 远端 `ls-remote` 验证

远端 URL（经能力代理镜像，不打印 token）：

```text
https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
```

推送前（2026-12-15 UTC）实测：

```text
$ git ls-remote origin refs/heads/fix/bridge-keeper-integration-internal-20261216
（无输出：目标分支尚不存在）

$ git ls-remote origin refs/heads/beta refs/heads/main
5743d0325a6fce5bff6d6edd5fddf7b0538687bb	refs/heads/beta
6e3c366013fb35ae85cf3a8b534da1e691c54e2f	refs/heads/main
```

调查期间观察到 `beta` 由 `0037a6836293e1ce7ee80c4c5752295c625deb59` 前进到 `5743d0325a6fce5bff6d6edd5fddf7b0538687bb`（合并 laneq MVP）；本报告已基于新头重跑测试。

推送后（2026-12-15T21:29Z）实测：

```text
$ git ls-remote origin refs/heads/fix/bridge-keeper-integration-internal-20261216
3b0144e251a28daedafb65354e57aa224ee09ff2	refs/heads/fix/bridge-keeper-integration-internal-20261216
```

该次远端头与本地提交 `3b0144e` 一致，确认报告已落分支。本次追加验证段落后会再产生一个文档提交，分支头会继续前进；最终头以推送后的 `ls-remote` 和交付记录为准，不以本地 ref 代替。

## 8. 新问题

以下问题均在本次调查中发现，附症状/证据/影响/建议；不在本报告分支修复。

| # | 症状 | 证据 | 影响 | 建议 |
|---|---|---|---|---|
| 1 | laneq 批量 tick 不扣空槽、不做 inflight 预留，始终选第一个后端 | `internal/lanequeue/dispatcher.go:493-541`：每轮 `FreeSlots` 读缓存健康、成功后不递减，`slot := eligible[0]`，默认 `MaxBatch=64`；`internal/sched/colab_pool.go` 已有 `InflightTTL=60s`/`ReserveInflightMB` 先例 | 多票批量派发时可能全部落到同一后端，重现 ROOTFIX-L3FIX5 的“批量不 sharding/过载”问题；keeper 若依赖 laneq 会制造新的 undershoot/超卖 | 每 tick 维护后端剩余空槽并扣减，调用 inflight 预留；按空位总数限批、后端轮转；加多后端批量测试 |
| 2 | laneq `PeekNext`/`ClaimNext` 分离导致票面不一致 | `dispatcher.go:497,533,541-550`：用上一张票的 `AgentType/EstMB/WorkingDir` 查容量，claim 后只复核 `RequestedBackend` | 并发/多进程时可能把票派到不匹配的 agent/内存后端，或错误路由；与“按容量准入”矛盾 | 先原子 claim 再按完整票面查容量并 requeue；或把 claim+容量检查做成单事务/单实例锁 |
| 3 | laneq 账本 claim 失败仍继续派发 | `dispatcher.go:559-561`：`claimErr != nil` 只追加 warning，仍调用 `Dispatch` | 账本不可写/损坏时失去幂等保护，存在双派风险；keeper 无法区分“已记账”与“仅发出” | 默认 fail-closed（写 started 失败不派发）；若要 fail-open，必须显式开关并让票据进入可审计的降级状态 |
| 4 | laneq 完成回执未接线，dispatched 不会过期 | `internal/lanequeue/store.go:831` 有 `Complete`，但 `cmd/bridge/laneq.go` 无 complete 子命令/调用；`RecoverStale` 只扫 `granted`（`store.go:966`）；`Stats.Depth` 只算 queued（`:648`）；`docs/lane-queue-mvp-20261216.md` 已知边界承认完成回执未接 | 票据长期停在 `dispatched`，无自动收敛；深度统计不含在途，keeper 无法据此判断真实占用；人工清理成本高 | 从 `receipts.jsonl`/`tasks.jsonl` 映射完成，或提供 `laneq complete`；dispatched 超时转 unknown 并写账本，不自动重发 |
| 5 | laneq 仓库内无 HTTP 派发端点接收方 | `internal/lanequeue/dispatcher.go:191-235` 只定义 POST 客户端；全仓 grep 无 `BRIDGE_LANE_DISPATCH` 服务端/路由；`serve` 无 URL/token 退出码 2 | 当前无法用 `laneq serve` 端到端派发；keeper 仍需自建接收端，或只能用 grant/list 阶段一方案 | 明确阶段一只发 grant；阶段二实现/复用控制面网关并补幂等、鉴权、重放测试；不要把“seam”当“已可派发” |
| 6 | laneq 引入 SQLite 与无关依赖升级 | `beta@5743d03` `go.mod`：`modernc.org/sqlite v1.64.0` 直接依赖 + 多个 indirect；`golang.org/x/sys` 由 v0.48.0 升 v0.49.0；当前 6 个 lanequeue 测试无多后端批量/并发/完成回执覆盖 | 二进制/依赖面扩大，偏离仓库原有 JSONL+flock 轻量范式；无关 `x/sys` 升级增加审阅面；并发/批量行为未被测试锁定 | 独立拆分 `x/sys` 升级；评估保留 SQLite（补批量/并发/完成测试）或换回 JSONL+flock；提交前 `go mod tidy -diff` 检查 |
| 7 | `beta` 调查期间前进，多个交付分支基线不一致 | `ls-remote`：`beta` 从 `0037a68` → `5743d03`（合入 `fix/bridge-lane-queue-mvp-20261216`）；`04be934` 父 `0f7dccf` 不是当前 beta 祖先；`0cbf0ab` 文档分支未合并 | 并行合入会冲突/重复审阅；按旧基线写的报告可能误判“未合入”；keeper 可能读到旧工作树 | 每次开工/合入前 `ls-remote` 核对；`04be934` rebase 后重跑 Python 单测；一次只合一个分支并记录合并头 |
| 8 | `investigate/*` 在现有租约上仍 403，尽管代码默认已放宽 | `reports/cred-investigate-refallow-20261216.md`：`846a556` 已把 `DefaultGrants`/`normalizePolicy` 扩到 `investigate/*`；但 live 显式 grant/declaration 未更新；兄弟 lane 推送 `investigate/...` 报 `scope-exceeded`；生产 credbroker 仍 37f345c | lane 不能按约定推 `investigate/*`，只能改用 `fix/*` 保命；默认代码修复被误认为线上已修 | 更新 live grant/declaration 或明确只用 `fix/*`；部署新 broker 前先在控制面验证 `/v1/capability/self` 与 `ls-remote` 行为 |
| 9 | 生产 credbroker 仍为旧版，浅镜像 ancestry 误判 | laneq 报告：旧 broker 对“分支已推、再单独推 beta 合并”报 non-fast-forward/403；深度 1 镜像缺合并第二 parent；`tree:0` 批量 fetch 仍 400；生产未部署 `846a556`/capability self 端点 | keeper 自动合并/推送可能被旧 broker 拒绝；合并流程依赖原子 push 变通，易错；无法推前自检 merge_ref | 由 keeper/控制面按维护窗口部署 beta 的 broker 修复；合并前用 `ls-remote`+本地对象确认祖先；保留原子 push 作为过渡并记录审计 |
| 10 | 先前会话 `5339` 不可读，交接事实缺失 | `get_session_info(5339)` → `broker round-trip failed: No such file or directory`；同环境中 laneq 报告也记录 codeg-mcp broker round-trip 不可用 | 前序“已结算”无法核实是否已落地，可能重复劳动或漏项；不能把其结论写进交付事实 | 由控制面重发/恢复 5339 记录，或在 keeper 状态中标记 lost；后续交接以 git 远端+收据+`tasks.jsonl` 为准 |
| 11 | 仓库/控制面没有 keeper 实现，PLAN 瘦身无法在本仓闭环 | `docs/lane-notify-inbox.md` §8：keeper/supervisor 是 Muse 侧 cron；`rg keeper/supervisor` 在控制面 `colab-lab`/`.config` 无实现；crontab 仅 keepalive/reap/backup；无 PLAN 文件 | 在 bridge 里做“PLAN 瘦身”会无处落代码；keeper 仍可能把长 PLAN 塞进 prompt，导致队列/日志膨胀 | bridge 侧只约束 `prompt_ref`/摘要 schema；keeper 侧单独改任务书模板与轮询脚本；把 PLAN 正文放仓库文档，按引用读取 |
| 12 | shim 与 acp-remote 排队能力不对称，60s 握手限制仍影响 pi 路径 | `cmd/bridge/shim.go` 默认 `queue_wait_s=30`；`cmd/acp-remote/deferred.go` 10 分钟延迟绑定；ROOTFIX-L3FIX5：60s `/acp_connect` 取消空壳；`docs/lane-queue-internal-20261216.md` §8.1 已列为结构性问题 | keeper 计数无法区分“在排队”与“已丢失”；pi 路径在饱和时更容易失败/回落，导致 undershoot | 阶段一 laneq 先 grant，让 keeper 在空位出现时再建会话；后续把 shim 接入同一队列/grant 语义，并明确 30s 与 60s 关系 |
| 13 | `taskqueue` 无深度上限、队首串行准入 | `internal/taskqueue/taskqueue.go` 的 `Enqueue` 无上限；`docs/lane-queue-internal-20261216.md` §2/§8.2：只有队首准入、15s 再准入、空位批量释放时串行回填 | 现有 `bridge exec -wait`/acp-remote 队列在突发下无背压、回填慢；keeper 若只看连接数会误判容量 | 新队列必须保留深度上限与按空位批量放行；现有 taskqueue 可另立小改补上限/背压；laneq 与 taskqueue 不要混用同一存储语义 |
| 14 | lane 身份是自报，inbox 不能当鉴权/事实源 | `docs/lane-notify-inbox.md` §5/§7.1：`_meta.laneId` 当前不会被带上，relay `LANES` 实际为空；`lane_id` 自报；`done` 需三重降级；`deploy/lane_inbox.py` 参考读者只信 git/收据/tasks | keeper 若按 `lane_id` 做权限/去重/结算，可能被伪造摘要误导；lane 丢失身份后日志难关联 | 维持 inbox=hint；用 `trace`+`branch`+`commit`+`receipt` 交叉核对；若要严格 lane 鉴权，先做可信 `_meta.laneId` 下发（独立分支） |
| 15 | 执行主机无 Go 工具链，测试依赖临时安装 | 宿主原 `go: command not found`；本次将 go1.27.1 装到 `/tmp/lane0428-07/tools/go`；`go.mod` 要求 `go 1.27` | 新 lane/CI 若未预装 Go 无法复跑测试；临时目录随沙箱迁移丢失会阻塞验证 | 在执行端镜像/任务书 bootstrap 固定 Go 1.27 工具链（或复用控制面构建产物）；报告/收件箱记录实际 `go version` 与测试命令 |
| 16 | 控制面与执行端文件系统/工具面分离，会话迁移会丢工作树 | 执行 shell hostname `2cf0bb60337e`；控制面 `hcss-ecs-47d5`；`workspace_control_bash` 被 sandbox 拒绝；laneq 报告记录 4 次 worktree 被清空 | 调查/实现若只在本地未推送，迁移即丢失；MCP 读到的文件不一定是执行端文件 | 每阶段尽早 commit+push（仅允许分支）；关键证据落报告/收件箱；执行端只读写 `/work`/`/tmp`，控制面文件用只读 MCP |

## 9. 不做事项与风险边界

- 不新增平台/常驻服务/消息队列；不把 dash 改成写派发器（dash 是只读面板）。
- 不在 `gitrelay.checkAncestry`、push 授权、`done` 最终结算中引入缓存；缓存只用于观测预筛。
- 不在队列票据、快照、审计中存凭据或完整 transcript/PLAN 正文；凭据继续由 `bridge cred` 能力平面在 spawn 时解析，租约轮换后不得复用入队时快照。
- 不把 lane inbox 的 `done`/`blocked` 摘要当事实；必须验 `ls-remote`、收据、`tasks.jsonl`。
- 不在本环境推 `main`/`beta`；本报告分支只推 `fix/bridge-keeper-integration-internal-20261216`，合并由 keeper/控制面身份执行。
- 不在本分支实现代码；P1/P2/P3 均需各自分支、测试、评审与 `ls-remote` 验证。

---

BRIDGE-KEEPER-INTEGRATION-INTERNAL-0428-DONE
