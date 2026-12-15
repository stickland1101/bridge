# Bridge 内置 Lane 队列可行性调查（2026-12-16）

- 分支：`investigate/bridge-lane-queue-internal-20261216`（基于 `origin/beta` @ `d84b966`）
- 性质：只调查、不实现；结论供后续实现分支立项参考。
- 背景：现行 lane 并发靠外部 keeper 每 15 分钟轮询计数、补派到 13（并发带 8–18），
  轮内任务结算后槽位空出来却要等下一轮才补，存在 undershoot。
  本调查回答：bridge 本身能不能支持「任务先入队、按空位自动派发补位」的 lane 队列，
  队列计数/深度/上限怎么定，空位感知与回填触发怎么复用现有机制。

## 0. 结论速览

1. **能做，且不需要新存储、不需要新调度算法。** bridge 里已经有三件现成的队列原语
   （跨进程 FIFO 票据队列、执行端会话槽位队列、sched 的 `queue` 决策短等），
   缺的只有一层「持久任务队列 + 空位驱动的派发器」。
2. **推荐落点：控制面（dash 所在主机）的常驻进程内**，新增 `bridge laneq` 子命令
   （与 `bridge queue` 并列），复用 router 健康探测 + sched 决策 + dispatch 幂等账本。
   不要放执行端（执行端只管自己的槽位，也看不见全局任务），不要放 relay
   （relay 是纯转发，无任务语义）。
3. **推荐深度上限：`max_depth = 2 × 目标并发`（目标 13 → 26），并设硬顶拒绝。**
   超限返回明确错误（429 语义），由提交方（keeper/上层）保留待派清单重试；
   票据 TTL 建议 30–60 分钟，到期自动出队并写账本。
4. **回填触发：派发器 tick（2–5s）主动探健康为主，turn_end/session 释放事件为辅。**
   tick 里直接读执行端健康里的 `free_sessions`/`queued` 字段，空位出现后
   秒级补位，相比 keeper 的 900s 轮询快两个数量级。
5. **改动量：最小可用版约 1.5–2k 行核心代码 + 同量级测试**（分阶段见 §7）。
   第一阶段甚至可以不建 codeg 会话、只发「派发许可」，让 keeper 仍负责建会话，
   只把「计数 + 时机」内化进 bridge——改动最小、先消 undershoot。

## 1. 现行派发链（证据）

```
codeg-server ──acp_connect──▶ pi-acp ──spawn──▶ bridge shim            (pi 原生路径)
                                          └──▶ acp-remote               (custom agent 路径)
                                                 │ sched.Decide (internal/sched/decide.go)
                                                 │ preflight (准入/资源门)
                                                 ▼
                                          bridge relay (控制面转发)
                                                 ▼
                                          bridge serve (执行端, internal/server)
                                                 └─ session 槽位 + 动态容量 (capacity.go)
```

- shim 是 codeg 侧 `PI_ACP_PI_COMMAND` 的落点（`cmd/bridge/shim.go`，
  `resolveSchedRoute`）：先问 `sched.Decide`，`mode=queue` 时以 1s 节奏
  重问，直到 `WaitFor` 到期（policy 默认 `queue_wait_s=30`，
  `internal/sched/policy.go`；另有冷却剩余等 `WaitSeconds` 覆盖），
  仍不可用则软亲和回落本地，strict 时明确失败（`SCHED-QUEUE-TIMEOUT`）。
- acp-remote 是 custom agent 的落点（`cmd/acp-remote/`），带连接期排队 +
  延迟绑定（`deferred.go`）：无租约时先在本地替 codeg 应答 ACP 握手，
  prompt 留在可重放 stdin 日志里，拿到租约后再绑定到真实执行端。
  默认排队预算 10 分钟（`dispatchWaitDefault`，`BRIDGE_DISPATCH_WAIT` 可调）。
- keeper 不在本仓：`docs/lane-notify-inbox.md` §8 明说 keeper/supervisor
  是 Muse 侧 cron，只按约定收件箱工作；派发计数/补派逻辑不在 bridge 内。

## 2. 已有的三件队列原语（现状盘点）

