# NEXT-TRAIN-MERGE-BATCH2 结算（20261222）

- lane: `fix/next-train-merge-batch2-20261222`
- marker: `NEXT-TRAIN-MERGE-BATCH2-DONE`
- repo: bridge，remote 经租约注入 `insteadOf` + `cred-git-helper` 指向 capability broker
- beta 基线: `ea2d3d7a0d556e9bfc79392f667b5f140f3518d0`
- beta 合后头: `462076fd3fa94b035dac883eac5568881a7828cf`
- main: `d45605af8d7523a65038f377a17d707f6e2c3703`（未改、未合 main）
- 本批: 7764 / 7768 / 7769 两支；7766 relay-keepersnap 待审计 7771，不在本批
- 路径范围：只合入 beta；**未部署**。完成度止于“合 beta + 整树门 + 受影响模块冒烟”。

## Gate0

| 检查 | 结果 |
|---|---|
| hostname 非控制面 `hcss-ecs-47d5` | `75c2584fbb1e`（非控制面）PASS |
| `/work/bridge` 是 git 仓 | 是（main `d45605a`）PASS |
| 磁盘 `df` | overlay 108G，可用 106G >= 20G PASS |
| broker rewrite + cred helper | `cred-git-helper` 存在；`insteadOf https://github.com/` → broker 存在 PASS |
| 隔离克隆 | `/tmp/batch2-a7ed2563-40667/repo`（会话专属 `/tmp/batch2-a7ed2563-40667`，唯一后缀）经 broker URL 克隆 PASS |

未缺失 rewrite/helper，未匿名克隆私仓；凭据值未进入日志、报告或提交。

## 逐支远端核验（派前 ls-remote 核头）

| 支 | 派前远端头 | 期望头 | merge-base | 相对新 beta 独有 | 结论 |
|---|---|---|---|---|---|
| 7764 `fix/pipeline-queue-union-20261222` | `954daa106178` | `954daa10` | `176a35c2306f` | 15 commits（13 non-merge） | 头符、非祖先，合入 |
| 7768 `fix/migration-terminal-rebase-beta-20261222` | `67b64391827f` | `67b64391` | `176a35c2306f` | 13 commits（12 non-merge） | 头符、非祖先，合入 |
| 7769 `fix/unicom-canary-rebase-20261222` | `cc4599c81488` | `cc4599c8` | `ea2d3d7a0d55` | 2 commits（1 功能提交 + beta 合并） | 头符、非祖先，合入 |
| 7769 `fix/canary-acceptance-rebase-20261222` | `b8b971ba930c` | `b8b971ba` | `ea2d3d7a0d55` | 4 commits（3 功能/报告 + beta 合并） | 头符、非祖先，合入 |

四支均不存在“已是 beta 祖先”的 no-op；清理清单为空。无头部不符或不存在而跳过的支。

## 合并（逐支 --no-ff）

```
ff1fc5cf merge(beta): fix/pipeline-queue-union-20261222 (7764)          rc=0
0ae36220 merge(beta): fix/migration-terminal-rebase-beta-20261222 (7768) rc=0（docs 冲突语义解）
069d1de2 merge(beta): fix/unicom-canary-rebase-20261222 (7769)          rc=0
89bd22c2 merge(beta): fix/canary-acceptance-rebase-20261222 (7769)      rc=0
462076fd fix(canary): adapt acceptance self-test to merged pipeline schema  rc=0（合后语义解）
```

冲突与语义处理：

1. **7768 文本冲突** `docs/lifecycle-registry.md`：双方都在 kill-switch 表尾新增行。语义解为两边全保留（beta 现有 `owner-materialize-queue-bindings-off` / `owner-pipeline-off` / `deploy-pipeline-enabled-off` / `cred-delete-merged-off` + 7768 的 `migration-alert-off`），未删任何登记。
2. **7768 语义核对**：`cmd/acp-remote/migrate.go` 合后仍保留 beta 的默认 2h 挂起 TTL/短 TTL 追加窗口（`suspendCap = total + suspendCap`）与 7746 的终止分类/告警/checkpoint；未带回 `suspendCap <= total` 的恒假 clamp。定向测试 `TestNoAltSuspendEnvMappingAndCapRegistry` / `TestMigrationConfigEnv` rc=0。
3. **7764 × 7769 合后语义冲突**：`acceptance-next-train-20261222.py --self-test` 的 shape B 仍在旧基线上裸建最小 `changes/trains/pipeline_events`，遇到 7764 真实迁移表后报 `sqlite3.OperationalError: table changes already exists`。在合后提交 `462076fd` 修复 `_seed_pipeline_rows`：按真实 schema 列插入，保留旧 schema 回退；复测 selftest rc=0（见冒烟节）。已即时 `lane_notify` milestone 记录。

