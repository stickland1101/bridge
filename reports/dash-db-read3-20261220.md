# dash-db-read3-20261220: 概览供给水位对账 + keeper 自动读取 db supply 水位

Branch: `fix/dash-db-read3-20261220`
Marker: `DASH-DB-READ3-DONE`
Baseline: `main@426434b` (isolated clone `/work/bridge-dashdb3-1948`)

## 范围与边界

- 只改本分支自有文件；未触碰/推送 7073 `fix/lease-supply-watermark-20261220`（`c4e8ec1`）或任何 7093 merge-DU 分支。
- 独立可合入，不依赖 7073 新文件；按 7073 schema v9（`internal/bridgedb/schema.go` `schemaV9`）的稳定表结构只读消费。
- 不实现自动替换/自动 `spawn`/调度器改动。
- 主口径保持 `relay_agents`（relay 已接受注册执行端 `groups[].agents`）；`provider_status state=active` 仅诊断分列，不驱动水位或告警。

## 修复内容

1. `internal/supplyread`：新增严格只读的 schema v9 消费器（raw SQL + `mode=ro&immutable=1`）。
   - 每次取最新 `observed_at_ms` 轮的 per-pool `pool_watermark` 与 `supply_alerts(state='open')`。
   - DB 缺失 / 空文件 / 旧 schema 无表 / 无记录 → `status=no_data`，不是 error、绝不合成 `relay_agents=0`。
   - 行值带 `observed_at_ms` / `age_s` / `relay_observed`；`relay_observed=0` 或超 5 分钟新鲜窗口 → `stale`（保留最后已知值用于诊断），新鲜且 `relay_observed=1` → `ok`。
   - `immutable=1` 防止 SQLite 在观测目录创建/修改 `-wal`/`-shm`（严格 passive）。
2. `internal/dash/overview.go` + `internal/dash/dash.go`：
   - 概览每个池新增 `supply_status`、`relay_agents`（缺失时省略而非 0）、`relay_observed`、`supply_age_s`、`supply_observed_at_ms`、`provider_active`/`provider_observed`/`active_minus_agents`、`cooldown_until_max`、`successor_state`、`supply_error`。
   - 池映射：`colab→colab`、`kaggle→kaggle`、`local(本地常驻)→resident`；`device` 无水位映射 → `no_data` 且无 `relay_agents`。
   - 总览新增 `supply_status`/`supply_age_s`/`supply_observed_at_ms`/`supply_error`/`supply_alerts`；读取失败只标 `error` 不阻塞概览。
   - `BridgeDBPath` 未显式设置时读取统一默认 DB；显式路径优先。
3. `internal/keepersnap` + `cmd/bridge/snapshot.go`：
   - keeper 单入口 `bridge snapshot` 自动包含 `supply`（等价自动调用 `bridge db supply` 的水位读取；缺失 DB/表为 `no_data` 且不写入 errors/不影响退出码）。
   - `supply` 固定输出 `colab/kaggle/modelscope/resident` 四池视图（缺失池省略 `relay_agents`，不显示 0），附 `open_alerts`；聚合状态由核心三池 colab/kaggle/resident 的新鲜度决定。
   - 新增 `-bridge-db` flag（默认 `bridgedb.DefaultPath()`，`-json=false` 文本输出每池状态，缺失值显示 `-`）。

## Failure-first 验收

失败用例：`internal/dash/overview_supply_test.go` 用手写 schema v9 fixture 构造 colab=3 / kaggle=1 / resident(本地)=2 / modelscope=4、kaggle 缺失及过期场景；修复前运行：

```
go test ./internal/dash -run 'TestOverviewSupply' -count=1
--- FAIL: TestOverviewSupplyWatermarkPerPoolReconciliation
    colab supply_status=<nil> want ok
    colab relay_agents=<nil> want 3
    kaggle supply_status=<nil> want ok
    local relay_agents=<nil> want 2
rc=1
```

修复后同一 fixture：

```
go test ./internal/dash -run 'TestOverviewSupply' -count=1
ok  	github.com/stickland1101/bridge/internal/dash	1.096s
rc=0
```

覆盖断言：缺失池 `supply_status=no_data` 且 JSON 无 `relay_agents` 键（不是 0）；缺失 DB 所有映射池 `no_data`/无 `relay_agents`；10 分钟旧行保留数值但 `stale` 且 `age_s=600`；`relay_observed=0` 即使时间戳新鲜仍 `stale`。

