# lane-queue.db 缺失导致 dash 报错 — 修复报告

- Lane: `fix/lane-queue-db-missing-20261218`
- Marker: `LANE-QUEUE-DB-MISSING-DONE`
- Branch: `fix/lane-queue-db-missing-20261218`
- Base: `main` @ `4c29f40`（Merge PR #30）
- Code commit: `0af4e012765096d1f8a51b7a353384b0f8a2bb45`
- 结论：missing DB 走只读空态降级，不建文件、不报错；`/api/state` 返回可识别的 canonical empty view，并在 `data_sources[lane_queue]` 显式标注 `no_data`（缺失 ≠ 0）。

## Gate0 与隔离

- hostname `f5d503d1d7cd`，不是控制面 `hcss-ecs-47d5`；`/work` 存在且可写；`df` 可用约 106G（>20G）。
- git 全局 rewrite 已确认指向 broker：`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf https://github.com/`；未读密钥、未匿名直连。
- 隔离 clone：`/work/bridge-lanequeue-db-0033`；会话临时目录：`/tmp/lane-lanequeue-db-0033/`。
- 只在本功能分支提交并推送；未部署、未重启、未改线上配置、未触碰真实 `~/.local/state/bridge/`。
- 已在 `lane_notify` 发送 start（seq 1）；结算时再发送 done。

## 复现与根因

历史用户报错（旧报告 `reports/lane-queue-db-missing-20261216.md`，脱敏路径）：

```text
lane 队列不可读: stat /home/bridge/.local/state/bridge/lane-queue.db: no such file or directory
```

该原始问题已由旧支 `d939878`（结算 `11f87dd`）修过一半：`ReadView` 对 `ENOENT`
返回 `Missing=true`，`dash` 不再设置 `LaneQueueErr`。本支基线 `main@4c29f40` 上
继续检查发现残留缺口——默认 passive 观察路径仍返回裸对象：

```go
return &lanequeue.View{Missing: true}, true, nil
```

因此 `/api/state` 虽然 HTTP 200 且无报错，但 `lane_queue` 空态缺少 `path`、
`generated_ms`、非 null `tickets` 与 `max_depth`；`data_sources` 的 `lane_queue`
详情只是泛化的“lane 队列尚未观测”，无法从接口区分“文件缺失/未初始化”与
“未采集”，不满足“空态带数据源标注（缺失≠0）”。

先加 FAIL_TO_PASS 测试 `TestLaneQueueMissingAPIEmptyWithDataSourceAnnotation`
（走真实 `/api/state?full=1`），在未改代码上得到：

```text
=== RUN   TestLaneQueueMissingAPIEmptyWithDataSourceAnnotation
    dash_test.go:964: missing lane_queue empty state lacks path/time/zero stats: &{Path: Missing:true GeneratedMS:0 Tickets:[] Stats:{Total:0}}
--- FAIL: TestLaneQueueMissingAPIEmptyWithDataSourceAnnotation (0.01s)
FAIL
FAIL	github.com/stickland1101/bridge/internal/dash	0.022s
FAIL
```

## 最小实现（选择“空态降级”，不选“dash 自动建库”）

| 文件 | 改动 |
|---|---|
| `internal/lanequeue/store.go` | 新增 `MissingView(path, maxDepth)` canonical 空态：绝对路径、`missing=true`、`generated_ms`、默认 `max_depth`、非 null `tickets: []`；`ReadView` 缺失分支复用。 |
| `internal/lanequeue/unified.go` | `ReadPreferredView` 在 legacy/unified 都缺失且无真实读取错误时返回 `MissingView`（优先 legacy 路径，其次 unified），不创建任何文件；损坏/degraded 仍保留错误。 |
| `internal/dash/sqlite_observer.go` | passive 路径仍只做 `os.Stat`，但缺失时返回带配置路径的 `MissingView`，不透传 `stat` 文本；文件存在时的 `errLiveSQLite` 被动约束保持不变。 |
| `internal/dash/data_envelope.go` | `lane_queue` 缺失信封保持 `expected=true / observed=false / status=no_data / error="" / age_s=nil`，`detail` 明确写“lane 队列尚未初始化（文件不存在）: <path>”。 |
| 测试 | `internal/dash/dash_test.go` 覆盖 `/api/state` 与 legacy 兼容读；`internal/lanequeue/unified_test.go` 覆盖 legacy/unified 缺失的 canonical 空态且不建文件。 |