未跳过任何支；未硬解不可解冲突。

## 整树门与受影响包 test

```
$ go build ./...
FINAL_BUILD_RC=0  (ELAPSED=25s，合后最终树)
$ go vet ./...
FINAL_VET_RC=0    (ELAPSED=2s，合后最终树)
$ git diff --check origin/beta..HEAD   # 推送前检查
rc=0
```

受影响 Go 包：

```
$ go test ./internal/bridgedb ./internal/lanelledger ./cmd/bridge ./cmd/acp-remote
ok   github.com/stickland1101/bridge/internal/bridgedb    13.324s   rc=0
ok   github.com/stickland1101/bridge/internal/lanelledger  4.265s   rc=0
ok   github.com/stickland1101/bridge/cmd/bridge           76.975s   rc=0
cmd/acp-remote 首次失败仅因本会话环境注入 BRIDGE_SESSION_TMP：
  FAIL TestEnvPairsForSessionTmpFallback：回退环境多出 TMPDIR/BRIDGE_SESSION_TMP
$ env -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote
ok   github.com/stickland1101/bridge/cmd/acp-remote       96.114s   rc=0
```

其它受影响检查：

```
$ python3 -m py_compile scripts/acceptance-next-train-20261222.py   rc=0
$ bash test/codeg_ui_nginx_patch_test.sh                           rc=0
  ===== codeg nginx patch cold-start: 通过 47 / 失败 0 =====
$ python3 scripts/validate-lifecycle-registry.py                    rc=0
  GREEN registry=docs/lifecycle-registry.md rows=99 cap=42 dead-code=7 dual-write=10 kill-switch=18 shadow=14 workaround=8
```

## 修改模块冒烟（命令 + rc + 关键输出原文）

### 1. owner 冷启真实进程（空目录无库 + 表创建 + 逃生开关零写）

```
$ bash scripts/pipeline-tables-realrows-coldstart-smoke.sh
OWNER_PIPELINE_SMOKE_RC=0
fixture_work=/tmp/.pi/agent/sessions/tmp/pipeline-tables-realrows.mVc8Yr
db_before=ABSENT
owner_round1_rc=0
round1_count_lanes=1
round1_count_lane_events=1
round1_count_dynconc_ticks=1
round1_count_dynconc_state=1
round1_count_dynconc_metrics=4
round1_count_lane_queue=1
round1_count_lane_bindings=1
round1_count_changes=1
round1_count_trains=1
round1_count_pipeline_events=2
round2_count_pipeline_events=4
round4_count_pipeline_events=4
read_status_counts={'changes': 1, 'dynconc_metrics': 16, 'dynconc_state': 1, 'dynconc_ticks': 4, 'lane_bindings': 1, 'lane_events': 1, 'lane_queue': 1, 'lanes': 1, 'pipeline_events': 4, 'trains': 1}
healthcheck_rc=0
escape_command=deploy/docker/entrypoint-reconciler-owner.sh with BRIDGE_OWNER_PIPELINE=0
escape_rc=0
escape_count_lanes=1
escape_count_lane_queue=1
escape_count_lane_bindings=1
escape_count_changes=0
escape_count_trains=0
escape_count_pipeline_events=0
escape_switch=PASS
escape_healthcheck_rc=0
RESULT=PASS pipeline_tables_realrows_coldstart
```

同时跑了默认 resident 模式冷启 `bash scripts/reconciler-owner-coldstart-smoke.sh` rc=0：`db_before=ABSENT`、`resident_alive_after_tick=YES`、`healthcheck_rc=0`、`entrypoint_terminated_rc=0`，10 张验收表全部 >=1 行（lanes/lane_events/lane_queue/lane_bindings/dynconc_ticks/state/metrics/changes/trains/pipeline_events）。

### 2. acp-remote 真二进制/冷启与逃生开关

