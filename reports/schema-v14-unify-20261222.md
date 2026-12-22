# Schema v14 撞号统一 + 派生断言（rebase 结算：beta d40b9539）

- Lane: `fix/schema-v14-rebase-20261222`
- Marker: `SCHEMA-V14-REBASE-DONE`（任务号 7895）
- Repo: `bridge`
- Base: `beta` `d40b9539fe4925737b21e3bf217aadc007c5d72f`
- Source: `fix/schema-v14-unify-20261222` `ac4df1d7dcea4000bafeb9369e9580ceb45a54ed`（原基线 `9e89ae6a`）
- 已推送提交（checkpoint）：`dd1e5b5`（失败夹具）、`babc454`（实现 + 语义解冲突 + rebase 账本夹具）、`a829d65`（本报告）；最终报告提交为分支 HEAD，推后以 `ls-remote` 自核。
- 范围：只推本支 `fix/schema-v14-rebase-20261222`；不合 beta/main；不部署；不删分支。复用既有 `internal/bridgedb` 迁移账本/执行器、`cmd/bridge db`、`cmd/bridge-schema`，未引入第二套 ledger/executor。
- Shadow：无新增 shadow 表/开关/旁路出口；既有 shadow store 未改动。

## Gate0（会话迁移后重新正面核验）

- `hostname` = `e815a6e05b67`；不单凭 12 位 hex 主机名下结论，同时核验落点/远端/磁盘/仓库。
- `df -h /work /tmp` → `108G` 总容量、`103G` 可用（`5%` used），满足 `>= 20G`。
- 独立工作 clone：`/work/bridge-schemarebase-9d77b9bc-r2`（隔离目录，未使用 `/work/bridge` 主 checkout，未与其他 lane 共用 checkout）。
- `origin` 经 broker：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp insteadOf` 存在 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` 的 broker 改写。凭据由 capability broker 提供，未写入日志/报告/提交。
- 未使用匿名直连 github.com 私仓；未使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对；大文件未整读。
- 会话迁移恢复：原工作目录 `/work/bridge-schemarebase-9d77b9bc` 在磁盘上仅剩 `.bridge-preserve/{fd769693,9d77b9bc,938458a0}/`（无 `.git`）。按可恢复件核对后，用 broker 重新做隔离 clone、fetch 源分支，并应用保留 patch 到新 clone；所有门禁在本 clone 重跑，未把旧日志当成本轮结果。

## 语义解冲突（rebase 到 beta d40b9539）

rebase 源分支 3 个提交到 beta `d40b9539` 时，与 beta 新增的 `20261222000000_trunk_queue_gate`、`20261222065500_docs_channel` 及其手写常量 `trunkQueueGateSchemaVersion=17`、`docsChannelSchemaVersion=18` 在 4 个文件发生冲突；统一按“单真相源 + 身份对账”语义收口：

- `internal/bridgedb/store.go`：删除 beta 的 `CurrentSchemaVersion = docsChannelSchemaVersion` 手写常量；`CurrentSchemaVersion` 保持由 `migration_ledger.go` 中 registry 高水位派生，不再手写赋值。
- `internal/bridgedb/schema.go`：删除 beta 新增的 `trunkQueueGateSchemaVersion = 17`、`docsChannelSchemaVersion = 18` 两个手写版本常量（原分支的 pipeline/train/branch 手写常量也已删除）；timestamp migration 的版本只由排序后的 registry 派生。
- `internal/bridgedb/schema_verify.go`：去掉 `trunk_queue_gate` / `docs_channel` requirement 的 `Version` 字段，保留不可变 `MigrationID`；索引冲突块统一为按 `MigrationID` 登记，覆盖 `pipeline_tables`、`train_changes`、`branch_events_sla`、`trunk_queue_gate`、`docs_channel` 的增量表/索引校验。
- `internal/bridgedb/branch_events_test.go`：保留源分支的派生断言（`SchemaVersion == CurrentSchemaVersion == BinarySchemaVersion`，且 `SchemaVersionForMigration("20261222071242_branch_events_sla")` 合法且在范围内）。
- `internal/bridgedb/schema_v13_test.go`：删除硬编码 16/17/18 断言，保留 `legacyHigh := legacyHighWater(migrations)` 与派生 registry/唯一性断言。
- `internal/bridgedb/schema_unify_failfirst_test.go`：新增 rebase 专项夹具 `TestBetaCompatVersionLedgerAcceptedWithoutRenumber`：
  - `full_beta_era_ledger`：构造 beta 时代按实际落地顺序分配兼容版本的账本（pipeline=14、branch=15、train=16、trunk=17、docs=18，与 ID 排序投影不同），只读打开 + 写打开都必须按 identity 通过，且版本号不被重排。
  - `partial_beta_heals_without_collision`：仅应用 pipeline/branch/train(14/15/16) 的旧账本，写开由既有 reconciler 补齐 trunk/docs 两个缺失 identity，且新版本分配在已有版本之上，无撞号。

