# Schema v14 撞号统一 + schema-verify 派生断言 F1

- Lane: `fix/schema-v14-unify-20261222`
- Marker: `SCHEMA-V14-UNIFY-DONE`
- Repo: `bridge`
- Base: `9e89ae6a` (`merge(beta): fix/branch-naming-sla-r2-20261222 (7871)`, 1648 批本地基线)
- Checkpoints: `ade065e4`（失败夹具）、`34e61ef5`（实现）；最终报告提交为分支 HEAD（推后以 ls-remote 自核）
- 范围：只推本支；不合 beta/main；不部署；复用既有 `internal/bridgedb` 迁移账本/执行器、`cmd/bridge db`、`cmd/bridge-schema`，未引入第二套 ledger/executor。
- Shadow：无新增 shadow 表/开关/旁路出口；既有 shadow store 未改动。

## Gate0（会话迁移后重新正面核验）

- `hostname` = `c86c260e6661`，不等于控制面 `hcss-ecs-47d5`；按任务书不单凭 12 位 hex 主机名下结论，同时核了落点/远端/磁盘。
- `/work` 存在且充足：`df -h /work /tmp` → `108G` 总容量、`103G` 可用（`6%` used）。
- `/work` 下目标仓为 git 仓；新建独立 worktree `/work/schema-v14-unify-3b93` 指向本任务分支。
- remote 经 `insteadOf` 指向 broker：`https://code.stickland.top/v1/cred/v1/git/git/github/`（GitHub rewrite 存在）；`origin` 为 broker 仓库 URL。凭据由 capability broker 提供，未写入日志/报告/提交。
- 未使用匿名直连 github.com 私仓；未使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对；大文件未整读。

## 失败夹具（先红后绿）

夹具文件：`internal/bridgedb/schema_unify_failfirst_test.go`（commit `ade065e4`，实现前实测）。

测试命令：

```bash
go test ./internal/bridgedb \
  -run 'TestPartialTimestampLedgerReadOnlyCollision|TestCurrentSchemaVersionDerivedFromRegistry|TestSchemaVerifyScriptDerivesLayerAssertions' \
  -count=1 -v
```

实现前结果：`RED_RC=1`（真实失败输出摘要）：

- `TestPartialTimestampLedgerReadOnlyCollision/20261221214736_pipeline_tables`
  → `bridgedb: applied schema is incomplete: missing schema_migrations row 20261222071242_branch_events_sla`
- 同测试 `branch_events_sla` / `train_changes` 部分账本分支
  → `bridgedb: applied schema is incomplete: version 14 missing table changes`
- 该夹具复现的撞号面：并行分支各自把不同 timestamp migration 落到兼容版本 14（pipeline_tables / branch_events_sla / train_changes），旧 verifier 按数字层要求整套表，读旧分支库直接失败。
- `TestCurrentSchemaVersionDerivedFromRegistry`
  → `CurrentSchemaVersion=16, want derived registry high-water 17`（复现手写高水位 16 不随登记表派生）。
- `TestSchemaVerifyScriptDerivesLayerAssertions`
  → 命中脚本硬编码 `target < 14`、`target < 13`、`target < 12`、`if cur >= 14`、`("changes","trains","pipeline_events")`，确认 v14 派生断言 F1 未统一。

实现后同一夹具全部 PASS（见下方整树/脚本记录）。

## 单真相源与派生断言实现

1. 新增 `internal/bridgedb/schema_registry.go`：
   - `schemaCompatVersions(list)`：legacy 冻结整数身份保留；timestamp migrations 按工具生成 ID（`YYYYMMDDHHMMSS_slug`）排序后从 legacy 高水位顺序派生兼容版本。
   - `schemaHighWater(list)` / `SchemaVersionForMigration(identity)` / `SchemaManifestSnapshot()`。
   - `refreshCurrentSchemaVersion()`：timestamp migration `init()` 注册后重算 `CurrentSchemaVersion`。
2. `store.go`：`CurrentSchemaVersion` 从常量改为由 `schemaHighWater(migrations)` 派生的变量；不再手写 14/15/16。
3. `schema.go`：删除 `pipelineTablesSchemaVersion=14`、`trainChangesSchemaVersion=15`、`branchEventsSchemaVersion=16` 三个分支持有数字常量；legacy v1..v13 SQL/checksum 完全未改。
4. `schema_verify.go`：
   - 表/索引要求改为按迁移身份（legacy Version 或 timestamp MigrationID）登记，不再与 timestamp 数字常量绑定。
   - `verifySchema(ctx,q)` 读取 `schema_migrations` 应用集合：只对“已应用且本二进制已知”的迁移验证对应表/列/索引；校验每个已知已应用行的 checksum；校验重复身份/重复兼容版本与 legacy 连续高水位。
   - 旧分支部分账本读开时按 applied identity 验证，不再因未应用层缺表误报；写开时缺失 timestamp identity 由既有 `applyMigrations` 就地补齐，不复用版本号。
