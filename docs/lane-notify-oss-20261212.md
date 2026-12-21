# Lane 主动传消息：开源横向调研（LANE-NOTIFY-OSS-20261212）

- 分支：`fix/lane-notify-oss-20261212`（从 `main@180310b` 切出）
- 隔离目录：`/work/bridge-lane-notify-oss`
- 会话临时目录：`/tmp/lane-notify-oss-oss-200012/{fetch,tools}`
- 核验时间：2026-12-11 20:00–20:20 UTC（宿主 `f3e54d54e0d9`，可用磁盘 104G）
- 性质：**只调研**。未改任何代码、未动部署、未推 CNB。
- 方法：`git ls-remote`／GitHub REST API（许可证/star/最后 push）＋仓库内文档原文（`raw.githubusercontent.com`）＋官方文档站 HTML 抽取正文。凡未取到原文的，记入文末「未核实清单」，不写推测。

> 约束基线（对照用）：lane 是 Pi agent，跑在 Colab 租约（中位存活约 20 分钟），经 bridge relay（wss）连控制面 codeg（ACP）；主会话在 Muse VM，只能 SSH 轮询控制面；今天 lane→控制面只有 MCP 读接口，无控制面 SSH 密钥；Muse 侧无文档化 inbound；最后一公里是 keeper/supervisor cron 轮询。

---

## 1. 项目清单表

| # | 类别 | 项目 | 仓库 | 许可证 | 成熟度（2026-12-11 核实） |
|---|------|------|------|--------|--------------------------|
| 1 | 1 协议推送原语 | Agent Client Protocol (ACP) | `agentclientprotocol/agent-client-protocol` | Apache-2.0 | ★4,861；最后 push 2026-12-11；`docs/protocol/v1` 已成体系，远程传输仍在 RFD |
| 2 | 1 协议推送原语 | Model Context Protocol (MCP) | `modelcontextprotocol/modelcontextprotocol` | NOASSERTION（规范仓，非代码仓） | ★9,891；最后 push 2026-12-11；已有 `2024-11-05`…`2026-07-28` 多版规范 |
| 3 | 1 协议推送原语 | Agent2Agent (A2A) | `a2aproject/A2A` | Apache-2.0 | ★26,928；最后 push 2026-12-11；`specification/a2a.proto` 为 1.0 形态（含 `tenant`、`protocol_version`） |
| 4 | 2 编排器回调/事件 | Temporal | `temporalio/temporal` | MIT | ★25,021；最后 push 2026-12-11；workflow message passing（Signal/Query/Update）文档完整 |
| 5 | 2 编排器回调/事件 | LangGraph | `langchain-ai/langgraph` | MIT | ★46,192；最后 push 2026-12-11；checkpointer / interrupts / event streaming 均为正式能力页 |
| 6 | 3 轻量消息流 | NATS JetStream | `nats-io/nats-server` | Apache-2.0 | ★21,422；最后 push 2026-12-11；文档含 Streams/Consumers 完整字段表 |
| 7 | 3 轻量消息流 | Redis Streams | `redis/redis` | NOASSERTION（Redis 源可用许可，非 OSI） | ★78,003；最后 push 2026-12-11；`XACK`/`XAUTOCLAIM` 命令文档为权威源 |
| 8 | 4 CI/任务回调 | GitHub Actions + Checks API | `docs.github.com`（`/rest/checks/runs`、workflow commands） | 文档（非 OSS 仓库） | 文档现行版（`X-GitHub-Api-Version: 2026-03-10`） |
| 9 | 5 沙箱控制面回调 | E2B | `e2b-dev/E2B` | Apache-2.0 | ★15,209；最后 push 2026-12-09；沙箱生命周期 webhook 为正式文档页 |
| 10 | 6 邮箱/IM 信箱先例 | HumanLayer（远程 daemon + Slack 任务更新） | `humanlayer/humanlayer` | Apache-2.0 | ★13,031；最后 push 2026-12-06；README 自述含 `riptide-pi-extension`（把 Pi 会话镜像出去） |

---

## 2. 逐项目：机制与不适合点

### 2.1 ACP：`session/update` 通知 + `subagent_update` + `session/load|resume`

**来源**
- `https://github.com/agentclientprotocol/agent-client-protocol/blob/main/docs/protocol/v1/transports.mdx`
- `.../docs/protocol/v1/overview.mdx`
- `.../docs/protocol/v1/prompt-turn.mdx`
- `.../docs/protocol/v1/subagents.mdx`