writer/reader/reconciler 一致性：writer 仍走唯一 `applyMigrations`，没有新增版本分配器；reader 的 `verifySchema` 按 applied identity 校验表/列/索引/checksum/重复版本；reconciler 缺失 identity 时由既有执行器补应用并保留历史版本；`CurrentSchemaVersion` 与 `SchemaManifestSnapshot()` 均由同一 registry 派生。

## 失败夹具（先红后绿）

夹具文件：`internal/bridgedb/schema_unify_failfirst_test.go`。源分支的实现前夹具提交 `ade065e4` 在本 rebase 中作为**第一个提交**重放为 `dd1e5b5`，之后才是实现提交 `babc454`；因此提交顺序仍是 fail-first。

源基线（9e89ae6）实现前实测 `RED_RC=1` 的失败摘要（记录保留，用于证明夹具确实先失败）：

- `TestPartialTimestampLedgerReadOnlyCollision/20261221214736_pipeline_tables`
  → `bridgedb: applied schema is incomplete: missing schema_migrations row 20261222071242_branch_events_sla`
- 同测试 `branch_events_sla` / `train_changes` 部分账本分支
  → `bridgedb: applied schema is incomplete: version 14 missing table changes`
- `TestCurrentSchemaVersionDerivedFromRegistry`
  → 当时源基线 `CurrentSchemaVersion=16, want derived registry high-water 17`
- `TestSchemaVerifyScriptDerivesLayerAssertions`
  → 命中脚本硬编码 `target < 14`、`target < 13`、`target < 12`、`if cur >= 14` 及硬编码表名列表，确认 v14 派生断言 F1 未统一。

rebase 到 beta d40 后，同一实现前夹具在实现前仍针对旧 verifier 的数字层/手写高水位假设；实现提交 `babc454` 后连同新增的 beta 时代账本兼容夹具全部绿色（见下方测试记录）。

## 单真相源与派生断言实现

1. 新增 `internal/bridgedb/schema_registry.go`：
   - `schemaCompatVersions(list)`：legacy 冻结整数身份保留；timestamp migrations 按工具生成 ID（`YYYYMMDDHHMMSS_slug`）排序后从 legacy 高水位顺序派生兼容版本。
   - `schemaHighWater(list)` / `SchemaVersionForMigration(identity)` / `SchemaManifestSnapshot()`。
   - `refreshCurrentSchemaVersion()`：timestamp migration `init()` 注册后重算 `CurrentSchemaVersion`。
