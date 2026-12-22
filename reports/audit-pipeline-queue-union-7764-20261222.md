# Independent audit 7764 — pipeline/queue semantic union

Marker: `AUDIT-PIPELINE-QUEUE-UNION-7764-DONE`

- Audit target: `fix/pipeline-queue-union-20261222` @ `954daa10` (`954daa1061788c6957a5fd2263d7890508284a75`)
- Diff base: `febb697f` (7727 head / branch base)
- Audit branch: `fix/audit-pipeline-queue-union-7764-20261222` (isolated worktree `/work/bridge-wt-audit-7764`)
- Auditor: independent audit session; not the union author. Read-only audit; no deployment, no merge to beta/main.

## 结论

**B-（通过，带非阻断欠账；不是退回，不建议剔出本班）。**

- 7764 的语义并集（7727 queue/bindings 真行 + 7741 pipeline 三表 owner + 7761 registry 并集）在最终树上成立；owner 部署形态真接线、两个物化开关默认开启且可逃生；changes/trains/pipeline_events 与 lane_queue/lane_bindings 都由同一 owner tick 写真实行并可对账；registry 三表与两个 env 开关登记齐全；整树 build/vet 与相关测试全绿。
- 未发现 P0、数据丢失、新数据库、schema 版本撞号、凭据泄漏或未对账的双写。
- 非阻断欠账见「新问题」与「已知欠账」；均不改变本班的生产路径结论。

## Gate0（正面核查）

```sh
hostname                                        # caa2e4a24fb3 (≠ control-plane hcss-ecs-47d5)
test -d /work && echo ok                         # ok
git -C /work/bridge rev-parse --show-toplevel    # /work/bridge
git -C /work/bridge remote -v                    # origin code.stickland.top broker URL
git config --get-regexp 'url\..*\.insteadof'     # GitHub/CNB -> broker rewrites present
df -h /work                                     # 107G available
```

Verdict: PASS. No anonymous direct github.com access; no credential value recorded in this report or the logs it cites.

## 引用与合并核对

- `git fetch origin fix/pipeline-queue-union-20261222` → rc=0; head = `954daa10…`; `git cat-file -t 954daa10` = commit.
- 12 个独有提交 vs `febb697f`.
- 贡献支 refs: `fix/queue-bindings-prod-rows-20261222`=`febb697f`, `fix/pipeline-tables-owner-b-20261222`=`1db40fb3`, `fix/lifecycle-registry-audit-fix-20261222`=`782416fe`.
- 合并提交父关系：`fad11c98` = `febb697f` + `1db40fb3`；`66d9d5e6` = `fad11c98` + `782416fe`。即最终头确实是三支的并集，不是重放或伪造。
- 目标头已是 `beta`(`462076fd`) 的祖先（`git merge-base --is-ancestor 954daa10 462076fd` rc=0；beta 领先 48 个提交）。本次审计仍只针对 `954daa10`，未把 beta 的后续语义解析算进本班结论。
- 并集超集启发式（对每个父支新增行检查是否仍出现在合并树）：60 条字面缺失逐条判定，全部是注释/文档/被合并改写的打印行或等价重构；无代码语义丢失。

## 部署形态（entrypoint / compose / systemd / healthcheck）

- `cmd/bridge/reconciler_owner.go:100` `-materialize-queue-bindings`（默认 `envBool("BRIDGE_OWNER_MATERIALIZE", true)`）；`:103` `-materialize-pipeline`（默认 `envBool("BRIDGE_OWNER_PIPELINE", true)`）；`:263-264` 传入 `MaterializeQueueBindings`/`MaterializePipeline`。
- `deploy/docker/entrypoint-reconciler-owner.sh:43-61`：两个开关默认 true，非法值 `die`（fail-closed），显式映射为 CLI flag；`:97-98` 传 `-materialize-queue-bindings=` / `-materialize-pipeline=`；`:104` 日志带 `materialize=%s pipeline=%s`；`:105` `exec` 真启动。
- `deploy/docker/compose.control.yml:545-546`：`BRIDGE_OWNER_MATERIALIZE: "${…:-1}"`、`BRIDGE_OWNER_PIPELINE: "${…:-1}"`（默认 1）。
- `deploy/systemd/bridge-reconciler-owner.service:12-13`：`Environment=…=1`。
- `deploy/docker/healthcheck-reconciler-owner.sh:50-95`：按两个开关独立要求对应表组非空；`dynconc_metrics` 直接只读查询；缺表/缺行 fail-closed。
- 物化不受 shadow-only 门控：`internal/lanelledger/reconcile.go:286-290` 在开关开时直接调用 `materializeQueueBindings` 与 `materializePipeline`。reconciler-owner 本身按设计只有 `mode=shadow`（observation-only），entrypoint 对其它 mode 直接拒绝；这不是“物化被 shadow 挡住”。

## 三表 + queue/bindings：writer / reader / 对账

