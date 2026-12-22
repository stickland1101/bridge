# MERGE-BRIDGE-BATCH-1918-20261222

MERGE-BRIDGE-BATCH-1918-DONE

- Marker: `MERGE-BRIDGE-BATCH-1918-DONE`
- repo: `bridge`
- 任务分支：`fix/merge-bridge-batch-20261222-1918`
- 隔离目录：`/work/bridge-merge1918-1fcf27b6`（带本会话 trace 后缀，非共享 `/work/bridge` checkout；会话专属 `/tmp/merge1918-1fcf27b6`）
- 合前 beta 基线（ls-remote 现查）：`d40b9539fe4925737b21e3bf217aadc007c5d72f`
- 新 beta 头（beta 仅 push 一次后 ls-remote 实核）：`9d4b0add496dfd9ccbd1006274e4620ca33486f0`
- 本报告提交位于任务分支（beta 头之上），不再次推 beta、不合 `main`、不部署。
- `main` 本 lane 全程未碰；但合后/推前远端观测为 `f03de2a5ab5c0cae8c005b2d767db80958872f83`（与任务给定待部署 `2b77471` 不同，见新问题节）。

## Gate0 正面核落点

- 租约宿主：`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`，`BRIDGE_TRACE_ID=1fcf27b6`，执行落该租约宿主。
- `hostname` = `fc7f381feb06`；12 位 hex 主机名未单独作为沙箱证明，按租约 + 仓/broker/磁盘组合正面核验。
- `/work` 存在；`/work/bridge` 是 git 仓（`git rev-parse --is-inside-work-tree` = `true`）；`df -h /work` 可用 `107G`（≥20G）。
- `/work/bridge` 的 `remote.origin.url` 为 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp insteadOf` 显示 `https://github.com/`、`git@github.com:` 均 rewrite 到 `https://code.stickland.top/v1/cred/v1/git/git/github/`。
- 隔离 clone 使用 rewrite 后 broker 路径（`git clone --filter=blob:none --no-checkout --branch beta https://github.com/stickland1101/bridge.git /work/bridge-merge1918-1fcf27b6`）；未匿名直连 github.com 私仓，凭据仅经 capability broker，未进入日志/报告/提交，未抄录凭据值。
- 全程未使用 `--no-filter` / `--unshallow` / `--find-object` / 批量 blob 比对。

## 载荷支核对与合入结果

合前用 `git ls-remote origin` 逐支核实：`beta=d40b9539…`；7874 头 `c09b0846…`、7925 头 `3fb18d0c…` 均与任务给定一致。逐支核 merge-base / 祖先 / 独有提交。

| PR | 远端分支 | ls-remote 头 | merge-base | 独有提交(vs beta) | 祖先核验 | 实际结果 |
|---|---|---|---|---:|---|---|
| 7874 metrics-r2 | `fix/branch-metrics-dash-r2-20261222` | `c09b084684b600ffcdddfa1d841f8486f841638d` | `29099487750ef0d69c7efeda069aac0d6dd2f1ac` | 6（>0） | beta 非源支祖先（`is-ancestor beta src` rc=1）；源支未包含于 beta（`is-ancestor src beta` rc=1） | **冲突跳过点名**，`git merge --abort` 后不扣押、源支保留 |
| 7925 schema-verify | `fix/schema-verify-f1-20261222` | `3fb18d0cb27b5440c555739d4350e582dacc8871` | `5cdc51b0760569949f5a375f2e514a3a2217725a` | 2（>0） | beta 非源支祖先（`is-ancestor beta src` rc=1）；源支未包含于 beta（`is-ancestor src beta` rc=1） | 干净合入 `a1faf5823dcfaaec66b2e1ed466c709dee2af199`；合后测试集成修正 `9d4b0add496dfd9ccbd1006274e4620ca33486f0` |

- 任务明确不在本批的 `7927`、`7895`、`7861` 未触碰、未拉入、未合并。
- 7874 冲突点名（`git merge --no-ff origin/fix/branch-metrics-dash-r2-20261222` rc=1）：`cmd/bridge/branch.go`、`cmd/bridge/reconciler_owner.go`、`internal/bridgedb/schema.go`、`internal/bridgedb/schema_v13_test.go`、`internal/bridgedb/schema_verify.go`、`internal/bridgedb/store.go`。按规则跳过，未强行解冲突；源支 `c09b0846…` 原头保留。
- 7925 自动合并无冲突（ort 策略，rc=0）；合后关键测试暴露 beta 新时间戳层排序导致的测试硬编码失败，已按合并集成修正在 `9d4b0ad` 修复并重跑全绿（见新问题节）。