2. `store.go`：`CurrentSchemaVersion` 由 `schemaHighWater(migrations)` 派生；删除源分支与 beta 的全部 timestamp 手写版本常量/赋值，包括 beta 的 `trunkQueueGateSchemaVersion=17`、`docsChannelSchemaVersion=18`。
3. `schema.go`：删除 `pipelineTablesSchemaVersion`、`trainChangesSchemaVersion`、`branchEventsSchemaVersion`、`trunkQueueGateSchemaVersion`、`docsChannelSchemaVersion`；legacy v1..v13 SQL/checksum 完全未改。
4. `schema_verify.go`：表/索引要求按迁移身份（legacy Version 或 timestamp `MigrationID`）登记，不再与 timestamp 数字常量绑定；`verifySchema(ctx,q)` 读取 `schema_migrations` 应用集合，只对“已应用且本二进制已知”的迁移校验对应表/列/索引；校验每个已知已应用行的 checksum；校验重复身份/重复兼容版本与 legacy 连续高水位；beta 的 `gate_runs`/`branch_refs`/`docs_numbers`/`docs_index_state` 已登记在对应 MigrationID 下。
5. `cmd/bridge-schema`：`manifest --json` 输出版本/身份/表/索引/checksum 投影；`verify --db <file> [--json]` 经 `bridgedb.Open` 只读、真跑 `verifySchema`，校验 applied identity/checksum/当前版本。
6. `scripts/verify-schema-v12-rollback-20261221.sh`：构建真 `bridge` 与 `bridge-schema`，`CURRENT_SCHEMA` 从 `bridge-schema manifest --json` 派生并与迁移后 DB `MAX(version)` 交叉核对；`strip()` 按 manifest 通用删除 layer 索引/表与账本行；冷启断言遍历 manifest 所有 layer 的 tables/indexes（覆盖新增 trunk/docs layer）。
7. 测试去硬编码：`schema_v13_test.go` 验证 registry/manifest/派生版本唯一性与 legacy 冻结边界；`branch_events_test.go` 从 `SchemaVersionForMigration` 派生；`schema_reform_test.go` 验证替换 registry 时同步刷新派生 `CurrentSchemaVersion`。

## Schema / 表登记面清单（由 `bridge-schema manifest --json` 导出）

`current_version=18 legacy_high_water=13 migrations=18`（legacy 13 + timestamp 5）。

- v1 [legacy] `legacy:1` name=`initial_unified_schema` checksum=`bc68f4796e230c5b88b655c4ffcb7729f5c2a9e92a09a094911ca71c5fb17eda`；tables/indexes: SQL 内置（verifier 增量清单自 v12 起）
- v2 [legacy] `legacy:2` name=`cross_executor_mailbox_v1` checksum=`0051da94efe963be5a74a6df7e572be5248a22a11f282b878a5ad64003e1224a`；tables/indexes: SQL 内置（verifier 增量清单自 v12 起）
- v3 [legacy] `legacy:3` name=`lane_queue_attempt_epoch` checksum=`1a9a9a72e5c7d8e26feecde6391435c09b12476339d77602e1be248368ae2b66`；tables/indexes: SQL 内置（verifier 增量清单自 v12 起）
- v4 [legacy] `legacy:4` name=`source_observations` checksum=`eaa3cfcb5bbc965f25904b4a40ce8683b61ccb4c04e637a91abc5ede185c38f3`；tables/indexes: SQL 内置（verifier 增量清单自 v12 起）
- v5 [legacy] `legacy:5` name=`deploy_canary_results` checksum=`18557cfb3000c62c2502d41811aa868e136b6579ea2283485e07c21d2413f2a6`；tables/indexes: SQL 内置（verifier 增量清单自 v12 起）
- v6 [legacy] `legacy:6` name=`executor_memory_telemetry` checksum=`b931c9685447f9e849e33c4cd6bd241cf35b61bfb55859f9a2e701ba65d5f40b`；tables/indexes: SQL 内置（verifier 增量清单自 v12 起）
- v7 [legacy] `legacy:7` name=`lane_ledger_evaluations` checksum=`7b32e4c3224022fab106991d5035a9154090bb3605f9826f23d1fd52de91007e`；tables/indexes: SQL 内置（verifier 增量清单自 v12 起）
- v8 [legacy] `legacy:8` name=`lane_queue_authority` checksum=`6917277f7fbe427a3be61a0b3ff1969e655c1cc8615abb402b21d271dade51a3`；tables/indexes: SQL 内置（verifier 增量清单自 v12 起）
- v9 [legacy] `legacy:9` name=`pool_supply_watermark` checksum=`a6b73fca3619b7570fd070ea953ea2320fad89ec196ad741273ac28c900af5d3`；tables/indexes: SQL 内置（verifier 增量清单自 v12 起）
- v10 [legacy] `legacy:10` name=`sched_telemetry_policy` checksum=`cff23479947a714b3a5b372b038fa8063d66d1c68ad54de7e321b8511c1decbd`；tables/indexes: SQL 内置（verifier 增量清单自 v12 起）
- v11 [legacy] `legacy:11` name=`executor_heartbeat_state` checksum=`2aa81c19a518a942bb1aa6e38050ac703a3c2228a0bf0887ff093da3b91ad49a`；tables/indexes: SQL 内置（verifier 增量清单自 v12 起）
- v12 [legacy] `legacy:12` name=`dynconc_shadow_controller` checksum=`f15371f9d87b1ed9c027802256b3466c5899a28d5038f3c34f26b57d82dba314`
  - tables: `dynconc_policy`, `dynconc_state`, `dynconc_ticks`, `dynconc_metrics`
  - indexes: `idx_dynconc_ticks_at`, `idx_dynconc_metrics_group`
