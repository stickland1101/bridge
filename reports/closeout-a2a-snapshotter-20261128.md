# A2A 收尾 B5 实施报告：Snapshotter 具体实现 + a2a-server 接线（2026-11-28）

- 实施员：bridge a2a-server 收尾 B5（B 组，只做 B5）
- 分支：`closeout-a2a-snapshotter-20261128`（从新 main 切出）
- 基线：远端 main `a45160c15ff8fcc973da54d26bf106bec0a0b2d0`（B1–B3 已合入：Dockerfile a2a-server 目标、compose 服务、`-file-store-signing-key-file`）
- 工作模式：**(B) 执行端真实 worktree**。开发/测试/push 全在执行端 `/work/closeout-a2a-snapshotter-20261128`（真实 `.git`，由 `/work/a2a-server-checkout` 在 a45160c 上新建）；控制面 worktree `/tmp/closeout-a2a-snapshotter-20261128` 仅作对照。原因：控制面无 `git` 二进制，执行端同步目录 `.git` 为失效指针，`/work/a2a-server-checkout` 是唯一可用的真实仓库（与 B1–B3 同法）。
- 未动 `/home/collin/bridge`；未 force push；未动 `deploy/docker/*`；未读/未写签名 key。

## 0. 基线核实（动手前）

执行端 `git rev-parse HEAD` = `a45160c…`，`git status --porcelain` 干净；`git ls-remote origin main` = `a45160c…`；分支在 origin 尚不存在（首次 push 创建）。

## 1. B5a a2a.Snapshotter 具体实现 — **DONE**

新增 `internal/a2a/snapshotter.go`：`WorkspaceSnapshotter` 实现 `Snapshotter`。

### 1.1 契约问题与最小扩展（工作区根目录 / task→context 映射）

`Snapshotter.Snapshot(ctx, taskID, reason)` 只有 taskID。实际调用点 `internal/a2aserver/executor.go` 的 `Execute` 持有 `execCtx.ContextID`，但 `ExecutorConfig` 里没有任何 `taskID → cwd` 记录；只有：
- `ExecutorConfig.Cwd`（进程级工作目录），
- `SessionStore`（键为 `contextID`，`SessionBinding` 含 `Cwd`，由 `bind()` 写入 `ExecutorConfig.Cwd`），
- 可选 `TaskStore`（`StoredTask.Task.ContextID`）。

最小扩展：Snapshotter 不假设映射，由调用方注入解析函数。

```go
type Workspace struct{ Root, Backend string }
type WorkspaceResolver func(ctx context.Context, taskID a2a.TaskID) (Workspace, error)
func NewWorkspaceSnapshotter(cfg WorkspaceSnapshotterConfig) (*WorkspaceSnapshotter, error)
// cfg: FileStore（必需）, Resolve（必需）, SkipDirs（默认 {".git"}）
```

`cmd/a2a-server` 组装的映射链（`workspaceResolver`）：

```
taskID -> TaskStore.Get(taskID) -> Task.ContextID -> SessionStore.Get(contextID) -> SessionBinding.Cwd
       -> (无记录/无绑定) 回退到进程 -cwd
       -> (两者皆无) 返回错误，绝不猜目录
```

单 cwd 运行时该链退化为常量；若将来 SessionStore 按 context 持久化不同 cwd，链路无需改动。映射**可解**，未 BLOCKED。

### 1.2 实现要点

- 遍历工作区：`filepath.WalkDir`；跳过 `SkipDirs`（默认 `.git`）与一切非普通文件（软链/设备/socket 不跨端，防逃逸）。
- 每个文件：`FileMetaFromFile`（算 logicalPath+sha256+size，拒绝绝对路径/越界）+ `FileStore.PutFile`（内容寻址）；两者 hash/size 必须一致，否则报 `ErrHashMismatch`（快照期间文件被改则失败而非写入坏快照）。
- `ManifestFromFileMetas` 生成确定性 manifest（按 logicalPath 排序）；manifest JSON 本身 `FileStore.Put` 得 `manifestHash`。
- 索引：`FileStore.Root()/snapshots/<sha256(taskID)>/<reason>.json`，内容 `SnapshotRecord{taskId, reason, backend, manifestHash, entries, bytes}`；无时间戳，temp+rename 原子写。
- **幂等**：同一内容重复快照 → manifest 字节一致 → `manifestHash` 与 `SnapshotRecord` 完全一致；仅 mtime 变化不改变 manifest（manifest 只含 path/sha256/size）。
- 提供 `Load(taskID, reason)` 与 `LoadManifest(...)` 供下游重建/测试；未命中返回 `ErrSnapshotNotFound`（区别于损坏索引）。
- 并发安全：无共享可变状态，原子 rename；4 并发快照测试通过。