5. `cmd/bridge-schema`：新增 `manifest --json`（输出版本/身份/表/索引/checksum 投影）与 `verify --db <file> [--json]`（经 `bridgedb.Open` 只读、真跑 `verifySchema`，校验 applied identity/checksum/当前版本）。
6. `scripts/verify-schema-v12-rollback-20261221.sh`：
   - 构建真 `bridge` 与 `bridge-schema`，`CURRENT_SCHEMA` 从 `bridge-schema manifest --json` 派生并与迁移后 DB `MAX(version)` 交叉核对。
   - `strip()` 按 manifest 中 `version > target` 的 layer 通用删除索引/表与账本行，删除硬编码 `target < 14/13/12` 与表名列表；冷启断言遍历 manifest 所有 layer 的 tables/indexes（覆盖 v14 pipeline/v15 branch/v16 train_changes，F1 派生化）。
7. 测试去硬编码：`schema_v13_test.go` 改为验证 registry/manifest/派生版本唯一性与 legacy 冻结边界，不再断言字面 13/14/15/16；`branch_events_test.go` 从 `SchemaVersionForMigration` 派生；`schema_reform_test.go` 测试替换 registry 时同步刷新派生 `CurrentSchemaVersion`。

对应冲突面状态：旧常量链中 `branchEventsSchemaVersion`/`trainChangesSchemaVersion` 与并行分支 `trunkQueueGateSchemaVersion=17` 均由分支各自手写，统一后都不再是真相源。

## Schema / 表登记面清单（由 `bridge-schema manifest --json` 导出）

`current_version=16 legacy_high_water=13 migrations=16`（legacy 13 + timestamp 3）。

- v1 [legacy] `legacy:1` name=`initial_unified_schema` checksum=`bc68f4796e230c5b88b655c4ffcb7729f5c2a9e92a09a094911ca71c5fb17eda`；tables: 内置全量 v1；indexes: v1 内联
- v2 [legacy] `legacy:2` name=`cross_executor_mailbox_v1` checksum=`0051da94efe963be5a74a6df7e572be5248a22a11f282b878a5ad64003e1224a`
- v3 [legacy] `legacy:3` name=`lane_queue_attempt_epoch` checksum=`1a9a9a72e5c7d8e26feecde6391435c09b12476339d77602e1be248368ae2b66`
- v4 [legacy] `legacy:4` name=`source_observations` checksum=`eaa3cfcb5bbc965f25904b4a40ce8683b61ccb4c04e637a91abc5ede185c38f3`
- v5 [legacy] `legacy:5` name=`deploy_canary_results` checksum=`18557cfb3000c62c2502d41811aa868e136b6579ea2283485e07c21d2413f2a6`
- v6 [legacy] `legacy:6` name=`executor_memory_telemetry` checksum=`b931c9685447f9e849e33c4cd6bd241cf35b61bfb55859f9a2e701ba65d5f40b`
- v7 [legacy] `legacy:7` name=`lane_ledger_evaluations` checksum=`7b32e4c3224022fab106991d5035a9154090bb3605f9826f23d1fd52de91007e`
- v8 [legacy] `legacy:8` name=`lane_queue_authority` checksum=`6917277f7fbe427a3be61a0b3ff1969e655c1cc8615abb402b21d271dade51a3`
- v9 [legacy] `legacy:9` name=`pool_supply_watermark` checksum=`a6b73fca3619b7570fd070ea953ea2320fad89ec196ad741273ac28c900af5d3`
- v10 [legacy] `legacy:10` name=`sched_telemetry_policy` checksum=`cff23479947a714b3a5b372b038fa8063d66d1c68ad54de7e321b8511c1decbd`
- v11 [legacy] `legacy:11` name=`executor_heartbeat_state` checksum=`2aa81c19a518a942bb1aa6e38050ac703a3c2228a0bf0887ff093da3b91ad49a`
- v12 [legacy] `legacy:12` name=`dynconc_shadow_controller` checksum=`f15371f9d87b1ed9c027802256b3466c5899a28d5038f3c34f26b57d82dba314`
  - tables: `dynconc_policy`, `dynconc_state`, `dynconc_ticks`, `dynconc_metrics`
  - indexes: `idx_dynconc_ticks_at`, `idx_dynconc_metrics_group`
