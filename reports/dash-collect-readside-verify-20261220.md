# DASH-COLLECT-READSIDE-VERIFY-DONE — dash 读侧切 bridge.db 复核

- Lane: `fix/dash-collect-readside-verify-20261220`
- Marker: `DASH-COLLECT-READSIDE-VERIFY-DONE`
- 基线: `origin/main` @ `426434b`（任务给的线上 sha）
- 隔离目录: `/work/bridge-dashcollect1151`
- 未部署：以下均为本地构建/测试/真启动冒烟，未做线上回测。

## Gate0（隔离与身份）

- 本会话迁移后主机名 `4200640a3a51`。12 位 hex 本身不作为沙箱证明，另做正面核对。
- `/work` 存在；`df -h /work` 可用 107G（> 20G）。
- `/work/bridge` 是 git 仓；`origin` 指向
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
- `git config --get-regexp insteadOf` 有 4 条，均映射到 `code.stickland.top` 的
  `.../v1/git/git/github/` 与 `.../v1/git/git/cnb/` broker 前缀；未匿名直连 github.com。
- 会话迁移中断后的恢复：控制面快照（2026-12-20T04:03:34Z）判定
  `/work/bridge-dashcollect1151` 无 `.git` 且 `work.patch` 为空，恢复包只有
  `manifest.json`/空 patch/空 untracked。按磁盘现状从 broker 重新隔离 clone，
  重新建分支；除 `/tmp` 冒烟 fixture 外没有丢失已落盘代码改动。旧恢复包移到
  `/work/bridge-dashcollect1151-preserve-ff30d3c5`。

## 结论

读侧确实会在显式开启时读 `bridge.db` 的采集表，且“缺失=no_data 而不是 0”
在 components/leases/sessions/events/lane_queue 信封上成立；概览的每池
`total/online` 与 `backends` 表行数对得上，live 会话数与 `events` registry 对得上。
复核发现 3 个口径缺口：

1. **components 统一读启用后，动态租约/provider 卡被整表替换丢弃**（未修，建议拆分）。
2. **registry 不可用时，池内只要有在线卡，仍可能显示 `sessions=0/ok`**（未修，建议拆分）。
3. **共享表实际行数与采集水位 `row_count` 可能不同，接口只显示水位数字**（本支已修）。

## 代码现状（读侧真读 DB 的路径）

- `internal/dash/unified_sources.go`
  - `unifiedEnabled()`：需要 `Config.BridgeDBPath` 非空，且
    `BRIDGE_DB_READ` 列出该域（`bridgedb.ReadEnabledFor`）。若配置了
    `BridgeDBSocket` 且未开 `LegacySQLiteReads`，统一读直接关闭。
  - `loadUnifiedDashSources()`：文件不存在/零字节 → no_data；未开
    `LegacySQLiteReads` → 显式错误（不碰 WAL）；只读打开后分别
    `ListDashComponents/ListDashLeases/ListDashSessions/QueryDashEvents`
    以及 lane_queue 视图，并用 `source_observations` 水位判断“未观测”。
  - `setDomainWatermark()`：零水位保持 `observed=false`、detail=`未观测`；
    有水位才 observed。
- `internal/dash/dash.go` `Refresh()`：`BridgeDBPath + BRIDGE_DB_READ`
  开启后，components 表成为卡片权威列表；leases 表进入 `schedState`；
  sessions/events 表进入会话与 live registry；lane_queue 表进入 lane 视图。
- `internal/dash/data_envelope.go` `buildDataSources()`：每个域输出
  `status/observed/expected/updated_at/age_s/error/detail`；缺失或未观测为
  `no_data`，读取失败为 `error`。
- `internal/dash/overview.go`：每池 `colab/kaggle/local/device` 拆分；
  `provider_status/<pool>.json` 缺失且无会话信号 → `no_data +
  data_source_missing`；过期 → `stale`；registry 可用时每池 sessions 取
  `LiveByPool`，不把 provider 的 active 再加一遍。