```
$ go build -o /tmp/batch2-a7ed2563-40667/acp-remote-smoke ./cmd/acp-remote
ACP_BUILD_RC=0
$ /tmp/batch2-a7ed2563-40667/acp-remote-smoke --help
ACP_HELP_RC=0
$ SMOKE_ACP_BIN=/tmp/batch2-a7ed2563-40667/acp-remote-smoke env -u BRIDGE_SESSION_TMP \
  go test ./cmd/acp-remote -run '^(TestSmokeRealBinarySpawnBudgetF1|TestSmokeRealBinarySpawnBudgetF3|TestSmokeSessionGitSnapshotAndRestore)$' -count=1 -v
ACP_BINARY_SMOKE_RC=0
--- PASS: TestSmokeSessionGitSnapshotAndRestore (0.23s)
--- PASS: TestSmokeRealBinarySpawnBudgetF1 (0.43s)
  SMOKE-BINARY-F1-OK backend=lease-a->lease-b sid=sid-smoke-f1 exit=0
--- PASS: TestSmokeRealBinarySpawnBudgetF3 (0.16s)
  SMOKE-BINARY-F3-OK exit_nonzero=1
ok   github.com/stickland1101/bridge/cmd/acp-remote  0.830s
$ BRIDGE_SESSION_NOALT_SUSPEND=off env -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote \
  -run '^(TestMigrationNoAltBudgetExhaustedWritesStructuredBlocked|TestNoAltSuspendEnvMappingAndCapRegistry|TestMigrationConfigEnv|TestCheckpointRestoreRejectsTrueDirtyTargetExit12)$' -count=1 -v
ACP_ESCAPE_TESTS_RC=0
--- PASS: TestMigrationNoAltBudgetExhaustedWritesStructuredBlocked (0.19s)
--- PASS: TestNoAltSuspendEnvMappingAndCapRegistry (0.00s)
--- PASS: TestCheckpointRestoreRejectsTrueDirtyTargetExit12 (0.38s)
--- PASS: TestMigrationConfigEnv (0.00s)
ok   github.com/stickland1101/bridge/cmd/acp-remote  0.585s
```

### 3. canary acceptance 脚本（修复后验收先行自测）

```
$ python3 scripts/acceptance-next-train-20261222.py --self-test
ACCEPTANCE_SELFTEST_RC=0
SHAPE_A_CURRENT_PRODUCTION_RC=1   # 预期失败：pipeline/queue/bindings/owner 等未达标
...
PASS    pipeline.changes             rows=1 real=1
PASS    pipeline.trains              rows=1 real=1
PASS    pipeline.pipeline_events     rows=1 real=1
PASS    bridge.lane_queue            rows=1 real=1
PASS    bridge.lane_bindings         rows=1 real=1
PASS    owner.healthy                healthcheck rc=0
PASS    spawn.external_growth        external spawn exit=0; transcripts=1 grew_bytes=57 real=1
PASS    owner.pipeline_escape        BRIDGE_OWNER_PIPELINE=0
PASS    zero_writes                  4 data-write signatures unchanged (counts+walsize+main stat)
SUMMARY pass=17 fail=0 unknown=0 overall=PASS rc=0
SHAPE_B_REAL_ROWS_RC=0
SELFTEST=PASS acceptance_first_rc=1 real_rows_rc=0
```

### 4. unicom nginx patch 测试

```
$ bash test/codeg_ui_nginx_patch_test.sh
NGINX_PATCH_TEST_RC=0
===== codeg nginx patch cold-start: 通过 47 / 失败 0 =====
```

## 单真相源 / schema / shadow 登记核对

- 新表 DDL 只在 `internal/bridgedb`（`bridge.db` 单一真相源）：
  - `lane_queue` 在 `internal/bridgedb/schema.go`；
  - `lane_bindings` 在 `internal/bridgedb/schema.go`；
  - `changes` / `trains` / `pipeline_events` 只在 `internal/bridgedb/migration_20261221214736_pipeline_tables.go`。
- 禁 `lane-queue.db`：新增迁移/表无 `lane-queue.db` 写入；grep 仅见 `cmd/bridge/reconciler_owner.go` 的只读兼容 legacy 参数与 `internal/lanelledger/reconcile.go` 只读注释/测试 fixture。
- schema 版本不撞号：timestamp migration id `20261221214736_pipeline_tables` 唯一，兼容高水位 `pipelineTablesSchemaVersion=14` 排在既有 legacy/schema v13 之后；`internal/bridgedb` 全包测试（含 `schema_v9_test.go` / `schema_v13_test.go` / `schema_reform_test.go`）rc=0。
- shadow / 双写出口：`docs/lifecycle-registry.md` 已有 `reconciler-owner-shadow-tick`（shadow，注明 lane_queue/lane_bindings/changes/trains/pipeline_events 真写与退出路径），以及 kill-switch `owner-materialize-queue-bindings-off`、`owner-pipeline-off`、`migration-alert-off`、`acp-checkpoint-autopush-shadow`；registry lint rc=0。

