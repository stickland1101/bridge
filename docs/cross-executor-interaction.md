# 跨执行端交互设计（lane ↔ lane mailbox）

- 分支：`fix/cross-executor-interaction-20261216`
- 基线：`beta` @ `a6786a234f167fd9c5f69a9ee3949c09f61323f7`
- 性质：设计文档，只定义协议、数据模型、失败语义、分期与验收；不含运行时代码、不部署、不合并 `beta`/`main`
- 关联：统一 DB #5467、回测分离 #5471
- 结论标记：`CROSS-EXECUTOR-INTERACTION-1037-DONE`

## 0. 结论先行

1. **不做租约到租约的直连。** 执行端（lease）只有出站连接、地址临时、死后没有稳定收件人；任何“A 直接 dial B”的方案都会把路由、重试、鉴权、重复投递重新发明一遍，而且无法覆盖迁移窗口。
2. **控制面统一 DB 做唯一事实源。** 在 #5467 的统一 DB 上增加 `messages`、`message_deliveries`、`message_acks`、`topic_subscriptions`、`mailbox_cursors`（以及合并协调用的 `branch_locks`）。所有 lane 只通过控制面 API 读写，lease 不直接连 DB。
3. **投递语义是 at-least-once，消费必须幂等。** 发送用 `(from_lane, idempotency_key)` 去重；接收按 `(message_id, lane_id)` 只 ack 一次；崩溃在“已产生副作用、未 ack”之间时允许重复投递，靠消费端幂等键收敛。
4. **push 只是延迟优化，poll 才是保底。** 控制面通过现有 relay 反向 WSS 隧道向 lease 的本地 helper 发“有新消息”的唤醒提示；消息正文永远从 DB/API 取。隧道不在线、租约已死、standalone 部署时，一律退回 poll，消息不丢。
5. **身份与租约分离。** `lane_id` 是跨租约稳定的逻辑身份；`lease_id`/`lease_epoch`/`session_id` 是可变的执行绑定。lane 只能以自己身份发送，只能读自己的收件箱和已订阅 topic；换租约后 `lease_epoch` 递增，旧租约的 ack 被拒绝。
6. **消息只放引用，不放工件。** 正文硬上限 4 KiB；代码、日志、回测证据、share bundle 用 `payload_ref` 指向 git ref / bundle / 对象存储。消息表不是文件传输层。
7. **合并 lane 用 DB 分支锁串行化。** `branch_locks` 带 `fencing_token` 和 TTL；锁只解决“谁现在可以动这个 ref”，最终仍以 `ls-remote`、快进检查和 credbroker 授权为准。

## 1. 现状：已有的跨执行端通道

### 1.1 总表

| 通道 | 拓扑 / 落点 | 方向 | 延迟量级 | 可靠性 | 当前鉴权 | 主要缺口 |
|---|---|---|---|---|---|---|
| git 分支 / commit | 所有 lane 经 credbroker 访问同一镜像远端 | 双向，异步 | push 秒级到数十秒 | 持久；由 git 保证 | capability broker `cred-git-helper`，仓库/分支范围授权 | 只是代码交换，不是消息；没有“你该处理了”的通知、ack、关联 ID；未提交工作不在 ref 里 |
| `lane_notify` 文件收件箱 | 控制面 `~/.local/state/bridge/lane-inbox/<lane_id>/<seq>-<kind>-<ts>.json` | lane → 控制面，单向 | 写入秒级；消费取决于 keeper（当前约 900s cron 或人工） | 单事件原子写、同 seq 去重；无投递给 lane 的 ack | `lane_id` **自报**，不是鉴权凭据；目录/符号链接防护、每 lane 限流 | 不能 lane→lane；没有请求/响应、topic、TTL；主会话没有文档化入站推送；租约死亡可能丢“写盘前”事件 |
| MCP `workspace_read` / `workspace_write` / `workspace_list` / `workspace_grep` | lane 的 codeg-mcp 经 WSS 到控制面 mcp-relay / 聚合器 | lane → 控制面（请求/响应） | 秒级 | 连接在时可靠；断线即失败，无持久队列 | WSS 共享 secret + 连接参数；工具过滤；`workspace_write` 只写控制面 | 没有 lane 身份、没有 mailbox 语义；`workspace_control_bash` 暴露面存在部署差异；不能作为跨 lane 消息总线 |
| relay WSS 隧道 | 执行端主动注册到控制面 relay group；控制面经隧道访问执行端 HTTP/WS | 控制面 → lease（请求/响应）；lease 先出站注册 | 秒级 | 连接期间可靠；lease 死/隧道断则流全断 | 每 group 一套注册 token/HMAC；relay 组隔离 | 没有离线队列、没有稳定地址、没有应用级 push 到 agent；不能直接把消息投给另一个 lane |
| `a2a-server` 容器 | 控制面/Muse → 每 runtime 的 A2A 1.0 JSON-RPC + SSE | 控制面/Muse → runtime | 秒级 | runtime 活着时可靠；TaskStore 在 runtime 本地 | Bearer（HTTP/gRPC），AgentCard | `PushNotifications=false`；没有入站 webhook；租约死则本地 TaskStore 跟着丢；未接线到 lane 生命周期 |
| 会话迁移（acp-remote） | 旧 lease → 新 lease，`session/load` + transcript 投递证明 + `.bridge-preserve/<trace>/` | 控制面协调，旧→新 | 数十秒到分钟 | transcript 有 `ReadCursor` 证据；工作区保留是 best-effort | acp-remote / 目标 lease 凭据；迁移事件落 sessionlog/tasklog | 只保 ACP 会话与部分工作区；没有 mailbox cursor，没有未 ack 消息的转交，没有任务级所有权 |
| `sessions.jsonl` / `tasklog` / `dispatch` / `receipts` | 控制面状态文件 | lane/控制面 → 控制面，审计 | 秒级落盘 | append-only/轮转；不是消息队列 | 文件权限 + 控制面进程 | 只读审计，不能被 lane 当收件箱；没有消费/ack 语义 |
| dash `/api/state` 事件推送 | 控制面 → 浏览器 | 控制面 → UI | 秒级 | 仅 UI 状态 | dash 登录/角色 | 不是 lane 通道；不能替代 mailbox |

### 1.2 关键事实与证据

- **`lane_notify` 是线索，不是事实源。** `docs/lane-notify-inbox.md` 明确：`done` 只是 claim，读者必须用 `git ls-remote`、`receipts.jsonl`、`tasks.jsonl` 交叉验证；`summary` 不能当事实。事件去重键是 `(lane_id, external_id, seq)`，同 `external_id` 重发原地覆盖，读者游标是 `<lane>/.keeper-seen.json`。
- **`lane_notify` 的 lane 身份是自报的。** 同文档 §7.1 核实：relay 的 `_register_lane` 只读 `_meta.laneId`/`params.laneId`，仓库里没有写入方；`LANES` 表实际为空。因此今天无法把“写事件的 lane”与“被授权的 lane”绑定。
- **relay 是反向注册，不是可寻址消息总线。** `docs/relay-groups.md` 说明执行端主动连 register 端口，控制面按 backend 端口转发；同名重连会顶掉旧隧道。`docs/mcp-tunnel.md` 说明 lane 的 codeg-mcp 走 `wss://.../v1/mcp` 到控制面 `mcp-bridge`，secret 在 WebSocket 头里。两者都依赖“lease 先出站连接”，没有离线投递。
- **MCP 工具面是控制面文件系统的延伸。** `deploy/codeg-mcp-workspace.py` 的 `workspace_*` 把控制面路径映射给 lane；`workspace_write` 只写控制面，不再推送到执行端。它可以读控制面文件，但不是 lane 收件箱协议，也没有 ack。
- **A2A 的语义最接近，但部署假设不成立。** `internal/a2aserver/doc.go` 已实现 A2A 1.0、Task/context、`SubscribeToTask`/`GetTask` 重连；但 `internal/a2aserver/card.go` 把 `PushNotifications` 设为 `false`，TaskStore 是 runtime 本地文件。租约一死，TaskStore 跟着消失；控制面副本只到“最后一次成功投递”为止。`docs/lane-notify-oss-20261212.md` 已把这个边界写清楚。
- **迁移只保 transcript 的一部分。** `cmd/acp-remote/migrate.go` 用 `session.ReadCursor` 的连续投递前缀做 `session/load` 证据；`migrate_preserve.go` 把控制面可见的未提交改动导出到目标 `<remoteCwd>/.bridge-preserve/<trace>/`，失败/降级发 `preserve-failed`/`preserve-warn`。`docs/lease-migration-work-1808-audit.md` 明确：`remoteCwd` 之外的隔离目录（例如 `/work/share-bundle-*`）仍可能丢；执行端本地从未回流控制面的提交也看不到。 mailbox cursor 不在这个机制里。
- **lane 队列不是 mailbox。** `docs/lane-queue-mvp-20261216.md` 的 `internal/lanequeue` 存任务规格、派发状态、TTL、`dispatch_id` 幂等；它不存消息、不存会话 transcript，也没有收件人 ack。mailbox 应作为统一 DB 的另一组表，不能复用 lane-queue SQLite 当跨 lane 总线。