其他测试：

```
go test ./internal/dash ./internal/keepersnap ./internal/supplyread -count=1
ok  	github.com/stickland1101/bridge/internal/dash	22.132s
ok  	github.com/stickland1101/bridge/internal/keepersnap	0.543s
ok  	github.com/stickland1101/bridge/internal/supplyread	0.049s
rc=0

go test ./internal/dash ./internal/keepersnap ./internal/supplyread ./cmd/bridge -count=1
ok  	github.com/stickland1101/bridge/internal/dash	...
ok  	github.com/stickland1101/bridge/internal/keepersnap	...
ok  	github.com/stickland1101/bridge/cmd/bridge	...
rc=0
```

（含 `TestTwoPassiveDashboardsLeaveStateUntouched` 对观测状态树零写入验证；`immutable=1` 修复前该用例因 `-shm` 读取标记变更失败 n=4096，修复后通过。）

## Smoke（真实启动/真实调用）

模块：`cmd/bridge`（dash HTTP API + snapshot CLI），fixture `/tmp/dashdb3-1948/smoke/bridge.db`（schema v9，colab=3、resident=2、modelscope=4，kaggle 无行，1 条 open 告警）。

构建并启动真实 dash（隔离 flag，`-auth-file` 0600，无凭据入日志）：

```
go build -o /tmp/dashdb3-1948/smoke/bridge ./cmd/bridge
/tmp/dashdb3-1948/smoke/bridge dash -listen 127.0.0.1:18765 -auth-file /tmp/dashdb3-1948/smoke/auth \
  -config /tmp/dashdb3-1948/smoke/backends.json -bridge-db /tmp/dashdb3-1948/smoke/bridge.db -interval 60 ...
curl -fsS -u admin:pw http://127.0.0.1:18765/api/state
```

真实响应解析（verbatim）：

```
overview.supply_status= no_data supply_age_s= 38 alerts= [('kaggle', 'pool_agents_low')]
pool colab supply_status ok relay_agents 3 age 38 relay_observed True
pool kaggle supply_status no_data relay_agents <omitted> age None relay_observed None
pool local supply_status ok relay_agents 2 age 38 relay_observed True
pool device supply_status no_data relay_agents <omitted> age None relay_observed None
DASH_SMOKE_OK
rc=0
```

真实 keeper snapshot CLI：

```
/tmp/dashdb3-1948/smoke/bridge snapshot -json -disk-path / -meminfo /proc/meminfo \
  -state-dir /tmp/dashdb3-1948/smoke/state -transcripts /tmp/dashdb3-1948/smoke/no-tr \
  -inbox /tmp/dashdb3-1948/smoke/no-inbox -bridge-db /tmp/dashdb3-1948/smoke/bridge.db
```

结果（verbatim）：

```
snapshot supply.status= no_data age= 39 alerts= [('kaggle', 'pool_agents_low')]
snapshot pool colab status ok relay_agents 3
snapshot pool kaggle status no_data relay_agents <omitted>
snapshot pool modelscope status ok relay_agents 4
snapshot pool resident status ok relay_agents 2
SNAPSHOT_SMOKE_OK
rc=0
```

文本路径 `snapshot -json=false`：

```
supply_status: no_data
supply[colab]: status=ok relay_agents=3
supply[kaggle]: status=no_data relay_agents=-
supply[modelscope]: status=ok relay_agents=4
supply[resident]: status=ok relay_agents=2
supply_open_alerts: 1
rc=0
```

## 新问题

无。

## 备注 / 合并顺序

- 本分支可独立合入；在 7073 schema v9 合入前，`supplyread` 对旧 schema 只输出 `no_data` 且不报错（已有 `TestCollectSupplyOldSchemaIsNoData` / dash 缺失 DB 测试）。
- 7073 合入后无需改动即可消费其 `pool_watermark`/`supply_alerts`。
- `immutable=1` 严格避免观测树副作用；若写者长期不 checkpoint 且仅 WAL 中有新行，静态主文件可能暂时看不到最新行（`bridge db collect-dash` 每轮进程退出会 checkpoint）。作为独立可合入的只读消费层不改写 7073 写路径。

DASH-DB-READ3-DONE