- v13 [legacy] `legacy:13` name=`lane_events` checksum=`944b7af5206beec0957fcdb1c0a9536eac2bbddd2ee1cefbe0a1ec9a2abc3814`
  - tables: `lane_events`
  - indexes: `idx_lane_events_lane`, `idx_lane_events_created`, `idx_lane_events_kind`
- v14 [timestamp] `20261221214736_pipeline_tables` name=`pipeline_tables` checksum=`bb5dae68add68520c8661d041431455e023b4aeb91cf2d9a6721f3f85e7bde08`
  - tables: `changes`, `trains`, `pipeline_events`
  - indexes: `idx_changes_lane`, `idx_changes_state_updated`, `idx_changes_repo_branch`, `idx_trains_change`, `idx_trains_state_updated`, `idx_trains_lane`, `idx_pipeline_events_change`, `idx_pipeline_events_train`, `idx_pipeline_events_lane`, `idx_pipeline_events_kind_created`
- v15 [timestamp] `20261222000000_trunk_queue_gate` name=`trunk_queue_gate` checksum=`fbd945e7204ee984d4b464c082285ff4351d85eb3e9582d11a7148b6c1eecb64`
  - tables: `gate_runs`, `branch_refs`
  - indexes: `idx_gate_runs_tree`, `idx_gate_runs_train`, `idx_gate_runs_verdict`, `idx_branch_refs_lock`, `idx_branch_refs_repo_updated`
- v16 [timestamp] `20261222065500_docs_channel` name=`docs_channel` checksum=`ef95a47a249c6a1fbeb9ad57b73c4e6aee5c6629cb69589f0a2edccc8eb42e5f`
  - tables: `docs_numbers`, `docs_index_state`
  - indexes: `idx_docs_numbers_path`, `idx_docs_index_state_generated`
- v17 [timestamp] `20261222071242_branch_events_sla` name=`branch_events_sla` checksum=`dcff7c52071904af3ce3008e81f84b45eb805544ccdba845379c5c42fd3973b3`
  - tables: `branch_events`, `branch_sla_metrics`
  - indexes: `idx_branch_events_repo_branch_at`, `idx_branch_events_kind_at`, `idx_branch_events_at`, `idx_branch_sla_metrics_repo_branch`, `idx_branch_sla_metrics_state`, `idx_branch_sla_metrics_computed`
- v18 [timestamp] `20261222072121_train_changes` name=`train_changes` checksum=`b212aeb7db022315f37c8b836de1c13b434482b23da63ce19e61d5db30918b85`
  - tables: `train_changes`
  - indexes: `idx_train_changes_change`, `idx_train_changes_lane`, `idx_train_changes_updated`