### 1.3 任务书里的问题，逐条回答

| 问题 | 现状答案 | 目标答案 |
|---|---|---|
| lane 之间能直接发消息吗？ | **不能。** lease 出站、临时、无稳定地址；`lane_notify` 只到控制面；MCP 工具只读写控制面文件。 | 通过控制面 mailbox；发送方只写 DB，接收方 poll/被唤醒；不建立 lane 直连。 |
| 任务能在飞行中 handoff 吗？ | **只能迁移会话。** `session/load` + transcript 投递证明能续跑；工作区保留是 best-effort；没有任务所有权、收件箱游标、未 ack 消息的转交。 | `lane_id` 稳定，`lease_epoch` 递增；mailbox cursor/ack 在 DB 中按 lane 保存；handoff 消息带 `state_ref` 和 cursor，旧 epoch 的 ack 被拒。 |
| 共享工件只能走 git 吗？ | 代码/文本走 git 最稳；大日志、trace、bundle 没有统一通道；`workspace_write` 只写控制面；迁移可能丢 `remoteCwd` 外的 bundle 目录。 | 消息只带 `payload_ref`：`git://`、`bundle://`、`object://`、`artifact://`；大文件不进入消息正文/DB blob。 |
| 回测 lane 能请求修复 lane 吗？ | **没有请求/响应通道。** 只能写 `lane_notify`（单向、给 keeper 看）或 push 分支让 fix lane 自己发现；没有关联 ID、优先级、TTL、结果回传。 | `bt-*` 向 `fix-*` 发 `kind=request`，带失败证据 ref、复现命令、correlation；fix lane ack + `event` 进度 + `response`；回测按 response 的 commit 重跑。 |
| keeper 能广播吗？ | **没有。** keeper 读 `lane-inbox`，主会话没有文档化入站；模型切换/暂停只能靠任务书或人工。 | 控制面 `bridge.control`/`keeper` topic 广播 `model.switch`/`lane.pause`/`lane.resume`，带 `control_epoch`，lane 订阅并幂等应用；lane_notify 保持上行事件通道。 |

## 2. 目标协议：控制面 mailbox

### 2.1 边界与信任模型

```text
 lane A (lease A1)                control plane                    lane B (lease B1)
 ────────────────                 ────────────                    ────────────────
 mailbox_send  ──MCP/HTTPS──►  mailbox API  ──tx──►  unified DB
                                   │  messages / deliveries / acks
                                   │  cursors / subscriptions
                                   │
                                   └──push hint──► relay WSS tunnel ──► lease B helper
                                                                        │
 lane B: mailbox_poll ◄───────────────MCP/HTTPS─────────────────────────┘
 lane B: mailbox_ack  ─────────────────────────────────────────────────►
```

- **唯一写入点**是控制面 mailbox 服务。lease 不直连统一 DB；lane 不持有 DB 凭据。
- **消息正文/引用落 DB 后**才可能被 push；push 丢了你最多晚一点收到，不会“只存在于隧道里”。
- **所有身份由控制面派生**：请求里的 `from_lane` 不采信；从 capability token 的 `lane_id` 取值。`lane_notify` 继续作为兼容的、不可信的上行事件通道。
- **控制面不是 lane 之间的透明代理**：它做收件人解析、topic fan-out、配额、TTL、审计和死信，这样才能统一失败语义。

### 2.2 身份、能力与租约 epoch

建议在 #5467 已有的 `lanes`/`sessions`/`leases` 上补齐以下绑定（若 5467 已有等价字段则直接复用）：

```sql
-- 逻辑 lane 与当前执行绑定的关系；lane_id 跨迁移稳定
CREATE TABLE IF NOT EXISTS lane_bindings (
  lane_id       TEXT PRIMARY KEY,
  lease_id      TEXT NOT NULL,
  lease_epoch   INTEGER NOT NULL,      -- 每次绑定/接管 +1；旧 epoch 不得 ack
  session_id    TEXT NOT NULL,
  trace         TEXT NOT NULL DEFAULT '',
  capability_id TEXT NOT NULL,         -- 指向控制面签发的 capability grant
  updated_at_ms INTEGER NOT NULL
);
```

控制面签发的 lane token（只放 claim，不放密钥）示例：

```json
{
  "sub": "lane:fix-xexec-1037",
  "lane_id": "fix-xexec-1037",
  "lease_id": "lease-cred-prod-20261214",
  "lease_epoch": 7,
  "session_id": "sess-...",
  "trace": "trace-...",
  "cap": [
    "mailbox.send",
    "mailbox.read.self",
    "mailbox.ack",
    "mailbox.read.topic:bridge.control",
    "branchlock.acquire:refs/heads/beta"
  ],
  "exp": 1799999999
}
```

规则：

1. `lane_id` 只能由派发/迁移参数或控制面绑定注入；不接受 lane 在消息体里自称。
2. `lease_epoch` 是 fencing 的核心：ack、branch lock renew、handoff 确认都校验当前 epoch。
3. 读权限 = 自己的收件箱 + 已订阅 topic；写权限 = 以自己身份发给显式 lane 或自己有发布权的 topic。
4. `keeper`/`admin` 是独立 principal，可发布 `bridge.control`，但**不能伪造 `from_lane`**；keeper 广播的 `from_lane` 固定为 `keeper`。
5. 旧 epoch 的 token 在迁移后立即失效；控制面保留短期审计记录，不接受其 ack。

### 2.3 数据模型（mailbox v1）

下面是建议 DDL；具体 SQLite/Postgres 方言由 #5467 的统一 DB 实现决定。时间统一用 Unix epoch 毫秒，字段命名与 `internal/lanequeue` 的 `*_at_ms` 风格保持一致。

