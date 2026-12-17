# Lane 持久派发队列 MVP（2026-12-16）

状态：MVP，实现于 `internal/lanequeue` + `bridge laneq`。设计调查见
`docs/lane-queue-internal-20261216.md`（报告分支
`fix/bridge-lane-queue-internal-20261216`）。

## 为什么需要它

控制面原先的派发是“request → 立刻找后端 → 立刻开会话”。当所有会话槽位都满时，
请求只能失败或由调用方自己重试，缺少：

- 跨进程、跨重启的**排队**；
- 可配置的**深度上限**和 TTL；
- 以 `dispatch_id` 为键的**幂等**，避免同一任务被派发两次；
- 对 429/5xx/超时的**明确失败语义**（尤其不能把“结果未知”当成可安全重试）。

lane 队列只保存任务规格，**不保存凭据、不保存会话 transcript**。真正的会话由
派发端点（`Dispatcher`）在收到请求时创建。

## 组成

| 层 | 位置 | 职责 |
| --- | --- | --- |
| 存储 | `internal/lanequeue/store.go` | SQLite 票据、状态机、TTL、深度、事件 |
| 派发 seam | `internal/lanequeue/dispatcher.go` | `Dispatcher`/`Capacity` 接口、fail-closed 默认实现 |
| HTTP 适配器 | 同上 | POST JSON、Bearer、`Idempotency-Key`、非 2xx 分类 |
| 调度器 | 同上 `Engine` | 过期/恢复 → 探容量 → claim → 派发 → 记账 |
| CLI | `cmd/bridge/laneq.go` | `enqueue` / `list` / `cancel` / `complete` / `pause` / `resume` / `serve` / `inbox-wake` |
| owner | `bridge laneq serve` | 单实例派发器；`<queue>.serve.lock` 保证同一队列只有一个写者 |
| dash | `internal/dash` | 只读 SQLite 视图，不参与调度或写操作 |

SQLite 驱动是 `modernc.org/sqlite`（纯 Go，`CGO_ENABLED=0` 可构建）。写连接使用
WAL、`busy_timeout`、`_txlock=immediate`、单连接，深度检查和 claim 在事务内完成。
默认文件 `~/.local/state/bridge/lane-queue.db`（`0600`），可用
`BRIDGE_LANE_QUEUE` 或 `BRIDGE_STATE_DIR` 覆盖。

`bridge laneq` 的所有子命令（包括 `serve`）都通过 `lanequeue.Open` 启动：它会
自动创建父目录、数据库文件、WAL 和 schema（`CREATE TABLE IF NOT EXISTS`），
重复/并发启动是幂等的；部署不依赖预先存在的 `lane-queue.db`。

## 状态机

```
queued ──claim──> granted ──2xx──> dispatched ──complete──> completed
  │                  │                 │
  │                  ├─retryable──────> queued（带 backoff）
  │                  ├─rejected/unknown/超次数──> failed / unknown
  │                  └─grant lease 过期──> queued（账本无 started）或 unknown（有 started）
  ├─cancel──> cancelled
  └─TTL─────> expired
```

- **unknown**：派发结果可能已经到达端点（超时、连接中断、5xx/408、账本已有 started
  但租约过期）。这类票据**绝不自动重试**，必须人工核对。
- **failed**：端点明确拒绝（4xx，不含 408/429），或重试次数用尽。
- **queued 重试**：仅用于可确定“未送达/未接受”的失败，按 `RetryBackoff` 退避。

默认值：`max_depth=26`（2×目标并发 13），硬顶 `512`；TTL `45m`；grant lease
`2m`；失败退避 `5s`；最大尝试 `5`。队列满返回 `QueueFullError`，CLI 退出码 `3`
（429 语义）；`dispatch_id` 与未终结账本冲突返回 `4`；用法错误 `2`。

## CLI

