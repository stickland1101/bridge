# 任务跟踪状态机（DB-backed `tasks` / `task_events`）— 2026-12-23

- Branch: `feat/task-tracking-state-machine-20261223`
- Base: `main` frozen at `3bd590391c915aeb1c5c6e8e619f94ed0a4bae83`（Merge PR #66 from beta；未合 main/beta、未推送 main/beta、未删分支）
- Code commits: `f2bfb82d8dccc1cea2609e70493f83df0f277a41`（`feat(tasks): add DB task state machine with claim fencing and owner projection`）
- Report commit: 本文件提交；报告无法自包含自身提交后的 SHA，最终分支头以 `git ls-remote origin refs/heads/feat/task-tracking-state-machine-20261223` 自核、marker 与 `lane_notify(kind=done)` 为准
- Marker: `TASK-TRACKING-STATE-MACHINE-DONE`
- Settlement: settled pending merge（只推自己的 feat 分支）
- Source lineage: 从 broker 重克隆 `main@3bd5903`（原基线 `fd61be5`；保留的工作区 patch 校验 `PATCH_OK` 后重放）；实现、夹具与文档均在 `f2bfb82` 内；未复用 /work/bridge 共享 checkout

## 0. Gate0 正面落点

核验时间：`2026-12-22T18:00Z–18:42Z`（UTC）。全程只经 capability broker；凭据不落日志/报告/提交；未使用 `--no-filter` / `--no-unshallow` / `--find-object`。

