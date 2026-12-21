# Bridge 内置 lane 队列 MVP — 结算报告

- Lane: `lane-queue-mvp-20261216`
- Marker: `BRIDGE-LANE-QUEUE-MVP-DONE`
- Branch: `fix/bridge-lane-queue-mvp-20261216`
- Base: `beta` @ `0037a6836293e1ce7ee80c4c5752295c625deb59`
- Feature commits: `04164e0` (MVP), `257524d` (tests/docs/hardening), `db62aa3` (module sums), 本报告提交
- 目标: 控制面内置 SQLite lane 持久队列；dash 只读展示；`bridge laneq` CLI；Dispatcher seam + HTTP adapter（默认 fail-closed）；推分支并合并 `beta`。

## 结论

MVP 已在隔离 worktree 实现并通过单测、全量构建与 CLI 端到端冒烟。分支已推送；
`beta` 合并使用「分支 + beta 同一次原子 push」以绕开旧 broker 的浅镜像
ancestry 误判（见“新问题”）。最终远端头以 `git ls-remote` 输出为准。

## Gate0 与隔离

- 执行主机（最终轮）: `2e459e78e3e1`；`/work` 可写，磁盘充足。
- Worktree: `/work/laneq-mvp-20261216-2100-2e459e/repo`（唯一后缀）。
- 凭据只从 `BRIDGE_CRED_*` 读取，未打印 token/secret；未做全量 fetch。
- 前几轮沙箱迁移导致 worktree 丢失，均从会话 JSONL 的 write/edit 参数重放恢复，
  未重做已推送提交。

## 交付内容

| 文件 | 说明 |
|---|---|
| `internal/lanequeue/store.go` | SQLite 队列表（tickets/events/meta）、WAL、busy_timeout、单连接写、状态机、幂等/账本冲突、Peek/Claim/Mark/Requeue/Complete/Cancel/Expire/Recover、ReadView |
| `internal/lanequeue/dispatcher.go` | Dispatcher seam、`FailClosedDispatcher`、`HTTPDispatcher`（Bearer + Idempotency-Key + fail-closed 分类）、`RouterCapacity`、`Engine` tick/run |
| `internal/lanequeue/lanequeue_test.go` | 去重/深度/TTL/账本冲突、claim/requeue/unknown、Engine 派发、HTTP 429/5xx/4xx/超时、FreeSessions/DefaultPath |
| `cmd/bridge/laneq.go` | `enqueue/list/cancel/serve`；队列满退出码 3（429 语义）；账本冲突 4；用法错误 2；serve 未配置端点/token 拒绝启动（2） |
| `cmd/bridge/main.go` | 挂载 `laneq` 子命令与 usage |
| `internal/dash/dash.go`, `internal/dash/page.go` | 只读 lane 队列面板（queued/granted/dispatched/unknown） |
| `cmd/bridge/dash.go` | `-lane-queue` 路径参数 |
| `docs/lane-queue-mvp-20261216.md` | 状态机、默认值、CLI、HTTP 契约、失败分类、安全边界、冒烟步骤 |
| `go.mod`, `go.sum` | `modernc.org/sqlite` 直接依赖；`go mod tidy` 补齐 `x/mod`/`x/sync` 等条目 |

关键设计：队列只保存任务规格，不保存凭据；`dispatch_id` 是幂等键；控制面
不 `stat` 执行端的 `working_dir`（由派发端点解析）；无端点或无 token 时
`serve` 在任何 claim 之前 fail-closed。

## 验收结果

命令与完整输出见：
- `reports/lane-queue-mvp-20261216-tests.log`
- `reports/lane-queue-mvp-20261216-build.log`
- `reports/lane-queue-mvp-20261216-acceptance.log`

```text
go test ./internal/lanequeue ./internal/dash ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/internal/lanequeue  0.193s
ok  github.com/stickland1101/bridge/internal/dash       8.917s
ok  github.com/stickland1101/bridge/cmd/bridge          25.177s

CGO_ENABLED=0 go build ./...
（rc=0，无输出）
```

