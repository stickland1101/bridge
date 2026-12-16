# lane-queue depends_on join phase 1（LANE-QUEUE-DEPENDS-ON-1318）

- lane_id：`lane-dependson1318`
- 分支：`fix/lane-queue-depends-on-20261216`
- 基线：`bridge beta=faf48f5eab15dfba517d26efcf10fd9574d11d06`
- 代码提交：`20dfbec177ed88b2385d60133fafa35d121eb2fb`
- 隔离目录：`/work/bridge-lane-dependson1318-uniq`
- 会话临时目录：`/tmp/lane-dependson1318`
- Marker：`LANE-QUEUE-DEPENDS-ON-1318-DONE`

## Gate0

- `hostname` = `1b7f55cfdcf2`，非 `hcss-ecs-47d5`；`/work` 存在。
- `df -h /work`：overlay 108G，可用 107G（≥20G），磁盘预检通过。
- `/work/bridge` 的 `origin` 为
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`，
  与目标仓库一致。
- 远端 `beta` 经 `git ls-remote` 复核为
  `faf48f5eab15dfba517d26efcf10fd9574d11d06`；本分支从 `origin/beta` 新建隔离
  worktree，未直推 `main`/`beta`，未使用匿名克隆或禁用脚本的 git 参数。
- 凭据经 capability broker（`cred-git-helper` / `BRIDGE_CRED_*`）使用，未落盘。
- 说明：会话迁移后旧 worktree/tmp 在磁盘上不存在，本分支按迁移后的磁盘现状
  重建了隔离 worktree，并重新应用代码、测试、文档改动；以下证据均来自重建后的
  工作区与当前 `origin/beta` 基线。

## 问题确认

按任务要求核实 `internal/lanequeue` 运行时路径：

1. `EnqueueRequest`/`Ticket` 没有 `depends_on` 字段，SQLite schema 没有依赖存储。
2. `PeekNext`/`ClaimNext`/`ClaimTicket` 只按 state/优先级/时间选票，无法表达
   “所有前置依赖 completed 才 ready”的 join 语义。
3. 入队路径没有依赖环检测，前向引用或互相依赖会形成永远不可调度的阻塞票。
4. CLI `bridge laneq enqueue`、HTTP dispatch payload、统一 DB 影子镜像与 dash
   读视图都没有透传/返回依赖信息，文档缺少 API/语义说明。

## 改动点

### `internal/lanequeue/store.go`

- 新增 `Ticket.DependsOn []string`（JSON `depends_on,omitempty`）与
  `EnqueueRequest.DependsOn []string`；新增 `ErrDependencyCycle`。
- schema：新增规范化表
  `ticket_deps(ticket_id, seq, depends_on, PRIMARY KEY(ticket_id,seq), UNIQUE(ticket_id,depends_on))`
  与 `idx_lane_ticket_deps_depends_on` 索引；`meta.schema_version` 升为 `2`；
  `tickets` 主表未加列。建表使用 `CREATE TABLE IF NOT EXISTS`，兼容旧库自动补表。
- `normalizeDependsOn`：trim、拒绝空/空白/超长引用、按首次出现顺序去重；
  `Enqueue` 在同一事务内做 `dispatch_id`/`ticket_id` 冲突检查后、写入前执行
  `checkDependencyCycleTx`（全图 DFS，`ticket_id` 与 `dispatch_id` 均可作为引用
  别名；发现闭环返回 `ErrDependencyCycle: <path>`，不落票据/依赖/事件），随后写入
  `ticket_deps` 行并在 `enqueued` 事件 detail 追加 `depends_on=...`。
- readiness：新增 `readyDependencyClause` SQL 谓词，要求每个依赖都能匹配到
  `tickets.state = 'completed'` 的票据（`ticket_id` OR `dispatch_id`）；未知/前向
  引用、queued/granted/dispatched/cancelled/failed/unknown/expired 均保持阻塞。
  `PeekNext`、`ClaimNext` 的 SELECT 与 `ClaimTicket` 的 UPDATE 都在同一原子语句中
  加入该谓词；依赖在每次 peek/claim 时动态求值，依赖完成无需重新入队。
- 读取路径：`getTicketTx`、`Get`、`List`、`PeekNext`、`ReadView` 均装载
  `DependsOn`。`loadDeps`/`loadAllDeps` 对缺 `ticket_deps` 表的旧库只读视图容错
  返回空依赖；`ReadView` 先关闭 ticket rows 再批量加载依赖，避免单连接嵌套查询。

### `internal/lanequeue/dispatcher.go`

- `Request` 与 `dispatchPayload` 新增 `DependsOn []string`（JSON
  `depends_on,omitempty`）；`HTTPDispatcher.Dispatch` 拷贝到 payload；`Engine.Tick`
  把票据 `t.DependsOn` 透传给派发请求。

### `internal/lanequeue/unified.go`

- `unifiedLanePayload` 新增 `depends_on,omitempty`；legacy→统一 DB 影子镜像与
  `ReadUnifiedView` 反向还原均保留依赖列表。

### `cmd/bridge/laneq.go`

- 新增可重复、逗号分隔的 `dependsOnFlag` 与 `-depends-on ID[,ID...]` flag，接入
  `laneqEnqueue` → `EnqueueRequest.DependsOn`；usage 更新；人类输出在存在依赖时
  回显 `depends_on: ...`。

### `docs/lane-queue-mvp-20261216.md`

- 新增「依赖 join（depends_on，phase 1）」小节：ready 语义、引用命名空间/去重/
  非法输入、入队全图环检测、旧库兼容/影子镜像、CLI/JSON/API/HTTP payload/dash
  返回字段，以及 phase 1 边界（失败/取消不级联、依赖图入队后不可改、不做依赖
  失败/超时传递）。
- 更新 dispatch payload 示例、验收 smoke 命令（含 join 与闭环拒绝）、已知边界。

### `internal/lanequeue/lanequeue_test.go`

新增/扩展用例：

- `TestDependsOnBlocksUntilAllDependenciesCompleted`：依赖按 `ticket_id` 和
  `dispatch_id` 混合引用 roundtrip（Enqueue/Get/List/ReadView/PeekNext 均返回），
  queued/granted/dispatched 依赖均阻塞，全部 completed 后才放行，覆盖
  `PeekNext`/`ClaimNext`/`ClaimTicket`。
- `TestDependsOnForwardReferenceDedupAndTerminalNonCompletion`：前向引用允许但阻塞、
  重复依赖去重、`enqueued` 事件含 `depends_on=`、依赖 cancelled 后依赖方保持
  queued 阻塞（phase 1 不级联）。
- `TestDependsOnCycleDetection`：自环（`dispatch_id`/`ticket_id`）、两节点前向闭环、
  三节点闭环、合法 DAG 放行、空/空白/超长引用返回 `ErrInvalid`，并断言环检测
  失败不泄漏票据。
- `TestEngineDependsOnSkipsBlockedUntilComplete`：Engine 第一轮只派发依赖票，join
  保持 queued 且 attempts=0；依赖 complete 后下一轮派发 join，并断言派发请求的
  `DependsOn` 透传。
- `TestReadViewOldSchemaWithoutDepsTable`：删除 `ticket_deps` 模拟旧库，`ReadView`
  仍成功且依赖为空。
- `TestUnifiedShadowMirrorPreservesDependsOn`：统一 DB 影子镜像/`ReadUnifiedView`
  保留 `depends_on`。
- `TestHTTPDispatcher`：请求与 HTTP payload 增加 `depends_on` 断言。

## 测试证据

工具链：`/usr/local/bin/go`（go1.27.5 linux/amd64），`CGO_ENABLED=0`，SQLite 使用
纯 Go 的 `modernc.org/sqlite`；验收日志见
`reports/lane-queue-depends-on-20261216-acceptance.log` 与
`reports/lane-queue-depends-on-20261216-cli-smoke.log`。

```text
$ GOMAXPROCS=4 go test -count=1 ./internal/lanequeue ./internal/dash ./cmd/bridge
ok  github.com/stickland1101/bridge/internal/lanequeue  3.561s
ok  github.com/stickland1101/bridge/internal/dash       13.098s
ok  github.com/stickland1101/bridge/cmd/bridge          27.894s
TEST_RC:0