| 检查 | 证据 | 结论 |
| --- | --- | --- |
| 执行端主机 | `hostname=7dece4dca8f9`（执行容器，非控制面；不以 hostname 单独证明沙箱） | PASS |
| `/work` 与目标仓 | `test -d /work`；`git -C /work/bridge rev-parse --show-toplevel` = `/work/bridge`；`/work/bridge/.git` 存在 | PASS |
| 远端 broker 改写 | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp '^url\..*\.insteadof$'` 含 github.com / git@github.com / cnb.cool / git@cnb.cool 改写 | PASS |
| 磁盘可用 | `df -h /work` → `overlay 108G 4.1G 104G 4% /`（≥20G） | PASS |
| 隔离目录 | 独立 clone `/work/bridge-tasktrack-360fe97c`；会话私有临时目录 `/tmp/bridge-tasktrack-360fe97c`；未共用共享 checkout | PASS |
| 任务环境 | `BRIDGE_TRACE_ID=360fe97c`、`BRIDGE_TASK_ID=360fe97c`、`BRIDGE_SESSION_TMP=/tmp/.pi/agent/sessions/tmp` | PASS |
| 设计文档 / PLAN | `hidden_files/task-tracking-design-20261222.md` 与 PLAN:72 缺失；已 `lane_notify` milestone seq 1 上报，改用冻结 S0 契约（`docs/investigations/20261222/task-tracking-s0.md` + `scripts/acceptance/task-tracking-s0-20261222/`） | UNKNOWN / 新问题 1 |

## 1. 契约与失败夹具

设计文档缺失，按 S0 冻结契约实现：8 状态 `queued → claimed → running → settled → merged → deployed → canary → done`、append-only `task_events`、claim 四元组（token/owner/expiry/epoch）与唯一 active claim / running-requires-claim 约束、SLA deadline 索引、独立时间戳迁移身份；同时覆盖 S0 登记为 OPEN 的两项：executor 降格（`background`/`attachment`）与 PLAN 导出视图。

先写失败测试（未实现时构建报错，随后实现）：

```text
$ go test ./internal/bridgedb -run TestTask -count=1   # 实现前
# internal/bridgedb/task_tracking_test.go:...
undefined: TaskCreate
st.CreateTask undefined
undefined: TaskStateQueued
st.ClaimTask undefined
st.StartTask undefined
st.TransitionTask undefined
undefined: TaskStateRunning
```

失败夹具保留在：

- `internal/bridgedb/task_tracking_test.go`：状态机/claim fencing/事件 8 条、append-only 触发器、唯一 active claim、running-requires-claim、claim 过期回收与 epoch 递增、降格、PLAN 导出、观察幂等/单调/不一致检测/reconcile。
- `cmd/bridge/reconciler_owner_tasks_test.go`：`reconciler-owner serve -once` 两轮真实 fixture，默认物化 `tasks=1 task_events>=1`、reconcile OK、第二轮不重复事件；`BRIDGE_OWNER_TASKS=0` 后 `tasks=0 task_events=0`。

## 2. 最小实现

### 2.1 Schema / migration / 兼容版本

- 新迁移：`internal/bridgedb/migration_20261222180129_task_tracking_state_machine.go`（version 19，schema migration identity 高于旧高水位 13；`schema_migrations` 实际登记 `(19, '20261222180129_task_tracking_state_machine')`）。
- `tasks`：重命名旧表为 `tasks_v13_legacy` 作为回滚备份（不删除），新建 `tasks`（PK `task_id`；`trace_id/source/lane_id/session_id/instance_id/state/claim_token_hash/claim_owner/claim_expires_at/epoch/sla_deadline_at/executor_role/executor_demoted_to/title/repo/branch/marker/head_sha/started_at/ended_at/updated_at/created_at/exit_code/error/prompt_ref/prompt_sha256/metadata_json`）；复制旧行并保留 `legacy-task-<rowid>` fallback。`state` CHECK 覆盖 8 个机器状态，并保留旧兼容状态 `starting/active/completed/failed/cancelled/unknown` 以无损复制旧行。
- `task_events`：append-only 历史（`event_id/task_id/kind/from_state/to_state/source/reason/payload_json/created_at`）；触发器 `task_events_no_update` / `task_events_no_delete` 阻断 UPDATE/DELETE。
- 索引：`idx_tasks_active_claim`（UNIQUE partial，仅 `claimed/running` 且 token 非空）、`idx_tasks_sla_deadline`（未 `done`）、`idx_tasks_state_updated`、`idx_tasks_instance`、`idx_tasks_lane`、`idx_tasks_claim_expires`、`idx_tasks_trace_id`（UNIQUE partial，非空 trace）、`idx_task_events_task/kind/created`。
- 防护触发器：`tasks_running_requires_claim_ins/upd`、`tasks_claimed_requires_claim_ins/upd`；`running` 与 `claimed` 行必须有 claim token。
- 迁移账本修复：`internal/bridgedb/migration_ledger.go` 时间戳迁移按 `schemaCompatVersions(list)` 的规范时间槽分配，修复缺失中间时间迁移修复时不会把 version 推到 `CurrentSchemaVersion` 之上（修复测试/回滚测试版本 8 语义保持）。`internal/bridgedb/schema_v9_test.go` 回滚夹具同步 drop 新表、恢复 `tasks_v13_legacy` 与旧索引。
- `internal/bridgedb/schema_verify.go` 登记 `tasks`/`task_events` 与关键索引。

### 2.2 Writer / reader / reconciliation / PLAN

`internal/bridgedb/task_tracking.go`（`Store` 方法）：`CreateTask`、`GetTask`、`ListTasks`、`ClaimTask`、`StartTask`、`TransitionTask`、`RenewTaskClaim`、`ReapExpiredTaskClaims`、`DemoteExecutorTask`、`ListTaskEvents`、`TaskSnapshot`；claim 使用随机 token 的 SHA-256 入库（明文 token 不落库），epoch 单调递增；错误语义 `ErrStaleEpoch` / `ErrConflict` / `ErrInvalidTransition` / `ErrInvalid` / `ErrNotFound`；非法跳转拒绝；引用 `TaskStates`/`CanTransitionTask`/`TaskStateFromLane`。

`internal/bridgedb/task_tracking_reconcile.go`：`RecordTaskObservation` 幂等（同观测无新事件）、单调（旧观测不回退状态/时间）、按状态路径补齐中间状态观察事件；`ReconcileTasks` 检查过期 claim、SLA 超期、running 无 claim、事件缺失/孤立、lane 与 task 状态/缺失不一致、非法状态；`TaskPlanItems`/`ExportTaskPlan` 输出 markdown checklist（未完成 `- [ ]`、done `- [x]`，不输出 token/claim hash）。executor 降格字段在观察合并中采纳合法 `background`/`attachment` 并同步 `executor_demoted_to` 与事件。

### 2.3 Owner shadow 真行模式

- `internal/lanelledger/tasks.go`：`materializeTasks` 对每个 lane 调 `RecordTaskObservation`（TaskID/LaneID=lane，source=reconciler-owner，state 由 `TaskStateFromLane(CanonicalState(lane.State))` 映射；metadata 存 dispatch/ticket/session/model/task_class/failure_class），随后 `ReconcileTasks`，失败追加 error。
- `internal/lanelledger/reconcile.go`：`ReconcileOptions.MaterializeTasks` 接线，在 `materializePipeline` 后执行。
- `cmd/bridge/reconciler_owner.go`：`-materialize-tasks` / `BRIDGE_OWNER_TASKS` 默认 true；`ownerTickSummary` 增加 `Tasks`/`TaskEvents`；`status -json`/shadow tick 输出与表清单同步加入 `tasks/task_events`。

### 2.4 CLI DB reader / writer

- 新增 `cmd/bridge/tasks_db.go` + 扩展 `cmd/bridge/tasks.go`：子命令 `list|show|events|snapshot|create|enqueue|claim|start|transition|settle|merge|deploy|deployed|canary|done|renew|reap|demote|reconcile|plan|export`（`export-plan` 别名）。
- `cmd/bridge tasks db <sub>` 显式 DB；顶层 `state|reconcile|plan|demote|export-plan` 直接路由 DB；`bridge task <sub>` 作为 DB 别名；未指定 `-db` 的顶层 `list/show` 保持原 `tasks.jsonl` 兼容路径。
- 支持 `-db -owner -token -epoch -ttl -sla -to -reason -state -out -json -open`，owner/token/epoch 可由 `BRIDGE_TASK_OWNER`/`BRIDGE_TASK_TOKEN`/`BRIDGE_TASK_EPOCH` 提供；reconcile 失败退出码 1。

### 2.5 Deploy / lifecycle registry

- `deploy/docker/entrypoint-reconciler-owner.sh`：开关循环加入 `BRIDGE_OWNER_TASKS`，默认 `true`，非法值 fail-closed，传 `-materialize-tasks="$TASKS_FLAG"`。
- `deploy/docker/healthcheck-reconciler-owner.sh`：解析 `BRIDGE_OWNER_TASKS`，默认要求 `tasks`/`task_events` 非空；=0 时跳过；非法值 fail-closed。
- `deploy/docker/compose.control.yml`、`deploy/systemd/bridge-reconciler-owner.service`、`deploy/docker/control.env.example`、`deploy/docker/README.control-compose.md` 同步默认值/逃生说明；`deploy/docker/containers.spec.json` 用 `python3 deploy/generate_container_spec.py` 重生成（13 services，`--check` 通过）。
- `docs/lifecycle-registry.md` 增加 `BRIDGE_OWNER_TASKS` env 行、`owner-tasks-off` kill-switch 行，并更新 `reconciler-owner-shadow-tick` 的写入范围/逃生/证据。
- `scripts/reconciler-owner-coldstart-smoke.sh` 纳入 `tasks`/`task_events` 非空与行断言；`deploy/test_reconciler_owner_deploy.py` 增加 tasks 默认/逃生/healthcheck/非法值断言。

## 3. 登记面与冲突

| 面 | 结论 | 证据 |
| --- | --- | --- |
| registry | 新增 env + kill-switch + 更新 shadow 行；validator GREEN；self-test 预期 RED fixture + GREEN positive fixture | `docs/lifecycle-registry.md:52,75,199`；`python3 scripts/validate-lifecycle-registry.py` → `GREEN registry=docs/lifecycle-registry.md rows=110 cap=42 dead-code=7 dual-write=15 kill-switch=24 shadow=14 workaround=8`，rc=0；`--self-test` rc=0 |
| env / 逃生 | `BRIDGE_OWNER_TASKS` 默认 unset/1=true；`0/false/no/off` 只停 `tasks/task_events`；消费者 `cmd/bridge/reconciler_owner.go:120`；entrypoint/healthcheck/compose/systemd/env example/README 均接线 | deploy 测试 19 个 OK；`deploy/test_owner_entrypoint_race_a.py` 8 个 OK |
| 双写 / 投影 | 无第二个并行 writer；owner 通过观察合并幂等写真实 `tasks/task_events`（非 shadow-only），显式 CLI/API 生命周期 claim fencing 与事件仅经同一 DB writer | `internal/lanelledger/tasks.go:19`、`internal/bridgedb/task_tracking_reconcile.go:109,313`；owner 两轮测试无重复事件 |
| schema 版本 | 时间戳迁移 19 高于 legacy 13 且不超过 `CurrentSchemaVersion=19`；修复缺失中间迁移的分配逻辑不越界；回滚夹具恢复 v13 legacy 任务表 | 迁移文件 + `schema_v9_test.go` 回滚/迁移测试；S0 `task.migration.registered` PASS `[(19, '20261222180129_task_tracking_state_machine')] max=19` |
| 冲突面 | 只修改自己分支；未触碰 main/beta；未删除分支；未逐支核对远端其他在飞分支（UNKNOWN，不冒充 PASS） | `git status --short` 于报告前仅本报告文件；分支 `feat/task-tracking-state-machine-20261223` |

## 4. 冒烟（真实 CLI + owner 冷启 + 验收脚本）

所有产物在隔离临时目录 `/tmp/bridge-tasktrack-360fe97c/smoke/final`；日志脱敏，不含 token/凭据。

### 4.1 真实 CLI 生命周期 / 降格 / 回收 / PLAN / reconcile

命令（`cwd=/work/bridge-tasktrack-360fe97c`，`BIN=/tmp/bridge-tasktrack-360fe97c/smoke/bridge`）：

```text
go build -o /tmp/bridge-tasktrack-360fe97c/smoke/bridge ./cmd/bridge   # rc=0
/tmp/bridge-tasktrack-360fe97c/final-smoke.sh > /tmp/bridge-tasktrack-360fe97c/smoke/final/smoke.log 2>&1
FINAL_SMOKE_RC=0
```

关键 raw 结果（脱敏）：

```text
db migrate rc=0 schema_version=19 binary_schema_version=19
events_count= 8 kinds= ['created','claimed','started','settled','merged','deployed','canary','done'] states= ['queued','claimed','running','settled','merged','deployed','canary','done']
demote rc=0 task-smoke-2 executor_demoted_to=background
claim ttl=1ms + sleep 0.05 + reap rc=0 -> task-smoke-3 queued epoch=2
stale old token start rc=1 (stale_start_rc=1)
reconcile rc=0 {"ok": true, "tasks": 3, "events": 13, "active_claims": 0}
export-plan rc=0 plan_done_checkbox=True plan_open_checkbox=True plan_has_secret_token=False
```

### 4.2 Owner 真实部署形态冷启（entrypoint + healthcheck + 真行）

```text
TMPDIR=/tmp/bridge-tasktrack-360fe97c BRIDGE_BIN=/tmp/bridge-tasktrack-360fe97c/smoke/bridge \
  bash scripts/reconciler-owner-coldstart-smoke.sh