### 1.3 验证（离线单测）

`go test ./internal/a2a/ -run TestWorkspaceSnapshotter -v`：
- `TestWorkspaceSnapshotterStoresManifestAndArtifacts`：临时工作区（README / src/main.go / 空文件 / `.git/config` / 软链）→ manifest 恰好 3 项，`.git` 与软链被排除；每项按 sha256 从 FileStore `Read` 取回字节与原文一致；manifest 对象本身可按 hash 取回。
- `TestWorkspaceSnapshotterIsIdempotent`：两次快照（中途只改 mtime）`SnapshotRecord` 与 manifest `reflect.DeepEqual` 一致；`periodic` 与 `task_completed` 各自独立索引、manifestHash 相同。
- `TestWorkspaceSnapshotterConcurrentSnapshots`：4 goroutine 并发同键快照无错、结果唯一。
- `TestWorkspaceSnapshotterRejectsBadInput`：非法 reason / 空 task / 缺根 / 根是文件 / resolver 报错 全部报错；缺 FileStore 或缺 Resolve 构造报错；未知键 `Load` 返回 `ErrSnapshotNotFound`。
- `TestWorkspaceSnapshotterEmptyWorkspace`：空工作区 = 0 项 0 字节的合法 manifest。

## 2. B5b acp-remote periodic 定时快照 — **BLOCKED**

未改 `cmd/acp-remote`（未加 `-snapshot-interval`）：调查后确认依赖缺失，按任务要求如实记 BLOCKED，不伪造。

### 2.1 缺的确切信息（两条独立阻断）

1. **没有 A2A taskID 可用。** `cmd/acp-remote` 不 import `internal/a2a`（`grep internal/a2a cmd/acp-remote/main.go` 为空）。它的身份只有 trace 与 ACP `sessionId`（codeg `external_id`）：
   - `cmd/acp-remote/main.go:1376`：下发 `BRIDGE_TASK_ID="+trace`——是 trace ID，不是 A2A TaskID；
   - `internal/tasklog/tasklog.go` 的 `Record` 无 TaskID 字段（只有 Trace/DispatchID/ReceiptID）。
   每个 tick 生成随机 UUID 当 taskID 会破坏幂等与 manifest 链（任务明确禁止），因此不能在本进程内“造”一个。
2. **快照源不在 acp-remote 本地。** acp-remote 在控制面运行，真实工作区在执行端：会话前 `maybePushWorkspace`（`main.go:2003/2043`）把本地 `localCwd` 推到远端 `remoteCwd`，agent 在远端改文件，会话结束才 `pullWorkspace`（`main.go:2255/2298`）。会话进行中本地 `localCwd` 是**开工前**的旧副本；对本进程 `localCwd` 快照只会得到过期树。此外主循环是 `sessionclient.Run`（`main.go:2180`）阻塞式直通，唯一 `NewTicker`（`main.go:1423`）是排队等待，不是 turn ticker——没有“活跃 turn”的周期循环可挂。

### 2.2 解堵条件

- 需把 A2A taskID（或等价的稳定、幂等任务键）从调用方一路透传到 acp-remote；**或**在 `internal/a2a` 增设以 session 为键的快照 API（`SnapshotSession(ctx, sessionID, reason)`），并明确 session→A2A task 的对应关系；
- 同时需要**远端工作区读取能力**（按 manifest 从执行端拉取当前树，或提供远端 manifest 生成 API），否则只能快照本地过期副本；
- 二者就绪后，periodic 钩子可在 `sessionclient` 事件循环（首个 `session/prompt` 到 `turn_end` 之间）用 ticker 调用 `TriggerSnapshot(periodic)`。

## 3. B5c ExecutorConfig.Snapshotter 在 cmd/a2a-server 接上 — **DONE（接线 + live 启动验证）；端到端快照触发 LIVE 验证 BLOCKED（依赖 B4）**

### 3.1 接线

