# DASH-SESSION-COUNT-RECHECK-DONE — dash 会话数/概览 Colab 数据源复核

- 分支：`fix/dash-session-count-recheck-20261218`
- 基线：`origin/beta` @ `78d64cf52c7926b8b34c5d60b1869fcdc143dc55`（复核时最新；AG 批已合入 beta，本 lane 未重复合并）
- 隔离目录：`/tmp/lane-dash-recheck-2303`
- 范围：PLAN§3 复核 + 单机制小修 + 报告；未部署，未推 `beta`/`main`。

## 口径核对

### 1. 实际会话 vs exec 槽位

- 概览会话数来自 session registry/转录并集（`SessionRegistry.LiveByPool`），
  只数逻辑会话；exec 槽位来自卡片 `health.active` / `max_jobs`，在
  `OverviewPool.Active` / `MaxJobs` 单列。
- `registryCardSessions` 只读 `sessions` / `max-free` 兜底，从不读 `b.Active`；
  `p.Active += b.Active` 与 `p.Sessions` 是两条独立累计路径。
- 真启动冒烟（case B）：`overview.sessions=1 active=0 max_jobs=2`，证明会话数
  不随 exec 槽位变化。

### 2. Colab 池缺失 no_data 非 0

- `Snapshot` 固定传 `CheckColabProviderSource:true` / `CheckKaggleProviderSource:true`。
- 缺 `provider-status/colab.json` 且该池无会话时，概览 Colab 池为
  `sessions=0` 但 `sessions_status=no_data`、`data_source_missing=true`、
  `incomplete=true`，不是可信的 0；聚合信封同时为
  `provider_status=no_data ... missing=colab` 并输出
  `provider_status.colab=no_data`。
- 真启动冒烟（case A）原文摘要：
  `colab sessions= 0 ... status= no_data missing= True`。
- 注意：若该池已有其它来源的正数会话，概览保留正数并标 `ok`，缺失仍由
  `provider_status.colab=no_data` 信封单独暴露；本次未改变该语义。

### 3. 发现的确凿小 bug：仅转录 registry 覆盖卡片会话数

- 现象：事件文件缺失/不可读时，`mergeTranscriptsIntoRegistry(nil, tr, now)`
  会造出 `known=true` 的 registry，但其中只有磁盘转录观测到的池；概览随后
  只要 `Registry.Known` 就把**所有池**覆盖成 `LiveByPool`，把其它池卡片上报的
  会话数覆盖成 0。
- 与设计注释矛盾：`overview.go` 明确写“事件源不可读时才回退卡片上报的
  registry 占用槽数”。
- 真启动复现（case A，修复前）：Kaggle 卡片 `sessions=5/max=10`，概览
  `overview.sessions=1`、`kaggle sessions=0`、`local sessions=1`
  （registry 仅转录：`live_by_pool={colab:0,kaggle:0,local:1}`）。
- 影响：事件源缺失时概览少报实际会话，正是“概览显示 0 会话”的一类来源；
  exec 槽位无关。

## 修复（单机制）

- `internal/dash/session_registry.go`：`SessionRegistry` 增加
  `TranscriptOnly`（JSON `transcript_only,omitempty`）。
- `internal/dash/session_reconcile.go`：仅当 registry 是从 nil + 转录新建时
  置 `TranscriptOnly=true`；事件流 registry 及其合并结果保持 false。
- `internal/dash/overview.go`：`TranscriptOnly` registry 只能把池会话数补高，
  不得下调卡片数；事件源权威时仍整池覆盖（保留 stale SID 排除语义）。
  `live_sessions` 始终保留 registry 真值供对账。

## 测试（真跑，红→绿）

先失败（修复前）：

```
$ go test ./internal/dash -run '^TestOverviewTranscriptOnlyRegistryKeepsCardSessions$' -count=1 -v -timeout 120s
=== RUN   TestOverviewTranscriptOnlyRegistryKeepsCardSessions
    overview_session_registry_test.go:259: 事件源不可读时不得用仅转录口径把 Kaggle 卡片 5 覆盖成 0: {Pool:kaggle ... Sessions:0 ... LiveSessions:...}
--- FAIL: TestOverviewTranscriptOnlyRegistryKeepsCardSessions (0.00s)
FAIL
rc=1
```

修复后：

```
$ go test ./internal/dash -run '^TestOverviewTranscriptOnlyRegistryKeepsCardSessions$' -count=1 -v -timeout 120s
--- PASS: TestOverviewTranscriptOnlyRegistryKeepsCardSessions (0.00s)
ok  github.com/stickland1101/bridge/internal/dash  0.011s
rc=0
```

相关包全量：

```
$ go test ./internal/dash ./internal/sessionlog ./cmd/bridge -count=1 -timeout 600s
ok  github.com/stickland1101/bridge/internal/dash       14.106s
ok  github.com/stickland1101/bridge/internal/sessionlog  0.084s
ok  github.com/stickland1101/bridge/cmd/bridge          38.378s
rc=0
```

其它：

```
$ go vet ./internal/dash ./internal/sessionlog   # rc=0
$ go build -o bin/bridge ./cmd/bridge             # rc=0
```

## 冒烟（模块：dash 真启动 + /api/state 真调用）

每个 case 都真启动 `bridge dash`，等待 `/healthz` 后请求 `/api/state?full=1`，
再杀进程。统一旗标模板（`$S` 为 case 目录，端口/case 源不同）：