```sql
-- 1) 不可变消息；id 是全局幂等键，idempotency_key 是发送方重试键
CREATE TABLE IF NOT EXISTS messages (
  id               TEXT PRIMARY KEY,              -- UUIDv7/ULID，创建后不变
  idempotency_key  TEXT NOT NULL,                 -- 发送方生成；同 from_lane 内唯一
  from_lane        TEXT NOT NULL,
  to_lane          TEXT,                          -- 与 topic 二选一
  topic            TEXT,
  channel_key      TEXT NOT NULL,                 -- 'lane:<id>' 或 'topic:<name>'
  kind             TEXT NOT NULL
                   CHECK (kind IN ('request','response','event','control','handoff')),
  correlation_id   TEXT NOT NULL DEFAULT '',      -- 请求/响应/回测循环关联
  reply_to         TEXT NOT NULL DEFAULT '',      -- 期望回复的 lane/topic
  payload_ref      TEXT NOT NULL DEFAULT '',      -- git:// bundle:// object:// artifact://
  body             TEXT NOT NULL DEFAULT '',       -- 可选短说明；不是工件通道
  body_bytes       INTEGER NOT NULL DEFAULT 0 CHECK (body_bytes <= 4096),
  seq              INTEGER NOT NULL,               -- 每 (from_lane, channel_key) 单调，从 1 开始
  created_at_ms    INTEGER NOT NULL,
  expires_at_ms    INTEGER NOT NULL DEFAULT 0,     -- 0 = 不自动过期；否则到期进 dead/expired
  ack_required     INTEGER NOT NULL DEFAULT 1 CHECK (ack_required IN (0,1)),
  trace            TEXT NOT NULL DEFAULT '',
  metadata_json    TEXT NOT NULL DEFAULT '{}',     -- 小 JSON；禁止 secret/大正文
  CHECK ((to_lane IS NOT NULL) <> (topic IS NOT NULL)),
  UNIQUE (from_lane, idempotency_key),
  UNIQUE (from_lane, channel_key, seq)
);

CREATE INDEX IF NOT EXISTS messages_due_idx
  ON messages(expires_at_ms, created_at_ms);
CREATE INDEX IF NOT EXISTS messages_topic_idx
  ON messages(topic, created_at_ms);

-- 2) 每个收件人的投递账本；topic 在发送时对当前订阅者做快照
CREATE TABLE IF NOT EXISTS message_deliveries (
  message_id       TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
  lane_id          TEXT NOT NULL,
  state            TEXT NOT NULL
                   CHECK (state IN ('pending','sent','acked','expired','dead')),
  lease_id         TEXT NOT NULL DEFAULT '',
  lease_epoch      INTEGER NOT NULL DEFAULT 0,
  attempts         INTEGER NOT NULL DEFAULT 0,
  next_attempt_at_ms INTEGER NOT NULL DEFAULT 0,
  first_sent_at_ms INTEGER NOT NULL DEFAULT 0,
  acked_at_ms      INTEGER NOT NULL DEFAULT 0,
  last_error       TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (message_id, lane_id)
);

CREATE INDEX IF NOT EXISTS deliveries_due_idx
  ON message_deliveries(state, next_attempt_at_ms);

-- 3) ack 按收件人独立；不能把 topic 的 ack 做成 messages 上的一个全局布尔
CREATE TABLE IF NOT EXISTS message_acks (
  message_id   TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
  lane_id      TEXT NOT NULL,
  lease_id     TEXT NOT NULL,
  lease_epoch  INTEGER NOT NULL,
  acked_at_ms  INTEGER NOT NULL,
  result       TEXT NOT NULL DEFAULT 'ok'
               CHECK (result IN ('accepted','done','rejected','failed','ok')),
  detail_ref   TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (message_id, lane_id)
);

-- 4) topic 订阅；cursor 用 last_seq 做缺口检测，ack 才是事实
CREATE TABLE IF NOT EXISTS topic_subscriptions (
  lane_id        TEXT NOT NULL,
  topic          TEXT NOT NULL,
  capability_id  TEXT NOT NULL,
  created_at_ms  INTEGER NOT NULL,
  last_seq       INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (lane_id, topic)
);

-- 5) 按逻辑 lane 保存的消费水位；handoff/换 lease 时自动沿用
CREATE TABLE IF NOT EXISTS mailbox_cursors (
  lane_id          TEXT NOT NULL,
  channel_key      TEXT NOT NULL,               -- 'lane:<from>' 或 'topic:<name>'
  last_seq_seen    INTEGER NOT NULL DEFAULT 0,
  last_seq_acked   INTEGER NOT NULL DEFAULT 0,
  updated_at_ms    INTEGER NOT NULL,
  PRIMARY KEY (lane_id, channel_key)
);

-- 6) 合并 lane 的分支锁；见 §3.5
CREATE TABLE IF NOT EXISTS branch_locks (
  ref              TEXT PRIMARY KEY,             -- 完整 ref，例如 refs/heads/beta
  owner_lane       TEXT NOT NULL,
  lease_id         TEXT NOT NULL,
  lease_epoch      INTEGER NOT NULL,
  fencing_token    INTEGER NOT NULL,
  reason           TEXT NOT NULL DEFAULT '',
  acquired_at_ms   INTEGER NOT NULL,
  renewed_at_ms    INTEGER NOT NULL,
  expires_at_ms    INTEGER NOT NULL,
  released_at_ms   INTEGER NOT NULL DEFAULT 0
);
```

设计说明：

- **`messages` 只追加，不原地改 ack。** 投递状态在 `message_deliveries`，ack 在 `message_acks`。这样 topic 多个收件人各自 ack，direct 消息也复用同一套重投逻辑。
- **`seq` 是每个发送流的序号，不是全局序号。** `channel_key` 让“A 发给 B 的流”和“A 发到 topic 的流”各自从 1 开始；consumer 按流检测 gap。全局时间顺序不存在，也不应假装存在。
- **`idempotency_key` 与 `id` 分开。** 发送方重试复用 `idempotency_key`，服务端返回原消息（相同 `id`），不产生第二条；`id` 由服务端生成，避免发送方伪造/碰撞。
- **`body_bytes <= 4096`** 是硬限制；`payload_ref` 另限 512 字符。正文只用于“请处理这个 ref”这类短说明，不用于 PLAN、日志、diff。
- **`expires_at_ms=0`** 表示不自动过期；控制类消息建议短 TTL，handoff/回测请求建议覆盖任务时限。过期是 `expired`，连续重试失败到上限是 `dead`，两者都保留审计，不静默删。
- **`message_acks.result`** 区分“已接收”（`accepted`）和“业务完成”（`done`）；request 的长任务先 ack accepted，最终用 response 表达 done/failed。

### 2.4 控制面 API

API 只监听控制面内部/回环，经现有 MCP relay 暴露为 lane 工具；不新增公网入站。

#### `POST /v1/mailbox/send`

请求头：`Authorization: Bearer <lane capability>`、`Idempotency-Key: <key>`（也可放 body，二者必须一致）。

```json
{
  "idempotency_key": "fix-xexec-1037:req:bt-loop-42",
  "to_lane": "fix-xexec-1037",
  "kind": "request",
  "correlation_id": "bt-loop-42",
  "reply_to": "backtest-xexec-1037",
  "payload_ref": "git://origin/fix/backtest-xexec-1037@<sha>:reports/fail.json",
  "body": "回测在 commit <sha> 失败，请按 ref 复现；证据在 payload_ref。",
  "expires_at_ms": 1799999999000,
  "ack_required": true,
  "trace": "trace-..."
}
```

服务端行为：

1. 从 token 取 `from_lane`，忽略/拒绝 body 里的 `from_lane`。
2. 校验 `to_lane` 或 `topic` 恰好一个；`topic` 必须有发布 capability。
3. 在单事务里分配 `seq`、插入 `messages`、为 direct 收件人或 topic 当前订阅者插入 `message_deliveries`。
4. `(from_lane, idempotency_key)` 冲突时返回原消息，`duplicate=true`，不重复 fan-out。
5. 返回 `{id, seq, state:"pending", duplicate:false, expires_at_ms}`。

#### `GET /v1/mailbox/poll`

查询参数：`limit`（默认 20，最大 50）、`wait_ms`（默认 0，最大 25000）、`include_acked=0|1`。lane 身份从 token 取，不能用 query 冒充别人。

返回：

```json
{
  "messages": [
    {
      "id": "01J...",
      "from_lane": "backtest-xexec-1037",
      "to_lane": "fix-xexec-1037",
      "kind": "request",
      "correlation_id": "bt-loop-42",
      "payload_ref": "git://...",
      "body": "...",
      "seq": 7,
      "created_at_ms": 1799990000000,
      "expires_at_ms": 1799999999000,
      "ack_required": true,
      "delivery": {"state": "pending", "attempts": 1}
    }
  ],
  "cursors": {"lane:backtest-xexec-1037": 7},
  "next_poll_ms": 250
}
```