**核实到的机制**
1. 推送原语是 JSON-RPC **notification**：`session/update`，其 `params.update.sessionUpdate` 是判别字段（`plan`、`agent_message_chunk`、`tool_call`、`notice`、`session_message`、`subagent_update`…）。overview 原文：`Agent → Client: session/update notifications for progress updates and user-facing notices`。
2. **子 agent 向父级汇报是协议内建能力**：`subagents.mdx` 原文——父会话上发 `subagent_update` 宣告子会话（外层 `sessionId` 是父，`update.sessionId` 是子），`state` 整体替换（可表达 running/idle），"Updates are ordered within each session"；"A child has one parent"。子 agent 的具体产物仍走**子会话自己的** `session/update`。
3. **没有 id、没有 ack、不进重放**：`prompt-turn.mdx` 关于 `notice` 的原文——`Notices have no ID or Agent-managed lifecycle. Each occurrence is an independent live event, not conversation history, and SHOULD NOT be included in session replay.` 以及 `Advertising support does not acknowledge delivery or guarantee display of an individual notice.`；断线后若条件仍成立，Agent `MAY` 重新发一条新 notice。
4. **断线补历史靠客户端主动拉，不靠服务端补发**：`session/load`（`loadSession` 能力）带**历史重放**恢复会话；`session/resume` 是"Resume an existing session **without replaying**"（`agentCapabilities.sessionCapabilities.resume`）。即：事件不丢的前提是"会话状态在 Agent 侧持久 + 客户端重连后 load"。
5. **传输层面只有 stdio 是正式定的**：`transports.mdx` 原文 `The protocol currently defines one transport mechanism ... stdio`；远程 Streamable HTTP 仍在 `rfds/streamable-http-websocket-transport`；`Custom transports` 允许实现方自定（bridge relay 属此类）。

**不适合我们的点**
- 20 分钟租约：ACP 的"不丢"依赖会话持久化 + 重连 `session/load` 重放。lane 进程随租约死掉后，内存里的 session 和未送达 update 一起消失，`session/load` 无处可读；协议本身**没有任何 ack/重传/去重 id**，`notice` 明确说"可能没收到，MUST 当作没收到处理"。
- Muse 侧无 inbound：ACP 是 agent↔client 的**双向长连接**，主会话不直连 lane，靠 relay + codeg；ACP 没有"第三方只读订阅"的角色。
- lane 无控制面写权限：ACP 的 `session/update` 走已建立的连接（relay），不需要 lane 有网络入站，这一条**恰好不冲突**——可借鉴处就在这里（复用已建立的出站连接，而不是新开反向通道）。
- relay allowlist：`subagent_update` 属 ACP 内建会话事件，不需要新增工具声明，比"新增 MCP 工具"更贴合 `internal/relay/policy.go` 的 tools/domains 白名单模型（不新增域名）。

### 2.2 MCP：notifications / subscriptions / MRTR（eliitation、sampling）

**来源**
- `.../docs/specification/2026-07-28/basic/index.mdx`
- `.../basic/patterns/mrtr.mdx`
- `.../basic/patterns/subscriptions.mdx`
- `.../basic/transports/index.mdx`

**核实到的机制**
1. `index.mdx`：`Notifications are sent from the client to the server or vice versa, as a one-way message.` `The receiver MUST NOT send a response.` `Notifications MUST NOT include an ID.` —— 即**无 id ⇒ 无去重键、无应用层 ack**。
2. 服务端→客户端的"主动事件流"唯一正式形态是 **`subscriptions/listen`**：一个长连接请求，之后每个通知在 `_meta["io.modelcontextprotocol/subscriptionId"]` 里带上**发起它的那个 JSON-RPC 请求 id** 以便多路分解；流断了客户端 `MUST` 重新发 `subscriptions/listen` 重建（不补发断档期事件）。
3. `mrtr.mdx`（2026-07-28 新增，breaking change）：`Servers MUST send server-to-client requests (such as roots/list, sampling/createMessage, or elicitation/create) using the MRTR pattern. The previous pattern of server-initiated requests is no longer supported.` —— 即 elicitation/sampling 现在是**请求-响应式**（有 id、有响应、可超时），而不是服务端单方面推。
4. `index.mdx`：`The Model Context Protocol (MCP) is a stateless protocol: all the information needed to process a request is contained in the request itself.`

**不适合我们的点**
- 20 分钟租约 + 不丢：`subscriptions/listen` 明确要求断线后客户端重发，断档期事件不补；通知无 id ⇒ 消费侧无法去重。要靠 MCP 做到"消息不丢"必须自己加持久层。
- lane 无控制面写权限：MCP 是"服务端被调用"模型，lane 作为客户端要主动上报，仍得先有一个被调用的入口或一条长连接——回到 relay。
- relay allowlist：新增 MCP 工具要过 `internal/relay/policy.go` 的 `Declaration.Tools`（未声明的工具一律拒绝），成本高于复用现有 `session/update`。
- 真正可借鉴的是**形状**：`subscriptionId`（把通知关联到发起请求）+ `_meta` 自带关联键 —— 对应我们的"lane_id + marker 作为去重键"。