## 与 DB 表行数对账（正常 fixture）

采集 fixture：`backends.json` 3 条（colab-a/kaggle-a/local）、
`leases.json` 2 条 + colab/kaggle 租约各 1 条、sessions 2 个会话/4 条事件、
provider-status colab/kaggle 各 1 份。

```
collect-dash: components=3 leases=4 sessions=2 events=4 skipped=[modelscope-leases:...]

bridge.db:
backends 3
leases 4
sessions 2
events 4
source_observations 4
[('components', 1, 3), ('events', 1, 4), ('leases', 1, 4), ('sessions', 1, 2)]
```

`GET /api/state`（HTTP 200）对应字段：

```
backends=3
overview.pools: colab total=1 online=1 sessions=0 live=0
                kaggle total=1 online=1 sessions=1 live=1
                local  total=1 online=1 sessions=0 live=0
                device total=0 online=0 sessions=0 live=0
overview.sessions=1  status=ok
data_sources: components rows=3; leases rows=4; sessions rows=2; events rows=4; lane_queue no_data/未观测
```

口径：每池 `total` 之和 = `backends` 表行数；`leases` 信封 = `leases` 表行数；
`events` 信封 = `events` 表行数；概览 sessions 只算 registry 的 live（kaggle 1），
colab 的 provider active=1 未被混加（该会话已 END）。

## 缺口与新问题

### 1) components 统一读会丢弃租约/provider 动态卡（未修，建议拆分）

现象：`backends.json` 只有 local，但 `leases` 表 4 行、provider-status colab/kaggle
各有 1 个 backend 时，dash 最终只显示 `["local"]`，概览 colab/kaggle `total=0`。
证据（真启动，HTTP 200）：

```
{"backends":["local"],"sessions":2,"ov_sessions":1,"ov_status":"ok",
 "pools":[{"pool":"colab","total":0,...},{"pool":"kaggle","total":0,...},{"pool":"local","total":1,...}]}
```

原因：`Refresh()` 末尾
`if dbSources.active && dbSources.components.enabled { out.Backends = dbSources.backends }`
把此前由统一 leases 生成的 colab 卡、server 卡、provider discovery 卡一起覆盖。
影响：概览每池在线数/总数会少算，虽然 sessions 仍可能从 registry 显示。
建议：另开一路，决定由采集器把动态卡也写进 `backends` 表，或读侧只替换 legacy
部分并保留去重后的动态卡；需要单独设计/回归，不在本支做。

### 2) registry 不可用时池内 0 会话仍可能是 `ok`（未修，建议拆分）

现象：只采集过 components 的 DB，sessions/events 信封均为 `no_data`，但概览
colab/kaggle 因有在线卡而显示 `sessions=0, sessions_status=ok`。证据：

```
{"ds":[{"source":"components","status":"ok","detail":"rows=3"},
       {"source":"sessions","status":"no_data","detail":"未观测"},
       {"source":"events","status":"no_data","detail":"未观测"},
       {"source":"leases","status":"no_data","detail":"未观测"}],
 "pools":[{"pool":"colab","total":1,"online":1,"sessions":0,"sessions_status":"ok"}, ...]}
```

原因：`overview.go` 的 no_data 判定只在 `p.Online == 0` 时生效；DB components
卡片不带会话数，`online>0` 就被当成“0 会话可信”。
影响：未知会话数可能显示成可信的 0。
建议：另开一路，区分卡片会话数的来源（真实探活 vs DB 快照无 sessions 字段），
registry 未知且卡片没有真实会话数时保持 no_data。行为变化需要专门回归。

### 3) 水位 row_count 与实际表行数不一致（本支已修）

现象：采集后原生写入方再向共享 `backends` 表插 1 行，接口 `backends` 已 4 条，
但 components 信封仍显示 `rows=3`（水位快照值）。
证据（修复前/后，同一 DB，HTTP 200）：