- v13 [legacy] `legacy:13` name=`lane_events` checksum=`944b7af5206beec0957fcdb1c0a9536eac2bbddd2ee1cefbe0a1ec9a2abc3814`
  - tables: `lane_events`
  - indexes: `idx_lane_events_lane`, `idx_lane_events_created`, `idx_lane_events_kind`
- v14 [timestamp] `20261221214736_pipeline_tables` name=`pipeline_tables` checksum=`bb5dae68add68520c8661d041431455e023b4aeb91cf2d9a6721f3f85e7bde08`
  - tables: `changes`, `trains`, `pipeline_events`
  - indexes: `idx_changes_lane`, `idx_changes_state_updated`, `idx_changes_repo_branch`, `idx_trains_change`, `idx_trains_state_updated`, `idx_trains_lane`, `idx_pipeline_events_change`, `idx_pipeline_events_train`, `idx_pipeline_events_lane`, `idx_pipeline_events_kind_created`
- v15 [timestamp] `20261222071242_branch_events_sla` name=`branch_events_sla` checksum=`dcff7c52071904af3ce3008e81f84b45eb805544ccdba845379c5c42fd3973b3`
  - tables: `branch_events`, `branch_sla_metrics`
  - indexes: `idx_branch_events_repo_branch_at`, `idx_branch_events_kind_at`, `idx_branch_events_at`, `idx_branch_sla_metrics_repo_branch`, `idx_branch_sla_metrics_state`, `idx_branch_sla_metrics_computed`
- v16 [timestamp] `20261222072121_train_changes` name=`train_changes` checksum=`b212aeb7db022315f37c8b836de1c13b434482b23da63ce19e61d5db30918b85`
  - tables: `train_changes`
  - indexes: `idx_train_changes_change`, `idx_train_changes_lane`, `idx_train_changes_updated`

说明：v1-v11 的 manifest `tables/indexes` 为 `-` 是因为 verifier 的增量要求清单只登记 v12 起（以及 timestamp layers）；其 SQL 仍由冻结 legacy migration 执行并保留原 checksum。v14/v15/v16 的派生版本按 timestamp ID 排序得到；不再依赖分支手写数字。

## 冲突面核对（merge 批 1648 / 7866）

命令与结果：

- `git merge-base HEAD origin/fix/merge-bridge-batch-20261222-1648` → `9e89ae6a90a57dd856e8e2aea9c5cd54bfe43e34`（rc=0）
- `git merge-tree --write-tree --name-only HEAD origin/fix/merge-bridge-batch-20261222-1648` → `MERGE_TREE_1648_RC=1`
  - 1648 远端头：`9a207973` (`merge(beta): fix/trunk-queue-gate2-20261222 (7878)`)
  - 内容冲突文件（4 个）：
    1. `internal/bridgedb/branch_events_test.go`
    2. `internal/bridgedb/schema_v13_test.go`
    3. `internal/bridgedb/schema_verify.go`
    4. `internal/bridgedb/store.go`
  - 文本可自动合并但存在语义冲突：`internal/bridgedb/schema.go`、`internal/bridgedb/migration_20261222000000_trunk_queue_gate.go`（7878 新增 `trunkQueueGateSchemaVersion=17` 并把 `Version` 字段塞进 `schema_verify` 要求项）。
  - 下次 merge 批处理动作：保留本支唯一 registry/派生方案；删除 `trunkQueueGateSchemaVersion` 常量与新增 requirement 的 timestamp `Version` 字段（保留 `MigrationID: "20261222000000_trunk_queue_gate"`）；把 `gate_runs`/`branch_refs` 及 5 个索引作为 `20261222000000_trunk_queue_gate` 的 manifest requirement；按 timestamp ID 派生顺序为 pipeline 14 / trunk_queue_gate 15 / branch_events_sla 16 / train_changes 17（fresh high-water=17），测试全部用派生断言。不得直接合并本支与 1648 而不做该收敛。
- `git merge-tree --write-tree HEAD origin/beta` → `MERGE_TREE_BETA_RC=0`（beta `d025e693` 已是本支祖先；本支未合 beta/main）。
- 7866：**UNKNOWN，不是 PASS**。当前可访问 repo reports/docs/scripts/remote branch list/commit messages 未找到 7866 到分支的映射（命中仅为既有报告 `reports/train-changes-rootfix-20261222.md`、`reports/disk-retention-rebase-20261222.md` 记录的 UNKNOWN 本身）；没有可执行 merge-tree 的 7866 目标分支。已列入 PLAN 欠账，下一 merge 批必须先映射并重跑 merge-tree。