```sh
# 入队（dispatch_id 是幂等键，同一 ID 重复入队返回原票）
bridge laneq enqueue \
  -dispatch-id task-20261216-001 -agent pi -dir /work/repo \
  -prompt '修复 ...' -priority 10 -ttl 45m

bridge laneq list -state queued -limit 30
bridge laneq list -json
bridge laneq cancel task-20261216-001 -reason 'superseded'
bridge laneq complete task-20261216-001 -detail 'receipt observed'
bridge laneq pause -pause-reason 'cutover pause'
bridge laneq resume -resume-reason 'rollback complete'

# 常驻 owner（独立进程）；默认 fail-closed：没有 URL/token 拒绝启动
BRIDGE_LANE_DISPATCH_TOKEN=... \
bridge laneq serve -config ~/.config/bridge/backends.json \
  -dispatch-url https://control.example/v1/lane/dispatch -interval 3s \
  -inbox-root ~/.local/state/bridge/lane-inbox

# 验收/单次 tick
bridge laneq serve -once -json ...

# lane inbox 唤醒状态（默认只读 Peek；-poll 才推进水位）
bridge laneq inbox-wake -json
```

### 上线（owner）与默认安全态

- **owner 进程**：`bridge laneq serve` 就是队列 owner。它不依赖预置数据库，
  启动时由 `lanequeue.Open` 自动建父目录（0700）、数据库（0600）、WAL 和
  schema；失败/并发首次初始化均为幂等。每个数据库只允许一个 `serve`
  （`<queue>.serve.lock`，第二实例退出码 2）。
- **默认不是自动“已暂停”**：新库默认 active（可派发），但默认已经是安全态：
  `serve` 缺少 `-dispatch-url` 或 token 环境变量时 fail-closed 拒绝启动；
  未配置可用容量时只产生空 tick；默认槽位守卫为 target 13 / floor 8 / hard max 18；
  队列满在 CLI 以退出码 3 返回；`unknown` 永不自动重试。
- **计划上线/维护时先 pause**：在启动 owner 或切换端点前执行
  `bridge laneq pause -pause-reason 'cutover'`。pause 期间 Tick/Refill 零派发，
  但保留 queued 票据与待补位触发；确认后 `bridge laneq resume` 回滚暂停，
  待补位触发按原窗口继续，不会因 pause 丢失或重复派发。
- **done 事件补位 1:1**：`complete`（或 keeper 的完成回执）写 `done` 事件并入队
  一个 refill trigger；释放一个槽位就只补一张 queued 票，且受默认 13/18/8 槽位帽
  约束。同一个 30s refill 窗口内多次 done 会合并为一次触发（`RefillRateLimited`
  期间保持 pending），窗口到期后补位到当前空槽数，不超发。仓库内 keeper 仍负责
  调 `complete` 或写 lane-inbox done 事件，队列不会自动推断远端会话完成。
- **dash 读面**：数据库缺失时 dash 返回 `missing=true` 空态且不创建文件（不是
  错误）；数据库存在后，默认纯被动观察因“不触碰 live WAL/SHM”会报
  `errLiveSQLite`。上线面板时在 dash 显式加 `-legacy-sqlite-reads`（兼容直读，
  仍不写队列），或后续改用 owner socket 只读端点；不要让 dash 参与写。
- **与统一 `bridge.db` 的边界**：phase 1 中 legacy `lane-queue.db` 仍是权威，
  `BRIDGE_DB_*` 影子写入默认关闭。若启用影子写入，`laneq serve` 会成为目标
  SQLite 的直写者；此时不要在同一 `bridge.db` 上同时运行独占写锁的
  `bridge db serve`（`fslock.ErrSQLiteWriterBusy`），除非 `laneq` 改走 owner
  socket（当前未接线）。`laneq serve` / `laneq complete` 等写命令与
  `stateowner` 不可共用同一文件。

### 生产部署清单（供主会话执行；本分支不部署）

控制面 compose 新增一个 `laneq` service（与现有服务同一 `bridge-control:local`
镜像、`network_mode: host`、`restart: unless-stopped`、`init: true`、
`read_only: true`、`user: "1000:1000"`、`HOME=/home/bridge`）：