OWNER_COLDSTART_RC=0
healthcheck_rc=0
reconciler-owner shadow tick: ... tasks=1 task_events=1 ... errors=0
count tasks=1
count task_events=1
row tasks=('lane-coldstart-smoke-20261221','lane-coldstart-smoke-20261221','running','authority')
row task_events=[('lane-coldstart-smoke-20261221','observed','','running')]
```

### 4.3 S0 验收脚本（prod mode，fresh DB）

```text
go build -o /tmp/bridge-tasktrack-360fe97c/smoke/bridge ./cmd/bridge   # rc=0
/tmp/bridge-tasktrack-360fe97c/smoke/bridge db migrate -db /tmp/bridge-tasktrack-360fe97c/smoke/final/s0/bridge.db -json   # rc=0
python3 scripts/acceptance/task-tracking-s0-20261222/acceptance.py \
  --db /tmp/bridge-tasktrack-360fe97c/smoke/final/s0/bridge.db \
  --bin /tmp/bridge-tasktrack-360fe97c/smoke/bridge --no-probes > .../run1.log 2>&1
S0_RUN1_RC=1
SUMMARY pass=10 fail=1 skip=0 overall=FAIL rc=1
FAIL p2p.readonly.no_mutation DB/WAL size or mtime changed: bridge.db-wal ((-1,-1),(0,mtime))