```
修复前: {"backends":["local","colab-a","kaggle-a","native-extra"],
         "ds":[{"source":"components","status":"ok","observed":true,"detail":"rows=3"}]}
修复后: {"backends":["local","colab-a","kaggle-a","native-extra"],
         "ds":[{"source":"components","status":"ok","observed":true,"detail":"rows=4 obs_rows=3"}]}
```

修复：`internal/dash/unified_sources.go` 的 `setDomainWatermark()` 用实际读侧
行数作为 `rows=`，与水位数不同时追加 `obs_rows=`；一致时保持原 `rows=N`。
回归：`TestSetDomainWatermarkShowsActualRowsOnMismatch`。
影响：只改展示口径，不改计数/水位写入；避免接口看起来与实际表一致。

### 4) socket 纯读模式没有 dash 域的读路径（未修，建议拆分）

`unifiedEnabled()` 在 `BridgeDBSocket` 非空且 `LegacySQLiteReads=false` 时直接返回
false；目前 socket/owner 路径只覆盖 relay/collect 写入，dash 的
components/leases/sessions/events/lane_queue 读取仍要靠直连 SQLite
（`-legacy-sqlite-reads`，可能触碰 WAL/SHM）。纯读验收需要 owner 提供读接口，
属于独立设计项。

### 5) provider-status 每池仍以 JSON 文件为权威

`collect-dash` 只写 components/leases/sessions/events（及 lane_queue 观察），不写
`provider_status` 域；概览的逐池新鲜度仍读 `provider-status/<pool>.json`。
`internal/providerstatus` 有 DB mirror，但 dash 读侧未切到该 mirror。属当前范围边界，
不是本次回归。

## 测试结果（真跑）

```
go test ./internal/dash ./internal/dashcollect ./internal/bridgedb ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/internal/dash          38.901s
ok  github.com/stickland1101/bridge/internal/dashcollect    2.119s
ok  github.com/stickland1101/bridge/internal/bridgedb      13.643s
ok  github.com/stickland1101/bridge/cmd/bridge             74.598s
```

说明：首次全量跑时 `internal/dash` 的 passive acceptance 出现一次 relay stale
导致的偶发失败（`TestTwoPassiveDashboardsLeaveStateUntouched`，与本次 detail
字符串改动无关）；单测重跑和整包重跑均通过，上表为最终全绿结果。

新增用例：

```
--- PASS: TestSetDomainWatermarkShowsActualRowsOnMismatch
```

## 冒烟（模块 + 确切命令 + 结果原文脱敏 rc）

模块：`dashcollect.CollectOnce` 写入 bridge.db、`bridge dash` 真启动、
`GET /api/state` 真调用、概览字段与 DB 表行数对账。

构建：

```
cd /work/bridge-dashcollect1151 && go build -o /tmp/dashcollect1151-bridge ./cmd/bridge
# rc=0
```

采集（fixture 路径以 `/tmp/dashcollect1151` 为根）：

```
HOME=/tmp/dashcollect1151/home /tmp/dashcollect1151-bridge db collect-dash -once -json \
  -db /tmp/dashcollect1151/run/bridge.db \
  -backends /tmp/dashcollect1151/legacy/backends.json \
  -leases /tmp/dashcollect1151/legacy/leases.json \
  -colab-lease /tmp/dashcollect1151/legacy/colab-lease.json \
  -kaggle-lease /tmp/dashcollect1151/legacy/kaggle-lease.json \
  -modelscope-lease /tmp/dashcollect1151/legacy/modelscope-lease.json \
  -sessions /tmp/dashcollect1151/legacy/sessions.jsonl
# rc=0; ok=true components=3 leases=4 sessions=2 events=4
```

DB 行数（不整读大文件，只用 sqlite3 COUNT）：

