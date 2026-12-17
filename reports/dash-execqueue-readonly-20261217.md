# dash 读 exec-queue 写副作用 + tasklog 重扫根治（DASH-EXECQ-0103）

- lane_id：`fix/dash-execqueue-readonly-20261217`
- 分支：`fix/dash-execqueue-readonly-20261217`
- 基线：`bridge main=7f20da88e3a464d7844797afa1e0182325c73a38`
- 代码提交：`4e77f76218cc025c8c30370c0af2288fb71588de`
- 隔离目录：`/work/bridge-dash-execq-0103-dbbd2005`
  （迁移前旧目录已不在新容器磁盘上，按会话记录重放同一组改动）
- 会话临时目录：`/tmp/lane-dash-execq-0103`
- Marker：`DASH-EXECQ-0103-DONE`

## Gate0

- `hostname` = `8d0a231f43ec`，非控制面 `hcss-ecs-47d5`；`/work` 存在。
- `df -Pk /work`：可用约 105.8 GiB（≥20G），磁盘预检通过。
- `/work/bridge` 无 `.git`；按任务指引补 `GitHub -> broker` rewrite 后隔离
  clone，凭据经 capability broker / `cred-git-helper` 使用，非匿名克隆。
- 基线用 `git fetch <sha>` 固定到 `7f20da8`，不是当时已前进的 `main` 头。

## 问题确认

1. **dash 读 exec-queue 触发写事务**：`taskqueue.Head` 每轮都在本地 `/proc`
   回收全队列并通过 `update` 整文件重写；即使队列无变化也产生写事务。两个
   dash 面板每 2s 轮询时放大为持续写盘，并可能跨 PID namespace 误回收活票。
   纯展示路径本应只读 `Snapshot`。
2. **同 trace 无所有权隔离**：`Enqueue` 只按 ID 覆盖 PID/starttime，`Head`/`Leave`
   只按 ID 操作；两个进程可同时认领队首，或旧进程 `Leave` 删掉新活票。
3. **tasklog 每轮全量重扫**：`tasklog.Read` 每次 `os.ReadFile` 整个
   `tasks.jsonl` 并重新解析全部历史，随文件增长线性变慢。

## 改动点

### `internal/taskqueue/taskqueue.go`

- `HeadOwned`：无票据可回收时走纯读 fast path（不取写锁、不写文件）；只有确有
  死票/过期票时才在 flock 内重新加载、回收并按需写回。`mutate` 增加
  `DeepEqual` 检查，回收已被别的进程完成时不重复写。
- `Ticket` 增加 `PIDNS`、`Owner`、`Epoch`：`Enqueue` 返回带所有权令牌的票据；
  同 trace 被新进程接管时 `Epoch` 递增，旧所有者的 `HeadOwned`/`LeaveOwned`/
  `Enqueue` 返回 `ErrOwnershipLost`，不能误删新票。
- `reap` 只用本地 `/proc` 判定**同一 PID namespace** 的票据；其他/未知
  namespace 只按显式 deadline 或 24h 兜底，避免跨 PID 误回收。
- `LeaveOwned` 在票据不存在时不重建空队列文件；旧 `Head`/`Leave` API 保持兼容。

### `internal/tasklog/tasklog.go`

- 按路径维护进程内游标：首次全量后只读新追加字节，解析结果增量合并。
- inode 变化、文件截断、同 inode 同大小覆盖（tail 指纹不匹配）时自动重置重扫。
- 只推进到最后一个完整行，写入中途的半行不吞掉；无锁文件、无 sidecar、不写 state。

### `cmd/bridge/exec.go`、`cmd/acp-remote/main.go`

- 等待队列改用 `HeadOwned`/`LeaveOwned`；`ErrOwnershipLost` 时停止排队而不是
  重新入队或删除新票。
- 票据 deadline 取实际等待截止时间（`min(waitMax, queueDeadline)`），与进程退出一致。

### `internal/dash/passive_acceptance_test.go`

- 被动验收加入 `tasks.jsonl`：两个 dash 多轮刷新后 exec-queue 与任务历史均不变，
  任务记录仍可正确读出。

### 测试

- `internal/taskqueue/taskqueue_test.go`：
  - `TestSnapshotIsZeroWrite`、`TestHeadDoesNotRewriteUnchangedQueue`：读路径零写。
  - `TestCrossNamespaceLiveTicketNotReaped`：异 PID namespace 活票不被误回收。
  - `TestOwnershipFencingSameTrace`、`TestSameOwnerReenqueueKeepsEpoch`：同 trace
    所有权栅栏与幂等重入队。
- `internal/tasklog/tasklog_test.go`：
  - `TestReadIncrementalCursor`：第二次只读新增字节，未变化时零扫描。
  - `TestReadDetectsOverwriteAndRotation`、`TestReadWaitsForCompleteLine`、
    `TestReadIsReadOnly`：覆盖写/轮转/半行/无副作用。

## 测试证据

Go 1.27.5，2 vCPU 共享高负载环境，串行执行：

```text
$ go test ./internal/tasklog ./internal/taskqueue -count=1
ok  github.com/stickland1101/bridge/internal/tasklog    0.088s
ok  github.com/stickland1101/bridge/internal/taskqueue  0.259s

$ go test -p 1 ./internal/dash -count=1
ok  github.com/stickland1101/bridge/internal/dash       41.474s

$ go test -p 1 ./cmd/bridge -count=1 -timeout 30m
ok  github.com/stickland1101/bridge/cmd/bridge          29.114s

$ go test -p 1 ./cmd/acp-remote -count=1 -timeout 30m
ok  github.com/stickland1101/bridge/cmd/acp-remote      98.721s

$ go vet ./internal/taskqueue ./internal/tasklog ./internal/dash ./cmd/bridge ./cmd/acp-remote
（无输出，PASS）
```

相关等待队列定向用例（`TestWaitForTargetsQueue*`、`TestCmdQueue`、
`TestWriteQueue*`、`TestWaitForTargetsQueuesAndLeaves`、`TestEffectiveWait`）
全部 PASS。

## 未做项

- 未部署、未重启任何服务；合 beta/上线后回测由 keeper 安排。
- 未直推 `main`/`beta`，只推本 fix 分支。
- dash 的 `Snapshot` 本来就是只读；本次补的是等待进程侧的 `Head` 写放大与
  tasklog 重扫，没有改动 dash 展示字段。

## 新问题

- **混用新旧 writer 的滚动升级风险（需 keeper 协调）**：exec-queue 仍是整文件
  JSON 重写，旧二进制不认识 `Owner`/`Epoch`/`PIDNS`，会丢弃这些字段并继续按
  ID + 本地 PID 回收。合 beta/上线前应协调同时更新共享 `BRIDGE_QUEUE` 的
  `bridge exec` 与 `acp-remote` writer，并先排空旧票；否则新票据可能被旧进程
  误回收。本 lane 不部署，已作为 `DASH-EXECQ-0103-ROLLOUT-GATE` 上报。
- **会话迁移后 `lane_notify` 不可用**：新容器里 `/tmp/.pi/mcp.json` 指向的
  `/tmp/codeg-delegation-8.sock` 与 `codeg-mcp` 二进制均不存在，无法投递最终
  `done` 通知。分支与 marker 已就绪，恢复 MCP 连接后需补发
  `DASH-EXECQ-0103-DONE`。
- 期间远端 `main` 已从 `7f20da8` 前进到 `4d1b0725`；本分支按任务指定基线
  `7f20da8` 提交，合入时由集成方处理合并。

DASH-EXECQ-0103-DONE