## 验收与冒烟（确切命令 + rc 原文）

### 1) 整树 build / vet

```bash
cd /work/schema-v14-unify-3b93
go build ./...; echo "BUILD_RC=$?"
go vet ./...; echo "VET_RC=$?"
```

原文结果：`BUILD_RC=0`、`VET_RC=0`（无错误输出）。

### 2) 相关包测试（整树门加测受影响包）

```bash
cd /work/schema-v14-unify-3b93
go test ./internal/bridgedb ./internal/dashcollect ./cmd/bridge ./cmd/bridge-schema -count=1
```

原文结果：

```
ok  	github.com/stickland1101/bridge/internal/bridgedb	57.892s
ok  	github.com/stickland1101/bridge/internal/dashcollect	21.284s
ok  	github.com/stickland1101/bridge/cmd/bridge	250.609s
?   	github.com/stickland1101/bridge/cmd/bridge-schema	[no test files]
TEST_RC=0
```

### 3) 既有 schema rollback/upgrade 全量脚本（真二进制）

```bash
cd /work/schema-v14-unify-3b93
SCHEMA_V12_WORK=/tmp/lane-schema-v14-3b93/verify-full \
  bash scripts/verify-schema-v12-rollback-20261221.sh
```

原文结果（rc 原文：`SCRIPT_RC=0`）：

```
PASS build_current_binary: built current bridge binary
PASS build_schema_binary: built bridge-schema manifest/verify binary
PASS derive_current_schema: CURRENT_SCHEMA=16 from built binary registry manifest (single source of truth), migrated DB max=16
PASS coldstart_empty_db: bridge db migrate+health rc=0, schema=16, all manifest tables/indexes present
PASS old_v11_upgrade_through_v12: v11 -> v16 applied v12 dynconc + v13 lane_events, old row preserved
PASS v12_upgrade_to_current: v12 -> v16, dynconc rows/policy and old row preserved
PASS snapshot_backup_restore_v12: online snapshot/restore rolled v13 path back to v12 snapshot then reopened cleanly
PASS schema_downgrade_v12_to_v11_reapply: dropped v13/v12 additive tables+rows to v11, reapply rebuilt cleanly preserving older row
PASS old_v10_binary_on_v12: v10 health/migrate exit non-zero degraded=schema_newer, v12 DB logical state unchanged
PASS repeated_start_idempotent: two extra db migrate runs rc=0; migration rows/checksums and v12 rows unchanged
PASS bad_corrupt_file: migrate rc=1, file hash unchanged
PASS bad_half_missing_v12_table: migrate rc=1 health rc=1, migration rows/checksums and data unchanged
PASS bad_half_missing_v12_row: migrate rc=1, no row12 inserted and data/meta unchanged
PASS bad_v12_checksum_drift: migrate rc=1, checksum/data unchanged
PASS real_consumer_smoke: bridge db migrate + bridge dynconc status + bridge dynconc tick rc=0 on restored snapshot
SUMMARY pass=15 fail=0 unknown=0 work=/tmp/lane-schema-v14-3b93/verify-full
SCRIPT_RC=0
```

### 4) 模块冒烟：真二进制冷启空库 + 真跑 `schema verify`

```bash
go build -o /tmp/lane-schema-v14-3b93/smoke/bridge ./cmd/bridge
go build -o /tmp/lane-schema-v14-3b93/smoke/bridge-schema ./cmd/bridge-schema
/tmp/lane-schema-v14-3b93/smoke/bridge db migrate \
  -db /tmp/lane-schema-v14-3b93/smoke/empty.db -json
/tmp/lane-schema-v14-3b93/smoke/bridge db health \
  -db /tmp/lane-schema-v14-3b93/smoke/empty.db -json
/tmp/lane-schema-v14-3b93/smoke/bridge-schema verify \
  -db /tmp/lane-schema-v14-3b93/smoke/empty.db --json
/tmp/lane-schema-v14-3b93/smoke/bridge-schema manifest --json
```

关键输出与 rc 原文：