未新增 dash 写路径：`ENOENT` 仍只返回空态，合法 SQLite 损坏/缺表仍报错；不把
配置错误伪装成空队列。

### 与统一 DB 定调的关系

- 按 PLAN §3 的定调，统一 DB 的创建与 migration 由单独部署的
  `bridgedb.Open`（`bridge db` / owner）负责；已有 `Open` 自动建父目录、建库、
  幂等应用 migration（`internal/bridgedb` 测试全绿）。
- 本支选择空态降级：dash 是 observer，不调用 `Open`、不建库、不执行 migration；
  legacy 与 unified 均缺失时按“未初始化”返回空态 + `no_data` 信封，而不是报错或
  伪造可信 0。
- phase 1 仍是 legacy 权威、影子读可选；已存在的 live SQLite 在默认 passive 模式
  仍显式不可直读（需 `-legacy-sqlite-reads` 兼容开关或未来 owner 只读端点），
  本支未改其契约，也未启用双写/切流。

## 验收结果

FAIL_TO_PASS 同一测试修后转绿：

```text
$ go test ./internal/dash -run 'TestLaneQueueMissingAPIEmptyWithDataSourceAnnotation|TestLaneQueueMissingIsEmptyNotError|TestLaneQueueCorruptIsError|TestRefreshDataSourceEnvelopesMissingNoDataNotZero' -count=1 -v
=== RUN   TestLaneQueueMissingIsEmptyNotError
--- PASS
=== RUN   TestLaneQueueMissingAPIEmptyWithDataSourceAnnotation
--- PASS
=== RUN   TestLaneQueueCorruptIsError
--- PASS
=== RUN   TestRefreshDataSourceEnvelopesMissingNoDataNotZero
--- PASS
ok  github.com/stickland1101/bridge/internal/dash  0.041s
```

相关与全量测试/构建：

```text
$ go test ./internal/lanequeue ./internal/dash ./internal/bridgedb -count=1
ok  github.com/stickland1101/bridge/internal/lanequeue  4.914s
ok  github.com/stickland1101/bridge/internal/dash       20.333s
ok  github.com/stickland1101/bridge/internal/bridgedb   3.351s

$ go test ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/cmd/bridge  33.393s

$ go test -race ./internal/lanequeue -run 'TestReadViewMissingDatabaseIsEmpty|TestReadPreferredViewMissingSourcesReturnsCanonicalEmpty' -count=5
ok  github.com/stickland1101/bridge/internal/lanequeue  1.247s

$ go test -race ./internal/dash -run 'TestLaneQueueMissing' -count=3
ok  github.com/stickland1101/bridge/internal/dash  1.103s

$ CGO_ENABLED=0 go build ./...
rc=0

$ git diff --check
rc=0
```

验收项对应：

- missing 时 `/api/state` 200、无 `lane_queue_err`、`missing=true`、空 `tickets=[]`、
  有 `path/generated_ms`、不创建文件：`TestLaneQueueMissingAPIEmptyWithDataSourceAnnotation`。
- `data_sources[lane_queue]` 为 `expected=true, observed=false, status=no_data,
  error="", age_s=nil` 且 detail 含未初始化路径：同上及
  `TestLaneQueueMissingLegacyCompatibilityReadIsCanonicalEmpty`。
- 损坏库仍报错：`TestLaneQueueCorruptIsError`。
- legacy/unified 都缺失或仅 unified 缺失：`TestReadPreferredViewMissingSourcesReturnsCanonicalEmpty`。

## 推送与远端核对

功能分支推送 `origin fix/lane-queue-db-missing-20261218`；远端以 `git ls-remote`
头 + 本报告 marker 为准。合入由后续 merge lane 执行；本支不直推 `main`/`beta`。

## 新问题

- **默认 passive 遇到已存在 live SQLite 仍报 `errLiveSQLite`**：这是既有被动读
  验收契约（不能触碰 WAL/SHM），上线展示已有队列需 `-legacy-sqlite-reads` 或后续
  owner socket 只读端点；不在本刀扩展范围。
- **phase-1 空影子表仍无 coverage watermark**：`ReadPreferredView` 对“unified 已
  建库但 lane_queue 影子表为空”仍不当作权威零值；真正切流需 coverage marker 与
  对账，不是本刀改的 missing 文件空态。
- **容器无默认 git 身份**：为提交在本 clone 设置了 repo-local `user.name/email`；
  未改全局 git 配置。