`cmd/a2a-server/main.go`：
- 构造共享 `sessions := a2aserver.NewInMemorySessionStore()`，同时传给 `ExecutorConfig.Sessions` 与 `workspaceResolver`（使 resolver 能读到 executor 写的绑定）。
- 当 `-file-store-dir` 与 `-cwd` 均非空：`NewWorkspaceSnapshotter(FileStore, workspaceResolver(taskStore, sessions, cwd))` → `a2aserver.AdaptSnapshotter(...)` → `ExecutorConfig.Snapshotter`。`-file-store-dir` 有而 `-cwd` 空时打 WARN 并禁用（当前 SessionStore 绑定的 Cwd 也来自 `-cwd`，无根可用）。无 `-file-store-dir` 时保持 nil（设计：无 FileStore 不快照）。
- 启动日志新增 `snapshots=true|false`。

`internal/a2aserver/executor.go` 一处必要修正：`snapshot()` 改用 `context.WithoutCancel(ctx)`。原因：SDK 在客户端拿到终态/`INPUT_REQUIRED` 事件后可能立即取消请求 ctx，而快照仍在执行；若沿用请求 ctx，快照会被取消、暂停/终态树丢失。**未触碰 B4 范围**（未实现真实 ACPRunner、未做 SessionStore 持久化/bearer/JWKS），仅改快照调用点的 ctx 生命周期。

### 3.2 验证

- 单测：`cmd/a2a-server` 新增 `TestWorkspaceResolver*`（任务→context→binding cwd；回退 -cwd；无根报错）全 PASS。
- 组合集成测（真实 FileStore + 真实 WorkspaceSnapshotter + `AdaptSnapshotter` + 真实 HTTP + fake ACPRunner，`internal/a2aserver/snapshot_integration_test.go`）：
  - `TestExecutorSnapshotsWorkspaceOnCompletion`：任务完成 → `task_completed` 索引与 manifest 落盘，2 个文件按 hash 从 FileStore 取回字节一致；
  - `TestExecutorSnapshotsWorkspaceOnInputRequired`：任务进 `INPUT_REQUIRED` → `input_required` 快照落盘。
  注：SDK 可能在 Execute 的 goroutine 仍在收尾快照时就把任务返回客户端，测试用轮询等待（已加说明）；这属正常异步边界，不是缺陷。

### 3.3 Live 验证（分支二进制，执行端实跑；未用 docker）

构建：`go build -o /tmp/a2a-server-b5 ./cmd/a2a-server`（exit 0）。以 `-addr 127.0.0.1:18994 -cwd <tmp> -file-store-dir <tmp> -task-store-dir <tmp>` 启动，原文输出：

```
WARN a2a-server: no -file-store-signing-key; using an ephemeral key, signed URLs die with this process
INFO a2a-server listening addr=127.0.0.1:18994 endpoint=http://127.0.0.1:18994 backend=claude runtime="" kind=colab acp_runner=unwired snapshots=true
```

探针原文（HTTP 状态）：
```
healthz                        200
/.well-known/agent-card.json   200
/files/<unsigned 64-hex>       403
```
进程按 PID 杀干净（`STOPPED`）。→ 接线未弄坏启动，`snapshots=true`，FileStore 路由在。

JSON-RPC 边界（同端口）：
```
无 A2A-Version 头: {"code":-32009,"message":"this version is not supported: requested \"0.3\", served \"1.0\""}
带 A2A-Version: 1.0: {"code":-32603,"message":"a2aserver: open ACP session: a2a-server: no ACP host wired into this scaffold"}
```

### 3.4 明确 BLOCKED 的部分

**“快照在任务终态真实触发的端到端 live 验证” BLOCKED**：live 二进制仍是 `unwiredRunner`，`Execute` 在 `bind()→EnsureSession` 即失败（上条 -32603），根本走不到 `RunTurn`/快照调用点。需要真实 ACPRunner（B4 / 主聊 A2），不在 B5 范围，未实现。当前证据链：单测（快照语义）+ 集成测（真实 HTTP + 真实 FileStore 上快照在两处触发）+ live（接线不坏启动、版本/未接线边界），三级分明，不把集成测当 live 端到端。

## 4. 测试汇总（merge 最新 main 后重跑，离线）

| 命令 | 结果 |
|---|---|
| `go build ./...` | exit 0 |
| `go vet ./internal/a2a/ ./internal/a2aserver/ ./cmd/a2a-server/ ./internal/mcpregistry/ ./internal/skills/ ./cmd/acp-remote/` | clean |
| `gofmt -l`（改动文件） | 无输出 |
| `go test -count=1 ./internal/a2a/ ./internal/a2aserver/ ./cmd/a2a-server/ ./internal/mcpregistry/ ./internal/skills/` | 全 ok |
| `go test -count=1 ./test/a2a/` | ok（无回归） |
| `go test -count=1 ./cmd/acp-remote/` | ok 22.3s（无回归） |
| `git diff --cached --stat origin/main` 自查 | 仅 8 个 B5 文件，+1047/−6 |