| 原语 | 位置 | 语义 | 关键限制 |
|---|---|---|---|
| 跨进程 FIFO 票据队列 | `internal/taskqueue` | `bridge exec -wait` 与 acp-remote 连接期排队共用；JSON 文件 `~/.local/state/bridge/exec-queue.json`（0600）+ flock；按 Priority 降序→入队时间升序；只有**队首**能跑预检；票据含 trace/PID/StartTicks/EstMB/Want/Agent/Priority/DeadlineMS | ①**无深度上限**，无拒绝/背压；②票据靠等待进程 PID 存活，进程死票即亡，**不是持久任务**；③只有队首准入，acp-remote 再准入周期 15s（`BRIDGE_DISPATCH_RECHECK`），多个空位也只能串行回填；④只存在于控制面本机文件，不跨机 |
| 执行端会话槽位队列 | `internal/server/server.go`（`slotWaiter`/`tryAcquireSessionSlot`/`releaseSession`） | 已派发会话在执行端等槽：禁止插队、槽位直接移交队首；健康里暴露 `queued`、`session_queue_wait_s`；pump 侧认 `queued:N` Welcome 并继续等待（`internal/sessionclient/pump.go`） | ①`-session-queue-wait` **默认 0 = 不排队直接忙拒绝**（`cmd/bridge/serve.go`）；②sched/router 在派发前就把饱和后端过滤掉（`CandidatesFor` 不含饱和后端，另有 `QueuedCandidatesFor` 只作解释），执行端队列实际只在「探测后槽位被抢」的竞态时才生效；③队列是内存态，执行端重启全丢 |
| sched `queue` 决策 | `internal/sched/decide.go`（`DecisionQueue`/`WaitReason` 等 20+ 原因码） | 本地进程内短等：shim 以 1s 节奏重问 Decide，默认总窗 30s | 进程内、短窗；超时即回落本地或失败；无法表达「等几十分钟的任务队列」 |

三件原语共同结论：**bridge 有「等待」能力，但没有「任务队列」**。
等的是「已经在途的连接/进程」，不是「尚未派发的作业」。这正是外部 keeper
存在的结构性原因。

派发侧还有两块现成基础设施可复用：

- **幂等账本** `internal/dispatch`（`dispatches.jsonl`，append-only + flock）：
  同一 `dispatch_id` 最多一行未终结的 `started`，第二份 claim 返回已有行，
  完成收据不可变；这就是「派发锁/去重」的现成实现（背景双派撞车 719/707 即由此解决）。
- **动态容量** `internal/server/capacity.go`：有效会话上限由 `MemAvailable`
  与 cgroup 余量推导（`-max-sessions` 只是硬顶），健康接口
  （`internal/server/server.go` health）输出 `free_sessions`、`queued`、
  `max_sessions_cap` 等——**队列派发器需要的「空位计数」已经现成**。

## 3. 状态存储与重启恢复（现状）

- 全仓无 SQLite（`rg sqlite` 无命中）：状态一律是 JSON 文件 / JSONL，
  flock 串行化、0600 权限。实例：`leases.json`（sched 租约，
  `internal/sched/lease.go` Store）、`affinity.json`（会话亲和，`affinity.go`）、
  `dispatches.jsonl`/`receipts.jsonl`（`internal/dispatch`）、
  `exec-queue.json`（`internal/taskqueue`）、`tasks.jsonl`（任务生命周期日志）。
- 执行端会话纯内存：断线靠 grace + resume token（`internal/server/session.go`），
  acp-remote 把 resume state 落盘以便下次 `acp_connect` 续连
  （`cmd/acp-remote/resume_state.go`）；执行端进程重启 = 会话全丢。
- 调度状态（租约/亲和/在途预留 `InflightTTL=60s`）落盘可恢复，重启后按
  TTL/过期时间自然收敛；派发账本重启不丢。
- **对 lane 队列的含义**：新队列应沿用同一套范式——单 JSON 文件 + flock +
  原子写，重启后重放未派发部分的票据；已派发未确认的任务按账本的
  `unknown` 语义处理（先自查、不盲重发），不新发明存储。

## 4. Lane 队列设计（推荐方案）

### 4.1 落点：控制面常驻派发器 `bridge laneq`

