# DASH-UNIFIED-DB-READSOURCE-DONE — dash 读源切到 bridge.db 采集表

- 分支：`fix/dash-unified-db-readsource-20261218`
- 基线：6046 `fix/dash-unified-db-collect-20261218@aa40dc6`（第一路，待合 beta 批 S）
- 本路提交：`70bdf4d`（读源/no_data/Kaggle 契约）、`c3e20c4`（no_data detail）
- 范围：PLAN§3 dash-unified 拆小第二路；只改读侧与 CLI 契约，不改 6046 的采集循环
- 未部署：以下均为本地构建/测试/真启动冒烟，未做线上回测

## 采集表核对（6046 基线）

- `internal/dashcollect.CollectOnce` 读 `backends.json`、`leases.json` +
  colab/kaggle/modelscope 租约源、`sessions.jsonl`，经
  `SyncDashComponents/Leases/Sessions/Events` 原子替换快照并写
  `source_observations` 水位；缺失文件只进 `Skipped`，不写观测行。
- 表结构核对：`backends/leases/sessions/events` 主键与 CHECK 约束、
  `source_observations(source,revision,observed_at_ms,row_count,fingerprint)`
  均符合“缺失≠已观测空集”的读契约。
- 本路发现并修复的读侧缺口：`ListDash*` 对 `ErrNotFound` 返回零水位且不报错，
  `setDomainWatermark` 却把零水位标成 `observed=true`，dash 于是把“从未采集”
  显示为 `ok rows=0`。修复后零水位保持 `no_data/observed=false`，detail 为
  `未观测`；真正的空快照（revision>0,row_count=0）仍为 `ok`。

## 修复内容

1. `internal/dash/unified_sources.go`：零水位不再伪造已观测；零字节 DB
   （未初始化占位）按 `no_data` 处理，不报 schema 错误。
2. `internal/dash/data_envelope.go`：未观测域 detail 不再默认 `rows=0`。
3. `internal/bridgedb/config.go`：`ConfiguredPath("dash")` 识别
   `components/leases/sessions/events` 读请求，dash 与应用采集器默认指向同一
   `bridge.db`（仍需显式 `-legacy-sqlite-reads` 才直连）。
4. `internal/dashcollect/collect.go` + `cmd/bridge/db.go` +
   `cmd/bridge/db_dash_import.go`：抽出 `dashcollect.LeaseSources`，
   `import-dash` 与 `collect-dash` 共用 Colab/Kaggle/ModelScope 路径契约；
   `import-dash -kaggle-lease/-modelscope-lease` 不再被静默忽略；缺失租约源逐个
   记入 `Skipped`。

## 测试结果（真跑）

```
go build ./...                                             # rc=0
go vet ./internal/dash ./internal/bridgedb ./internal/dashcollect ./cmd/bridge  # rc=0
go test ./internal/dashcollect ./internal/dash ./internal/bridgedb ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/internal/dashcollect  1.152s
ok  github.com/stickland1101/bridge/internal/dash        12.970s
ok  github.com/stickland1101/bridge/internal/bridgedb     3.117s
ok  github.com/stickland1101/bridge/cmd/bridge           36.045s
```

新增用例（`-run ... -v`）：

```
--- PASS: TestUnifiedDashSourcesNeverObservedIsNoData
--- PASS: TestDashConfiguredPathIncludesCollectionDomains
--- PASS: TestLeaseSourcesPathContract
--- PASS: TestImportDashHonorsKaggleLeasePath
```

## 冒烟（模块 + 确切命令 + 结果原文脱敏）

模块：dash 读源与 `/api/state` 接口；采集器 CLI：`db collect-dash`。

采集命令（fixture：3 backends、3 leases、1 session/3 events）：

```
bridge db collect-dash -once -json -db .../run/bridge.db \
  -backends .../backends.json -leases .../leases.json \
  -colab-lease .../colab-lease.json -kaggle-lease .../kaggle-lease.json \
  -modelscope-lease .../modelscope-lease.json -sessions .../sessions.jsonl
# rc=0; components=(true,3) leases=(true,3) sessions=(true,1) events=(true,3) skipped=[]
```

dash 真启动 + 真调用（`COMMON` 为完整旗标集，各 case 仅端口/`-bridge-db` 不同）：

```
BIN=.../bridge
COMMON=(dash -listen 127.0.0.1:<port> -interval 1 -history 5 -procs 0
  -state "" -queue-state "" -config .../backends.json
  -admin-file "" -audit-file "" -logs-file "" -events-file ""
  -placement "" -sched "" -leases "" -colab-lease "" -kaggle-lease ""
  -modelscope-lease "" -modelscope-cn-lease "" -modelscope-ai-lease ""
  -colab-control "" -colab-health "" -tasks "" -exec-queue "" -lane-queue ""
  -bridge-db-socket "" -legacy-sqlite-reads -relay-control "" -relay-status ""
  -executors "" -executor-dead "" -proxy-status ""
  -provider-status-dir .../provider-status -agents=false
  -agents-manifest "" -agent-ops "" -agent-status "" -executor-config ""
  -enroll-store "" -device-state "" -snapshot-state-dir "" -snapshot-inbox ""
  -snapshot-transcripts "")
HOME=... BRIDGE_DB=.../run/bridge.db BRIDGE_DB_READ=components,leases,sessions,events \
  $BIN "${COMMON[@]}" [-bridge-db <db>] >dash.log 2>&1 &
curl -s -o state.json -w '%{http_code}' http://127.0.0.1:<port>/api/state
```

| case | `-bridge-db` | HTTP | backends / sessions | leases_status | 域状态 |
|---|---|---|---|---|---|
| switch | 省略（由 `BRIDGE_DB` + `BRIDGE_DB_READ` 选中） | 200 | 3 / 1 | ok（3 leases） | components/leases/sessions/events 全 ok observed |
| missing | `.../missing.db`（不存在） | 200 | 0 / 0 | no_data | 全 no_data observed=false err=nil |
| unobserved | `db migrate` 初始化但从未采集 | 200 | 0 / 0 | no_data | 全 no_data observed=false err=nil |
| zero | 零字节占位 | 200 | 0 / 0 | no_data | 全 no_data observed=false err=nil |
| partial | 只采集过 sessions/events | 200 | 0 / 1 | no_data | components/leases no_data；sessions/events ok |

所有 case `/api/state` 均 HTTP 200、`events_err` 为空；DB 缺失/未初始化形态均为
空态且不报错。switch case 未传 `-bridge-db`，证明读源确实由采集表路径契约选中。

## 新问题

- 代码：无。
- 环境（非代码）：本轮前后两次会话迁移导致隔离工作区丢失。未提交改动已从远端
  checkpoint 恢复：`70bdf4d` 保留主体，最后一个小改动重放为 `c3e20c4`；本报告
  提交前远端头为 `c3e20c4`。建议迁移时保留 `/work/*-*` 与 `/tmp/lane-*`。

## 结算行

DASH-UNIFIED-DB-READSOURCE-DONE | fix/dash-unified-db-readsource-20261218@c3e20c4 | 基线 6046@aa40dc6；dash 未观测域曾显示 ok rows=0，且 import-dash 忽略 -kaggle-lease | 相关包全绿（dash 12.970s、dashcollect 1.152s、bridgedb 3.117s、cmd/bridge 36.045s），4 个新增用例 PASS | dash 真启动 + curl /api/state：switch 200 backends=3 sessions=1 leases=ok；missing/unobserved/zero 200 全 no_data err=nil；partial 200 components/leases no_data | 无代码新问题