# 同库第二次（WAL 已存在）
python3 scripts/acceptance/task-tracking-s0-20261222/acceptance.py \
  --db /tmp/bridge-tasktrack-360fe97c/smoke/final/s0/bridge.db \
  --bin /tmp/bridge-tasktrack-360fe97c/smoke/bridge --no-probes > .../run2.log 2>&1
S0_RUN2_RC=0
SUMMARY pass=11 fail=0 skip=0 overall=PASS rc=0
PASS task.lifecycle.states / task.events.table / task.events.append_only / task.claim.columns / task.claim.unique / task.claim.running_guard / task.sla.deadline / task.migration.registered / p2p.db.health / p2p.rowcounts.readable / p2p.readonly.no_mutation
```

`p2p.db.health`：`schema=19 binary=19 status=ok`。首跑 FAIL 根因见「新问题 2」。

### 4.4 门与回归

```text
go build ./...                                                    # rc=0
go vet ./...                                                      # rc=0
go test ./... -count=1                                            # rc=0（整树；输出见 /tmp/bridge-tasktrack-360fe97c/all-tests-1.log）
go test ./internal/bridgedb ./internal/lanelledger ./cmd/bridge -count=1   # rc=0
python3 deploy/test_reconciler_owner_deploy.py                     # 19 tests OK
python3 deploy/test_owner_entrypoint_race_a.py                     # 8 tests OK
python3 deploy/generate_container_spec.py --check                  # rc=0 (13 services)
python3 scripts/validate-lifecycle-registry.py                     # rc=0 GREEN rows=110
```

## 5. 新问题 / 欠账

1. **设计文档与 PLAN:72 缺失**（已 `lane_notify` milestone seq 1）
   - 现象：`hidden_files/task-tracking-design-20261222.md` 与 PLAN:72 不可得。
   - 证据：全仓/工作区查找无文件；S0 `docs/investigations/20261222/task-tracking-s0.md` 为可用契约。
   - 影响：无法逐条对照设计文档的额外字段/边界；本次按 S0 冻结契约 + 任务文字实现。
   - 建议：合并评审时补回设计文档/PLAN 并核对字段语义（本次未声称覆盖未提供设计文档的隐含要求）。

2. **S0 `--db` fresh DB 首跑 `p2p.readonly.no_mutation` 误报（非状态机缺陷）**
   - 现象：刚 `bridge db migrate` 的无 WAL 新库首次运行 S0 prod，`p2p.readonly.no_mutation` FAIL：`bridge.db-wal ((-1,-1),(0,mtime))`；同库第二次 PASS。
   - 证据：`/tmp/bridge-tasktrack-360fe97c/smoke/final/s0/run1.log`、`run2.log`；失败来自 Python `sqlite3.connect("file:...?mode=ro")`（以及 `bridgedb.openReadOnly` 注释已说明 WAL/SHM 可能被触及）在 WAL 模式库上创建 0 字节 WAL 文件。
   - 影响：只影响 fresh DB 首跑检查判定，不影响任务状态机/schema/health；首跑结果 `pass=10 fail=1`，第二次 `pass=11 fail=0`。
   - 建议：验收脚本对“原本不存在 WAL、打开后仅创建 0 字节且未写入”的 scratch 文件豁免，或使用 snapshot/immutable 只读方式读取；本分支未改冻结验收脚本。

3. **S0 `--self-test` 在实现完成后不再适用**
   - 现象：`acceptance.py --self-test --no-probes` phase 1 当前 shape 已通过（不再是预期的 fail-first），phase 2 `target_task_tracking.sql` 执行 `CREATE TABLE task_events` 因新 schema 已存在而 `sqlite3.OperationalError: table task_events already exists`（rc=1）。
   - 证据：`/tmp/bridge-tasktrack-360fe97c/smoke/final/s0/selftest.log`；该脚本是预实现 fail-first 契约夹具，冻结脚本未修改。
   - 影响：实现前用于红/绿对照；实现后应以 `--db` prod 模式检查（见 4.3 第二次 PASS）。
   - 建议：后续把 self-test 的 target fixture 改成幂等或跳过已实现表；不要把 self-test rc=1 当作实现回归。

4. **旧状态兼容保留（设计选择，非同义反复）**
   - 现象：`tasks.state` CHECK 同时保留旧状态 `starting/active/completed/failed/cancelled/unknown`，旧 `tasks` 行存入 `tasks_v13_legacy` 并复制到新表；机器 API 仅允许 8 个机器状态上的合法转移，观察投影把旧/别名状态归并到机器状态。
   - 证据：迁移文件 `internal/bridgedb/migration_20261222180129_task_tracking_state_machine.go`；S0 `task.lifecycle.states` 仍 PASS 全部 8 状态；`schema_v9_test.go` 回滚夹具恢复 legacy 表。
   - 影响：旧行可读且回滚安全；legacy 状态行不会通过状态机自动推进，需观察/迁移映射。
   - 建议：后续若收紧 CHECK 到仅 8 状态，先单独迁移 legacy 行并更新回滚夹具。

5. **S0 登记面残留 OPEN 项的处理**
   - S0 registration 输出仍把“executor 降格到 background/attachment”和“PLAN file input -> DB export”标为 OPEN contract item（脚本静态 inventory，不是 FAIL 断言）。
   - 本次已实现：`executor_role/executor_demoted_to` 列 + `DemoteExecutorTask` + schema 迁移触发器；`ExportTaskPlan`/`bridge tasks plan -out`。合并评审时应把登记 inventory 更新视为后续文档工作，不重复开修。