- `internal/bridgedb/pipeline.go`（新增）：`PipelineChange/Train/Event/Observation`、normalize、事务性 `RecordPipelineObservation`（change+train+events 同一事务，幂等，旧观测不回退）、`ReconcilePipeline`、List/Get；`limit<=0` 为不限。
- `internal/lanelledger/pipeline.go`（新增）：`materializePipeline` 把 lane 真值投影为 `changes(change_id=lane_id)`、`trains(train_id="train:"+lane_id)`，并追加不可变 `pipeline_events`（source/phase 显式 `reconciler-owner`/`observed`）。
- 单写者：全树只有 reconciler-owner 调这两个 materializer；`changes/trains/pipeline_events` 无第二个 writer。
- queue/bindings：`internal/lanelledger/materialize.go` 在同一 `ReconcileLanes` pass 内 upsert `lane_queue` 并写 lease `lane_bindings`；`internal/lanequeue`/mailbox 为 reader。
- 不可变历史：`pipeline_events` 同 event_key 同内容幂等、不同内容 `ErrConflict`（`internal/bridgedb/pipeline_test.go:22` 起覆盖 state transition、旧观测不回退、历史行不被改写）。
- 对账：`TestPipelineReconcileDetectsMissingAndStateMismatch` 覆盖缺 change 与 state mismatch；owner tick 内 `ReconcilePipeline` 结果非 OK 会作为 tick error 上报。

## 逃生开关（实测）

- pipeline 逃生：`BRIDGE_OWNER_PIPELINE=0` 的全新库上，changes/trains/pipeline_events = 0，而 lanes/lane_queue/lane_bindings 仍 = 1；脚本输出 `escape_switch=PASS`。
- queue/bindings 逃生：`queue-bindings-prod-rows-deploy-smoke.sh` 中 `BRIDGE_OWNER_MATERIALIZE=0` 时 lane_queue/lane_bindings = 0，其余表继续写；queue 为空时 healthcheck 返回 rc=1（fail-closed）。
- 非法值：entrypoint 与 healthcheck 都 fail-closed（deploy Python 契约测试覆盖）。

## 冷启空库真行复现（命令 + rc）

在 `/work/bridge-wt-audit-7764`、go1.27.5 下：

```sh
scripts/pipeline-tables-realrows-coldstart-smoke.sh        # RC=0  RESULT=PASS pipeline_tables_realrows_coldstart
scripts/reconciler-owner-coldstart-smoke.sh                # RC=0  all tables >=1, healthcheck_rc=0
scripts/queue-bindings-realrows-coldstart-smoke.sh         # RC=0  RESULT=PASS queue_bindings_realrows_coldstart
scripts/queue-bindings-prod-rows-deploy-smoke.sh           # RC=0  compose/systemd/spec/docs wired
```

pipeline smoke 的真实 owner 轮次（同一库，非 mock）：

```text
round1: changes=1 trains=1 pipeline_events=2
round2: changes=1 trains=1 pipeline_events=4
round3: changes=1 trains=1 pipeline_events=4
round4: changes=1 trains=1 pipeline_events=4
```

DB 实检（冒烟产物，只读）：

- `journal_mode=wal`。
- `schema_migrations` 尾部：`(13,'lane_events',…,'bridge')`、`(14,'20261221214736_pipeline_tables','bb5dae68add6','reconciler-owner')`。
- `changes`/`trains`/`pipeline_events` 行数 1/1/4；索引 `idx_changes_lane`、`idx_changes_repo_branch`、`idx_changes_state_updated`、`idx_trains_change`、`idx_trains_lane`、`idx_trains_state_updated`、`idx_pipeline_events_change`、`idx_pipeline_events_kind_created`、`idx_pipeline_events_lane`、`idx_pipeline_events_train` 齐全。
- 事件种类：`change_observed`、`train_observed`、`change_updated`、`train_updated`。

## Registry / 单真相源 / 无新 DB / 无撞号

- `python3 scripts/validate-lifecycle-registry.py` → `GREEN registry=docs/lifecycle-registry.md rows=96 …` REG_RC=0。
- `docs/lifecycle-registry.md:33` 登记 owner 行含 queue/bindings + pipeline 三表 + 两个逃生开关；`:149` 登记 `owner-pipeline-off`。
- `python3 deploy/generate_container_spec.py --check` → `container spec up to date: 13 services` SPEC_CHECK_RC=0。
- 没有新建数据库：三表落在既有统一 DB；`lane_queue/lane_bindings` 也在同一 DB。
- 无版本撞号：legacy 版本 1..13 保持冻结；时间戳迁移 `20261221214736_pipeline_tables` 以完整 ID 为身份，兼容版本由 `max(已应用)+1` 分配（`migration_ledger.go` 的 `legacyMax`），不再用 `CurrentSchemaVersion` 当前值作 floor。`applyMigrations` 拒绝未知身份、重复身份、共享 version。
- shadow 出口：owner 行注明 `BRIDGE_RECONCILER_ENABLED=0` 停循环、停/删 compose service + systemd unit 的退路。

## 整树门