- **挂载**：
  - `/home/collin/.config/bridge:/home/bridge/.config/bridge:ro`（`backends.json`）
  - `/home/collin/.local/state/bridge:/home/bridge/.local/state/bridge:rw`
    （`lane-queue.db`、`lane-queue.db.serve.lock`、`dispatch` 账本、lane-inbox）
  - `tmpfs: [/tmp]`
- **入口/命令**：`entrypoint: ["/usr/local/bin/bridge"]`；
  `laneq serve -config /home/bridge/.config/bridge/backends.json -interval 3s
  -inbox-root /home/bridge/.local/state/bridge/lane-inbox`
- **env**：
  - `HOME=/home/bridge`
  - `BRIDGE_CONFIG=/home/bridge/.config/bridge/backends.json`
  - `BRIDGE_LANE_QUEUE=/home/bridge/.local/state/bridge/lane-queue.db`（可选，
    与默认 HOME 路径一致）
  - `BRIDGE_LANE_DISPATCH_URL=<dispatch endpoint>`
  - `BRIDGE_LANE_DISPATCH_TOKEN=<token>`：经宿主 0600 `env_file` 注入，不写 argv，
    不回显；未配置时 owner 拒绝启动（退出码 2）
  - phase 1 不设置 `BRIDGE_DB_ENABLE` / `BRIDGE_DB_WRITE` / `BRIDGE_DB_READ`
    （或仅 dash 按需设置 `BRIDGE_DB_READ=lane_queue`）；若启用 `bridge db serve`，
    另给 `BRIDGE_DB_SOCKET`，且确保同一 `bridge.db` 上只有 owner 一个写者
- **`bridge db serve`（若单独启用）**：`-db` 指向统一库，`-socket` 指向同 UID
  私有目录中的绝对路径；socket 父目录必须事先存在且 0700（`install -d -m 700`），
  否则 `stateowner.Serve` 会因 `checkPrivateDir` 拒绝启动。DB 文件本身由
  `bridgedb.Open` 自动创建。
- **dash**：现有 8765 服务增加 `-legacy-sqlite-reads` 才能展示已存在的 lane 队列；
  不加时 missing 空态正常、live 文件会报告不可被动直读。不要把 dash 指向单独
  owner socket 以外的写路径。
- **上线顺序建议**：先部署 dash/owner → 对空库执行 `laneq pause` → 接入 keeper
  `complete` / inbox-wake → 确认 `/api/state` 与 `laneq list -json` → resume。


`-prompt-file` 读取大任务文本；也可以只写 `-prompt-ref` 让执行端按引用取任务书。
正文上限 1 MiB。`-prompt` 和 `-prompt-file` 不能同时使用。`complete` 用于回执
尚未自动接线时的显式收敛；它只更新队列票据，不伪造 dispatch 收据。

`serve` 对同一队列文件加单实例锁（`<queue>.serve.lock`）；第二个进程直接退出，
避免两个 tick 在写 inflight 预留之前重复探测同一个空位。


## 依赖 join（depends_on，phase 1）

票据可以声明一个或多个前置依赖（`depends_on`），形成 join 节点：

- **ready 语义**：只有当所有依赖票据都进入 `completed` 时，该票据才可被
  `PeekNext`/`ClaimNext`/`ClaimTicket` 选中。`queued`、`granted`、`dispatched`、
  `cancelled`、`failed`、`unknown`、`expired` 以及尚未入队的前向引用都保持阻塞；
  依赖在每次 peek/claim 时动态求值，依赖完成后无需重新入队。
- **引用解析**：`depends_on` 的每一项可写 `ticket_id` 或 `dispatch_id`，两者共享
  引用命名空间（未强制跨列全局唯一）。重复项按首次出现顺序去重，空项、空白或
  超长引用返回 `lanequeue: invalid request`。
- **环检测**：入队时在同一事务内对现有票据 + 新票据做全图 DFS 环检测；发现环返回
  `ErrDependencyCycle`（`lanequeue: dependency cycle: ...`），不写入票据/依赖/事件。
  前向引用本身允许，但当目标票据入队导致闭环时会被拒绝。
