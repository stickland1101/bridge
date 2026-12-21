# dash exec-queue / tasklog 纯读根治报告（2026-12-18）

- 分支：`fix/dash-execqueue-readonly-20261218`
- 基线：`main@4c29f40`
- marker：`DASH-EXECQUEUE-READONLY-DONE`
- Gate0：当前主机 `hostname=6a682423e62f`，`/work` 存在且仅含 `.pi/mcp.json`（非控制面仓库），根分区可用约 `106G`（`df < 20G` 拒绝条件未触发）。
- 会话迁移说明：上一轮租约在迁移时中断，旧 `/tmp/lane-*-dash-execqueue-readonly` 隔离目录未保留且当时尚未提交/推送；本报告与修复均在新隔离目录中重新落盘，未将丢失内容声称为已保留。

## 定位（rg）

- `internal/dash/dash.go:1081`：dash 每次刷新调用 `tasklog.Read(c.cfg.TasksPath, n)`。
- `internal/dash/dash.go:1092`：dash 通过 `taskqueue.Open(c.cfg.ExecQueuePath).Snapshot()` 读取执行队列。
- `internal/tasklog/tasklog.go`：`Read` 使用 `os.ReadFile` 全量读取并重扫历史 JSONL。
- `internal/taskqueue/taskqueue.go`：`Head` 走 `update()`，即使队列无变化也取 `.lock` 写锁并重写整份队列文件。
- 注：当前 `main` 上 `taskqueue.Snapshot()` 已是零写只读实现（历史提交 `56863ae` 已让 dash 的队列观察无写副作用）；本轮仍将 dash exec-queue 零写作为回归守卫，并根治执行路径上剩余的 `Head` 纯读写副作用。

## 修复

1. `internal/tasklog/tasklog.go`
   - `Read` 改为进程内按路径复用的增量游标：只读取追加的新字节，不再全量重扫 `tasks.jsonl`。
   - 通过 inode、长度、首尾 64 字节指纹检测替换/轮转/截断/同大小覆盖并重置游标；尾片段 `pending` 防止半行被提前吞掉。
   - 保持原有合并/重试覆盖/倒序/limit/损坏行跳过语义；`Read` 不写任何文件或锁旁路文件。
2. `internal/taskqueue/taskqueue.go`
   - `Head` 增加无回收项的纯读快路径：直接读队列文件、内存排序定位，不创建/获取 `.lock`、不改写文件。
   - 仅在确有死票据/过期票据需要回收时进入 `updateChanged`，且在 flock 内仅当队列实际变化时才写回。
3. `internal/dash/passive_acceptance_test.go`
   - 将 `tasks.jsonl` 纳入被动观察零写验收，并校验任务记录可读且合并不变。

## FAIL_TO_PASS（修前在 `main@4c29f40` 原始失败文本，已脱敏）

- `internal/taskqueue`: `TestHeadUnchangedIsZeroWrite`
  ```
  taskqueue_test.go:174: Head rewrote unchanged queue: bytesEqual=false mtimeBefore=2026-12-17 16:42:48.579621469 +0000 UTC mtimeAfter=2026-12-17 16:42:48.832644669 +0000 UTC
  --- FAIL: TestHeadUnchangedIsZeroWrite (0.27s)
  ```
- `internal/tasklog`: `TestReadDoesNotFullRescanOnAppend`
  ```
  readonly_linux_test.go:73: Read rescanned full history on small append: rchar delta=756175 bytes (file size=756000)
  --- FAIL: TestReadDoesNotFullRescanOnAppend (1.15s)
  ```
- `internal/dash`: `TestDashRefreshDoesNotRescanTasklog`
  ```
  readonly_linux_test.go:124: dash Refresh rescanned full tasklog on small append: rchar delta=782986 bytes (file size=756000)
  --- FAIL: TestDashRefreshDoesNotRescanTasklog (0.56s)
  ```
- `internal/dash`: `TestDashExecQueueReadIsZeroWrite` 在修前 `main` 已 PASS（`Snapshot` 已零写），作为 dash 读取 exec-queue 不变异文件的回归守卫保留。

## FAIL_TO_PASS（修后）

- `TestHeadUnchangedIsZeroWrite`：PASS
- `TestReadDoesNotFullRescanOnAppend`：PASS
- `TestDashExecQueueReadIsZeroWrite`：PASS
- `TestDashRefreshDoesNotRescanTasklog`：PASS

## PASS_TO_PASS / 相关测试

- `go test ./internal/taskqueue ./internal/tasklog -count=1`：PASS
- `go test ./internal/dash -count=1 -timeout 300s`：PASS（含 `TestTwoPassiveDashboardsLeaveStateUntouched`，720 次刷新 / 1440 次 full+delta GET 后状态树零变更，覆盖 exec-queue 与 tasks log）
- `go test ./cmd/bridge -count=1 -timeout 300s`：PASS
- `go test ./cmd/acp-remote -count=1 -timeout 300s`：PASS

## 新问题

无。