### 2.3 A2A：TaskStatusUpdateEvent + SSE 重订阅 + pushNotificationConfig

**来源**
- `https://github.com/a2aproject/A2A/blob/main/specification/a2a.proto`
- `https://a2a-protocol.org/latest/topics/streaming-and-async/`

**核实到的机制**
1. 任务状态推送是一等事件：`message TaskStatusUpdateEvent { task_id; context_id; TaskStatus status; metadata }`，产物用 `TaskArtifactUpdateEvent { artifact; append; last_chunk }`。`Task.status` 是持久状态（含 `INPUT_REQUIRED` 等中断态），不是一次性通知。
2. 两条投递路径：
   - **在线**：`rpc SubscribeToTask(...) returns (stream StreamResponse)`（SSE）。文档原文：`If a client's SSE connection breaks prematurely while a task is still active, the client is able to attempt to reconnect to the stream using the SubscribeToTask RPC method.` —— 重连即重订阅，**事件源是服务端持久 Task，不是内存队列**。
   - **离线**：`/tasks/{task_id}/pushNotificationConfigs`（POST/GET/DELETE）配置 webhook 回调；`message AuthenticationInfo { scheme; credentials }` 注释原文 `Defines authentication details, used for push notifications.`；文档另有 `Client Webhook Receiver Security`、`Example Asymmetric Key Flow (JWT + JWKS)` 两节，用于 webhook 的真实性校验。
3. 消息有创作者生成的稳定 id：`string message_id ... REQUIRED ... This is created by the message creator.`；另有 `context_id`/`task_id` 用于关联。`AgentInterface` 带 `protocol_version` 与 `tenant`（多租户路由）。
4. 与我们的仓库现状咬合：`internal/a2aserver/doc.go` 自述已实现 `A2A 1.0（JSON-RPC + SSE）`、`contextId ↔ ACP session`、`Task ↔ 一个 ACP turn`、`SubscribeToTask / GetTask reconnect`、`Terminal tasks are never restarted`；`internal/a2a/doc.go` 自述 `TaskStore` 为 `a2asrv/taskstore.Store`，控制面有 `FileTaskStore` 持久实现。

**不适合我们的点**
- 20 分钟租约：A2A 的"不丢"建立在 **Task 状态在服务端（执行端 a2a server）持久**。租约一死，执行端 TaskStore 跟着没了；只有控制面侧的副本还在，而那份副本的更新本身就依赖最后一次成功投递。
- Muse 侧无 inbound：`pushNotificationConfig` 要求**接收方有可达 webhook**。Muse VM 不可入站 ⇒ 这一半机制在我们这里不可用（除非把 webhook 指向控制面，再由控制面转发——但那还是控制面轮询/推送给我们）。
- lane 无控制面写权限：`SubscribeToTask` 是控制面作为客户端来订阅，lane 不需要写权限——方向是对的；但需要控制面**保持在线订阅**，否则断档期只能靠 `GetTask` 重读。
- relay allowlist：A2A 需要 lane 侧起 HTTP/JSON-RPC 服务（`internal/a2aserver` 已有），这属于"执行端对**控制面**开放端点"，与 relay 只转发 ACP 的现状有落差，需评估是否新增域名/端口声明。
- 结论：A2A 是**语义最贴近**的一类（task 状态 + 重订阅 + 认证回调），但它假设"执行端可持久、接收端可入站"，两条我们都不满足。

### 2.4 Temporal：Signal/Update + Activity Heartbeat

**来源**
- `https://docs.temporal.io/develop/python/message-passing`
- `https://docs.temporal.io/workflow-execution/message-passing`
- `https://docs.temporal.io/encyclopedia/detecting-activity-failures`

**核实到的机制**
1. Workflow 是"有状态服务"：入站消息分 **Query / Signal / Update**（`A Workflow can act like a stateful web service that receives messages: Queries, Signals, and Updates.`），由 handler 处理并可返回值；Signal 是"发后不管"、Update 可等待结果。
2. Activity 用 **Heartbeat + Heartbeat Timeout** 上报进度：heartbeat 可携带自定义进度信息，若重试可读回；文档原文：`Tip We strongly recommend setting a Start-To-Close Timeout. The Temporal Server doesn't detect failures when a Worker loses communication with the Server or crashes.` —— 即**执行端崩溃靠超时判定，不靠执行端主动上报"我死了"**。
3. 状态全部落在服务端（Event History / Workflow 状态），worker 是无状态的、可随时换。