$ GOMAXPROCS=4 go vet ./internal/lanequeue ./internal/dash ./cmd/bridge
VET_RC:0

$ CGO_ENABLED=0 GOMAXPROCS=4 go build -o /tmp/lane-dependson1318/bridge ./cmd/bridge
BUILD_RC:0
BUILD_OK（二进制 25,724,250 bytes，sha256 25e9a2fbb0757453d852800e6081438e9c242cf6afc4d8834d636c975f14f038）
```

`internal/lanequeue` 详细 verbose 测试全部 PASS（含上述全部新增用例，约 3.6s，
`-count=1`）：覆盖依赖阻塞/动态放行、环检测、Engine 跳过阻塞票、旧库只读兼容、
统一镜像与 HTTP payload。

CLI smoke（真实二进制）：

- `enqueue smoke-2 -depends-on smoke-1`：退出 0，人类输出回显
  `depends_on: smoke-1`，`list -json` 中 smoke-2 含 `"depends_on": ["smoke-1"]`。
- `smoke-3` 前向依赖 `smoke-4` 入队成功；`smoke-4` 依赖 `smoke-3` 被拒绝，退出 1，
  stderr 为 `lanequeue: dependency cycle: ...`。
- 未配置 endpoint 时 `laneq serve -once` 仍 fail-closed，退出码 2。

## 未做项

- phase 1 边界（已写入文档）：依赖失败/取消不自动级联到依赖方，依赖方保持
  queued 需人工 cancel/重新入队；不支持运行时修改依赖图；不做依赖失败/超时传递。
- 未改 `internal/bridgedb` 的统一 29 表 schema 本体（lane_queue 主表无独立
  depends_on 列，依赖保存在 legacy SQLite `ticket_deps`；统一 DB 通过
  `payload_json` 影子镜像携带 `depends_on`）。
- 未做跨列 `ticket_id`/`dispatch_id` 全局唯一约束（沿用既有命名空间约定，文档
  已注明）。
- 未新增 HTTP 派发接收端/自动回执接线（既有后续 lane 范围，不在本任务内）。

## 新问题

- **会话迁移清空旧 worktree/tmp**（环境事件，非代码问题）：继续任务时磁盘上旧
  `/work/bridge-lane-dependson1318-uniq` 与 `/tmp/lane-dependson1318` 已不存在，
  且旧会话记录中保存的改动不可恢复。处理：按迁移后的磁盘现状重新建 worktree，
  在 `origin/beta=faf48f5` 上重新完成实现/测试/文档并重跑全部验收；未影响最终
  交付。
- **`check_user_feedback` 仍不可用**：调用返回
  `broker round-trip failed: No such file or directory (os error 2)`（与迁移前
  report 记录的旧 parent connection 问题一致）；同通道 `lane_notify` 正常。
  影响：任务期间无法读取用户/委派者中途反馈；其余验收不受影响。
- 未发现本次代码改动引入的代码新问题；既有 laneq 边界见「未做项」。

LANE-QUEUE-DEPENDS-ON-1318-DONE
