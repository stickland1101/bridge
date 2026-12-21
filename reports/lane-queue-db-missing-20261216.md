# lane-queue.db 缺失导致 dash 误报读取错误 — 修复报告

- Lane: `fix/lane-queue-db-missing-20261216`
- Marker: `LANE-QUEUE-DB-MISSING-1012-DONE`
- Branch: `fix/lane-queue-db-missing-20261216`
- Base: `beta` @ `66d7b0ecdf4c0f1f97379c58d8273e950da17245`
- Code commit: `d93987828968339bf8e20f72871dfabc81f3acf2`（报告提交随后追加）
- Merge target: `beta`；`main` 不动
- 结论：根因已修复；分支已推送，远端以 `git ls-remote` 为准。

## Gate0 与隔离

- 控制面主机 `hcss-ecs-47d5`；本执行容器主机 `39c866e48cb9`，`/work` 可写，
  磁盘可用约 105G（>20G 门槛）。
- 隔离 clone：`/work/bridge-laneqdb-1012`；会话临时目录：
  `/tmp/lane-laneqdb-1012`。
- 未写控制面真实 `~/.local/state/bridge/`，未在真实状态目录创建数据库；冒烟只用
  `/tmp` 下的临时库。

## 复现与根因

用户报告（2026-12-16 10:12，dash UI）：

```text
lane 队列不可读: stat /home/bridge/.local/state/bridge/lane-queue.db: no such file or directory
```

根因在 dash 的只读读取路径：

- `internal/lanequeue.ReadView` 先对数据库路径做 `os.Stat`，文件不存在时直接返回
  `ENOENT`。
- `internal/dash/dash.go` 把任何读取错误统一包成 `lane 队列不可读: ...`，于是
  “队列尚未初始化”被当成故障，向 UI 暴露原始 `stat` 文本。

核对 `beta` 后确认：lane 队列 MVP（`internal/lanequeue` + `bridge laneq`）已经合入，
队列 owner 的 `lanequeue.Open` 已具备创建父目录、WAL 和 schema 的能力。任务描述里
“MVP 尚未合入/部署”的部分已过时；本刀不另造 schema，也不让 dash 承担写职责。

## 修复内容

| 文件 | 改动 |
|---|---|
| `internal/lanequeue/store.go` | `View` 增加 `missing`；`ReadView` 仅在文件不存在（`ENOENT`）时返回空的未初始化视图且不报错，不创建文件；损坏/不可读仍返回错误。`Open` 的 schema 初始化增加对 `SQLITE_BUSY`/`SQLITE_LOCKED` 的有界重试，保证多个 laneq 进程同时首次创建同一个库时不会失败。 |
| `internal/dash/page.go` | 缺失库显示干净的“Lane 队列 / 未启用”空面板，不再显示原始错误；损坏库仍走“不可读”错误面板。 |
| `internal/lanequeue/lanequeue_test.go` | 覆盖缺失库 -> 空视图无错误且不创建文件；损坏库 -> 错误；`Open` 创建父目录/schema 幂等；8 进程并发首次创建。 |
| `internal/dash/dash_test.go` | 覆盖 dash 快照：缺失库无错误且 `missing=true`；损坏库仍报读取错误。 |
| `docs/lane-queue-mvp-20261216.md` | 记录 owner 自动初始化语义，以及 dash 对“缺失”和“损坏”的不同处理。 |

保留的边界：只有 `ENOENT` 视为未初始化。若路径上是合法 SQLite 但缺少 lane 队列
schema（例如指错文件），仍按不可读/损坏报错，避免把配置错误伪装成空队列。

## 验收结果

```text
go test ./internal/lanequeue ./internal/dash ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/internal/lanequeue
ok  github.com/stickland1101/bridge/internal/dash
ok  github.com/stickland1101/bridge/cmd/bridge

go test -race ./internal/lanequeue -run 'TestOpenConcurrentMissingDatabase|TestOpenInitializesMissingDatabaseIdempotently|TestReadView' -count=20
ok  github.com/stickland1101/bridge/internal/lanequeue

go test -race ./internal/lanequeue -count=1
ok  github.com/stickland1101/bridge/internal/lanequeue

CGO_ENABLED=0 go build ./...
rc=0
```

验收项对应测试：

- 缺失库 -> 空状态、无错误：`TestReadViewMissingDatabaseIsEmpty`、
  `TestLaneQueueMissingIsEmptyNotError`。
- 损坏库 -> 错误：`TestReadViewCorruptDatabaseReturnsError`、
  `TestLaneQueueCorruptIsError`。
- 初始化创建 db + schema 且幂等：`TestOpenInitializesMissingDatabaseIdempotently`。
- 并发首次创建安全：`TestOpenConcurrentMissingDatabase`。

CLI 冒烟（临时目录，连续两次 `bridge laneq list -json`）：

```text
path: /tmp/lane-laneqdb-1012/smoke/new/state/lane-queue.db
max_depth: 26
tickets: []
db mode: 600
```

首次命令自动创建了不存在的多级父目录、数据库和 schema；第二次结果一致。

## 推送与远端核对

```text
git push origin HEAD:refs/heads/fix/lane-queue-db-missing-20261216
* [new branch] HEAD -> fix/lane-queue-db-missing-20261216

git ls-remote --heads origin \
  refs/heads/fix/lane-queue-db-missing-20261216 refs/heads/beta
d93987828968339bf8e20f72871dfabc81f3acf2  refs/heads/fix/lane-queue-db-missing-20261216
66d7b0ecdf4c0f1f97379c58d8273e950da17245  refs/heads/beta
```

本刀只推功能分支；合入由 merge lane 对 `beta` 执行，禁止合入 `main`。合入后按
`docs/merge-branch-cleanup-20261216.md` 删除源分支并用 `ls-remote` 复核。

## 新问题

- **部署滞后于代码**：修复只在重新构建/部署 dash（控制面镜像）后生效；用户看到的
  `sha-ad49480` 镜像是否已包含 lane 队列 MVP 未在本刀核实。本刀不做部署，部署车需
  单独确认镜像和 `bridge` 二进制版本。
- **报告前提已过时**：5379 MVP 实际已在 `beta`，owner（`lanequeue.Open`）已有创建
  schema 逻辑；无需新增 dash 懒初始化，避免读写职责混合。
- **并发首次初始化会撞 `SQLITE_BUSY`**：普通单测不易触发，`-race` 重复并发测试
  可稳定复现；已加有界重试（8 次，10ms 起指数退避，封顶 500ms）。若进程风暴超出
  重试窗口仍会启动失败，不采用无限重试。
- **合法 SQLite 但缺 schema 仍报错**：这是有意区分，避免路径指错文件时静默展示空
  队列；如未来需要“自愈空库”，应由 owner 的 `Open` 做，不应由 dash 写。
- **codeg-mcp broker 反馈通道仍不可用**：`check_user_feedback` 报
  `broker round-trip failed: No such file or directory`；状态回报改用 `lane_notify`。
- **全仓 `gofmt -l` 有既有未格式化文件**：`cmd/bridge/executorlink.go`，本刀未触碰；
  本刀修改文件均已 gofmt，`git diff --check` 干净。
