# DASH 概览 Colab 数据源回测取证（2026-12-18）

- Lane: `fix/dash-overview-colab-backtest-20261218`
- Marker: `DASH-OVERVIEW-COLAB-BACKTEST-DONE`
- 基线: `origin/beta` = `b0a70491d83cb8017b6041ba2f5c72719a4ae202`（2026-12-17 19:23:20 +0000）
- 执行端 host: `023f7a9cb1ff`（不是控制面 `hcss-ecs-47d5`）
- 隔离目录: `/tmp/lane-dash-overview-colab-backtest-20261218/`（clone + 构建 + 夹具 + 输出）
- 性质: 只取证，不改生产代码；本报告是唯一提交物。

## 0. 会话迁移说明

上一轮在会话迁移（旧租约传输中断）时终止。迁移后确认：

- 旧的 `/tmp/lane-dash-overview-colab-backtest-20261218/` 目录在新执行端不存在；
  `/tmp/.bridge-preserve` 的保留清单里也没有该 lane。
- 因此上一轮在 `/tmp` 下的 clone、`bridge-beta` 二进制、夹具和未提交输出均未确认保留，按丢失处理。
- 已推送的 checkpoint 分支仍在 origin：`fix/dash-overview-colab-backtest-20261218`
  = `b0a7049`（当时尚无提交，指向 beta 头）。没有任何已提交工作丢失。
- 本轮从该分支重新拉取，重建必要的构建/夹具/冒烟证据；结论以本轮磁盘现状和输出为准。

## 1. Gate0

| 检查 | 结果 | 证据 |
|---|---|---|
| hostname 不是 `hcss-ecs-47d5` | PASS | `hostname` = `023f7a9cb1ff` |
| `/work` 存在 | PASS | `ls -d /work` -> `/work` |
| 目标仓 checkout 可达 | PASS | 隔离 clone `https://github.com/stickland1101/bridge.git` 成功；首次 clone 遇一次 sideband 断连，重试成功 |
| `df` 可用 >= 20G | PASS | overlay 108G，可用 105G |
| GitHub -> broker `insteadOf` rewrite | PASS | `git config --get-regexp insteadof` 命中 `code.stickland.top/.../github/` 两条 |

全程未索要、未回显任何密钥；git 凭据由 capability broker 注入。

## 2. beta 现头包含的 dash 相关修复

`origin/beta` 比 `origin/main` 多 66 个提交，`origin/main` 没有 beta 之外的提交
（`git rev-list --count origin/main..origin/beta` = 66，
`origin/beta..origin/main` = 0）。逐提交核对祖先关系：

| 提交 | 在 beta | 在 main | 主题 |
|---|---|---|---|
| `8e4c6b5` | 是 | 是 | 概览同名历史去重，按 registry 计会话 |
| `826fb12` | 是 | 是 | 从 registry/连接态计 live 会话 |
| `9bdcb8b` | 是 | 是 | registry/transcripts/relay/codeg 四源会话计数对账 |
| `79296ba` | 是 | 是 | 每数据源信封 + UUID 去重 |
| `56863ae` | 是 | 是 | dash 观测改被动；unknown 与 zero 区分 |
| `6f61e0b` | 是 | 否 | 按 backend 元数据归属会话池 |
| `072435d` | 是 | 否 | 同上（另一分支上的同主题提交） |
| `43d800b` | 是 | 否 | Colab lanes 概览会话 + 分池回归测试（`DASH-COLAB-OVERVIEW-DONE`） |
| `0485a87` | 是 | 否 | 统计打包 adapter；ledger 明细缺失时显式失败（`DASH-SCHED-ADMISSION-DONE`） |
| `00cf10f` | 是 | 否 | unified lane ledger、heartbeat、自动结算/评估/回填 |
| `49d8eff` | 是 | 否 | executor 内存遥测上报与持久化 |

结论：原报告中的“Colab 0/会话 0、数据源缺 Colab 文件”相关的信封、unknown≠0、
Colab 分池与会话计数修复，均已在 beta 现头。

## 3. 回测方法

1. 从 beta 头源码真构建：
   `go build -o /tmp/lane-dash-overview-colab-backtest-20261218/bridge-beta ./cmd/bridge`
   （rc=0）。
2. 构造隔离夹具（`/tmp/lane.../fixtures/a`、`.../b`）：
   - `backends.json` 空后端列表；
   - `sched.json` / `leases.json` 最小调度文件；
   - `colab-lease.json` 两台 active 租约 `colab-a`/`colab-b`；
   - `provider-status/`：A 有 `colab.json`（active 2+1，max 4+4）与 `kaggle.json`；
     B 只有 `kaggle.json`，故意缺 `colab.json`；
   - `sessions.jsonl`：A 含 2 个 Colab、2 个 Kaggle、1 个 local live 会话；
     B 只有 1 个 Kaggle live 会话，无任何 Colab 会话信号；
   - `bridge.db`：`bridge db migrate` 生成统一 DB，并插入 1 条 running lane +
     1 条 evaluation，用于验证 dash 真读统一 DB。