- poll 可重复调用，**不删除**消息；返回顺序按 `(channel_key, seq)`，同一流内严格升序。
- `wait_ms` 是长轮询；服务端有消息立即返回，否则最多等到超时。它不依赖 push。
- `include_acked=1` 只用于审计/排障，不作为正常消费路径。

#### `POST /v1/mailbox/ack`

```json
{
  "message_id": "01J...",
  "result": "accepted",
  "detail_ref": "git://.../ack.json"
}
```

服务端行为：

1. 从 token 取 `lane_id`、`lease_id`、`lease_epoch`；校验 `message_deliveries` 存在且 epoch 匹配。
2. 插入 `message_acks`；`(message_id, lane_id)` 已存在时：
   - 同 `result`/`detail_ref`：返回 200 `{idempotent:true}`；
   - 不同结果：409，保留第一次 ack，不覆盖。
3. 更新 `message_deliveries.state='acked'`、`acked_at_ms`；更新 `mailbox_cursors.last_seq_acked`。
4. 旧 epoch：409 `stale_lease_epoch`，不写 ack；调用方应丢弃本地状态并重新绑定。

#### 其他

- `GET /v1/mailbox/state`：当前 lane 的订阅、cursor、未 ack 计数、lease epoch；handoff 后新 lease 用它恢复。
- `POST /v1/mailbox/subscribe` / `unsubscribe`：需要 topic 的 read capability；默认只允许控制面/keeper 发布。
- `POST /v1/branch-locks/acquire|renew|release`：见 §3.5。
- `POST /v1/mailbox/wake`：**lease 本地 helper** 的端点，由控制面经 relay 隧道调用；body 只有 `{lane_id, lease_epoch, hint_seq, pending_count}`，不含消息正文。返回 204；epoch 不匹配返回 409。它不是事实源，失败只影响延迟。

MCP 工具映射（加入 `deploy/codeg-mcp-workspace.py` 的工具表，和 `lane_notify` 并列）：

| MCP 工具 | 对应 API | 说明 |
|---|---|---|
| `mailbox_send` | POST `/v1/mailbox/send` | 发送 direct/topic；返回 id/seq/duplicate |
| `mailbox_poll` | GET `/v1/mailbox/poll` | 读自己的收件箱/订阅；可长轮询 |
| `mailbox_ack` | POST `/v1/mailbox/ack` | 幂等 ack；必须在副作用完成后调用 |
| `mailbox_state` | GET `/v1/mailbox/state` | handoff/重启后恢复 cursor |
| `branch_lock` | POST `/v1/branch-locks/*` | 合并 lane 专用 |

`lane_notify` 保持原样：kind 仍为 `start|milestone|done|blocked`，文件落点不变；它是给 keeper 的上行事件通道，不替代 mailbox。迁移期允许 dual-write：lane 在 `done`/`blocked` 时同时写 `lane_notify` 和一条 `event` 到 `bridge.events`，但读者不得把 mailbox 的 `event` 当作完成事实。

### 2.5 投递流程（at-least-once）

```text
A: mailbox_send(idempotency_key=k)
        │
        ▼
控制面事务：messages(id=m, seq=s) + deliveries(B, pending)
        │
        ├─ push worker：relay WSS → lease B /v1/mailbox/wake（只带 hint）
        │       └─ 失败/无隧道：不改变 m，只把 next_attempt_at 推后
        │
B: mailbox_poll ──► 返回 m（可重复返回）
        │
B: 处理副作用（幂等键：m.id 或 correlation_id）
        │
B: mailbox_ack(m, result) ──► 插入 ack + delivery=acked
        │
        └─ 若在“副作用完成、ack 之前”崩溃：
             delivery 仍 pending/sent，控制面重投；B 用本地幂等表/业务键避免二次副作用
```

- **发送成功** = 事务提交，不是 push 成功。send 返回时消息已经可 poll。
- **投递成功** = 收到 ack；push 返回 204 只表示“提示已送达”，不推进 ack。
- **重试**：指数退避（1s/5s/15s/60s，上限 5m），`attempts` 达上限或 TTL 到期转 `dead`/`expired`；控制类/handoff 不因一次失败转 dead，必须保留到 TTL。
- **lease 死亡**：投递账本里 `lease_id`/`lease_epoch` 与当前绑定不一致时，delivery 回到 `pending`，下一轮重投给新 lease；旧 lease 即使收到也 ack 不了（409）。
- **重复**：poll 可以返回已投递未 ack 的消息；push 可以重复；ack 唯一键保证只记一次；消费端必须用 `message_id` 或业务幂等键去重。
- **顺序**：同一 `(from_lane, channel_key)` 的 `seq` 在 poll 结果中升序；consumer 若看到 gap（例如 1,3），先缓存 3、请求 2，不得跳过 2 先处理 3。不同发送流之间没有全序。

### 2.6 大工件与引用格式

`payload_ref` 允许的 scheme（服务端只做格式/长度校验，不自动抓取）：

| scheme | 形式 | 用途 | 校验 |
|---|---|---|---|
| `git://` | `git://origin/<branch>@<commit>:<path>` | 代码、报告、patch、回测脚本 | branch/commit/path 字符集；commit 必须是 40/64 hex；接收方用 `git ls-remote`/fetch 验证 |
| `bundle://` | `bundle://<bundle_id>` | share-bundle / 大日志包 | 只允许控制面登记的 bundle id；不把 URL 当任意 SSRF |
| `object://` | `object://sha256:<hex>` | 内容寻址对象 | 64 hex；接收方从受控对象存储取 |
| `artifact://` | `artifact://<store>/<key>` | 已有 artifact 清单 | store 白名单；key 长度限制 |

规则：

- `body` ≤ 4 KiB；`payload_ref` ≤ 512 字符；整条消息（含 metadata）≤ 16 KiB。
- 不把 diff、日志、transcript、图片 base64 塞进 `body`；需要“给人看”的摘要写 `body`，完整内容写 ref。
- git ref 必须是已 push 的 commit；未 push 的本地工作不能作为跨执行端引用。接收方必须验证 commit 可达，不能只信消息文本。
- 引用不可达时：ack `failed` + `detail_ref` 指向错误报告；不要静默重试到 TTL 结束。发送方收到 failed 后决定重发/改写 ref。
- bundle/object 的清理由控制面保留策略负责；消息只保存 id，不保存签名 URL（避免过期链接和泄露）。

### 2.7 安全与审计

- **不直连 DB**：lane 没有 DB DSN；所有 SQL 在控制面服务内，参数化。
- **不从消息文本取身份**：`from_lane`、`lease_epoch`、`acked_by` 全部来自 token/绑定；日志只记 id，不记 token。
- **Topic ACL**：发布需要 `mailbox.publish.topic:<name>`；订阅需要 `mailbox.read.topic:<name>`；默认只有 control/keeper 能发布 `bridge.control`。
- **重放**：`idempotency_key` + message id；旧 epoch 的 ack/send 拒绝；控制面记录 `audit`（谁在何时发了哪条、ack 结果），不记录正文中的 secret。
- **体积/速率**：发送限流（每 lane 默认 30 条/分钟，burst 10；可配），单 lane 未 ack 上限（默认 256），topic fan-out 上限（默认 256 订阅者）；超限 429 + `Retry-After`，不静默丢。
- **脱敏**：`body`/`metadata_json`/`detail_ref` 经过与 `internal/credbroker/audit.go` 同级的 secret 正则；token/key/password 模式直接拒绝发送（400），而不是存进 DB。
- **审计保留**：ack 后至少保留 7 天；`dead`/`expired` 保留 30 天供排障；清理任务只删已终结且过保留期的行，不删 pending。