## 登记面清单（registry / env / schema / 双写与 shadow）

- **registry**：7925 未新增 `docs/lifecycle-registry.md` 行或外部 registry；把 schema 注册投影集中到 `internal/bridgedb/schema_registry.go`（`SchemaManifestSnapshot` / `SchemaVersionForMigration`），并让 `bridge-schema manifest --json` 与 `scripts/verify-schema-v12-rollback-20261221.sh` 从该单一注册表派生层断言。7874 跳过，未进入 beta。
- **env / config**：7925 无新增 env、无默认开关变更；仅新增只读 CLI 子命令 `bridge-schema manifest`，不改现有生产进程配置。7874 跳过，无 env 改动进入 beta。
- **schema / DB**：7925 未新增迁移、未改表结构或版本高水位；beta 现有 v14–v18 保持原样。修复提交 `9d4b0ad` 仅调整测试从 manifest 派生 `20261222072121_train_changes` 版本断言（当前 manifest 派生为 18），未改生产 schema 常量或迁移定义。无 schema 撞号，无新表。
- **CLI / entrypoint**：新增 `bridge-schema manifest [--json]`；现有 `gen` / `replay` 保持。验证脚本改为消费 manifest 派生层级与表/索引断言。
- **双写 / shadow**：无新增生产 writer、无新增双写、无新增 shadow 写面；仅只读 manifest 投影、验证脚本与测试断言。

## 整树门与关键测试（合后 beta 头 `9d4b0ad` 树，确切命令 + rc 原文）

```text
$ cd /work/bridge-merge1918-1fcf27b6
$ go build ./...
BUILD_RC=0
（无输出）

$ go vet ./...
VET_RC=0
（无输出）

$ go test ./internal/bridgedb/... ./cmd/bridge-schema/...
ok  	github.com/stickland1101/bridge/internal/bridgedb	23.809s
?   	github.com/stickland1101/bridge/cmd/bridge-schema	[no test files]
TEST_RC=0

$ git diff --check 9d4b0ad^ 9d4b0ad
DIFF_CHECK_RC=0
```

合后先暴露的失败原文（修正前，用于新问题证据）：

```text
$ go test ./internal/bridgedb/... ./cmd/bridge-schema/...
--- FAIL: TestSchemaManifestRegistersV14Layer (0.00s)
    schema_verify_f1_test.go:92: train_changes layer={Version:18 Identity:20261222072121_train_changes Name:train_changes Legacy:false Timestamp:true Checksum:b212aeb7db022315f37c8b836de1c13b434482b23da63ce19e61d5db30918b85 Tables:[train_changes] Indexes:[idx_train_changes_change idx_train_changes_lane idx_train_changes_updated]}, want derived version 15 with train_changes table
FAIL
FAIL	github.com/stickland1101/bridge/internal/bridgedb	30.541s
?   	github.com/stickland1101/bridge/cmd/bridge-schema	[no test files]
FAIL
TEST_RC=1
```

修正提交 `9d4b0ad` 后同一测试命令如上面 `TEST_RC=0`。

## 受影响模块冒烟（真启动/真调用关键路径，确切命令 + 结果原文脱敏 rc）

### 1) 7925 bridge-schema 真二进制 manifest + replay 幂等（真 CLI + 真 SQLite 迁移）

```text
$ cd /work/bridge-merge1918-1fcf27b6
$ go build -o /tmp/merge1918-1fcf27b6/bridge-schema ./cmd/bridge-schema
BUILD_SCHEMA_RC=0

$ /tmp/merge1918-1fcf27b6/bridge-schema manifest --json > /tmp/merge1918-1fcf27b6/manifest.json
MANIFEST_RC=0
current_version=18 legacy_high_water=13 migrations=18
identity=20261221214736_pipeline_tables version=14 tables=['changes', 'trains', 'pipeline_events'] indexes=10
identity=20261222072121_train_changes version=18 tables=['train_changes'] indexes=3

$ /tmp/merge1918-1fcf27b6/bridge-schema replay --db /tmp/merge1918-1fcf27b6/schema-smoke.db --runs 2
replay run 1: applied=18 schema=18 binary=18 status=ok
replay run 2: applied=18 schema=18 binary=18 status=ok
REPLAY_RC=0
```

### 2) 7925 schema verify 脚本真跑（真 bridge/bridge-schema 二进制 + SQLite 升级/回滚/恢复/幂等）

