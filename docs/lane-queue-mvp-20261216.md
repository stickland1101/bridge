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
| CLI | `cmd/bridge/laneq.go` | `enqueue` / `list` / `cancel` / `complete` / `serve` |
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

双心跳（阶段 1，见 `docs/double-heartbeat-separation-20261216.md`）：
lease/liveness 心跳（`LeaseHeartbeatMS` / `lease_heartbeat_at_ms`）只续租约存活
期限，单独过期**不释放** claim；lane progress 心跳（`ProgressHeartbeatMS` /
`progress_heartbeat_at_ms`）单独过期才释放 claim（回到 queued，或账本已有
started 行时 unknown）。两者是独立字段/类型与独立 TTL。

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

# 常驻派发器；默认 fail-closed：没有 URL/token 拒绝启动
BRIDGE_LANE_DISPATCH_TOKEN=... \
bridge laneq serve -config ~/.config/bridge/backends.json \
  -dispatch-url https://control.example/v1/lane/dispatch -interval 3s

# 验收/单次 tick
bridge laneq serve -once -json ...
```

`-prompt-file` 读取大任务文本；也可以只写 `-prompt-ref` 让执行端按引用取任务书。
正文上限 1 MiB。`-prompt` 和 `-prompt-file` 不能同时使用。`complete` 用于回执
尚未自动接线时的显式收敛；它只更新队列票据，不伪造 dispatch 收据。

`serve` 对同一队列文件加单实例锁（`<queue>.serve.lock`）；第二个进程直接退出，
避免两个 tick 在写 inflight 预留之前重复探测同一个空位。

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
  "est_mb": 0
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
./bridge laneq -db "$tmp/q.db" list -json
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