- `BUILD_BRIDGE_RC=0`、`BUILD_SCHEMA_RC=0`
- `db migrate`：`{"health":{"status":"ok","schema_version":16,"binary_schema_version":16,...},"ok":true}`，`MIGRATE_RC=0`
- `db health`：`{"health":{"status":"ok","schema_version":16,"binary_schema_version":16,...},"ok":true,...}`，`HEALTH_RC=0`
- `bridge-schema verify --db ... --json`：输出含 `"health":{"status":"ok","schema_version":16,"binary_schema_version":16,"role":"schema-verify",...},"manifest_current_version":16,"ok":true,"registry_migrations":16,"up_to_date":true`，`VERIFY_RC=0`
- `manifest --json`：`current=16 legacy_high=13 migrations=16 timestamp=3`，`MANIFEST_RC=0`
- 反向真检测（从冷启库副本 drop `changes` 表后重跑 verify）：
  `bridge-schema: verify schema: bridgedb: applied schema is incomplete: version 14 (20261221214736_pipeline_tables) missing table changes`
  → `VERIFY_NEGATIVE_RC=1`（证明 verify 真查表结构，不是恒真）。

## 全流程节（资源 + 不存在怎么办 + 欠账入 PLAN）

1. **Gate0 检查**：核 `hostname`、`/work`、git 仓、broker remote、`df`。若 `/work`/git 仓缺失则按任务书 BLOCKED+零写停；本容器全部满足。
2. **工作目录/分支**：因会话迁移（旧租约传输中断）原 worktree `/work/schema-v14-unify-3b93` 消失；已从 remote checkpoint `ade065e4` 重新 fetch 建独立 worktree，并按此前实现重放改动后重新跑完所有门。未从零重做已完成调研/夹具；磁盘现状已重新验证。
3. **迁移夹具与历史 SQL**：复用 `internal/bridgedb` 既有 migration/ledger/`bridge-schema`；legacy v1..v13 保持冻结未改。若历史文件不可读则用 `git show <base>:path` 小段恢复（本次恢复 `schema.go` 的 v8..v11 冻结块即用此方式）。
4. **7774 审计原文**：在 repo reports/docs/scripts/remote refs 中未定位到可引用审计正文（检索仅命中无关 F1 / 撞号行）→ 标记 **UNKNOWN**，不当作已读 PASS；F1 行为通过脚本契约夹具与 manifest 派生落实。
5. **7866 映射**：accessible artifacts 无 7866→branch 映射 → 冲突核对标记 **UNKNOWN**，已入 PLAN 欠账。
6. **报告 PLAN**：repo 中不存在顶层 `PLAN.md`（本次 find 仅见实现计划文档），故将欠账集中登记在本节 `PLAN / 欠账`。
7. **远端推送**：broker push 首次两次返回 `HTTP 502`/sideband disconnect，重试后成功；未绕过 broker、未匿名直连。每次自核使用 `git ls-remote origin fix/schema-v14-unify-20261222`。

## 新问题节

1. **会话租约迁移导致工作树丢失（已恢复）**：`ade065e4` 之后未提交实现原先只在旧容器 worktree，迁移后 `/work/schema-v14-unify-3b93` 与 `/tmp` 日志暂失；从 broker fetch 分支 checkpoint、重建 worktree、重放实现并重跑 build/vet/tests/脚本/冒烟全部通过。无凭据写入或泄露。
2. **broker push 瞬时 502（已恢复）**：两次 `git push` 报 `HTTP 502` / `send-pack: unexpected disconnect`，第三次成功，`git ls-remote` 已确认远端更新；非凭据/网络策略绕过。
3. **1648 新头 9a207973 仍手写 `trunkQueueGateSchemaVersion=17`**：与本支唯一 registry 方案产生 4 文件文本冲突 + 语义收口项（见冲突面节），未在本支擅自合入，留给下一 merge 批处理。

## PLAN / 欠账

- `[PLAN-1]` 7866 数字 lane→branch 映射仍 UNKNOWN；下一 merge 批在映射可用后必须对目标分支重跑 `git merge-tree`，不得按 PASS 处理。
- `[PLAN-2]` 7774 审计报告原文未在可访问 artifact 中定位（UNKNOWN）；若 owner 提供正文，补核对是否还有 F1 以外项。
- `[PLAN-3]` 与 1648 批 `9a207973` 的合并：按上方“冲突面”动作删除 `trunkQueueGateSchemaVersion` 及 timestamp requirement 的 `Version` 字段，统一派生版本后重跑整树门/rollback 脚本/冒烟。
- `[PLAN-4]` 本次按任务书只推本支、未合 beta/main、未部署；合并/部署由后续 merge/deploy 批完成。

## UNKNOWN ≠ PASS

- 7866 冲突面：UNKNOWN（不计 PASS）。
- 7774 审计原文定位：UNKNOWN（不计 PASS）。
- 其余声称 PASS 的项目均有上述确切命令、输出与 rc 原文支撑。