3. 真启动 `bridge-beta dash`（回环端口，`-interval 1`），真请求：
   - `GET /api/state?full=1`（概览接口，overview 在该响应内）；
   - `GET /api/lane-ledger` 与 `GET /api/lane-ledger/lanes?state=running&limit=5`
     （统一 DB 读取）。
4. 请求后立即停进程；输出保存在 `/tmp/lane-dash-overview-colab-backtest-20261218/`
   （临时目录，不随仓库保留）。

关键启动参数（A/B 相同，仅夹具目录、端口和 provider/session 文件不同）：

```
bridge-beta dash -listen 127.0.0.1:<port> -interval 1 -procs 0 \
  -state "" -queue-state "" -config $F/backends.json \
  -admin-file "" -audit-file $F/audit.jsonl -logs-file $F/logsources.json \
  -events-file $F/sessions.jsonl -placement "" \
  -sched $F/sched.json -leases $F/leases.json \
  -colab-lease $F/colab-lease.json -colab-control $F/colab-control.json \
  -colab-health $F/colab-health.json \
  -kaggle-lease "" -modelscope-lease "" -modelscope-cn-lease "" -modelscope-ai-lease "" \
  -lease-params "" -tasks "" -exec-queue "" -lane-queue "" \
  -bridge-db $F/bridge.db -lane-ledger-db $F/bridge.db -executor-telemetry-db "" \
  -bridge-db-socket "" -relay-control "" -relay-status "" \
  -executors "" -executor-dead "" -proxy-status "" \
  -provider-status-dir $F/provider-status \
  -enroll-store "" -device-state "" \
  -snapshot-transcripts $F/transcripts \
  -snapshot-disk / -snapshot-meminfo /proc/meminfo \
  -snapshot-state-dir $F/state -snapshot-inbox $F/inbox
```

## 4. 冒烟（真启动 + 真请求）

### 4.1 模块：dash 概览 / provider 数据源 / 统一 DB

确切命令：

```
./run-dash.sh a 18765 smoke-a
./run-dash.sh b 18766 smoke-b
```

结果原文（脱敏；无凭据参与）：

```
state_http=200 attempts=1
lane_ledger_http=200
lanes_http=200
rc-a=0
state_http=200 attempts=1
lane_ledger_http=200
lanes_http=200
rc-b=0
```

服务启动原文（A）：

```
bridge dash 已启动: http://127.0.0.1:18765/  采集 1s · 历史 90 点 · 认证 关闭（仅回环）
```

### 4.2 夹具 A：有 Colab provider-status + 有 Colab live 会话

`/api/state` 的 overview 原文（字段摘录，未改写数值）：

```json
{
  "online": 3, "offline": 0, "total": 3,
  "sessions": 5, "max_sessions": 11,
  "sessions_status": "ok",
  "data_source_missing": null, "data_source_missing_pools": null,
  "incomplete_pools": null,
  "pools": [
    {"pool":"colab","online":2,"offline":0,"total":2,"sessions":2,"max_sessions":8,"live_sessions":2,"sessions_status":"ok","sessions_age_s":1,"incomplete":false},
    {"pool":"kaggle","online":1,"offline":0,"total":1,"sessions":2,"max_sessions":3,"live_sessions":2,"sessions_status":"ok","sessions_age_s":1,"incomplete":false},
    {"pool":"local","online":0,"offline":0,"total":0,"sessions":1,"max_sessions":0,"live_sessions":1,"sessions_status":"ok","sessions_age_s":0,"incomplete":false},
    {"pool":"device","online":0,"offline":0,"total":0,"sessions":0,"max_sessions":0,"live_sessions":0,"sessions_status":"ok","sessions_age_s":0,"incomplete":false}
  ],
  "session_registry": {"known":true,"live":5,"live_by_pool":{"colab":2,"device":0,"kaggle":2,"local":1},"event_live":5}
}
```

判定：
- Colab 池 online 2/2、sessions=2、live_sessions=2，不是 0；
- 分池 colab 2 + kaggle 2 + local 1 = 总计 5；
- provider-status 上报 Colab active=3，但 registry 已知时以 live 归并（2）为准，
  `max_sessions` 仍来自 provider 卡（4+4=8）。

### 4.3 夹具 B：故意缺 `provider-status/colab.json`

`/api/state` 的 overview 原文（字段摘录）：