```text
go build ./...   BUILD_RC=0
go vet ./...     VET_RC=0
go test ./cmd/bridge ./internal/bridgedb ./internal/lanelledger   TEST_RC=0
                 (56.984s / 3.641s / 0.932s)
python3 deploy/test_reconciler_owner_deploy.py   # 17 tests OK rc=0
python3 deploy/test_deploy_agent.py              # 19 tests OK rc=0
python3 deploy/test_owner_entrypoint_race_a.py   # 8 tests OK rc=0
```

## 新问题（本审计发现）

### F1（minor，非阻断）旧 schema 回滚验证脚本未随 v14 更新，现已变红

- 文件：`scripts/verify-schema-v12-rollback-20261221.sh`
- 陈旧断言：`:190` `m["max"] == 13 and [… range(1,14)]`；`:219` `m["max"] == 13`；`:253` `v["max"] == 12 and m["max"] == 13`；`:328` `u["max"] == 13`；`:490` `schema_version == 13`。
- 夹具缺口：`:48-58` 的 `strip(target)` 只处理 `target<13` 和 `<12`，不删除 v14 的 `schema_migrations` 行，也不 drop `changes/trains/pipeline_events`。因此 “old v10 binary on v12 DB” 场景实际把 v14 库喂给旧二进制。
- 实跑：`SCHEMA_V12_WORK=/tmp/audit7764-schema-verify bash scripts/verify-schema-v12-rollback-20261221.sh` → `RC=1`，`SUMMARY pass=7 fail=6 unknown=0`。
- 失败项：`coldstart_empty_db`、`old_v11_upgrade_through_v12`、`v12_upgrade_to_current`、`schema_downgrade_v12_to_v11_reapply`、`old_v10_binary_on_v12`、`real_consumer_smoke`。
- 判定：这是脚本的陈旧期望/夹具，不是产品回归。旧 v10 二进制对 v14 库的行为本身正确：`hrc=1 mrc=1`，`degraded_reason=schema_newer`，`schema_version=14`，`binary_schema_version=10`，DB 逻辑状态未变。`real_consumer_smoke` 仅因 `:490` 硬编码 13 而失败。
- 影响：该脚本不在 Makefile/CI/merge gate 中，不影响 7764 的生产路径或本班验收；但它是仓库内仍可运行的验收脚本，变红会误导后来者。
- 建议：另开小提交把脚本断言改为“当前兼容高水位”并让 `strip` 能降级 v14；或明确把脚本 pin 到它验证的提交。**不需要从本班剔出**（它不是本班产物，也不阻断本班）。

## 已知欠账（非本审计新发现）

- 首次 queue→lane 元数据回流会各追加一条 `change_updated`/`train_updated`，其 `from_state == to_state`（本审计实见 event_id 3/4，created_at_ms 相同，reason “observed material change”）。第 3/4 轮起稳定，不重复，不丢历史。目标报告 `reports/pipeline-queue-union-20261222.md` 已把它记为 contract debt；不是新问题，也不影响幂等结论。
- 同一处 registry 证据行号有 1–3 行漂移：`docs/lifecycle-registry.md:33/149` 引用 `compose.control.yml:544`（实际 545-546）、`entrypoint-reconciler-owner.sh:43`（实际 45 起）、`healthcheck-reconciler-owner.sh:22`（实际 25）。仅文档句柄精度问题，建议随 F1 一起修。

## 重跑命令 / 证据句柄

```sh
cd /work/bridge-wt-audit-7764
go build ./... && go vet ./...
go test ./cmd/bridge ./internal/bridgedb ./internal/lanelledger
python3 deploy/test_reconciler_owner_deploy.py
python3 deploy/test_deploy_agent.py
python3 deploy/test_owner_entrypoint_race_a.py
python3 deploy/generate_container_spec.py --check
python3 scripts/validate-lifecycle-registry.py
scripts/pipeline-tables-realrows-coldstart-smoke.sh
scripts/reconciler-owner-coldstart-smoke.sh
scripts/queue-bindings-realrows-coldstart-smoke.sh
scripts/queue-bindings-prod-rows-deploy-smoke.sh
# F1 复现（预期当前为红）：
SCHEMA_V12_WORK=/tmp/audit7764-schema-verify bash scripts/verify-schema-v12-rollback-20261221.sh
```

关键代码句柄：`cmd/bridge/reconciler_owner.go:100,103,263-264`；`deploy/docker/entrypoint-reconciler-owner.sh:43-61,97-105`；`deploy/docker/healthcheck-reconciler-owner.sh:50-95`；`deploy/docker/compose.control.yml:545-546`；`deploy/systemd/bridge-reconciler-owner.service:12-13`；`internal/lanelledger/reconcile.go:286-290`；`internal/lanelledger/pipeline.go`；`internal/bridgedb/pipeline.go`；`internal/bridgedb/migration_20261221214736_pipeline_tables.go`；`internal/bridgedb/migration_ledger.go`；`internal/bridgedb/schema_verify.go`；`docs/lifecycle-registry.md:33,149`。

AUDIT-PIPELINE-QUEUE-UNION-7764-DONE