**不适合我们的点**
- 20 分钟租约：Temporal 的心跳模型**正好对应我们的租约**——但它要求有一个**常驻的 Temporal 服务**持有 workflow 状态。我们引进它等于新增一个有状态服务（DB + 调度器），对"改动尽量小"是反的。
- Muse 侧无 inbound：Temporal 客户端要连 Temporal 前端（gRPC），Muse → 控制面只能 SSH 轮询；把 Temporal 暴露给 Muse 不可行。
- lane 无控制面写权限：lane 只能"被调用"，无法作为 Temporal worker 向服务端 ack/心跳。**但心跳语义可抄**：lane 每 N 秒更新一次"我还活着 + 当前里程碑"的记录（走它已有的出站连接），控制面用"最近心跳时间 + Start-To-Close 式超时"推断 BLOCKED，而不是靠扫转录猜。

### 2.5 LangGraph：checkpointer + interrupt + event streaming

**来源**
- `https://docs.langchain.com/oss/python/langgraph/event-streaming`
- `https://docs.langchain.com/oss/python/langgraph/checkpointers`
- 事件流文档页（`Capabilities` 分组：Persistence / Checkpointers / Fault tolerance / Streaming / Event streaming / Interrupts）

**核实到的机制**
1. **checkpointer** 持久化图状态（每步一个 checkpoint），因此进程崩溃后可从最后 checkpoint 恢复；`interrupts` 是"图内暂停等人工输入"，恢复靠 checkpoint + resume，而不是靠"重跑"。
2. **event streaming** 是编排器侧的统一事件投影层：`stream.messages / stream.values / stream.subgraphs / stream.interrupts / stream.extensions`，"Multiple consumers can read these projections concurrently"，且"Reading `stream.messages` does not consume events needed by `stream.values`"；底层的 `stream_mode` 含 `updates / values / messages / custom / checkpoints`，其中 `custom` 由节点主动写（`get_stream_writer()`）。
3. 关键设计：事件是**从已持久化的 checkpoint 投影出来的**，不是独立的、可能丢的消息总线；`Resume after an interrupt` 是单独能力页。

**不适合我们的点**
- 20 分钟租约：checkpoint 在**编排器侧**（我们的对应物是控制面 codeg）。lane 崩溃后"续跑"要靠重放 checkpoint，而我们的 lane 是"一次租约一次任务"，重跑成本高且不可幂等（transcript 会断）。
- Muse 侧无 inbound：LangGraph 的事件流是**同进程/同服务**的 Python API（`client.runs.stream`）；跨机订阅要走 LangGraph Server 的 HTTP/SSE，Muse 侧仍需出站到控制面 → 还是轮询。
- lane 无控制面写权限：`get_stream_writer()` 只能在**同一张图**里写；lane 不在控制面的图里，无法直接写这个流。
- 可借鉴：**"投影 vs 总线"**的判断——我们不该造消息总线，而应把"lane 状态"做成控制面已有存储（DB/转录）里的一个**可投影字段**，主会话读投影即可（这也解释了为什么"蹭转录"不是脏路子，而是方向对了、只是投影没建好）。

### 2.6 NATS JetStream：`Nats-Msg-Id` 去重 + AckWait 重投 + 持久 consumer

**来源**
- `https://github.com/nats-io/nats.docs/blob/master/nats-concepts/jetstream/streams.md`
- `.../nats-concepts/jetstream/consumers.md`
- `.../using-nats/jetstream/model_deep_dive.md`

**核实到的机制**
1. 发布侧幂等：`JetStream support idempotent message writes by ignoring duplicate messages as indicated by the Nats-Msg-Id header.`（streams.md 亦述：`Streams support deduplication using a Nats-Msg-Id header and a sliding window within which to track duplicate messages.`）——**去重键由发送方给**，窗口内重复即丢弃。
2. 消费侧至少一次：`AckWait`＝"The duration that the server will wait for an acknowledgment ... If an acknowledgment is not received in time, the message will be redelivered."；`MaxDeliver` 上限，`-1` 为无限重投；`Backoff` 序列（`MaxDeliver=5, backoff=[5s,30s,300s,3600s,84000s]`）；`Durable` 消费者名让"客户端重连后 bind 回同一进度"（原文：`clients can have subscriptions bind to the consumer and resume until the consumer is explicitly deleted`）。
3. 更强的一致性：`AckSync()` "double-ack"，文档原文 `JetStream supports Exactly Once publication and consumption by combining Message Deduplication and double acks.`
4. 保留策略含 `WorkQueuePolicy`（一个消息被 ack 后即删），适合"任务队列"语义。