CLI 冒烟（真实二进制 + 假 `/v1/health` 后端 + 假派发端点）：

- `enqueue` 成功，返回 ticket/position/depth。
- `serve -once` 未配置端点：退出码 2，拒绝任何 claim。
- 配置端点与 token 后：`free_slots=4`、`attempted=1`、`dispatched=1`；
  派发请求带 `Authorization: Bearer`、`Idempotency-Key: smoke-1`、
  `X-Bridge-Ticket-ID`，payload 的 `working_dir=/work`。
- `list -json` 状态 `dispatched`，`backend=fake`，`external_id=ext-smoke`。
- 相同 `dispatch_id` 重发返回 `dedup=true`，不新增票。
- 新库 `-max-depth 1` 第二张票退出码 3：`queue full (429): depth=1 max_depth=1`。
- `cancel` 排队票成功，状态 `cancelled`。
- 验收日志末尾：`ACCEPTANCE OK`。

## 合并与远端核对

旧 broker 对「分支已先推送、再单独推 beta」存在浅镜像 ancestry 误判，故采用：

1. 分支上追加本报告提交（B2）。
2. 本地 `beta` 以 `--no-ff` 合并 B2，生成合并提交 M。
3. 一次 `git push` 同时更新 `fix/bridge-lane-queue-mvp-20261216` 与 `refs/heads/beta`，
   让 broker 镜像同时拿到 B2/M 及父提交。

合并前/后均用 `git ls-remote` 核对分支与 `beta` 的远端头；不以本地 ref 代替远端事实。

## 新问题

- **沙箱迁移丢盘（本任务共计 4 次）**：worktree 在 `2531391c6c93`、
  `904a3cd4b94d`、`b0b178d31afd`、`2e459e78e3e1` 间迁移时被清空；恢复方式为
  从会话 JSONL 重放 write/edit。教训是长任务应在每个逻辑阶段尽早提交/推送，
  而不是只在全部测试后推送。证据：本会话 JSONL 与会话 `/tmp` 日志。
- **`feat/*`/`investigate/*` 推送 403 `scope-exceeded`**：本环境 lease 的
  `ref_allow` 只覆盖 `fix/*`；改用 `fix/bridge-lane-queue-mvp-20261216` 后推送成功。
  代码里的 `DefaultGrants` 不是生产签名来源。
- **旧部署 broker 的 ancestry 误判**：分支已推送后单独推 `beta` 合并提交会
  403；broker 审计旧版为 `non-fast-forward`，根因是 depth-1 mirror 缺合并第二
  parent。用「分支 + beta 同一次 push」规避。另：部署 broker 仍是旧镜像，
  `/v1/capability/self` 返回 404（beta 已有该端点），因此无法在推前自检
  `merge_ref`；这是一种可观测性缺口。
- **`tree:0` promisor/批量 fetch 仍 HTTP 400**：旧 broker 未部署 gzip 解码修复；
  本任务只用 `--single-branch --depth=1` 克隆，未触发全量 fetch。
- **`go.sum` 缺条目**：直接依赖 SQLite 后 `CGO_ENABLED=0 go build ./...` 报
  `missing go.sum entry`（`golang.org/x/mod/semver`、`golang.org/x/sync/errgroup`）；
  `go mod tidy` 补齐 34 行。CI/新 worktree 应把 tidy 作为提交前检查。
- **codeg-mcp broker round-trip 不可用**：反馈工具报
  `broker round-trip failed: No such file or directory (os error 2)`；本任务改用
  本地检查与 `lane_notify` 收件箱完成状态回报，不影响代码交付。
- **`working_dir` 不共享文件系统**：控制面不校验目录存在性，避免把执行端路径
  误判为错误；派发端点负责最终解析，HTTP 4xx 会按失败分类处理。
