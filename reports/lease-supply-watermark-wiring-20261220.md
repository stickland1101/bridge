# 供给水位接线核验与冒烟（2026-12-20）

- Lane：`fix/lease-supply-watermark-wiring-20261220`
- 隔离目录：`/work/bridge-watermark-2133`（独立 clone，基于 `beta` 再并入 7073 分支）
- 核验前 `origin/beta`：`b96ce1f7bd5cd7ff77260958dbe87d330bbb2dbb`
- 7073 分支 `fix/lease-supply-watermark-20261220`：`c4e8ec124a0fe11e2cbcf0071f836f9a5a82aca4`
- 合并 beta 后本地提交：`30d3a13`（解决 `cmd/bridge/db.go`、`internal/dashcollect/collect.go` 冲突；保留 beta 的 `-modelscope-ai-lease` 与 7073 的 `SupplyPolicy`/`InboxRoot`）

## Beta 判定与接线

`git merge-base --is-ancestor c4e8ec1 origin/beta` 返回 1：beta **未包含** 7073，因此本分支补齐接线。beta 已包含只读消费侧（`internal/supplyread`、`internal/keepersnap` 的 `collectSupply`、`cmd/bridge/snapshot.go`、`bridge db supply` 的读取语义），7073 提供写侧。合并 beta 后：

- `internal/dashcollect/collect.go` 每轮 `collect-dash` 构造 `SupplyWatermarkInput`，直连模式经 `SyncDashSnapshot` 写库；state-owner 模式经 `stateowner.CollectDash` 调同一 `SyncDashSnapshot`，错误作为 `SupplyError` 返回，不拖垮 dash 域。
- `deploy/cron/bridge-collect-dash.cron` 周期执行 `bridge db collect-dash -once`，因此周期采集会写 `pool_watermark`/`supply_alerts`。
- keeper 单入口 `bridge snapshot` 已自动包含 `supply`（`keepersnap.Collect` 调 `collectSupply`，只读 `internal/supplyread`，`mode=ro&immutable=1`），等价于 `bridge db supply` 的自动调用，不依赖人工执行。
- 水位与告警主口径为 relay agents：`relay_observed=0` 时只记样本、不因缺失数据开或关低水位告警；`provider_active` 仅作诊断差值 `active_minus_agents`，未使用 `provider-status active` 充当供给。
- `bridge db supply` 实测文本与 `-json` 均 rc=0，读取 v9 的 `pool_watermark` 与未关 `supply_alerts`。

## schema v9 迁移与回滚顺序

新增冻结测试 `TestSchemaV9MigrationAndRollbackOrder`（`internal/bridgedb/schema_v9_test.go`）实际执行 SQLite 迁移/回滚，结果 PASS：

1. 构造真实 v8（只应用迁移 1..8，写入 `source_observations` 行并确认 `MAX(version)=8`）。
2. 当前二进制 `Open` 自动迁到 v9：`Health.SchemaVersion=9`、`schema_migrations` 中 v9 行名为 `pool_supply_watermark` 且 checksum 等于 `sha256(schemaV9)`，v8 数据保留。
3. 写入一条 `RecordSupplyWatermark` 成功。
4. 支持的回滚顺序：停写者后 `DROP TABLE supply_alerts`、`DROP TABLE pool_watermark`、`DELETE FROM schema_migrations WHERE version=9`（或恢复 v9 前备份），确认 `MAX(version)=8` 且两张表不存在，然后才启动旧二进制（旧二进制 `CurrentSchemaVersion=8`，直接打开 v9 会 `schema_newer` 降级，不能原位回滚）。
5. 再次用当前二进制 `Open`：v9 可清洁重放，1..8 checksum 未漂移，v8 行仍为 1234，迁移行数回到 9。

正向部署顺序：备份并停旧 collector → 换新二进制 → 由写者打开完成 v9 → 校验 schema=9 与两表 → 启动周期 collect/keeper。回滚严格反向：先停新写者 → 按上述 SQL/备份回到确切 v8 → 再启动旧二进制。

## 先失败复现（beta 基线）

用 beta `b96ce1f` 构建二进制，真实 CLI 对同一 fixture 先 `db import-relay` 再跑一轮 collect（均 rc=0、`ok:true`、唯一 skipped 为有意缺失的 modelscope lease），随后查库和 keeper：

```
bridge db collect-dash -db .../fixture/beta.db -backends .../backends.json -leases .../leases.json \
  -colab-lease .../colab-lease.json -kaggle-lease .../kaggle-lease.json \
  -modelscope-lease .../missing-modelscope.json -sessions .../sessions.jsonl -once -json
# => rc=0, ok=true, schema仍为v8
max_schema_version= 8
has_pool_watermark_table= False
has_supply_alerts_table= False
pool_watermark_query_error= OperationalError no such table: pool_watermark
supply_alert_query_error= OperationalError no such table: supply_alerts
snapshot_supply= {"status":"no_data","pools":[{"pool":"colab","status":"no_data"},{"pool":"kaggle","status":"no_data"},{"pool":"modelscope","status":"no_data"},{"pool":"resident","status":"no_data"}],"open_alerts":[]}
```