- 位置：控制面（与 dash/relay 同机），新增子命令 `bridge laneq serve|enqueue|list|cancel`，
  与现有 `bridge queue list`（只读票据）并列。理由：
  - 只有控制面同时看得见全部执行端健康、sched 策略与 codeg 本地 API；
  - dash 是只读面板（`cmd/bridge/main.go` 明示），把写派发塞进 dash 会污染其契约；
  - 执行端/relay 都不适合持有全局任务队列。
- 存储：新文件 `~/.local/state/bridge/lane-queue.json`（0600 + flock），
  或扩展 `taskqueue` 包加「持久任务票」模式。二选一倾向**新包 `internal/lanequeue`**，
  因为持久任务的存活判定（TTL + 显式取消）与等待进程 PID 存活完全不同，
  复用同一结构体只会互相污染。

### 4.2 接口（最小集）

```
enqueue  {dispatch_id, agent_type, working_dir, prompt_ref/taskbook,
          model?, priority, deadline_ms, est_mb}
       → {ticket_id, position, depth, state: queued}
list     → 各票状态（queued / granted / dispatched / expired / cancelled）
cancel   {dispatch_id | ticket_id} → 写账本 abandoned，出队
（内部） grant: 派发器在有空位时把队首标记 granted 并（阶段二）直接派发
```

- `dispatch_id` 为幂等键：enqueue 时对 `internal/dispatch` 账本做 claim
  （已有实现，check-then-claim 同一 flock），重复提交返回原票，不双派。
- 票据字段除现票据队列外必须新增：`prompt_ref`（任务书路径/内联 prompt 引用）、
  `working_dir`、`agent_type`、过期时间。**不存任何凭据**（见 §6）。

### 4.3 深度/上限与背压

- **建议上限 = 2 × 目标并发**（目标 13 → 深度 26），依据：
  队列深度的作用是吸收「轮内结算的尖峰 + 派发器 tick 间隔内的空位波动」，
  不是无限囤积任务。2 倍目标值足以覆盖一个完整并发带（8–18）的翻转，
  又不会让过期票据堆积到难以处置。
- 参数化：`laneq.max_depth`（默认按目标并发×2），另设绝对硬顶（如 512）防配置写错。
- 超限即拒绝：enqueue 返回明确错误（含当前深度与建议重试间隔），
  提交方（keeper/上层）自己保留待派清单——**背压在入口，不在队列内部**。
  这与 taskqueue 现行「无上限、默默堆积」形成对比：后者在真实流量下从不触发，
  一旦上层失控就是无界堆积。
- 单票 TTL 建议 30–60 分钟（可配）：排队超过 TTL 自动出队写账本，
  避免「僵尸任务在凌晨三点突然全部派发」。

### 4.4 与 codeg conversation 的关系：派发时建，不入队时建

这是本设计最关键的判断，证据链如下：

- codeg `/acp_connect` 有 **60s 固定握手上限**（`docs/codeg-old-session-restore.md`、
  `deploy/codeg-adapter-noresume.sh`、`cmd/acp-remote/deferred.go` 头注均有实证）；
  入队即建会话、干等数十分钟，必然撞 60s 空壳 `cancelled`（external_id=NULL）。
- acp-remote 的延迟绑定已经证明了正确解法：本地先应答握手、拿到租约再绑真实会话。
  但那是「连接已建立」后的连接期队列，不是任务队列；且 shim（pi 原生路径）
  没有这套机制，30s 窗口一过就回落/失败——**这正是 undershoot 在 pi 路径上的结构性来源**。
- 因此 lane 队列入队只存任务规格，**conversation 在派发时刻才经 codeg API 创建**
  （`acp_connect {agentType, workingDir, sessionId}` + 随后发 prompt；
  repo 内 `internal/agents/pinspec.go` 已核实其参数面，
  `internal/agents/codeg.go`/`internal/sched/codegapi.go` 已有 token 发现与调用骨架）。
- 附带好处：入队时不建会话 → 不占 codeg 连接、不占执行端槽位、
  keeper 数连接的口径不用改；取消队列任务不需要 disconnect 收尾。

### 4.5 内存门 / 网关探针放哪

- 派发器**不自创准入逻辑**，直接复用现有两层：
  1. router 层：`CandidatesFor`（健康 + 饱和过滤 + 资源适配）结果非空 = 远端有可派空位；
  2. sched 层：`Decide` 的 `execution_slot`/`resource_pressure_*` 等原因码 = 暂缓理由。