**不适合我们的点**
- 20 分钟租约：NATS 的"不丢"= **消息先落在 stream（服务端磁盘），执行端只是消费者**。我们的 lane 无法连 JetStream（无入站、无凭据、allowlist 只有 relay+少量域名），而且引进 NATS 服务器是新增部署组件（`不动部署`）。
- Muse 侧无 inbound：Muse 若要消费，需要主动 connect 到 NATS（出站），这在"只能 SSH 轮询控制面"的前提下不可行。
- lane 无控制面写权限：lane 发布消息需要 NATS 凭据 + 可达的 NATS 端点，两者都没有。
- 可借鉴：
  - **`Nats-Msg-Id` = 发送方生成去重键** → 我们的 `lane_id + marker` 天然就是它（例如 `sha256(lane_id|marker|status)`）。
  - **`AckWait` + `MaxDeliver`** → 控制面收下消息后回一个 ack；没 ack 就按固定间隔重投（在 lane 还活着的时间内），超过 `MaxDeliver` 交由 keeper 兜底。
  - **durable consumer 名** → "主会话的消费进度"应是一个持久游标（DB 一行），而不是每次扫全转录。

### 2.7 Redis Streams：PEL + `XACK` + `XAUTOCLAIM`

**来源**
- `https://redis.io/docs/latest/commands/xack/`（`redis-doc/commands/xack.md`）
- `https://redis.io/docs/latest/commands/xautoclaim/`（`redis-doc/commands/xautoclaim.md`）

**核实到的机制**
1. `XREADGROUP` 投递即入 **PEL（Pending Entries List）**；`XACK` 才把消息从 PEL 移除。xack.md 原文：`A message is pending ... when it was delivered to some consumer ... The pending message was delivered to some consumer but the server is yet not sure it was processed at least once.`
2. 租约式接管：`XAUTOCLAIM` 把"空闲超过 `min-idle-time` 的消息"转交给另一个 consumer，且 `claiming a message resets its idle time`，`only a single consumer can successfully claim a given pending message at a specific instant of time`；`JUSTID` 时**不增加投递计数**；反复失败的消息会累积高 delivery count，可监控。
3. 消息 id 是流内单调 id，天然可做游标（`0-0` 表示扫描完成）。

**不适合我们的点**
- 20 分钟租约：`XAUTOCLAIM` 的接管需要**另一个活着的 consumer 在场**（我们是 keeper cron，可扮演）；但如果消息在 lane 死前**从未 XADD 成功**，Redis 也救不了——"租约死时不丢已发消息"的边界就在"已发"二字上。
- Muse 侧无 inbound：Muse 消费需连 Redis（出站），与"只能轮询控制面"冲突。
- lane 无控制面写权限：lane 无 Redis 凭据。
- 可借鉴（本路最实用的两条）：
  - **PEL 语义 = "已投递未确认"是一个显式状态**，而不是"猜有没有送到"；对应我们：控制面收到即写一行 `delivered_at`，处理完写 `consumed_at`。
  - **min-idle-time 接管** = keeper 只接管"超过 N 秒没人确认"的消息，避免与还在跑的 lane 抢。

### 2.8 GitHub Actions / Checks：check run + `external_id` + job summary

**来源**
- `https://docs.github.com/en/rest/checks/runs`
- `https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-commands`

**核实到的机制**
1. 执行端（runner/CI）向控制面（GitHub）报告状态用 **POST `/repos/{owner}/{repo}/check-runs`**，字段含 `name`、`head_sha`、`status`（`queued|in_progress|completed|waiting|requested|pending`）、`conclusion`、`output{title,summary,text}`、`details_url`，以及 **`external_id`**——文档原文 `A reference for the run on the integrator's system.`（即"执行端自己的 id"，可用于幂等定位；API 本身**不**提供幂等键，重复 POST 会产生新 run，需要执行端保存返回的 `check_run_id` 再 PATCH）。
2. 认证是**平台签发令牌**：`GitHub App user access tokens` / `GitHub App installation access tokens`，权限 `"Checks" repository permissions (write)`；不是执行端自签 nonce。
3. **job summary 是"写到本地文件、由平台收集"**：`echo "{markdown content}" >> $GITHUB_STEP_SUMMARY`（`core.summary` 同类），文档原文 `You can set some custom Markdown for each job so that it will be displayed on the summary page of a workflow run.` —— 即执行端**不主动推**，而是写自己文件系统里的一个约定文件，平台在 job 结束时收集。

**不适合我们的点**
- 20 分钟租约：`GITHUB_STEP_SUMMARY` 那套的前提是"执行环境被平台托管、平台能读你的文件系统"。我们的 lane 在 Colab 租约上，控制面读不到 `/tmp`；这条**正好反面**：要抄的是"约定文件 + 收集器"，收集器得是 relay 侧而不是平台侧。
- Muse 侧无 inbound：Checks API 是 GitHub 收，Muse 再读 GitHub（出站），与"SSH 轮询控制面"同一形状 → **证明"轮询成品"是业界常态**，不是我们的临时凑合。
- lane 无控制面写权限：`Checks: write` 令牌不能下发给 lane（等于给它控制面写权限），违反最小权限。
- 可借鉴：
  - **`external_id` = 执行端本地 id**：让 lane 生成 `lane_id#attempt`，控制面按它 upsert（而不是 insert），天然幂等。
  - **状态机字段化**：`status`（进行中）+ `conclusion`（终态）两段式，正好补上"codeg 无 completed 状态"的缺口——不必新造状态机，抄这套字段名即可。