说明：v1-v11 的 manifest `tables/indexes` 为空是因为 verifier 的增量要求清单只登记 v12 起（以及 timestamp layers）；其 SQL 仍由冻结 legacy migration 执行并保留原 checksum。timestamp 兼容版本按 ID 排序派生：pipeline 14 / trunk_queue_gate 15 / docs_channel 16 / branch_events_sla 17 / train_changes 18；历史 beta 账本按 apply-time 分配的不同版本（如 branch=15、train=16、trunk=17、docs=18）由 `TestBetaCompatVersionLedgerAcceptedWithoutRenumber` 验证可读、可写、可补齐且不重排。

## 冲突面核对（merge 批 1648 / 7866）

- 1648 批 `9a20797` 的 trunk-queue-gate 及其手写 `trunkQueueGateSchemaVersion=17`、docs_channel 的 `docsChannelSchemaVersion=18` 已在 beta `d40b9539` 基线中；本 rebase 已按上述语义解决并删除手写常量，新增表/索引以 `MigrationID` 登记到 manifest/verifier。原报告中“留待下一 merge 批删除常量”的欠账在本支完成，不再保留任何 timestamp 手写版本常量。
- 7866：**UNKNOWN，不是 PASS**。当前可访问 repo reports/docs/scripts/remote branch list/commit messages 未找到 7866 到分支的映射；没有可执行 merge-tree 的 7866 目标分支。列入 PLAN 欠账，下一 merge 批必须先映射并重跑 merge-tree。

## 验收与冒烟（确切命令 + rc 原文）

工作目录：`/work/bridge-schemarebase-9d77b9bc-r2`；日志目录：`/tmp/.pi/agent/sessions/tmp/schema-v14-rebase-9d77b9bc`。

### 1) 整树 build / vet

```bash
cd /work/bridge-schemarebase-9d77b9bc-r2
go build ./...; echo "BUILD_RC=$?"
go vet ./...; echo "VET_RC=$?"
```

原文结果：`BUILD_RC=0`、`VET_RC=0`（无错误输出；首次冷编译因 `modernc.org/sqlite` 编译在 300s 超时，缓存热后重跑 49.6s rc=0）。

### 2) 关键测试（受影响包全量 + CLI DB 用例）

```bash
cd /work/bridge-schemarebase-9d77b9bc-r2
go test ./internal/bridgedb -count=1
go test ./cmd/bridge -run 'TestImportDashHonorsKaggleLeasePath|TestSupplyStaleDetail' -count=1
go test ./cmd/bridge-schema -count=1
```

原文结果：

```
ok  	github.com/stickland1101/bridge/internal/bridgedb	22.542s
BRIDGEDB_TEST_RC=0
ok  	github.com/stickland1101/bridge/cmd/bridge	0.910s
CMD_DB_TESTS_RC=0
?   	github.com/stickland1101/bridge/cmd/bridge-schema	[no test files]
CMD_SCHEMA_TESTS_RC=0
```

定向回归（含新增 beta 时代账本夹具）：

```bash
go test ./internal/bridgedb \
  -run 'TestSchemaV13FreshAndV12Upgrade|TestBranchEventsAndSLAMetricsShadowStore|TestPartialTimestampLedgerReadOnlyCollision|TestCurrentSchemaVersionDerivedFromRegistry|TestSchemaVerifyScriptDerivesLayerAssertions|TestTimestampMigrationsParallelMergeAnyOrder|TestLegacyDuplicateIntegerVersionRejected|TestTimestampMigrationChecksumDriftRejected|TestTimestampMigrationIsSchemaNewerForOldRegistry|TestBetaCompatVersionLedgerAcceptedWithoutRenumber' \
  -count=1 -v
```

