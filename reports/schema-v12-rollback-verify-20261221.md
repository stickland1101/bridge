# schema v12 rollback verification — 2026-12-21

- 任务/分支：`fix/schema-v12-rollback-verify-20261221`
- 结算标记：`SCHEMA-V12-ROLLBACK-VERIFY-DONE`
- 基线：beta `ed80073`（隔离目录 `/work/bridge-schemav12-1403`）
- 约束：只推本分支；未合并 beta/main；未触碰 PR#51；未改派发方验收口径/验收脚本。

## Gate0

- hostname `eb45f7b22a44`，非控制面 `hcss-ecs-47d5`。
- `/work` 存在；`/work/bridge` 为 git 仓；isolated clone `/work/bridge-schemav12-1403` 为 git 仓。
- remote 经 insteadOf 指向 `code.stickland.top` broker；未匿名直连 github.com，未记录凭据。
- `/work` 可用 105G（3%）。Gate0 PASS。
- 已发 `lane_notify(kind=start, lane_id=schemav12-1403)`，seq=1。

## Schema 链核对

代码单真相源：`internal/bridgedb/schema.go`，`CurrentSchemaVersion = laneEventsSchemaVersion = 13`。
迁移链 1..13 连续无缺口：

- v1 initial_unified_schema
- v2 cross_executor_mailbox_v1
- v3 lane_queue_attempt_epoch
- v4 source_observations
- v5 deploy_canary_results
- v6 executor_memory_telemetry
- v7 lane_ledger_evaluations
- v8 lane_queue_authority
- v9 pool_supply_watermark
- v10 sched_telemetry_policy
- v11 executor_heartbeat_state
- **v12 dynconc_shadow_controller**：`dynconc_policy` / `dynconc_state` / `dynconc_ticks` / `dynconc_metrics` + 2 索引
- v13 lane_events：`lane_events` + 3 索引

v12 常量为 `dynconcSchemaVersion = 12`，`migrations` 列表中存在该条目且 checksum 固定；无独立 v12 缺失。

## 先红：失败夹具证明缺口

脚本：`scripts/verify-schema-v12-rollback-20261221.sh`（红提交 `1c2c8f9`）。
真运行：

```
SCHEMA_V12_WORK=/tmp/lane-schemav12-1403/verify-red3 bash scripts/verify-schema-v12-rollback-20261221.sh
```

关键输出/rc：

```
FAIL bad_half_missing_v12_table: migrate rc=0 health rc=0; expected non-zero and no-overwrite. health_out={... "status":"ok", "schema_version":13, "ok":true ...}
SUMMARY pass=12 fail=1 unknown=0
SCRIPT_RC=1
```

失败点：v12 `schema_migrations` 行存在且 checksum 合法，但 `dynconc_metrics` 表被删（半完成库）；当前 `init` 只校验 ledger checksum 就 `continue`，不校验 v12 DDL 对象是否真实存在，`bridge db migrate` 和只读 `health` 都误报 ok，无证据证明半完成库会被拒绝。其余 12 项当时 PASS。

## 最小修复

修复提交 `bfc5d99`：

- 新增 `internal/bridgedb/schema_verify.go`：显式校验 v12 dynconc 表/列/索引与 v13 lane_events 表/列/索引，并校验 v12/v13 migration ledger 行存在及 checksum；缺失返回统一 `ErrSchemaIncomplete`，checksum 漂移仍为 `ErrMigrationChanged`。
- `internal/bridgedb/store.go`：写路径在迁移事务 `Commit` 前调用校验（失败回滚，不覆盖原库）；`openReadOnly` 在返回健康状态前调用同一校验（半完成库 fail closed）。
- `internal/bridgedb/schema_v12_test.go`：覆盖缺失 v12 表、缺失 v12 索引、缺失 v12 ledger 行、v12 checksum 漂移的读写 fail-closed 回归。
- 未改迁移 SQL/旧版本 checksum；回滚契约仍是停写后逆序 drop 加法表 + 删对应 `schema_migrations` 行。

## 修复后真运行证据（三态）

### 夹具脚本（13/13 PASS）

```
SCHEMA_V12_WORK=/tmp/lane-schemav12-1403/verify-green-final bash scripts/verify-schema-v12-rollback-20261221.sh
```

输出逐项：

```
PASS build_current_binary
PASS coldstart_empty_db: bridge db migrate+health rc=0, schema=13, v12 dynconc tables/indexes present
PASS old_v11_upgrade_through_v12: v11 -> v13 applied v12 dynconc + v13 lane_events, old row preserved
PASS v12_upgrade_to_current: v12 -> v13, dynconc rows/policy and old row preserved
PASS snapshot_backup_restore_v12: online snapshot/restore rolled v13 path back to v12 snapshot then reopened cleanly
PASS schema_downgrade_v12_to_v11_reapply: dropped v13/v12 additive tables+rows to v11, reapply rebuilt cleanly preserving older row
PASS old_v10_binary_on_v12: v10 health/migrate exit non-zero degraded=schema_newer, v12 DB logical state unchanged
PASS repeated_start_idempotent: two extra db migrate runs rc=0; migration rows/checksums and v12 rows unchanged
PASS bad_corrupt_file: migrate rc=1, file hash unchanged
PASS bad_half_missing_v12_table: migrate rc=1 health rc=1, migration rows/checksums and data unchanged
PASS bad_half_missing_v12_row: migrate rc=1, no row12 inserted and data/meta unchanged
PASS bad_v12_checksum_drift: migrate rc=1, checksum/data unchanged
PASS real_consumer_smoke: bridge db migrate + bridge dynconc status + bridge dynconc tick rc=0 on restored snapshot
SUMMARY pass=13 fail=0 unknown=0 work=/tmp/lane-schemav12-1403/verify-green-final
SCRIPT_RC=0
```