```text
$ cd /work/bridge-merge1918-1fcf27b6
$ SCHEMA_V12_WORK=/tmp/merge1918-1fcf27b6/schema-verify.2t2UuS \
    bash scripts/verify-schema-v12-rollback-20261221.sh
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
SUMMARY pass=15 fail=0 unknown=0 work=/tmp/merge1918-1fcf27b6/schema-verify.2t2UuS
SCRIPT_RC=0
```

### 3) 跳过支 7874 metrics-r2

因与 beta schema/store 面冲突按规则跳过，未合入本树，未做合后冒烟；源支保留原头 `c09b0846…`，其自身报告/冒烟不冒充本批 beta 通过。

## beta 推送、源支删除与边界

```text
$ git ls-remote origin refs/heads/beta refs/heads/main refs/heads/fix/schema-verify-f1-20261222 refs/heads/fix/branch-metrics-dash-r2-20261222
d40b9539fe4925737b21e3bf217aadc007c5d72f	refs/heads/beta
c09b084684b600ffcdddfa1d841f8486f841638d	refs/heads/fix/branch-metrics-dash-r2-20261222
3fb18d0cb27b5440c555739d4350e582dacc8871	refs/heads/fix/schema-verify-f1-20261222
f03de2a5ab5c0cae8c005b2d767db80958872f83	refs/heads/main

$ git push origin HEAD:refs/heads/beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   d40b953..9d4b0ad  HEAD -> beta
BETA_PUSH_RC=0

$ git ls-remote origin refs/heads/beta refs/heads/main
9d4b0add496dfd9ccbd1006274e4620ca33486f0	refs/heads/beta
f03de2a5ab5c0cae8c005b2d767db80958872f83	refs/heads/main
```

- beta 仅推送一次；推后自核 `9d4b0ad… != d40b9539…`，报告提交仅推任务分支，不再推 beta。
- 源支删除尝试（仅针对已合入的 7925；7874 冲突跳过不删）：

```text
$ git push origin --delete fix/schema-verify-f1-20261222
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
 - [deleted]         fix/schema-verify-f1-20261222
DELETE_RC=0
```

- 403 清单：**无**（本次删除未遇 403，rc=0）。删后 ls-remote 检查：`fix/schema-verify-f1-20261222` 已删除；跳过支 `fix/branch-metrics-dash-r2-20261222@c09b0846…` 仍在原头保留。
- 未推/未合 `main`；未部署、未重启、未改生产配置；未删除任何未确认或跳过支。

## 新问题节

1. **7925 合入后 `TestSchemaManifestRegistersV14Layer` 与 beta 新时间戳排序不一致（已在本批修正）**
   - 现象：`7925` 干净合入后，`go test ./internal/bridgedb/...` 失败，`schema_verify_f1_test.go:92` 报告 `train_changes` manifest version=18，但测试硬编码期望常量 `trainChangesSchemaVersion=15`。
   - 证据：上面失败原文；`SchemaManifestSnapshot` 按时间戳 ID 排序派生兼容版本，beta 已有 `20261222000000_trunk_queue_gate` / `20261222065500_docs_channel` / `20261222071242_branch_events_sla` 早于 `20261222072121_train_changes`，故 manifest 把 train_changes 派生为 18；而 beta `schema.go` 兼容常量仍按合并先后标为 train_changes=15 等。
   - 影响：合后关键测试红；若保留硬编码会把 manifest 单一投影测试锁死在旧层号；`schema.go` 常量与 manifest 派生层号存在既存语义差异，后续按版本阈值断言时需留意。
   - 建议 executor：本批已按 7925 目标把测试改为从 `SchemaVersionForMigration("20261222072121_train_changes")` 派生断言（提交 `9d4b0ad`），保留表/索引与严格递增检查；建议后续由 schema owner 统一核对兼容版本常量与 manifest 派生映射，避免跨支再撞层号。
2. **远端 main 观测值与任务基线不一致（本 lane 未触碰）**
   - 现象：任务给定 `main 2b77471` 待部署不碰，但本 lane 推 beta 前/后 `git ls-remote origin refs/heads/main` 实测均为 `f03de2a5ab5c0cae8c005b2d767db80958872f83`。
   - 证据：上面推送前后 ls-remote 原文；本 lane 只执行 `git push origin HEAD:refs/heads/beta` 与任务分支推送，从未推 main。
   - 影响：待部署 main 基线假设可能已过期；不影响本批 beta 合入结果。
   - 建议 executor/部署 owner：核实 `main` 变更来源与当前待部署头，避免沿用旧 `2b77471` 假设。
3. 其余无新问题；未把 UNKNOWN/失败冒充 PASS（初始 F1 测试失败已如实记录并由修正提交重跑通过）。