```
HOME=$S/home $BIN dash -listen 127.0.0.1:$PORT -interval 1 -history 5 -procs 0 \
 -state '' -queue-state '' -config $S/backends.json \
 -admin-file '' -audit-file '' -logs-file '' -events-file $EVENTS \
 -placement '' -sched '' -leases '' -colab-lease '' -kaggle-lease '' \
 -modelscope-lease '' -modelscope-cn-lease '' -modelscope-ai-lease '' \
 -colab-control '' -colab-health '' -tasks '' -exec-queue '' -lane-queue '' \
 -bridge-db-socket '' -legacy-sqlite-reads -relay-control '' -relay-status '' \
 -executors '' -executor-dead '' -proxy-status '' \
 -provider-status-dir $S/provider-status -agents=false \
 -agents-manifest '' -agent-ops '' -agent-status '' -executor-config '' \
 -enroll-store '' -device-state '' -snapshot-state-dir '' -snapshot-inbox '' \
 -snapshot-transcripts $S/transcripts >$S/dash.log 2>&1 &
curl -s -o $S/state.json -w 'HTTP %{http_code}\n' "http://127.0.0.1:$PORT/api/state?full=1"
```

- **case A**（`$PORT=18790`，`$EVENTS=$S/no-such-sessions.jsonl`；provider-status 仅
  `kaggle.json`，其 backend `kaggle-a` 上报 `sessions.active=5/max=10`；transcripts
  有 1 条新鲜 local 转录）：
  - 修复前：`HTTP 200`；`overview.sessions=1`；`kaggle sessions=0`；
    `local sessions=1`。
  - 修复后：`HTTP 200`；`overview.sessions=6 active=0 max_jobs=2 sessions_status=no_data`；
    `kaggle sessions=5 max_sessions=10 live_sessions=0 status=ok`；
    `local sessions=1 live_sessions=1`；
    `colab sessions=0 status=no_data missing=True`；
    `session_registry.transcript_only=true`。
- **case B**（`$PORT=18792`，`$EVENTS=$S/sessions.jsonl`；事件含 1 条 running
  Colab 会话；provider-status colab/kaggle 均存在且为空）：
  - `HTTP 200`；`overview.sessions=1 active=0 max_jobs=2 sessions_status=ok`；
    `colab sessions=1 live_sessions=1 status=ok`；
    `session_registry.event_live=1 transcript_only=absent`。
  - 说明事件源权威时仍整池覆盖，且 exec 槽位（`active/max_jobs`）与会话数分离。

## 部署后回测清单与判据

部署含本修复的 beta 后：

1. **仅转录回退**：移走/改名事件文件，保留新鲜转录；`/api/state` 中
   `session_registry.transcript_only=true`，其它池卡片会话数不得被覆盖成 0；
   `overview.sessions == sum(pools[].sessions)`。
2. **事件源权威**：恢复事件文件；`transcript_only` 缺失/false，running 逻辑会话
   与 `overview.pools[pool].sessions` 逐池一致；被 DISCONNECT/RETRY/MIGRATE 淘汰
   的旧 SID 不计入，同一逻辑会话只计 1。
3. **exec 槽位分离**：制造 exec 任务变化，`overview.active/max_jobs` 可变，
   `overview.sessions` 不得随之变化；反之 relay agent/codeg 连接数变化也不得
   改变会话数。
4. **Colab 缺源**：移走 `provider-status/colab.json` 且 Colab 无会话时，
   `provider_status=no_data missing=colab`、`provider_status.colab=no_data`，
   概览 Colab 池 `sessions_status=no_data`、`data_source_missing=true`、
   `incomplete=true`；页面显示“数据源缺失/No Data”而不是可信 0。恢复文件后
   标记消失。
5. **统一 DB 读源**：`BRIDGE_DB` + `BRIDGE_DB_READ=components,leases,sessions,events`
   下，DB 缺失/零字节/从未采集的域必须 `no_data observed=false`（不是
   `ok rows=0`）；已采集域 `ok` 且 sessions/events 计数与 `session_registry`
   一致；dash 默认与应用采集器指向同一 `bridge.db`（仍需显式
   `-legacy-sqlite-reads` 才直连）。
6. **增量心跳**：会话数变化后心跳持续带 `overview`，不因单池变化退化成全量抖动。

## 新问题

- 代码：无新增未修问题；本轮仅修复上述“仅转录 registry 覆盖卡片会话数”。
- 环境（非代码）：本 lane 执行中发生会话迁移，旧租约不可达，隔离目录
  `/tmp/lane-dash-recheck-2303` 丢失（无可恢复的未提交代码）；已按同一配方
  从 broker 远端重建 clone，并在最新 `origin/beta 78d64cf` 上重跑复核、测试与冒烟。
  建议迁移时保留 `/tmp/lane-*` 与 `/work/*` 工作区。
- 合并状态：复核时 AG 批已合入 beta（78d64cf）；本 lane 未重复合并 6209。

## 结算

DASH-SESSION-COUNT-RECHECK-DONE | `fix/dash-session-count-recheck-20261218`（分支头以推送后 `git ls-remote` 为准） | 基线 beta 78d64cf；仅转录 registry 曾把 Kaggle 卡片 5 覆盖成 0 | 相关包全绿（dash 14.106s、sessionlog 0.084s、cmd/bridge 38.378s），新增用例先 FAIL 后 PASS | dash 真启动 + /api/state：case A HTTP 200 kaggle=5 local=1 colab=no_data missing=true transcript_only=true；case B HTTP 200 colab=1 sessions 与 active/max_jobs 分离 | 无新增未修代码问题