## 3. 交互模式

### 3.1 Request → Response（lane 间同步语义的异步实现）

适用：回测请求修复、lane 请求另一 lane 生成/审查/测试、控制面请求 lane 执行一次性动作。**不提供同步 RPC**；调用方发 request 后继续做别的事，用 poll/唤醒等待 response。

流程：

1. A 生成 `correlation_id`（例如 `bt-loop-42`）和 `idempotency_key`，发 `kind=request` 给 B；`reply_to=A`，`payload_ref` 指向证据/任务书。
2. B 收到后先 ack `result=accepted`（表示已接管，不表示完成）；如果 B 不打算处理，ack `rejected` 并说明原因。
3. B 处理期间可发 `kind=event` 到 A（进度、需要补充证据、blocked 原因）；事件带同一 `correlation_id`。
4. B 完成发 `kind=response` 给 A：`result` 放在 `metadata_json` 或 body 摘要，`payload_ref` 指向结果分支/报告；response 也必须可幂等重发（同 `idempotency_key`）。
5. A 收到 response 后 ack；按 `correlation_id` 只接受第一条终态 response（`done|failed|rejected`），后续重复 response 记录但不重复触发副作用。
6. 超时：A 到 `expires_at_ms` 仍未收到终态 response，可发 `kind=event` 的 `cancel` 提示并标记本地超时；服务端到期把未 ack delivery 转 `expired`。超时不是“远端一定没做”，A 必须按幂等键处理迟到的 response。

错误语义：

| 情况 | 处理 |
|---|---|
| B 不在线/lease 已死 | request 留在 DB，delivery pending；B 新 lease 绑定后重投；不丢 |
| B 明确拒绝 | ack `rejected` + response `rejected`；A 结束循环，不自动重试同一 request |
| B 处理失败 | ack `accepted` 后 response `failed` + `detail_ref`；A 可带新证据发新 request（新 idempotency_key） |
| A 重发 request | 同 `idempotency_key` 命中，返回原 id，不新增/不重复 fan-out |
| 重复 response | 按 `(from_lane, correlation_id, kind=response)` 幂等；只处理第一条终态 |

### 3.2 Broadcast（模型切换 / 暂停 / drain）

适用：控制面/keeper 向所有或一组 lane 发布全局指令，例如模型切换、暂停接新任务、恢复、drain、维护窗口。**只有控制面/keeper 能广播**；lane 不能向其他 lane 广播。

消息示例（topic `bridge.control`，`kind=control`）：

```json
{
  "idempotency_key": "keeper:control:20261216-01",
  "topic": "bridge.control",
  "kind": "control",
  "correlation_id": "ctl-20261216-01",
  "payload_ref": "",
  "body": "pause new work; drain current",
  "ack_required": true,
  "metadata_json": {
    "action": "lane.pause",
    "control_epoch": 42,
    "scope": {"lane_prefix": "fix/"},
    "effective_at_ms": 1799990000000,
    "state_ref": "control://bridge/state/42"
  }
}
```

语义：

- **`control_epoch` 单调递增**，是幂等和防旧指令的核心。lane 本地记住已应用的 `(action, control_epoch)`；收到更小 epoch 直接忽略；收到相同 epoch 重放不重复执行。
- **暂停是粘性的**：`lane.pause` 生效后，lane 不再接新任务/新 request，直到更高 epoch 的 `lane.resume` 或 `drain` 完成；不能因消息重投而反复“暂停/恢复”。
- **新订阅者的状态**：控制面为 `(topic, scope)` 保留最新 control 状态（`control_state` 表或从最新 `control` 消息读）。新 lane 订阅时先 `GET /v1/mailbox/state`/`control-state` 拉当前状态，不依赖历史消息全量回放；历史 `event` 不做无限保留。
- **ack**：`lane.pause`/`lane.resume`/`drain` 要求目标 lane ack（`accepted` 或 `done`）；控制面按 delivery 统计未 ack 目标，超时重投/告警。纯信息性 `model.switch` 可 `ack_required=false`，但推荐 ack 便于确认。
- **模型切换**：payload 给的是“目标 model/profile + effective_at + control_epoch”，不把凭据/大配置放进 body；配置本体在控制面配置中心/ref，lane 应用后回 ack。
- **keeper 广播**：keeper 使用独立 `keeper` principal 发布；`from_lane` 固定 `keeper`，不能冒充某个 lane。`lane_notify` 仍是 lane 上行事件；控制面可把 keeper 的广播摘要映射到 dash/看板，但不把 `lane_notify` 文件当广播总线。

### 3.3 Handoff（迁移保留收件箱游标）

先区分两个游标，不能混为一谈：

| 游标 | 位置 | 作用 | 迁移时 |
|---|---|---|---|
| ACP transcript `ReadCursor` | `internal/session` + `cmd/acp-remote/migrate.go` | 已确认投递的 transcript 连续前缀，`session/load` 证据 | 现有机制继续使用；有 `preserve-*` 事件和 `.bridge-preserve` |
| Mailbox cursor | 统一 DB `mailbox_cursors` / `message_acks` | 该 `lane_id` 已看到/已 ack 到哪条流 | **新协议要求保留**；不随 lease 删除 |

同 lane 迁移（`fix-x` 从 lease L1 迁到 L2）：

1. 控制面停止向旧 lease 派发新任务；等待/截止旧 lease 的在途 ack（可配置 drain 窗口）。
2. 写入新 `lane_bindings`：`lease_id=L2`、`lease_epoch=old+1`；旧 token 立即失效。
3. 新 lease 启动后调用 `mailbox_state`，读取 `mailbox_cursors` 与未 ack 的 `message_deliveries`。
4. 对旧 epoch 的 `pending`/`sent` delivery，控制面重新排队并投给 L2；L2 poll 从 cursor 之后继续，同一条消息 id 可能重复出现（若旧 lease 已处理未 ack），消费端按幂等键处理。
5. L2 ack 必须带新 epoch；旧 lease 的任何迟到 ack 返回 409，不覆盖 L2 的结果。
6. 迁移期间 `lane_id` 不变，订阅和 cursor 不需要重建；如果跨 lane 转交任务（不是同 lane 迁移），则走 `kind=handoff` 消息。

跨 lane handoff 消息示例：

```json
{
  "idempotency_key": "handoff:task-77:from-bt:to-fix:1",
  "to_lane": "fix-xexec-1037",
  "kind": "handoff",
  "correlation_id": "task-77",
  "reply_to": "backtest-xexec-1037",
  "payload_ref": "git://origin/fix/backtest-xexec-1037@<sha>:reports/fail.json",
  "body": "task-77 交给 fix lane；状态与游标见 metadata。",
  "metadata_json": {
    "task_id": "task-77",
    "from_lane": "backtest-xexec-1037",
    "state_ref": "artifact://runs/task-77",
    "branch": "fix/backtest-xexec-1037",
    "commit": "<sha>",
    "cursor": {"lane:backtest-xexec-1037": 12, "topic:bridge.control": 42}
  }
}
```

- 接收 lane 先 ack `accepted`，验证 `state_ref`/commit 可达，再按 cursor 决定是否补拉旧 lane 的未读消息（若允许读旧 lane 收件箱，必须由控制面显式授权；默认只转交 handoff 消息本身）。
- 发送方在收到 ack 前不得删除本地状态；handoff 消息 TTL 至少覆盖任务时限，不能按普通 event 短 TTL 过期。
- **不保留的东西**要明示：未 push 的本地文件、`remoteCwd` 外的隔离目录、执行端内存中的未完成 prompt、旧 lease 上未回流控制面的提交。迁移前必须 push 分支/上传 bundle，并把 ref 写进 handoff；不能依赖 `.bridge-preserve` 之外的黑盒。

### 3.4 Backtest → Fix 循环（#5471 回测分离）