- **存储与兼容**：legacy SQLite 新增 `ticket_deps` 规范化表（`schema_version=2`），
  `tickets` 主表未改列；旧库通过 `CREATE TABLE IF NOT EXISTS` 自动补表，只读
  `ReadView` 遇到缺表旧库时把依赖视为空。统一 DB 影子镜像把 `depends_on` 写入
  `payload_json`，`ReadUnifiedView` 会还原该字段。
- **phase 1 边界**：依赖失败/取消不会自动取消或标记依赖方，依赖方保持 `queued`
  阻塞等待人工处置；不支持运行时修改依赖，也不做依赖失败/超时传递。

CLI（逗号分隔，可重复指定）：

```sh
bridge laneq enqueue -dispatch-id join-1 -agent pi -dir /work/repo \
  -prompt '汇总前面两个任务' -depends-on dep-a,dep-b
bridge laneq enqueue -dispatch-id join-1 ... -depends-on dep-a -depends-on dep-b
```

JSON/API 字段为 `depends_on`（`EnqueueRequest.DependsOn` 入参，`Ticket.depends_on`
出参，`omitempty`）；HTTP 派发 payload 与 `lanequeue.Request` 同样透传
`depends_on`。`bridge laneq enqueue` 人类输出在存在依赖时回显 `depends_on: ...`，
`list -json`、`Store.Get`/`List`/`PeekNext`/`Claim*` 与 dash 视图均返回该字段。

## 派发端点契约

`serve` 每 tick 先刷新 router 健康缓存，再用 `CandidatesFor` 找有会话能力且有空槽的
后端。tick 内按后端维护剩余空槽预算：首个容量快照扣掉已持久化的 inflight 预留，
每次成功派发（`MarkDispatched`）再递减；可用空位总数是本 tick 的批量上限（`-max-batch` 只是硬顶），
后端按轮转选择，不再重复使用 `eligible[0]`。派发前会调用 sched 的
`ReserveInflightMB`（60s TTL），确定失败时释放，unknown 保留到 TTL 以便人工核对。
选定票据后按 ticket_id 精确 claim，避免 `PeekNext`/`ClaimNext` 之间换票。

然后 POST 一个 JSON：

```json
{
  "ticket_id": "lq-...",
  "dispatch_id": "task-...",
  "claim_token": "...",
  "agent_type": "pi",
  "working_dir": "/work/repo",
  "prompt_ref": "...",
  "prompt": "...",
  "model": "...",
  "backend": "colab-a",
  "priority": 10,
  "est_mb": 0,
  "depends_on": ["task-20261216-000"]
}
```

请求头：

- `Authorization: Bearer <BRIDGE_LANE_DISPATCH_TOKEN>`
- `Idempotency-Key: <dispatch_id>`
- `X-Bridge-Dispatch-ID: <dispatch_id>`
- `X-Bridge-Ticket-ID: <ticket_id>`

响应建议为 JSON：`{"external_id":"...","detail":"..."}`；`session_id` 可作为
`external_id` 的别名。2xx 表示**已接受**；空响应或非 JSON 的 2xx 也按已接受处理
（不会自动重发）。

### 非 2xx 的 fail-closed 分类

| 状态 | 处理 | 票据 |
| --- | --- | --- |
| 2xx | 成功，记 `external_id` | `dispatched` |
| 429 | 读 `Retry-After` 作为退避；停止本 tick | `queued`（非永久） |
| 408 / 5xx | 结果未知，不自动重试；停止本 tick | `unknown` |
| 400/401/403/404/409/422 等 4xx | 明确拒绝；停止本 tick | `failed` |
| 其他非 2xx | 结果未知 | `unknown` |
| DNS/连接拒绝/证书错误 | 确定未送达，可重试 | `queued` |
| 超时/连接重置/EOF | 可能已送达，不自动重试 | `unknown` |