### 2.9 E2B：沙箱生命周期 webhook（签名 + delivery-id + 重试）

**来源**
- `https://e2b.dev/docs/sandbox/lifecycle-events-webhooks`

**核实到的机制**
1. 事件源在**平台侧**：沙箱 `created / killed` 等生命周期事件由平台向注册的 webhook 投递（`Webhook management: Register / List / Get / Update / Delete`）。
2. 请求头：`e2b-webhook-id`（哪个 webhook 配置触发）、**`e2b-delivery-id`（`Unique ID for the delivery attempt. A new value is generated for each retry of the same event`）**、`e2b-signature-version`（当前恒为 `v1`）、`e2b-signature`（验真）。
3. 重试与幂等，文档原文：`E2B attempts each delivery up to 3 times in total`；`Because a delivery can be retried, the same event may be delivered more than once. Make your webhook handler idempotent and use the event id field in the payload to deduplicate deliveries you've already processed.`
4. 事件类型含 `sandbox.lifecycle.created`、`sandbox.lifecycle.killed`。

**不适合我们的点**
- 20 分钟租约：E2B 的可靠来自**平台持有事件**并重试；我们的"平台"是 Colab（不给我们事件钩子），所以事件源只能放在 lane 自身或 relay。
- Muse 侧无 inbound：webhook 需要接收方可达；Muse 不可入站 → 接收方只能是控制面。
- lane 无控制面写权限：**但 E2B 的模型恰好绕开这一点**——lane 不需要"写控制面"，只需要 `POST` 到一个带签名校验的接收端；签名密钥由控制面签发、按 lane 绑定。
- 沙箱销毁后未送达：E2B 靠平台重试 3 次；**我们租约死后没有重试者**，这一条必须由 relay/keeper 补位。这是本路最重要的"缺口结论"。

### 2.10 HumanLayer：远程 daemon + 会话镜像 + Slack 任务更新

**来源**
- `https://github.com/humanlayer/humanlayer`（README）
- `https://docs.humanlayer.com/guide/remote-daemons`
- 文档导航中存在 `Send task updates to Slack` 页

**核实到的机制**
1. **执行端主动外连**：`humanlayer daemon launch --launch-token <TOKEN>` 在宿主上起 daemon，之后在 `app.humanlayer.com` 上管理与发消息（原文：`Open app.humanlayer.com after the daemon connects.`）。即**不需要执行端有入站**，方向是 daemon → 云。
2. **会话镜像插件**：README 原文 `plugins that mirror Claude Code, OpenCode, and Pi sessions into HumanLayer`（`apps/riptide-pi-extension`）。即"在 agent 里装一个薄扩展，把会话事件出站推给控制面"是被产品化的做法，且**正好支持 Pi**。
3. 任务更新外发到 IM：文档有 `Send task updates to Slack`。（注意：这是**单向通知**，未核实其双向回执/防伪造签名。）

**不适合我们的点**
- 20 分钟租约：HumanLayer daemon 是常驻进程；我们的是约 20 分钟的 lane。镜像插件在 lane 退出后同样停止。
- Muse 侧无 inbound：HumanLayer 的浏览器/手机端是连它自己的云；Muse 若要读，仍需出站轮询（同我们的现状）。
- lane 无控制面写权限：镜像插件用的是 daemon 的 `launch-token`（宿主级凭据），**不是 lane 级凭据**——这一条要抄就必须把凭据降到"只能写自己那条 lane 的记录"。
- **类别 6 的结论**：以邮件/IM 作为 agent 回执通道、且带身份校验/防伪造的开源先例，本轮**未核实到**（HumanLayer 的 Slack 更新只核实到"有这一页"，未核实签名/回执）；不硬凑。

---

## 3. 映射表：我们的环节 × 借鉴来源