```
python3 - /tmp/dashcollect1151/run/bridge.db <<'PY'
import sqlite3,sys
db=sqlite3.connect(sys.argv[1])
for t in ["backends","leases","sessions","events","source_observations"]:
    print(t, db.execute(f"select count(*) from {t}").fetchone()[0])
PY
# backends 3 / leases 4 / sessions 2 / events 4 / source_observations 4
```

dash 真启动 + 真调用（`COMMON` 为固定旗标，各 case 只换端口/DB）：

```
HOME=/tmp/dashcollect1151/home BRIDGE_DB=/tmp/dashcollect1151/run/bridge.db \
BRIDGE_DB_READ=components,leases,sessions,events,lane_queue \
/tmp/dashcollect1151-bridge dash -listen 127.0.0.1:49363 -interval 1 -history 5 -procs 0 \
  -state "" -queue-state "" -config /tmp/dashcollect1151/legacy/backends.json \
  -admin-file "" -audit-file "" -logs-file "" -events-file "" -placement "" \
  -sched "" -leases "" -colab-lease "" -kaggle-lease "" -modelscope-lease "" \
  -modelscope-cn-lease "" -modelscope-ai-lease "" -colab-control "" -colab-health "" \
  -tasks "" -exec-queue "" -lane-queue "" -bridge-db /tmp/dashcollect1151/run/bridge.db \
  -bridge-db-socket "" -legacy-sqlite-reads -relay-control "" -relay-status "" \
  -executors "" -executor-dead "" -proxy-status "" \
  -provider-status-dir /tmp/dashcollect1151/provider-status -agents=false \
  -agents-manifest "" -agent-ops "" -agent-status "" -executor-config "" \
  -enroll-store "" -device-state "" -snapshot-state-dir "" -snapshot-inbox "" \
  -snapshot-transcripts "" > /tmp/dashcollect1151/dash.log 2>&1 &
curl -s -o /tmp/dashcollect1151/state.json -w 'HTTP=%{http_code}\n' \
  http://127.0.0.1:49363/api/state
# HTTP=200; dash 正常退出 rc=0
```

启动原文：

```
bridge dash 已启动: http://127.0.0.1:49363/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）
```

各 case 结果：

```
normal   HTTP=200  backends=3 sessions=2 events_err=""  overview.sessions=1 status=ok
missing  HTTP=200  backends=0 sessions=0 events_err=""  overview.sessions_status=no_data
                   components/leases/sessions/events 全 no_data observed=false detail=未观测
partial  HTTP=200  backends=3 sessions=0 events_err=""  components ok rows=3；
                   leases/sessions/events no_data；colab/kaggle sessions_status=ok（缺口2）
bridge2  HTTP=200  backends=["local"]  overview colab/kaggle total=0（缺口1）
native   HTTP=200  backends 4 条，修复后 components detail=rows=4 obs_rows=3
```

## 新问题

- components 统一读覆盖动态租约/provider 卡，概览每池总数/在线数可能少算（缺口1）。
- registry 不可用且池内有在线卡时，0 会话仍可能标 `ok`（缺口2）。
- socket 纯读模式没有 dash 域读接口，仍需直连 SQLite（缺口4）。
- provider_status 每池仍是 JSON 文件权威，未切 DB mirror（缺口5）。
- 已通过 `lane_notify` 发 milestone `DASH-COLLECT-READSIDE-GAPS`。

## 结算行

DASH-COLLECT-READSIDE-VERIFY-DONE | fix/dash-collect-readside-verify-20261220@4631303 | 基线 426434b；读侧真读 DB/no_data 成立，共享表水位与实际行数口径已修 | 相关包全绿（dash 38.901s、dashcollect 2.119s、bridgedb 13.643s、cmd/bridge 74.598s），新增 1 用例 PASS | dash 真启动 + curl /api/state：normal 200 backends=3 sessions=2 overview=1/ok；missing 200 全 no_data；partial 200 sessions/events no_data；bridge2 200 暴露动态卡被覆盖 | 新问题：动态卡覆盖、registry 未知仍 ok、socket 无读路径、provider_status 未切 DB