按 #5471 的分离方向，回测与修复是**两个独立逻辑 lane**，可以在不同 lease、不同工作区，甚至不同 runtime；不能假设共享 `/work` 或共享控制面文件系统。循环完全通过 mailbox + git/artifact 引用完成：

```text
bt lane (lease bt-L)                          fix lane (lease fix-L)
────────────────────                          ─────────────────────
1. 在独立租约跑回测
2. 失败：push 回测分支/报告
   payload_ref = git://...@<sha>:reports/fail.json
3. mailbox_send(request, to=fix, correlation=bt-loop-42)
                                      4. poll → ack accepted
                                      5. 取 ref，检查 commit，复现/修复
                                      6. push fix 分支
                                      7. mailbox_send(response, to=bt,
                                         payload_ref=git://...@<fixsha>,
                                         metadata={result:"done"})
8. poll response → ack
9. 用 fixsha 重新跑回测
   ├─ pass：发 event done（或直接结束循环）
   └─ fail：带新证据发新 request（新 idempotency_key，同 correlation 链）
```

规则：

- **失败证据必须可复现**：`payload_ref` 包含失败 commit、测试命令、失败摘要/完整日志 ref；`body` 只写短摘要，不塞完整日志。
- **不重复派发相同失败**：发送方用 `fingerprint = sha256(test_id + commit + first_error)` 做幂等键的一部分；控制面同 `(from_lane, idempotency_key)` 去重；fix lane 也可按 fingerprint 合并重复 request。
- **回测 lane 不直接写 fix 分支**：只读/验证 ref；修复由 fix lane 完成并 push。若回测需要补测试，作为新 request 或 fix lane 的 response 里说明。
- **循环上限**：`metadata_json.loop_depth` 从 0 开始，超过 8 或超过 TTL 停止并给 keeper 发 `blocked` 摘要（lane_notify 或控制面告警）；防止两个 lane 互相踢皮球。
- **fix lane 不在线**：request 留在 DB，由新 lease/迁移后的 fix lane 处理；回测 lane 不阻塞等待，可继续跑其他用例。TTL 到期转 `expired`，回测发 blocked。
- **与 5471 的接口**：回测 lane 的身份/租约由分离后的调度产生；本协议只要求它拿到 `lane_id`、capability、`payload_ref` 可验证。若 5471 改变回测目录/租约命名，只需保证 `lane_id` 稳定、证据 ref 可读，不需要改 mailbox。

### 3.5 Merge lane 与分支锁

多个 merge lane 同时合 `beta` 或共享 release 分支会互相覆盖/重复合并；只靠 git 冲突检测太晚。用 DB 分支锁串行化**集成动作**：

```sql
-- 见 §2.3 branch_locks；核心约束：
-- ref 唯一；expires_at_ms 过期后可接管；fencing_token 单调递增
```

API：

- `POST /v1/branch-locks/acquire` body `{ref:"refs/heads/beta", ttl_ms:900000, reason:"merge fix/..."}`
  - 无锁或已过期：`fencing_token = old+1`，owner = 当前 lane/lease/epoch，返回 token。
  - 未过期且 owner 是别人：409 + 当前 owner/expiry；不排队，由调用方退避。
  - 已过期：允许接管，但旧 token 立即失效。
- `POST /v1/branch-locks/renew`：必须 owner + 当前 lease_epoch + token；续期 TTL；过期后拒绝。
- `POST /v1/branch-locks/release`：owner + token；置 `released_at_ms`。
- 锁 TTL 建议 15 分钟，每 5 分钟续期；单次持有上限 2 小时，超过必须释放重抢。

执行规则：

1. merge lane 先 acquire `refs/heads/beta`（或目标共享 ref），拿到 `fencing_token`。
2. 在锁内做 `ls-remote`、快进/冲突检查、merge、测试、push；push 前 credbroker/merge 工具校验 token 仍有效且 epoch 未变。
3. push 后按 `bridge branch cleanup -source <branch> -merged-into beta` 清理源分支（遵守既有分支删除策略；`main`/`master`/`beta` 永不删）。
4. release 锁；如果进程死亡，锁到期自动可接管；接管者必须重新 `ls-remote`，不能信任旧 lease 的本地状态。
5. **锁不是事实源**：最终仍以远端 ref、commit 祖先关系、receipts 为准；`fencing_token` 只防止两个 merge lane 同时写。普通 feature 分支不需要锁；保护 ref（`beta`、共享 release）才需要。
6. 锁冲突时不要 force push、不要绕过；在报告/lane_notify 记 blocked 或等待重试。

### 3.6 Keeper 广播与 lane_notify 的分工

| 方向 | 通道 | 用途 | 是否可信 |
|---|---|---|---|
| lane → 控制面/keeper | `lane_notify` 文件 inbox（保留） | start/milestone/done/blocked 生命周期事件；给看板/keeper 线索 | 否，读者必须验 branch/commit/receipts/tasks |
| lane → lane / 控制面 | mailbox `messages` | 请求/响应/事件/控制/handoff，有 ack 和重投 | 控制面鉴权；内容仍需验证 ref |
| 控制面/keeper → lanes | mailbox topic `bridge.control` / `keeper` | 模型切换、暂停、恢复、drain、维护通知 | 控制面/keeper capability 签发 |
| 控制面 → lease | relay WSS → `/v1/mailbox/wake` | 仅唤醒提示 | 否；只提示“去 poll” |

`lane_notify` 的 `done` 仍然是 claim；即使 mailbox 已上线，合并/部署前仍走原来的三重校验。后续可在 phase 4 让 `lane_notify` 与 mailbox `bridge.events` 双写，但不能让 keeper 只信 mailbox 摘要。

## 4. 失败模式与不变量

### 4.1 必须始终成立的不变量

1. **持久化先于投递**：send 返回前消息和 delivery 已提交；push/poll 都从 DB 读。
2. **ack 不丢、不重、不覆盖**：`(message_id, lane_id)` 唯一；同结果重试幂等，不同结果 409。
3. **旧 lease 不能提交**：ack/续锁/handoff 确认都校验 `lease_epoch`；epoch 不匹配拒绝。
4. **消费可重复**：任何消息至少投递一次；消费端按 `message_id`/业务幂等键保证副作用最多一次。
5. **顺序只承诺单流**：同一 `(from_lane, channel_key)` 的 seq 有序；跨流不承诺。
6. **有界**：body、metadata、inbox 深度、重试次数、fan-out、速率都有上限；超限显式失败，不静默丢。
7. **降级不伪造成功**：没有 DB/控制面时不能假装已发送或已 ack；本地 spool 只能暂存，恢复后重放。

### 4.2 失败模式表