- 等于把 shim 的 `resolveSchedRoute` 重问循环从「单连接短等」升级为
  「队列派发器长等」，准入口径与现行派发完全一致，不会派到不该派的地方。

## 5. 回填触发机制

三路取舍：

| 触发源 | 现状 | 评价 |
|---|---|---|
| 派发器 tick 主动探测 | router 健康有缓存（`HealthTTLS` 默认 30s，`internal/router/router.go`），`Invalidate` 可强制重探；acp-remote 已有「队首批量 Invalidate 后重探」先例 | **作主触发**：tick 2–5s + 每 tick 对目标后端 Invalidate，空位感知延迟 ≈ tick + 一次探测（约 2–9s），比 keeper 900s 快两个数量级；实现最简单、无新协议 |
| turn_end / session 释放事件 | 执行端 `releaseSession`（`internal/server/server.go:703`）在执行端本地移交槽位；turn 结束在控制面以 tasklog/账本 receipt 形式可见 | 作辅触发：派发器 tail 账本 `turn_end`/`receipt` 事件做即时唤醒，省一个 tick 的延迟；但控制面看不到 relay 转发的逐帧事件，需新增跨机通知，不值得单独为此建协议——tick 已够 |
| `lane_notify` 收件箱事件 | `docs/lane-notify-inbox.md`：一事件一文件、seq 单调的目录约定，读者是 keeper/主会话 | **不作触发源**：它是给人/keeper 看的通知面，无派发语义；且 `lane_notify` 工具本身在 harness 侧，不在 bridge 进程内。至多把队列状态变化以同格式落一份做可观测 |

推荐：**tick 为主（5s），账本 turn_end 事件唤醒为辅（P1 再加）**。
注意 tick 探测必须先 `Invalidate` 健康缓存，否则默认 30s TTL 会把感知延迟吃回来。

另需注意回填速率反例：现行 taskqueue「只有队首准入」在多空位同时释放时
是串行回填（每票之间隔着预检/握手）；lane 派发器应按「空位数」批量放行
（free_sessions 之和为 N 就放 N 票），并沿用 sched 在途预留防超派
（`ReserveInflightMB`/`InflightTTL` 先例即为此设）。

## 6. 风险与注意

| 风险 | 证据/说明 | 处置 |
|---|---|---|
| 凭据能力绑定时机 | cred 租约 env（`BRIDGE_CRED_*`）在 serve/shim 启动时注入进程环境，租约可轮换/过期（`cmd/bridge/cred.go`，sched 已有 `lease_expired/expiring` 等原因码） | **能力在派发时（spawn 时）从当前租约重新解析，严禁在入队票据里存能力快照**——存了既泄密又过期 |
| folder/workdir | `acp_connect` 的 workingDir 决定远端 cwd（`internal/agents/spec.go`、`docs/acp-remote-sync-cwd-fix.md`）；router 另有 adapter roots 准入 | enqueue 时校验目录存在 + roots 准入，派发时复检一次（目录可能在排队期被删/改名） |
| 模型默认 | `acp_connect` 参数面只有 `{agentType, workingDir, sessionId}`，无模型、无连接级 env（`internal/agents/pinspec.go` 核实结论）；pin 靠 spec 变体通道 | 票据只存 agent_type；模型由该 agent 的注册 spec 在派发时决定。若需「按任务选模型」，须走 pin-variant 式 spec 生成，不是改队列能解决的（见 §8 新问题） |
| 僵尸 lane 回收 | reap 只扫 codeg 连接/adapter 进程（`internal/sched/reap.go` `ReapCodegAdapters`，由 `bridge sched reap` 手动触发），扫不到纯队列票据 | 票据 TTL + enqueue 时账本 claim 双保险：过期自动出队；已派发未确认走账本 `unknown` 自查，不盲重发 |
| 过期/取消语义 | 现 taskqueue 靠 PID 存活隐式出队，无显式取消 | 新队列提供显式 `cancel`（写账本 abandoned）；TTL 到期与显式取消汇合到同一出队路径 |
| 重启恢复 | 执行端会话纯内存、重启全丢；控制面账本落盘不丢 | 队列文件重放未派发部分；grant 后未 accepted 的按 unknown 处理（先查 codeg 连接表，再决定重发与否） |
| 计数口径漂移 | acp-remote 延迟绑定期间 codeg 侧已有连接但执行端无会话 | lane 队列以执行端 `free_sessions`/`queued` 计数，不以 codeg 连接数计数；keeper 若保留，只数队列深度+执行端会话 |