### 模块冒烟与门

- `go test ./internal/bridgedb -count=1` → `ok github.com/stickland1101/bridge/internal/bridgedb 8.458s`，`BRIDGEDB_TEST_RC=0`
- `go vet ./internal/bridgedb ./cmd/bridge` → `VET_RC=0`
- `go build ./cmd/bridge` → `BUILD_RC=0`
- `git diff --check` → `DIFF_CHECK_RC=0`
- 真实接口冒烟：`bridge db migrate` + `bridge dynconc status` + `bridge dynconc tick` 对还原的 v12 快照 rc 均为 0，policy baseline=15/revision=1 保留，tick 产生 `tick_id`。

### 逐项结论

| 项目 | 结论 | 证据/说明 |
|---|---|---|
| v12 链与变更定位 | PASS | `dynconcSchemaVersion=12`，4 表 2 索引；Current=13 lane_events |
| 空库冷启建库 | PASS | 脚本 `coldstart_empty_db`，`db migrate+health` rc=0，v1..v13 |
| 最高旧版 v11 升级过 v12 | PASS | 脚本 `old_v11_upgrade_through_v12`，旧行保留、v12/v13 表建立 |
| v12 -> 当前升级 | PASS | 脚本 `v12_upgrade_to_current`，真实 dynconc 行保留 |
| 快照/备份后回滚 | PASS | 脚本 `snapshot_backup_restore_v12`，SQLite online backup integrity=ok，还原后回 v12 快照再重开 |
| v12 -> v11 降级/重放 | PASS | 脚本 `schema_downgrade_v12_to_v11_reapply`，逆序 drop + 删 ledger 后重放干净 |
| 旧 v10 二进制对 v12 | PASS | 脚本 `old_v10_binary_on_v12`，health/migrate rc!=0，degraded=`schema_newer`，逻辑状态不变 |
| 重复启动幂等 | PASS | 脚本 `repeated_start_idempotent`，ledger/checksum/v12 行不变 |
| 坏库不覆盖 | PASS | 脚本 `bad_corrupt_file`，rc=1，文件 hash 不变 |
| 半完成库缺 v12 表 | PASS（修复后） | 红时 FAIL（rc=0 假 OK）；修复后 migrate rc=1 health rc=1 且无覆盖 |
| 半完成库缺 v12 ledger 行 | PASS | 脚本 `bad_half_missing_v12_row` rc=1 无 row12 写入；单测补 readonly fail-closed |
| v12 checksum 漂移 | PASS | 脚本 `bad_v12_checksum_drift` rc=1 无覆盖；单测补 readonly fail-closed |
| 真实消费者 smoke | PASS | migrate + dynconc status + dynconc tick rc=0 |
| 全仓 `go test ./...`（范围外观察） | FAIL（环境/超时，非本模块） | 300s timeout；`cmd/acp-remote TestEnvPairsForSessionTmpFallback` 因环境 `TMPDIR/BRIDGE_SESSION_TMP` 失败，隔离去掉这两个 env 后该测 rc=0；本分支未改该包；已入 PLAN |

## 全流程节（资源/缺失处理/欠账）

碰到/使用的资源：

- `/work/bridge-schemav12-1403`：隔离 clone（从 beta `ed80073` 建分支），未改 `/work/bridge`（main、dirty）。
- `/tmp/lane-schemav12-1403/`：夹具工作目录、临时 bridge/current 与从 `09bff67` git archive 构建的 v10 旧二进制。
- `scripts/verify-schema-v12-rollback-20261221.sh`、`reports/schema-v12-rollback-verify-20261221.md`、`internal/bridgedb/{schema_verify.go,schema_v12_test.go,store.go}`（本分支内）。
- git 远端仅推本分支 `fix/schema-v12-rollback-verify-20261221`（经 broker insteadOf）；lane_notify `lane_id=schemav12-1403`（start/milestone/done）。
- 未触碰：beta、main、PR#51、生产 DB/state 路径、派发方验收脚本、任何凭据文件。

资源不存在/异常时怎么办：

- `/work` 或 git 仓缺失 / hostname=`hcss-ecs-47d5` → Gate0 立即 BLOCKED，`lane_notify blocked` 并零写停止。
- checkout 缺失 → 先核 insteadOf/broker 再隔离 clone；禁用匿名 github 直连。
- 旧 v10 源码/离线构建不可用 → 脚本记录 `UNKNOWN old_v10_binary_on_v12`（owner=environment/network），不伪造 PASS。
- 临时目录不存在 → 脚本 `mkdir -p` 自建；夹具 DB 每步独立于 `/tmp/lane-schemav12-1403/verify-*`，不碰生产路径。
- 发现半完成 v12 假 OK → 先提交红夹具，再最小修复并复跑全绿（本次已闭环，无遗留 UNKNOWN）。

PLAN 欠账：

- 全仓门在干净环境（清除 `TMPDIR`/`BRIDGE_SESSION_TMP` 或修该测试的环境假设）并放宽超时后复跑 `go test ./...`；责任：全树门/CI；本次仅验证本模块与 `cmd/bridge`。
- 当前回滚契约为快照还原 + 停写逆序 drop + 删 ledger，无独立 down CLI；本次按现契约验证通过，若后续要求自动降级命令另立任务。
- PR#51 仍 HOLD，未在本任务处理；合并/部署由上游整提 PR 流程决定。