派发前还会尝试在 dispatch 账本写一条 started（`dispatch.Claim`）。账本写入失败是
fail-open（只记录警告），但账本已有的未终结 started 会让票据直接失败，避免双派。

## 运维与安全

- token 只从环境变量读取（默认 `BRIDGE_LANE_DISPATCH_TOKEN`），不落盘、不打印、
  不写日志；错误信息只包含变量名。
- 队列文件权限 `0600`；数据库只存任务规格，不存 token 或完整会话。
- `serve` 在 claim 任何票据之前先 `Dispatcher.Check()`；没有端点或 token 直接退出，
  不会回退到本地执行。
- `working_dir` 由派发端点在目标执行端解析；控制面不做本地 `stat`（控制面与执行端
  可能不共享文件系统）。
- dash 只打开 SQLite 的只读连接，不创建、不修改队列文件。数据库文件不存在时按
  “未初始化”的空队列展示（`missing=true`，面板显示未启用），不是读取错误；
  文件损坏或不可读仍显示错误，二者不混淆。

## 验收冒烟

```sh
go test ./internal/lanequeue ./internal/dash ./cmd/bridge
CGO_ENABLED=0 go build ./cmd/bridge

tmp=$(mktemp -d)
./bridge laneq -db "$tmp/q.db" enqueue -dispatch-id smoke-1 \
  -agent pi -dir /work -prompt 'echo smoke'
./bridge laneq -db "$tmp/q.db" enqueue -dispatch-id smoke-2 \
  -agent pi -dir /work -prompt 'join smoke' -depends-on smoke-1
./bridge laneq -db "$tmp/q.db" list -json
# 闭环必须被拒绝（非 0 退出，错误包含 dependency cycle）：
./bridge laneq -db "$tmp/q.db" enqueue -dispatch-id smoke-3 \
  -agent pi -dir /work -prompt 'cycle' -depends-on smoke-4
./bridge laneq -db "$tmp/q.db" enqueue -dispatch-id smoke-4 \
  -agent pi -dir /work -prompt 'cycle' -depends-on smoke-3
# 无端点时必须 fail-closed，退出码 2：
./bridge laneq -db "$tmp/q.db" serve -once
```

## 合入后删源分支（队列边界）

lane 队列只负责任务规格与派发状态，不持有 git 工作区，也不在票据完成时自动
删除远端分支。merge lane 必须在合入提交推送成功后执行
`bridge branch cleanup -source <branch> -merged-into <ref>`：删除源分支并用
`ls-remote` 复核不存在（`main`/`master`/`beta`/`backup*`/`live*` 永不删除）。
常规 lane capability 无 delete 权限时工具返回 `pending-delete-denied`（exit 4），
按 `docs/merge-branch-cleanup-20261216.md` 在结算报告与 `lane_notify` 上报，
交控制面清理；不得 force push 或绕过策略。

## 已知边界（MVP）

- 仓库内没有 codeg 的 prompt-send 客户端，因此本阶段提供 HTTP seam 适配器；
  已有控制面网关可按上面的契约接入，后续可再加原生适配器。
- 完成回执通过 `bridge laneq complete` 接线，尚未接入 receipt/session 自动回调；
  `dispatched` 超过 `-dispatched-ttl`（默认 45m）没有回执会转 `unknown`，并尽量在
  dispatch 账本追加 unknown 事件；不会自动重发。
- `unknown` 票据不会自动恢复；需要人工核对账本和端点后，以新的 `dispatch_id` 重新
  入队（或直接更新票据状态）。
- 队列深度只统计 `queued`；`granted` 由 grant lease 恢复，`dispatched` 由
  `complete`、回执或 `dispatched-ttl` 转 unknown 收敛。
- 账本 claim 写入失败仍是 fail-open（只记 warning 后派发）；这是既有边界，改
  fail-closed 需要单独的兼容性评审。
- `depends_on` phase 1 仅以 `completed` 放行依赖；失败/取消不会级联，依赖图在
  入队后不可修改，详见「依赖 join」小节。