原文结果：`PASS` / `ok github.com/stickland1101/bridge/internal/bridgedb 10.896s`，`TARGETED_RC=0`；其中 `TestBetaCompatVersionLedgerAcceptedWithoutRenumber` 两个子用例（`full_beta_era_ledger`、`partial_beta_heals_without_collision`）均 PASS。

### 3) 既有 schema rollback/upgrade 全量脚本（真二进制）

```bash
cd /work/bridge-schemarebase-9d77b9bc-r2
SCHEMA_V12_WORK=/tmp/.pi/agent/sessions/tmp/schema-v14-rebase-9d77b9bc/verify-full \
  bash scripts/verify-schema-v12-rollback-20261221.sh
```

原文结果（`SCRIPT_RC=0`）：

```
PASS build_current_binary: built current bridge binary
PASS build_schema_binary: built bridge-schema manifest/verify binary
PASS derive_current_schema: CURRENT_SCHEMA=18 from built binary registry manifest (single source of truth), migrated DB max=18
PASS coldstart_empty_db: bridge db migrate+health rc=0, schema=18, all manifest tables/indexes present
PASS old_v11_upgrade_through_v12: v11 -> v18 applied v12 dynconc + v13 lane_events, old row preserved
PASS v12_upgrade_to_current: v12 -> v18, dynconc rows/policy and old row preserved
PASS snapshot_backup_restore_v12: online snapshot/restore rolled v13 path back to v12 snapshot then reopened cleanly
PASS schema_downgrade_v12_to_v11_reapply: dropped v13/v12 additive tables+rows to v11, reapply rebuilt cleanly preserving older row
PASS old_v10_binary_on_v12: v10 health/migrate exit non-zero degraded=schema_newer, v12 DB logical state unchanged
PASS repeated_start_idempotent: two extra db migrate runs rc=0; migration rows/checksums and v12 rows unchanged
PASS bad_corrupt_file: migrate rc=1, file hash unchanged
PASS bad_half_missing_v12_table: migrate rc=1 health rc=1, migration rows/checksums and data unchanged
PASS bad_half_missing_v12_row: migrate rc=1, no row12 inserted and data/meta unchanged
PASS bad_v12_checksum_drift: migrate rc=1, checksum/data unchanged
PASS real_consumer_smoke: bridge db migrate + bridge dynconc status + bridge dynconc tick rc=0 on restored snapshot
SUMMARY pass=15 fail=0 unknown=0 work=/tmp/.pi/agent/sessions/tmp/schema-v14-rebase-9d77b9bc/verify-full
SCRIPT_RC=0
```

### 4) 模块冒烟：真二进制冷启空库 + 真跑 `schema verify` + 反向检测

```bash
SMOKE=/tmp/.pi/agent/sessions/tmp/schema-v14-rebase-9d77b9bc/smoke-rebase
cd /work/bridge-schemarebase-9d77b9bc-r2
go build -o "$SMOKE/bridge" ./cmd/bridge
go build -o "$SMOKE/bridge-schema" ./cmd/bridge-schema
"$SMOKE/bridge" db migrate -db "$SMOKE/empty.db" -json
"$SMOKE/bridge" db health -db "$SMOKE/empty.db" -json
"$SMOKE/bridge-schema" verify -db "$SMOKE/empty.db" --json
"$SMOKE/bridge-schema" manifest --json
cp "$SMOKE/empty.db" "$SMOKE/negative.db"
python3 -c 'import sqlite3; c=sqlite3.connect("'"$SMOKE"'/negative.db"); c.execute("DROP TABLE docs_numbers"); c.commit(); c.close()'
"$SMOKE/bridge-schema" verify -db "$SMOKE/negative.db" --json
```

关键输出与 rc 原文：