| 失败 | 现象 | 协议行为 | 验证点 |
|---|---|---|---|
| lease 在消息处理中死亡 | 消息已 send/push，consumer 没 ack | 消息仍在 DB；delivery 的 lease_epoch 过期后回 pending；新 lease 同 lane_id 重投同一 message_id；旧 ack 409 | 验收 B；side effect 计数=1 |
| 重复投递 | poll 重复返回、push 重发、ack 重试 | 消费端幂等；ack 唯一键；重复 ack 200 idempotent；不同结果 409 | 验收 C；ack 行数=1 |
| 顺序错乱/缺口 | seq 1,3 到达；跨流乱序 | 单流按 seq 处理；gap 缓存等待/补拉，不跳过；跨流无全序 | 单元测试 gap；consumer 不提前处理 3 |
| 背压/限流 | 发送 429；inbox 满；fan-out 超限 | 429 + Retry-After；不静默丢；低优先级可合并/过期；控制/handoff 保留 | 压测；429 后重试成功；无丢消息 |
| standalone/降级 | 无控制面/DB/隧道 | 无 DB 不 ack；relay 断走 poll；无控制面只保留 git/lane_notify 单向；本地 spool 有界重放 | 验收 I；无假成功 |
| 迁移双活/脑裂 | 旧 lease 与新 lease 同时收消息 | epoch fencing；旧 lease ack/续锁/写拒绝；控制面只把新 epoch 当 current | 验收 B；旧 lease 409 |
| relay 隧道断 | push 失败 | 不改变消息状态；退避重试；poll 继续；恢复后 coalesce 唤醒 | 断隧道测试；消息延迟但不丢 |
| DB 短暂不可用 | send/poll/ack 失败 | send 返回 5xx；lane 本地 outbox 暂存同 idempotency_key；不 ack 未处理消息；恢复后重放 | 故障注入；恢复后只一条消息 |
| TTL 到期/重试耗尽 | 消息未 ack 过期 | 状态 `expired`/`dead` 保留审计；不自动删除；通知 sender（event/告警） | TTL 测试；pending 不删 |
| topic 迟到订阅 | 新 lane 没收到旧广播 | 只对发送时订阅者 fan-out；control 状态单独保留，新订阅拉当前 `control_epoch`；历史 event 不回放 | 广播测试；新订阅拿到当前 pause |
| 工件 ref 不可达 | git/bundle/object 不存在 | 接收方 ack `failed` + detail_ref；不无限重试；sender 决定重发 | 引用缺失测试；状态明确 |
| 身份伪造/旧 token | 自报 from_lane、旧 epoch | 服务端从 token 取 from_lane；capability 校验；旧 epoch 409；审计告警 | 负向鉴权测试；403/409 |
| 大消息/secret 泄露 | body 超限、含 token | 400 拒绝；脱敏规则；日志只记 id；payload 走 ref | 体积/脱敏测试；无 secret 落盘 |

### 4.3 关键失败场景细述

**lease 死亡在消息中间。** 典型时序：A send → 控制面提交 → push 到 B → B 处理了一半（或已完成副作用但未 ack）→ lease B 死。控制面不会因为 push 返回 204 就把消息标 acked；delivery 仍是 `pending`/`sent`。租约管理把新 lease 绑定到同一个 `lane_id` 并递增 `lease_epoch` 后，控制面扫描 `message_deliveries`：旧 epoch 的 delivery 重新入队，`attempts+1`，`next_attempt_at_ms` 退避；新 lease poll 到同一 `message_id`。如果旧 lease 在死前实际上完成了副作用但没 ack，新 lease 会再收到一次；这是 at-least-once 的必然代价，必须由消费端幂等键（`message_id` + 业务主键，或本地 `processed_messages` 表）吸收。控制面不能承诺 exactly-once。

**重复投递。** 重复来源有三类：push 重试、poll 在 ack 前重复返回、ack 响应丢失后发送方重试 ack。前两类靠“消息不删除 + 消费端去重”；第三类靠 `message_acks` 主键和“同结果 200 idempotent / 不同结果 409”。若 consumer 在副作用之后、ack 之前崩溃，恢复后必须能识别该 `message_id` 已处理（本地持久表或业务唯一键），否则就会重复执行。测试必须覆盖这个窗口，而不只是“ack 两次”。

**顺序。** `seq` 只在 `(from_lane, channel_key)` 内连续；不同发送者、不同 topic 之间没有全局顺序。控制面的 `created_at_ms` 受时钟影响，不能用于严格排序。consumer 对同一流看到 gap 时不得跳过；如果缺失消息已过期/死信，控制面必须返回明确 `gap` 状态，而不是让 consumer 永久等待。广播用 `control_epoch` 表达“新指令覆盖旧指令”，不靠时间戳猜。

**背压/限流。** 每个 lane 有发送速率、未 ack 深度、单消息大小、topic fan-out 上限。超限时 send 返回 429 + `Retry-After`，并保留客户端 idempotency_key；控制面不把超限消息悄悄丢弃。对于大量重复进度 `event`，允许按 `(correlation_id, kind, 短时间窗)` 合并/覆盖（只保留最新进度，最终 response 不合并）；`control`/`handoff`/`request`/`response` 永不合并丢弃。delivery 重试有上限和退避，避免坏收件人拖垮 worker；超过上限进 `dead` 并告警，但不删审计。

**standalone 部署退化。** 需要区分四种模式，不能一种 fallback 混过去：

| 模式 | 可用能力 | 行为 |
|---|---|---|
| 完整控制面 + 统一 DB + relay | 全部 | push + poll + ack + branch locks |
| 统一 DB 可用，relay 隧道断 | 无 push，有 poll | 消息留在 DB；lane 用 MCP/HTTPS poll；恢复后 push 只做唤醒 |
| 控制面 API 短时不可用，DB 尚在 | 无法 send/poll/ack | lane 本地 outbox（0600、有界、带 idempotency_key）暂存；未 ack 的消息不丢；恢复后重放；不伪造成功 |
| 无控制面 / 无统一 DB（standalone） | 仅 git + 本地文件 + 旧 lane_notify | 不提供 lane↔lane mailbox；lane_notify 仍可写本地/控制面文件（若挂载）；跨执行端只能通过 git ref 交换；明确标记 degraded，不假装有消息投递 |

旧 schema（尚未合入 #5467 mailbox 迁移）时，控制面以 feature flag `mailbox_v1` 关闭新 API；lane 侧工具返回 `unavailable`，不写未知表。回滚时保留消息表只读，不删除已投递审计；重新启用后按 idempotency key 重放。

## 5. 分期实现与验收

### 5.1 分期

| 阶段 | 内容 | 交付物 | 依赖/退出条件 |
|---|---|---|---|
| **P0 契约与 schema** | 与 #5467 对齐统一 DB 方言/迁移；冻结 `messages`/deliveries/acks/cursors/branch_locks；定义 capability claims、API/MCP 工具名、错误码 | 本文档 + 迁移 SQL 评审 + 字段兼容表 | #5467 schema 负责人确认；旧 `lanequeue` 不被复用 |
| **P1 存储核心** | `internal/mailbox` store：事务分配 seq、idempotency、delivery 状态机、ack 唯一键、TTL/dead、cursor、限流计数；不接网络 | 单测覆盖并发 send、重复 key、重复 ack、旧 epoch、gap、过期 | `go test ./internal/mailbox`；无 secret 落库 |
| **P2 API 与身份** | 控制面 HTTP API；capability token 校验/签发接线；MCP 工具 `mailbox_send/poll/ack/state`；`lane_notify` 保持 | 控制面集成测试；鉴权负向测试；MCP tools/list 含新工具 | lane 只能以自己的身份发送/读自己收件箱；旧工具不回归 |
| **P3 push + poll** | lease 本地 wake helper；relay 隧道调用 `/v1/mailbox/wake`；push worker/退避/合并；长轮询；限流/背压 | 隧道断/lease 死/重复 push 的集成测试；metrics | push 失败不影响 poll；无正文进隧道 |
| **P4 交互模式** | request/response、topic 广播+control_state、handoff cursor/epoch、回测→修复模板、branch locks 接入 merge/credbroker | 模式级集成测试；迁移测试；branch lock 争用测试 | 验收 A–G 通过；旧迁移测试不回归 |
| **P5 硬化与灰度** | standalone/降级 spool、审计/脱敏、保留清理、dash 只读视图、灰度开关/回滚 | 故障注入、压测、runbook；beta 合入评审 | 验收 H–L 通过；可关闭 feature flag 回退 |

实现落点建议（避免与 #5467 并行抢文件）：

- 统一 DB schema/迁移：落在 #5467 的 `internal/bridgedb` 迁移目录；本 lane 不直接改该分支，先以本文档作为输入。
- mailbox store：新增 `internal/mailbox/`，只依赖统一 DB 的 store 接口/事务；不 import `internal/lanequeue`。
- 控制面 API：`cmd/bridge/mailbox.go` 或控制面已有 HTTP 服务注册；不要新增公网监听。
- MCP 工具：`deploy/codeg-mcp-workspace.py` 工具表 + `deploy/test_lane_notify_inbox.py` 同级测试；relay 过滤名单只放行 mailbox 工具，不能放回 `workspace_control_bash` 之类未评审工具。
- push helper：复用 `internal/tunnel`/relay 现有流；新增 lease 本地端点，不新造隧道。
- 迁移接线：`cmd/acp-remote/migrate.go` 只负责在绑定新 lease 时调用控制面 `bind/epoch`；mailbox cursor 留在 DB，不写进 `.bridge-preserve`。