即旧状态即使周期 collect rc=0，也没有新 `pool_watermark` 行、不会触发告警。

## 测试

```
go test ./internal/bridgedb ./internal/dashcollect ./internal/supplyread ./internal/keepersnap -count=1
# ok bridgedb 12.836s; ok dashcollect 5.106s; ok supplyread 0.111s; ok keepersnap 0.439s; rc=0
go test ./internal/stateowner -run 'TestOwnerDashCollectRoute|TestOwnerDashCollectAbsentDomainsStayUnobserved' -count=1
# PASS, rc=0
go test ./cmd/bridge -run 'TestImportDashHonorsKaggleLeasePath|TestDashHelpers|TestModelScopeCNLeasePath|TestDashDeployWiresInProcessCollector' -count=1
# ok, rc=0
```

## 冒烟

模块：`cmd/bridge`（真实构建二进制，真实 DB 写入与读取）；因隔离会话无可达生产 relay socket，`relay-status.json` 为 fixture 并经真实 `bridge db import-relay` 路径导入（明确注明，非真实 relay 进程数据）。`BRIDGE_STATE_DIR` 指向本次会话隔离 fixture 目录，inbox hint 不写共享 `/tmp/.local`。命令均无凭据。

直连 collect（新库；relay groups: colab=2, kaggle=1, resident=2；provider_active fixture 未提供故为 0）：

```
bridge db import-relay -db .../fixture/direct.db -relay-status .../fixture/relay-status.json -json
# rc=0
bridge db collect-dash -db .../fixture/direct.db -backends .../fixture/backends.json \
  -leases .../fixture/leases.json -colab-lease .../fixture/colab-lease.json \
  -kaggle-lease .../fixture/kaggle-lease.json -modelscope-lease .../fixture/missing-modelscope.json \
  -sessions .../fixture/sessions.jsonl -once -json
# rc=0; output ok=true; skipped=["modelscope-leases:.../missing-modelscope.json"]
direct_schema= 9
direct_watermark_rows= 3
direct_watermarks= [('colab', 2, 0, -2), ('kaggle', 1, 0, -1), ('resident', 2, 0, -2)]
direct_alerts= [('pool_agents_low:kaggle', 'open')]
inbox_hint=.../state-direct/lane-inbox/supply-watermark-alerts/1-milestone-20261220T141010Z.json
```

state-owner socket 模式（先导入 relay 快照再启动 `db serve`，collect 经 `-socket` 提交并由 owner 写库）：

```
bridge db import-relay -db .../fixture/owner2.db -relay-status .../fixture/relay-status.json -json
# rc=0
bridge db serve -db .../fixture/owner2.db -socket .../sock/owner.sock &
bridge db collect-dash -db .../fixture/owner2.db -socket .../sock/owner.sock \
  -backends .../fixture/backends.json -leases .../fixture/leases.json \
  -colab-lease .../fixture/colab-lease.json -kaggle-lease .../fixture/kaggle-lease.json \
  -modelscope-lease .../fixture/missing-modelscope.json -sessions .../fixture/sessions.jsonl -once -json
# rc=0; owner2_collect_ok=True; supply_skipped=[]
owner2_schema= 9
owner2_watermark_rows= 3
owner2_watermarks= [('colab', 2, 0, -2), ('kaggle', 1, 0, -1), ('resident', 2, 0, -2)]
owner2_alerts= [('pool_agents_low:kaggle', 'open')]
```

读取侧：

```
bridge db supply -db .../fixture/direct.db
# supply ts=2026-12-20T14:10:10Z colab=2 kaggle=1 resident=2 open=1 [pool_agents_low:kaggle]; rc=0
bridge db supply -db .../fixture/owner2.db -json
# rc=0; pools含colab relay_agents=2/kaggle=1/resident=2, relay_observed=true, open_alerts含pool_agents_low:kaggle
bridge snapshot -json ... -bridge-db .../fixture/owner2.db
# rc=0; supply.status=ok; pools=[('colab','ok',2),('kaggle','ok',1),('modelscope','no_data',None),('resident','ok',2)]
# supply.open_alerts=[('pool_agents_low:kaggle','kaggle')]
```

结论：直连与 owner socket 两条真实写入路径均在 v9 产生 3 个池的新水位行，relay_agents 口径为 `2/1/2`，`relay_observed=true`，因 kaggle=1 立即开出唯一 `pool_agents_low:kaggle`，`db supply` 与 keeper 自动快照均能读到；无告警重复行。

## 新问题

无