## 5. 遗留项

1. **B5b 未做**（见 §2）：需 A2A taskID 透传或 session 键快照 API + 远端工作区读取；`-snapshot-interval` 未加，不放假开关。
2. **live 端到端快照未验**：依赖真实 ACPRunner（B4）。
3. **快照源 = a2a-server 进程本地 cwd**：与设计“运行时内 server”一致；跨控制面/执行端的快照需远端树读取（同 §2）。
4. **SessionStore 仍为内存**（B4 范围）：重启后 task→binding 解析回退到 `-cwd`，单 cwd 下不影响结果。
5. **默认跳过目录仅 `.git`**（可经 `SkipDirs` 覆盖）：未复用 `internal/archive.SkipDirs` 全表，避免把 tar 同步的排除策略硬绑进快照；如需与同步口径一致可后续对齐。
6. 未部署、未重建 dist、未重启线上服务；线上 `bridge-a2a-server` 仍跑旧镜像（unwiredRunner），本次仅代码 + 离线验证 + 分支推送。**本分支自身从未修改 `deploy/docker/*`**；第一版相对最新 main 出现的 `deploy/docker` 差异是分支基点落后所致，已通过 merge 最新 main 消除（见 §6）。

## 6. 事故复盘：第一版提交相对最新 main 显示“大面积回退”

### 6.1 现象

协调员复核第一版 `1b55f8f` 时，相对**最新** main 看到大量非 B5 文件被删/被改回旧版：`internal/a2aserver/bindings*.go`、`server.go`/`card.go` 的 Bindings、`cmd/a2a-server` 的 `-grpc-addr`/`-rest-path`/gRPC 启动、`go.mod/go.sum` 的 grpc 依赖、`internal/mcpregistry`、`internal/skills`、`cmd/acp-remote/mcp_ready*`、`deploy/docker` 的 C6 18880→18881、两份 reports。

### 6.2 事实核实（提交对象层面）

- `1b55f8f` 的 parent 就是 `a45160c`；`git diff --stat a45160c..1b55f8f` = 8 个文件、**+1047/−6**；`git show --stat 1b55f8f` 同样只有 6 行删除。提交对象里**从未包含**上述删除。
- 真正的变化是：派发基线 `a45160c` 之后 **main 又前进了**（`git ls-remote origin main` = `bd8cbd7`，包含 E2 bindings、C4/C5/C6 共 8 个提交）。拿 `1b55f8f` 与**最新** main 相比，24 个“后合入”的文件自然显示为删除/旧版。

### 6.3 根因

不是“把 `/work/a2a-server-checkout` 旧文件拷进工作区覆盖”——该 worktree 是 `git worktree add … a45160c` 新建、`git status` 全程干净，提交 diff 可证。根因是**分支基点落后于最新 main**，而我在合并前只与本地（同样陈旧的）`origin/main=a45160c` 自查，没先 fetch 最新 main。

### 6.4 修复

1. `git fetch origin main`（`a45160c..bd8cbd7`），确认后合入内容与协调员所列一致。
2. `git merge --no-ff origin/main`（**非 rebase、非 force**）。仅 `cmd/a2a-server/main.go` 冲突：取最新 main 版，再重新加回 B5 三样（`workspaceResolver`、snapshotter 构造段、`ExecutorConfig` 的 `Sessions`/`Snapshotter`），`-grpc-addr`/`-rest-path`/`Bindings`/gRPC 启动一行未删；其余文件由合并自动取 main 版（bindings、mcpregistry、skills、mcp_ready、go.mod/go.sum、deploy/docker、reports 全部回到 main 版本）。
3. `internal/a2a/doc.go` 只保留 Snapshotter 相关文档行；`internal/a2aserver/doc.go` 合并取 main 版（本分支未改）。
4. 重跑全套（§4）全绿；`git diff --cached --stat origin/main` 仅 8 个 B5 文件，符合“只应出现 B5 文件”。

### 6.5 教训（已执行）

- 提交前自查一律用**最新** `origin/main`：先 `git fetch origin main`，再 `git diff --stat origin/main`。
- 派发基线可能在你开工后前进；分支落后时先 merge 最新 main，再提交，避免把上游工作显示成“回退”。