### 5.2 验收测试

#### A. 两个不同 lease 的 lane 交换消息（必做）

- 准备控制面 + 两个 fake/真实 lease：`lane-a` 绑定 `lease-A`/epoch 1，`lane-b` 绑定 `lease-B`/epoch 1；两者 `lane_id` 不同、lease 不同。
- `lane-a` 调 `mailbox_send(to=lane-b, kind=request, idempotency_key=req-1, payload_ref=git://...)`；断言 DB 有一条 message、一条 delivery、seq 从 1 开始。
- 控制面 push worker 向 `lease-B` 发 wake（可注入）；`lane-b` poll 收到消息并 ack `accepted`；断言 ack 行存在、delivery=acked。
- `lane-b` 发 `response(correlation_id=req-1)`；`lane-a` poll 收到并 ack。
- 断言：双方看到相同 message id/correlation；没有重复消息；push 丢失时仅靠 poll 也能在 `wait_ms` 内完成。
- 反向：`lane-b` 不能读 `lane-a` 的收件箱；`lane-a` 不能伪造 `from_lane=lane-b`。

#### B. 杀死 lease 后重投（必做）

- `lane-a` 向 `lane-b` 发 request；控制面 push；测试 consumer 在“收到消息并执行一次副作用”后、调用 ack 前被 kill。
- 租约管理器把 `lane-b` 重新绑定到 `lease-B2`，`lease_epoch` 从 1 变 2。
- 断言：原 delivery 在旧 epoch 下不 acked；控制面重投同一 `message_id` 给新 lease；新 lease 消费端幂等表识别已处理（或第二次副作用被业务幂等键拒绝），最终 ack 成功。
- 用旧 epoch 调 ack 必须 409 `stale_lease_epoch`，且不能覆盖新 ack。
- 断言：`attempts >= 2`，消息最终 `acked`，副作用计数仍为 1（若模拟“副作用后 kill”）。

#### C. ack 去重（必做）

- 对同一 `(message_id, lane_id)` 连续两次 ack 同结果：第一次 200，第二次 200 `idempotent:true`；`message_acks` 只有一行。
- 重复 poll 返回同一消息；consumer 按 `message_id` 去重，业务处理次数为 1。
- 对同一消息换 `result=done` 再 ack：409，原 ack 不被覆盖。
- 模拟 ack 响应丢失后重试：发送方用同请求重试，服务端返回原 ack 状态；不得产生第二条 ack/第二次 fan-out。

#### D. 身份与能力（必做）

- 自报 `from_lane=other` 被忽略/拒绝；无 topic 发布 capability 发广播 403；未订阅 topic poll 不到；旧 epoch token 全部写操作 409/403。
- `lane_notify` 仍按原文件格式落盘，旧读者不回归。

#### E. 顺序、缺口与 TTL

- 同一流注入 seq 1、3；consumer 不处理 3 直到 2 到达或收到明确 gap/过期状态；跨流并发不要求全序。
- TTL 到期未 ack：delivery=expired，消息保留审计，不自动删；重试耗尽=dead 并告警。
- 发送速率/未 ack 深度超限返回 429 + `Retry-After`，重试后成功；无消息被静默丢弃。

#### F. 广播（模型切换/暂停）

- 控制面发布 `lane.pause`（epoch 1）到 `bridge.control`；两个订阅 lane 收到并 ack；重复投递不重复暂停。
- 发布 `lane.resume`（epoch 2）；旧 epoch 1 重放被忽略；新订阅 lane 通过 `control-state` 直接拿到 epoch 2，不依赖历史消息。
- 非控制面 principal 发布 `bridge.control` 被拒绝。

#### G. Handoff 与分支锁

- 同 lane 从 lease 1 迁到 lease 2：迁移前有未 ack 消息；新 lease `mailbox_state` 拿到 cursor 和未 ack；旧 epoch ack 拒绝；cursor 不重置。
- 跨 lane handoff：`kind=handoff` 带 `state_ref` 与 cursor；接收方验证 commit/ref 后 ack；发送方在 ack 前不删状态。
- 两个 merge lane 同时 acquire `refs/heads/beta`：一个成功，另一个 409；持锁者过期后接管者拿到更大 `fencing_token`，旧 token renew/release/push 校验失败；无 force push。

#### H. Backtest → Fix 循环（#5471）

- 回测 lane 在独立 lease 失败，push 分支/报告，发 request；fix lane 在不同 lease ack accepted、修复、push、发 response；回测验证新 commit 并重跑通过。
- 重复 request 同 idempotency_key 不重复 fan-out；fix lane 离线时 request 保留到 TTL；TTL 到期回测标记 blocked/expired；循环深度超限停止。

#### I. 降级与故障注入

- relay 隧道断开：push 失败但 poll 仍能收到，消息不丢；恢复后不重复副作用。
- 控制面 API 短时 5xx：lane 本地 outbox 暂存同 idempotency_key，恢复后重放只生成一条消息；未处理消息不 ack。
- 统一 DB 不可用/未迁移：API 返回明确 unavailable；lane_notify 旧路径仍可用；不写未知表、不伪造 ack。
- 大 body/含 secret：400 拒绝；日志无 token/正文；payload_ref 不可达时 ack failed 且不无限重试。

### 5.3 合入与验收清单

- [ ] `docs/cross-executor-interaction.md` 在 `fix/cross-executor-interaction-20261216`，推送后 `git ls-remote` 可见。
- [ ] 设计覆盖：现状通道清单与缺口、统一 DB mailbox schema/API、5 类交互模式、5 类失败模式、分期与验收测试。
- [ ] 与 #5467 的 schema/迁移负责人确认字段；与 #5471 的回测 lane/租约负责人确认 `lane_id` 与证据 ref 约定。
- [ ] 验收 A/B/C（不同 lease 交换、kill lease 重投、ack 去重）在 P3/P4 实现后必须自动化通过。
- [ ] `lane_notify` 兼容：旧事件文件/读者不回归；新问题写结算报告并在 `lane_notify` 上报。

## 6. 未决问题（实现前需确认）

1. **统一 DB 方言与事务能力**：#5467 最终用 SQLite 还是其他存储、是否支持上述唯一索引/事务/`json_valid`；DDL 需按实际方言改写，但语义不变。
2. **lane 身份来源**：`_meta.laneId` 当前未下发（`docs/lane-notify-inbox.md` §7.1）；需要由派发参数或 acp-remote 绑定注入 capability，才能做到“只能以自己身份发送”。这是 P2 的前置。
3. **push 端点位置**：relay 目前转发执行端 HTTP/WS 端点；P3 要确认 `/v1/mailbox/wake` 挂在 lease 本地 helper 还是 acp-remote 目标侧，以及如何在无 agent 运行时只落 hint 文件。
4. **topic 保留策略**：`bridge.control` 需要保留当前 control 状态；历史 `event` 是否保留、保留多久，需与 keeper/看板需求对齐。
5. **#5471 细节**：回测分离后的 lane 命名、租约来源、证据目录尚未在本仓文档中固化；本文按“独立 lane + git/artifact ref”设计，实现前需与 5471 对齐。
6. **分支锁执行点**：仅在 merge 工具检查是 advisory；若要强约束，应把 `branch_locks` 校验接进 credbroker 的 push/merge 授权路径（需评估与现有 capability 授权的关系）。

---

CROSS-EXECUTOR-INTERACTION-1037-DONE