## 7. 改动量与分阶段建议

### 阶段一（最小可用：队列 + 回填触发，先不自建会话）

- `internal/lanequeue`：持久票据队列（enqueue/list/cancel/TTL/深度上限/幂等 claim）
- `cmd/bridge/laneq.go`：`enqueue|list|cancel|serve` 子命令；serve 内含派发器 tick
- 派发器只做：探空位 → 按空位数 grant 票据（写状态 + 可选 lane_notify 格式通知文件）
- keeper 改为：提交意向走 enqueue，轮询/被通知后按 grant 建会话（建会话仍在 codeg 侧）

体量约 **800–1.2k 行实现 + 800–1k 行测试**。收益：计数与补位时机内化，
underscore 由 900s 收敛到秒级；不碰 codeg API 与会话语义，风险最低。

### 阶段二（bridge 直派）

- codeg 派发客户端：复用 `agents.CodegRegistrar`/`sched.CodegHTTPAPI`
  的 token 发现与 post 骨架，新增 `acp_connect` + prompt 发送
- grant 时直接建 conversation 并发 prompt，keeper 退出派发路径
- 账本 turn_end 事件唤醒优化 tick 延迟

增量约 **600–900 行实现 + 测试**。主要风险在 codeg API 面（prompt 发送通道
repo 内无现成客户端，需先实测验证）。

### 阶段三（可选）

- dash 只读展示队列深度/等待时长；优先级老化（防低优先饿死）；
  grant 失败自动重入队策略。

**优先级建议：先做阶段一。** 它单独就能消掉 undershoot（补位从 15 分钟变为秒级），
且阶段二的三块风险（codeg 建会话 API、模型参数面、凭据绑定）与队列本身完全解耦，
可以独立验证后再合。

## 8. 新问题

调查中发现以下问题，均建议另行立项跟踪，不在本分支处理：

1. **两条派发路径队列语义不一致。** acp-remote 路径有连接期排队 + 延迟绑定
   （默认 10 分钟、票据队列、15s 再准入），shim（pi 原生）路径只有 30s 短等后
   回落本地/失败。同一集群里两种 agent 的排队能力天差地别，keeper 计数时
   无法区分「在排队」与「已丢失」，这是 undershoot 的结构性根源之一。
   阶段一落地后应评估让 shim 路径也接入同一票据队列（至少把 `queue_wait_s`
   与 60s 握手上限的关系写清：30s 默认值卡在 60s 之下并非偶然）。
2. **taskqueue 无深度上限且队首串行准入。** `internal/taskqueue` 的 Enqueue
   无任何上限检查；1s tick + 队首独占 + 15s 再准入意味着空位批量释放时
   回填速率被串行化。任何新队列都应从此吸取教训（上限 + 按空位数批量放行），
   现有队列本身也建议补上限与背压（独立小改即可）。
3. **`acp_connect` 无模型/连接级 env 参数面。** 已由 pin 通道核实
   （`internal/agents/pinspec.go`）：按任务选模型只能靠生成 spec 变体，
   成本与回收复杂度远超「加个字段」。lane 队列若未来要支持 per-task 模型，
   需先在 agents 层建变体工厂，不能指望队列票据带个 model 字段就生效。
4. **执行端槽位队列默认关闭且被上层绕过。** `-session-queue-wait` 默认 0，
   且 sched/router 派发前已过滤饱和后端，执行端 `slotWaiter` 实际很少被用到；
   但其「禁止插队 + 槽位直交队首」的实现是现成的正确语义来源，
   lane 派发器的批量放行逻辑应与之对齐，避免控制面与执行端两层各自为政。
5. **keeper 计数口径与队列口径不一致的隐患。** keeper 按「codeg 连接/会话数」
   补派到 13，而真实容量在执行端 `free_sessions`（动态容量随内存浮动）。
   若直接在现行 keeper 上调窗口/缩短轮询，只会把 undershoot 换个地方复现；
   必须以执行端健康字段为准，这也是阶段一「计数内化」的核心价值。