| 我们的环节 | 具体动作 | 抄谁 | 抄的具体机制 |
|---|---|---|---|
| **A. lane 发消息** | lane 在里程碑/DONE/BLOCKED 时产生一条结构化记录（`lane_id, marker, status, summary, ts`） | NATS + A2A + E2B | 发送方生成去重键（`Nats-Msg-Id`）＝`sha256(lane_id\|marker\|status)`；`message_id` 由创建者生成（A2A）；`status`/`conclusion` 两段式字段（GitHub Checks） |
| **A'. 怎么发出去** | 不新开反向通道，复用已建立的 relay/wss 出站连接 | ACP | `session/update` 是"沿已建连接的通知"，不需要接收方入站；lane 无需控制面密钥 |
| **A''. 发不出去时** | 落本地 outbox 文件（约定路径），随下次连接补发 | GitHub Actions + Redis | `GITHUB_STEP_SUMMARY` 式"约定文件 + 收集器"；`PEL` 式"未确认"显式状态 |
| **B. 控制面收** | upsert 一行（按 `external_id`），写 `delivered_at`，回 ack | GitHub Checks + Redis + NATS | `external_id` 幂等 upsert（非 insert）；`XACK`/`AckSync` 式"收到才移出待确认"；`AckWait` 超时重投 |
| **B'. 收不到（租约死了）** | keeper/relay 侧的接管器按 `min-idle-time` 接管未确认记录；lane 的 outbox 由 relay 在重连时提取 | Redis + E2B | `XAUTOCLAIM` 的 `min-idle-time` 接管；E2B 的"重试 + 用 event id 去重"（把重试者从平台换成 keeper） |
| **C. 主会话收到** | 主会话只读一个**投影**（`lane_status` 行/单文件），不再扫转录 | LangGraph + NATS | LangGraph 的"投影 vs 总线"（从持久状态投影，多消费者并发读不互相消费）；NATS durable consumer 名＝持久游标 |
| **C'. 主会话的兜底** | cron 只看"投影里 status 非终态且心跳超时"的 lane | Temporal | Start-To-Close/Heartbeat Timeout 语义：`The Temporal Server doesn't detect failures when a Worker loses communication` → 用**超时**判定 BLOCKED，而不是等执行端报"我死了" |
| **D. 鉴权/防伪** | 每条记录带 lane 级签名或 lane 级写权限 | E2B + A2A | `e2b-signature`/`e2b-signature-version` 头；A2A `AuthenticationInfo{scheme, credentials}` + webhook 侧用 JWT/JWKS 验签 |

---

## 4. 三个优先推荐（按"改动小、收益大"排序）

### 推荐 1（首选）：lane 侧 outbox 文件 + relay 出站补发，控制面按 `external_id` 幂等 upsert

- **抄什么**：GitHub Actions 的"约定文件 + 收集器"（`GITHUB_STEP_SUMMARY`）＋Checks 的 `external_id` 幂等定位＋Redis 的"未确认是显式状态"（PEL/`XACK`）。
- **改哪里**（只读调研结论，未改动）：
  - lane 工具/系统提示层：约定 `NOTIFY.jsonl`（每行一条 `{lane_id, marker, status, summary, ts, attempt}`），写在会话专属 outbox 目录；里程碑/DONE/BLOCKED 时追加。
  - relay（`internal/relay`）：在既有 wss 连接上，把 outbox 未确认行随连接上行捎带（不需要新工具声明，不新增域名，符合 `policy.go` 的"声明式白名单"）。
  - 控制面：落一张/一行 `lane_status`，主键 `external_id = lane_id#marker`，`INSERT ... ON CONFLICT DO NOTHING` 语义 ⇒ **不重复消费**；写 `delivered_at` 后回 ack，lane 收到 ack 才截断 outbox。
- **代价**：需要 lane 侧一个"写文件 + 读 ack"的小循环（约百行级），relay 需要一个上行捎带钩子；不新增服务、不新增端口、不新增凭据。
- **解决不了**：① lane 在**写 outbox 之前**就死（消息从未存在）；② 主会话仍要靠"读控制面"这一跳（Muse 无 inbound 不变）；③ ack 丢失时可能重复投递（靠 `external_id` 幂等吸收，不是消除）。

### 推荐 2：`subagent_update` 式"父会话状态事件"——把 lane 状态做成 ACP 内建会话事件，而不是新消息类型

- **抄什么**：ACP `subagents.mdx` 的 `subagent_update`（外层 `sessionId` = 父，`update.sessionId` = 子，`state` 整体替换 = running/idle，`title`/`description` 可清空）＋"Updates are ordered within each session"。
- **改哪里**：codeg/ACP 适配层（`internal/a2aserver`、`internal/acp*`）把 lane 的里程碑映射成父会话上的 `subagent_update`（`state=running` + 摘要）；终态（DONE/BLOCKED）用 `title/description` + `state` 清空表达。
- **代价**：要确认 codeg 侧 ACP 实现是否已支持 `subagent_update`（本路**未核实**，见文末）；若支持，改动集中在映射层，**零新增协议、零新增凭据、天然过 relay allowlist**。
- **解决不了**：① ACP 通知**无 id、无 ack、不进 replay**（原文"Notices have no ID"）⇒ 消息丢了你不会知道；② 租约死后 `session/load` 无处可 load；③ 因此它只能当**低保证的进度信号**，不能当 DONE/BLOCKED 的唯一凭据。

### 推荐 3：控制面侧"心跳 + 超时判定"，把"猜状态"变成"读投影 + 超时"