```json
{
  "online": 1, "offline": 2, "total": 3,
  "sessions": 1, "max_sessions": 3,
  "sessions_status": "no_data",
  "data_source_missing": true,
  "data_source_missing_pools": ["colab"],
  "incomplete_pools": ["colab"],
  "sessions_error": "provider-status/colab.json 不存在，Colab 会话数未知",
  "pools": [
    {"pool":"colab","online":0,"offline":2,"total":2,"sessions":0,"max_sessions":0,"live_sessions":0,"sessions_status":"no_data","data_source_missing":true,"incomplete":true,
     "incomplete_note":"探活失败 2 张卡（数值未计入，数据不完整）；数据源缺失（data source missing）：provider-status/colab.json 不存在，Colab 会话数未知，不按 0 显示"},
    {"pool":"kaggle","online":1,"offline":0,"total":1,"sessions":1,"max_sessions":3,"live_sessions":1,"sessions_status":"ok","sessions_age_s":2,"incomplete":false},
    {"pool":"local","online":0,"offline":0,"total":0,"sessions":0,"max_sessions":0,"live_sessions":0,"sessions_status":"ok","sessions_age_s":0,"incomplete":false},
    {"pool":"device","online":0,"offline":0,"total":0,"sessions":0,"max_sessions":0,"live_sessions":0,"sessions_status":"ok","sessions_age_s":0,"incomplete":false}
  ]
}
```

判定：Colab 池 `sessions=0` 但同时 `sessions_status=no_data`、
`data_source_missing=true`、`incomplete=true`，并有明确错误文案；
概览总 `sessions_status=no_data`，没有把缺失源当成可信的 0。

### 4.4 统一 DB 读取证据

`GET /api/lane-ledger`（HTTP 200）原文摘要：

```json
{"counts":{"running":1},"lanes":[{"lane_id":"lane-fixture-1","state":"running","state_label":"运行中","external_id":"ext-a","source":"bridge","branch":"fix/dash-overview-colab-backtest-20261218","marker":"DASH-OVERVIEW-COLAB-BACKTEST-DONE","repo":"stickland1101/bridge","model":"fixture-model","task_class":"post"}]}
```

`GET /api/lane-ledger/lanes?state=running&limit=5`（HTTP 200）返回同一 lane，
证明 dash 真从统一 DB（`bridge.db`）读到了 lane 账本，而不是空态。

## 5. 相关测试

| 命令 | 结果 |
|---|---|
| `go test ./internal/dash/ -count=1` | `ok github.com/stickland1101/bridge/internal/dash 17.137s`（rc=0） |
| `go test ./internal/dash/ -count=1 -run 'Test(Overview\|RefreshDataSource\|DataSourceEnvelope\|ProviderStatus\|DashV3)' -v` | 34 个 `--- PASS`，0 个 `--- FAIL`；`ok ... 0.113s`（rc=0） |

定向测试覆盖（节选）：`TestOverviewColabLanesRunningSessionsPositiveAndPoolSplit`、
`TestOverviewColabLanesLiveSessionsReconcilePerPool`、
`TestOverviewColabProviderSourceMissingOnly`、`TestOverviewMarksColabDataSourceMissing`、
`TestRefreshDataSourceEnvelopesMissingNoDataNotZero`、
`TestDashV3MetadataPoolMissingProviderSourceNoData`。

## 6. 结论

- beta 现头已包含本任务相关的 dash 信封/unknown≠0/Colab 分池/会话计数修复。
- 真启动 dash 后：有 Colab 会话时 Colab 池计数为正且分池求和正确；
  缺 `provider-status/colab.json` 时标 `no_data` + `data_source_missing`，不报可信 0。
- 统一 DB 的 lane ledger 读取正常。
- 未发现阻塞性缺口。UI 页面渲染本路未验证（只验证 `/api/state` 数据面），标 **UNKNOWN**；
  stale 场景只由单测覆盖（`TestOverviewColabProviderStatusStale` PASS），未在真进程冒烟，标 **UNKNOWN**。

## 7. 新问题（非阻塞）

### 7.1 provider_status 聚合信封在某池文件缺失时仍为 ok（低）

- 现象：夹具 B 中 `provider-status/colab.json` 缺失，Colab 池已正确标
  `data_source_missing=true`，但 `data_sources` 里的聚合源仍是
  `provider_status = ok`（因为目录里还有 `kaggle.json`）。
- 证据：B 的 provider_status 信封为
  `[("provider_status","ok"),("provider_status.kaggle","ok")]`，没有
  `provider_status.colab` 条目。
- 影响：只看聚合信封的消费者可能漏掉“Colab 源缺失”；概览池瓦片本身是正确的。
- 最小修复建议：`buildDataSources` 在 `CheckColabProviderSource`/
  `CheckKaggleProviderSource` 开启时，为期望池固定输出明细信封（缺失即
  `no_data`），或在聚合信封上把“有期望池缺失”降级为 `no_data`/partial。
  不改动池瓦片逻辑。

### 7.2 无端口租约卡被文案归为“探活失败”（信息性）

- 现象：夹具 B 中两张 Colab 租约卡没有 relay 端口（`no_port`），概览备注写
  “探活失败 2 张卡”。
- 影响：数值确实未计入，但“失败”措辞可能掩盖“根本没有可探活端口”这一区别。
- 最小修复建议：在备注中区分 `no_port/未探活` 与真实探活失败；仅改文案/计数来源，
  不改变容量与会话口径。

---

`DASH-OVERVIEW-COLAB-BACKTEST-DONE`