## beta 推送（只推一次）

```
TARGET=462076fd3fa94b035dac883eac5568881a7828cf
pre_attempt_1_remote_beta=ea2d3d7a0d556e9bfc79392f667b5f140f3518d0
$ git push origin HEAD:refs/heads/beta
   ea2d3d7a..462076fd  HEAD -> beta
PUSH_ATTEMPT_1_RC=0
FINAL_PUSH_RC=0
REMOTE_BETA_FINAL=462076fd3fa94b035dac883eac5568881a7828cf
REMOTE_BETA_MATCHES_TARGET=YES
```

首次即成功，未触发 502/重试，未双推。`main` 仍为 `d45605af8d7523a65038f377a17d707f6e2c3703`；未部署。

## 源支删除（尝试 + 结果）

| 源支 | 结果 |
|---|---|
| `fix/pipeline-queue-union-20261222` | `DELETE_RC=0`，`- [deleted]` |
| `fix/migration-terminal-rebase-beta-20261222` | `DELETE_RC=0`，`- [deleted]` |
| `fix/unicom-canary-rebase-20261222` | `DELETE_RC=0`，`- [deleted]` |
| `fix/canary-acceptance-rebase-20261222` | `DELETE_RC=0`，`- [deleted]` |

无 403；四支远端均已删除。

## 全流程（资源逐项覆盖）

| 资源 | 覆盖 / 不适用理由 |
|---|---|
| 远端 `refs/heads/beta` | 已覆盖：仅 push 一次 `ea2d3d7a..462076fd`，重核远端头一致 |
| 远端四个源支 | 已覆盖：逐支尝试删除，四支 rc=0 成功 |
| 远端任务支 `fix/next-train-merge-batch2-20261222` | 已覆盖：本结算报告提交并推送此支 |
| `bridge.db` 表 `lane_queue` / `lane_bindings` | 已覆盖：owner 冷启真跑，空目录建库后两表均 >=1 真行；`BRIDGE_OWNER_MATERIALIZE` 默认开启，`BRIDGE_OWNER_PIPELINE=0` 时两表仍写 |
| `bridge.db` 表 `changes` / `trains` / `pipeline_events` | 已覆盖：同上冷启建表并写真行；`BRIDGE_OWNER_PIPELINE=0` 时三者均 0 行 |
| 逃生开关 `BRIDGE_OWNER_PIPELINE=0` | 已覆盖：独立空库冷启 rc=0，escape 计数 `changes=0 trains=0 pipeline_events=0`，基线 lanes/queue/bindings 保留，escape healthcheck rc=0 |
| 逃生开关 `BRIDGE_OWNER_MATERIALIZE=0` | 不在本批新增代码冒烟范围（7764 载荷为 union 语义保留既有开关；本轮已跑 pipeline 逃生零写与 owner 基线写入；未改该开关语义） |
| 逃生开关 `BRIDGE_SESSION_NOALT_SUSPEND=off` | 已覆盖：定向测试 rc=0，结构化 blocked + 无 suspend |
| `docs/lifecycle-registry.md` | 已覆盖：冲突保留双方向内容，registry lint rc=0 |
| 隔离 worktree / 临时目录 | `/tmp/batch2-a7ed2563-40667`（repo、acp 二进制、日志）；冒烟临时目录在 `$TMPDIR` 下，可丢弃；未污染 `/work/bridge` |
| main / 部署 | 不适用：任务只许合 beta，未合 main、未部署 |

## 新问题

1. **合后语义冲突（已修）**：7769 acceptance 自测在合入 7764 后 `_seed_pipeline_rows` 撞真实 `changes` 表（`sqlite3.OperationalError: table changes already exists`）。影响仅 acceptance shape B fixture；已在 `462076fd` 兼容真实 schema 并保留旧 schema 回退，selftest 复测 rc=0。已即时发 lane_notify milestone。
2. **测试环境隔离噪音（非产品回归）**：本会话环境注入 `BRIDGE_SESSION_TMP`，导致 `TestEnvPairsForSessionTmpFallback` 在 `cmd/acp-remote` 全包测试中失败；`env -u BRIDGE_SESSION_TMP` 后全包 rc=0。建议后续测试用 `t.Setenv("BRIDGE_SESSION_TMP","")` 显式隔离，但本批未扩改。
3. **未部署欠账**：7764/7768/7769 仅合入 beta；真行生产接线、canary/rollout 与生产 `bridge.db` 验证需后续部署 train 处理，不能以本报告冒充已部署。