- **抄什么**：Temporal 的 Heartbeat/Start-To-Close（"服务器不会检测 worker 崩溃，靠超时"）＋Redis `min-idle-time` 接管＋LangGraph"投影而非总线"。
- **改哪里**：控制面已有 lane 记录上加 `last_heartbeat_at`、`status`、`conclusion`；keeper/supervisor cron 从"扫转录推测"改为"读投影 + 超时规则"（例如 90s 无心跳 ⇒ 暂挂；租约消失 ⇒ BLOCKED(lease_lost)）。
- **代价**：极小（一列 + 一条规则）；不需要 lane 改任何东西就能先落地，先把"扫转录"这条最后一公里降级为兜底。
- **解决不了**：① 它只判断"死没死/卡没卡"，不能传**内容**（marker、摘要还得靠推荐 1/2）；② 超时参数需要按租约分布调（中位 20 分钟，长尾可能远超）。

---

## 5. 不适合的共性（各项目默认假设 vs 我们的约束）

| 项目默认假设 | 谁这么假设 | 与我们的冲突 |
|---|---|---|
| **机器持久**：执行端进程/文件系统在任务期间稳定，状态可落本地并被重读 | ACP(`session/load`)、Temporal(worker/workflow 状态)、LangGraph(checkpoint)、E2B(平台持事件)、NATS/Redis(服务端持消息) | lane 中位 20 分钟就没了，本地状态随之消失；**所有"靠执行端持久"的方案都要把持久点搬到 relay/控制面** |
| **执行端可写控制面**（或有可调用的控制面 API/凭据） | GitHub Checks(`Checks: write`)、MCP(服务端被调用)、HumanLayer(`launch-token`) | lane 只有 MCP **读**接口，无控制面 SSH 密钥；凭据必须降到"只能写自己那一条 lane 记录" |
| **orchestrator/接收方有 inbound**（webhook、回调 URL、可被连接） | A2A `pushNotificationConfig`、E2B webhook、MCP `subscriptions/listen` 的服务端、GitHub Checks | Muse 侧无文档化 inbound；**唯一可达的接收方是控制面**，主会话只能出站读 |
| **消息量小且可重放**：事件少、可重发、重复无害 | ACP notice（"MAY 重新发一条"）、A2A(重订阅)、NATS(重投) | 我们的消息量确实小（每 lane 几条），**这条不冲突**——所以"发送方生成去重键 + 接收方幂等 upsert"这一最小组合是可行的 |
| **执行端崩溃有人兜底**（平台重试 / 服务器检测） | E2B(3 次重试)、Temporal(超时)、NATS(AckWait/MaxDeliver) | 我们**没有平台重试**：Colab 不给事件钩子 ⇒ 兜底者只能是 keeper/relay（这也是推荐 1、3 都要落在这两处的原因） |

**一句话共性**：这些系统都把"可靠"下沉到一个**常驻的第三点**（平台/服务器/编排器）。我们缺的不是协议，而是那个第三点的位置——在本仓里它就是 **relay + keeper**，所以任何方案都得先回答"relay 能不能当这个第三点"。

---

## 6. 未核实清单（不猜）

1. **codeg 侧 ACP 是否已实现 `subagent_update`**（以及 `sessionCapabilities.resume`）：本路只核了协议文档与 `internal/a2aserver/doc.go` 的自述，未读 codeg 的 ACP server 实现。
2. **relay allowlist 是否允许 lane 上行捎带自定义通知**：`internal/relay/policy.go` 只核到"声明式 tools/domains 白名单"的形状，未核到上行帧的处理路径。
3. **A2A 是否对我们启用 pushNotificationConfig**：`internal/a2aserver/doc.go` 提到 JSON-RPC/SSE 与 `SubscribeToTask`，未核到 `pushNotificationConfigs` 是否实现。
4. **ACP 远程传输 RFD 现状**：只知其在 `rfds/streamable-http-websocket-transport`，未读 RFD 正文（是否含 ack/重放设计）。
5. **Daytona webhooks 细节**：页面存在（`daytona.io/docs/en/webhooks/`），但正文为 JS 渲染，未取到签名/重试原文 ⇒ 本报告未采用。
6. **Modal 的 webhook/异步回调语义**：`modal.com/docs/guide/webhooks` 返回内容不含 webhook 正文（已改版），未核实 ⇒ 未采用，改用 E2B 作类别 5 代表。
7. **HumanLayer "Send task updates to Slack" 的签名/回执机制**：只核实到该文档页存在与 daemon 的 `launch-token` 外连模型。
8. **任何用邮件/IM 做 agent 回执通道且带防伪造的开源系统**：本轮未找到可核实先例（类别 6 结论）。
9. **star/许可数据的时效**：均为 2026-12-11 GitHub REST API 快照；`NOASSERTION` 表示 API 未给出 SPDX 标识（MCP 规范仓、Redis 仓），未进一步判定。