- `BUILD_BRIDGE_RC=0`、`BUILD_SCHEMA_RC=0`
- `db migrate`：`{"health":{"status":"ok","schema_version":18,"binary_schema_version":18,"role":"db-cli","source":"bridge"},"ok":true}`，`MIGRATE_RC=0`
- `db health`：`{"health":{"status":"ok","schema_version":18,"binary_schema_version":18,"role":"db-cli","source":"bridge"},"ok":true,...}`，`HEALTH_RC=0`
- `bridge-schema verify --db ... --json`：`"health":{"status":"ok","schema_version":18,"binary_schema_version":18,"role":"schema-verify"},"manifest_current_version":18,"ok":true,"registry_migrations":18,"up_to_date":true`，`VERIFY_RC=0`
- `manifest --json`：`current_version=18`、`legacy_high_water=13`、`migrations=18`、`timestamp=5`，`MANIFEST_RC=0`
- 反向真检测（从冷启库副本 drop `docs_numbers` 表后重跑 verify）：
  `bridge-schema: verify schema: bridgedb: applied schema is incomplete: version 16 (20261222065500_docs_channel) missing table docs_numbers`
  → `VERIFY_NEGATIVE_RC=1`（证明 verify 真查新 beta layer 表结构，不是恒真）。

## 新问题节

- **无新增 schema/代码阻塞问题。** 过程记录：
  1. 会话迁移导致原工作目录 `/work/bridge-schemarebase-9d77b9bc` 无 `.git`（仅 `.bridge-preserve` 恢复包）；按隔离 clone 重取源分支并重放 patch 恢复，未复用旧日志，未泄露凭据。
  2. 2 CPU 容器冷编译 `modernc.org/sqlite` 时首次 `go build ./...` 超时（进程被 300s timeout 终止）；缓存热后重跑 49.6s、`BUILD_RC=0`，非代码问题。
  3. `lane_notify` 拒绝含 `/` 的 lane_id（正则要求字母数字及 `._-`）；改用任务号 `9d77b9bc` 上报成功（milestone seq=1）。

## 全流程节（资源 + 不存在怎么办 + 欠账入 PLAN）

1. **Gate0 检查**：核 hostname、`/work`、独立 clone、broker remote/insteadOf、`df`、非 shallow；本容器全部满足。
2. **会话迁移恢复**：旧工作目录无 `.git` 时，按恢复包核对后重新隔离 clone（`-r2`）、fetch 源分支、应用保留 patch，再重跑所有门禁；未重做已完成调研/夹具的历史证据，但本轮所有结果均来自当前磁盘/当前 clone。
3. **远端推送**：仅推 `fix/schema-v14-rebase-20261222`；checkpoint `a829d65` 推送成功并以 `git ls-remote --heads origin fix/schema-v14-rebase-20261222` 自核到远端头一致。最终报告提交推送后再一次 `ls-remote` 自核（见交付记录）；未绕 broker、未匿名直连、未推 beta/main、未删分支。
4. **迁移夹具与历史 SQL**：复用 `internal/bridgedb` 既有 migration/ledger/`bridge-schema`；legacy v1..v13 保持冻结未改。

## PLAN / 欠账

- `[PLAN-1]` 7866 数字 lane→branch 映射仍 UNKNOWN；下一 merge 批在映射可用后必须对目标分支重跑 `git merge-tree`，不得按 PASS 处理。
- `[PLAN-2]` 7774 审计报告原文未在可访问 artifact 中定位（UNKNOWN）；若 owner 提供正文，补核对是否还有 F1 以外项。
- `[PLAN-3]` 本支只推 fix 分支，未合 beta/main、未部署；合并/部署由后续 merge/deploy 批完成。
- `[PLAN-4]` 后续任何 timestamp migration 分支禁止再新增手写版本常量；版本只能由 registry 派生，表/索引要求以 `MigrationID` 登记并由 `bridge-schema manifest --json` 导出核对。

## UNKNOWN ≠ PASS

- 7866 冲突面：UNKNOWN（不计 PASS）。
- 7774 审计原文定位：UNKNOWN（不计 PASS）。
- 其余声称 PASS 的项目均有上述确切命令、输出与 rc 原文支撑。

## Marker

`SCHEMA-V14-REBASE-DONE`（7895）
