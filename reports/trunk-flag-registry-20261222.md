# Trunk feature flag registry

> Rebase note (2026-12-22): this historical settlement was rebased onto beta
> `d40b9539` by lane `fix/trunk-flag-rebase-20261222`. On the rebased branch the
> feature flag schema version is `19` (after beta `docsChannel=18`), not `15`;
> see `reports/trunk-flag-rebase-20261222.md` (`TRUNK-FLAG-REBASE-DONE`) for the
> semantic conflict resolution, registration-surface checklist, and rebased
> verification/smoke. The source-lane smoke below is pre-rebase history.

Lane: `fix/trunk-flag-registry-20261222`
Marker: `TRUNK-FLAG-DONE`
Repo: `bridge` (trunk), task level T3.

Gate0 (positive; re-checked at settlement): `hostname=959afc691672` (during
session migrations this lane also saw `c86c260e6661` and `6dfac419b1f4`; none is
the control plane `hcss-ecs-47d5`), `/work` exists, `/work/bridge` is a git repo,
`origin` is the broker URL
`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
via `url.*.insteadOf`, and `/work` has 107G available. No anonymous direct
GitHub access and no credential value appears in this report.

## 模块与改动

| 模块 | 主要文件 | 作用 |
| --- | --- | --- |
| `internal/bridgedb` | `flags.go`, `migration_20261222064218_feature_flag_registry.go`, `schema.go`, `schema_verify.go`, `store.go` | `flags`/`flag_events`/`deployments` 表、状态机、审计事务、指标与快照版本 |
| `internal/featureflags` | `plan.go`, `intake.go`, `runtime.go`, `reconcile.go`, `snapshot.go` | intake 门、PLAN cleanup 指针、运行时缓存、对账、快照 |
| `cmd/bridge` | `flags_registry.go`, `laneq.go`, `main.go`, `dash.go` | `bridge flags ...`、`laneq enqueue -declare-flag`、dash 接线 |
| `internal/dash` | `flags.go`, `dash.go`, `flags_inventory_test.go` | 只读 `/api/flags` 库存投影 |

## 登记面清单

### registry

- `flags` 是唯一注册表真相源：`flag_key` 主键、`flag_type`
  (`release`/`ops`/`experiment`/`permission`)、`owner`、`default_value`、
  `status` (`off`/`shadow`/`canary`/`on`/`cleanup`/`removed`)、`expires_at_ms`、
  `cleanup_lane`、`cleanup_pointer`、`description`、时间戳和 `metadata_json`。
- `flag_events` 是 append-only 审计：`event_id` 自增、`kind`
  (`register`/`transition`/`kill_switch`)、`from_status`/`to_status`、
  `actor`、`reason`、`payload_json`、`created_at_ms`。
- `deployments` 是部署快照：`deployment_id`、`repo`、`environment`、
  `commit_sha`、`flag_snapshot_version`（内容摘要）、`flag_snapshot_json`、
  `deployed_at_ms`、`applied_by`、`metadata_json`。
- 指标不另建表，复用共享 `metrics_samples`：`source='flags'`,
  `subject='registry'`, metric 为 `flags_total`、`flags_live`、`flags_active`、
  `flags_expired`、`flags_cleanup_pending`、`flags_status`（labels 带 status）。
- Cleanup 注册表指针是 `PLAN#flag-cleanup:<key>`，PLAN 行尾 marker 是
  `<!-- flag-cleanup:<key> -->`；真正派发由 keeper 负责。

### env

- `BRIDGE_DB`：`bridge flags` 与 `laneq -flags-db` 的默认注册表 DB。
- `BRIDGE_PLAN`：优先的 PLAN 路径；否则 `defaultPlanPath()`
  (`BRIDGE_PLAN_PATH`/`PLAN_PATH`)，最后回落用户配置目录。
- `BRIDGE_ACTOR`：默认审计 actor；空则 `USER`，再空为 `operator`。
- `BRIDGE_TRUSTED_FLAG_ACTORS`：kill-switch 信任 actor 列表（逗号分隔）。
- `bridge dash`：`-bridge-db`（默认 `bridgedb.ConfiguredPath("dash")`）和显式
  `-legacy-sqlite-reads`；两者缺一，`/api/flags` 返回 503，不造零值。
- `bridge laneq enqueue`：`-declare-flag K[@YYYY-MM-DD]`（可重复）、
  `-flags-db PATH`；未显式给 `-flags-db` 时沿 `-unified-db`。
- 以上 env 均不含密钥；没有新增凭据面。

### schema

- 新迁移 `20261222064218_feature_flag_registry`，由
  `go run ./cmd/bridge-schema gen --slug feature_flag_registry --sql-file ... --now ...`
  生成，不手挑 version。
- `featureFlagRegistrySchemaVersion = 15` 为高水位；
  `pipelineTables` 冻结在 14；legacy `Version 1..13` 冻结。
- `schema_verify.go` 校验 3 张表和 6 个索引：
  `idx_flags_status_expiry`、`idx_flags_owner`、`idx_flag_events_key`、
  `idx_flag_events_kind`、`idx_deployments_repo_env`、
  `idx_deployments_flag_version`。
- 迁移是 additive：不改 legacy 表。旧二进制见 `MAX(version)>13` 只读降级。
- 回滚测试先删 `deployments`/`flag_events`/`flags`，再删
  `schema_migrations` 对应行；账本按 identity+checksum 判断，不看 MAX(version)。

### 双写面

1. 状态变更和 `flag_events` 插入在同一 SQLite 事务；审计插入失败则状态回滚
   （测试用 `fail_flag_audit` 触发器证明）。
2. 注册先写 PLAN 指针（`fslock` + 原子 rename），再写 `flags`；DB 写失败时
   补偿删除刚追加的 PLAN 行。
3. `RecordFlagMetrics` 同时写共享 `metrics_samples`，dash 分支指标读同一张表。
4. 快照导出写规范化 JSON 和内容摘要；部署行写 `deployments`，摘要不匹配拒绝。
5. dash `/api/flags` 只读同一 DB 的 `flags` 与 `metrics_samples`，没有第二份库存。

### 冲突面

- 同一 key 重复登记：`ErrConflict`（"already registered"），PLAN 补偿后不留脏行。
- 已 `removed` 的 flag 再变更：`ErrConflict`。
- 部署快照版本与内容不符：`ErrConflict`；重复 `deployment_id`：`ErrConflict`。
- 非法状态转移：`ErrInvalidFlagTransition`；缺 actor/reason：
  `ErrFlagAuditRequired`；kill-switch 非受信 actor：`ErrFlagUntrustedActor`。
- schema 高水位冲突：新二进制迁移到 15，旧二进制只读；回滚测试覆盖账本顺序。
- PLAN 并发：同一 `PLAN.lock` 下串行；重复 marker 幂等。
- 运行时缓存：先读事件水位再读行，避免旧行压回水位；TTL 30s 兜底。

## 状态机与错误分类

- 显式白名单：`off -> shadow|removed`，`shadow -> off|canary|cleanup|removed`，
  `canary -> shadow|on|off|cleanup|removed`，`on -> canary|off|cleanup|removed`，
  `cleanup -> removed`，`removed` 终态。
- `off -> on` 的跳步被拒（先失败夹具驱动）；`on -> off` 是紧急边，
  kill-switch 提供额外的受信身份+审计入口。
- 统一分类：`ErrInvalid`（形状）、`ErrNotFound`、`ErrConflict`（状态/并发）、
  `ErrFlagExpiryRequired`、`ErrInvalidFlagTransition`、`ErrFlagUntrustedActor`、
  `ErrFlagAuditRequired`、`ErrIntakeUnavailable`。

## 验收夹具（先失败，后通过）

| 必选夹具 | 覆盖用例 |
| --- | --- |
| 未登记 flag 入队必拒 | `cmd/bridge.TestCheckFlagDeclarationsFailsClosed`；`featureflags.TestIntakeRejectsUnregisteredAndMissingExpiry` |
| 过期未 cleanup 告警必发 | `featureflags.TestReconcileEmitsExpiredNotCleanupAlert` |
| 非法状态转移必拒 | `bridgedb.TestFlagStateMachineAndAuditHistory`（`off -> on`） |
| kill-switch 无审计必拒 | `bridgedb.TestKillSwitchTrustedIdentityAndAtomicAudit` |

同一验收面的其余用例：`TestFlagRegisterRequiresExpiryAndStartsOff`、
`TestFlagTransitionRequiresAuditMetadata`、
`TestDeploymentSnapshotVersionMustMatchContent`、
`TestFlagMetricsReuseMetricsSamples`、`TestScanReferencesOnlyExplicitForms`、
`TestCleanupPlanIsIdempotentAndCompensated`、
`TestRuntimeCacheInvalidatesByEventWatermark`、
`TestSnapshotVersionAndDeploymentPayload`、
`TestFlagsInventoryReadsTrueRegistryRows`、
`TestFlagsInventoryRefusesLiveSQLiteWithoutExplicitRead`。

## 冒烟（真登记、真转移、dash 真行）

隔离目录 `SMOKE=/tmp/flag-smoke-iWaJm9`（不写生产 DB，不部署）。注册的是
`docs/lifecycle-registry.md:64` 已存在的 shadow flag
`dash-db-read-shadow`，到期日沿用 `2026-12-28`。原文摘自
`$SMOKE/transcript.txt`。

```text
$ env BRIDGE_PLAN=/tmp/flag-smoke-iWaJm9/PLAN.md /tmp/bridge-flag flags register -db /tmp/flag-smoke-iWaJm9/bridge.db -key dash-db-read-shadow -type release -owner dash -expiry 2026-12-28 -cleanup-lane flag-cleanup -description 'shadow-only unified DB read; legacy JSON+probe remains authoritative' -actor lane-smoke -reason 'dual-write existing shadow flag' -json
rc=0
$ /tmp/bridge-flag flags transition -db /tmp/flag-smoke-iWaJm9/bridge.db -key dash-db-read-shadow -to shadow -actor lane-smoke -reason smoke walk to shadow -json
rc=0
$ /tmp/bridge-flag flags transition -db /tmp/flag-smoke-iWaJm9/bridge.db -key dash-db-read-shadow -to canary -actor lane-smoke -reason smoke walk to canary -json
rc=0
$ /tmp/bridge-flag flags transition -db /tmp/flag-smoke-iWaJm9/bridge.db -key dash-db-read-shadow -to on -actor lane-smoke -reason smoke walk to on -json
rc=0
$ /tmp/bridge-flag flags metrics -db /tmp/flag-smoke-iWaJm9/bridge.db -record -json
rc=0
```

PLAN 真行（`$SMOKE/PLAN.md`）：

```text
- [ ] flag-cleanup `dash-db-read-shadow` owner=dash expires=2026-12-28T23:59:59.999Z lane=flag-cleanup <!-- flag-cleanup:dash-db-read-shadow -->
```

dash 真启动并读库存（端口是当次空闲端口）：

```text
$ /tmp/bridge-flag dash -listen 127.0.0.1:59201 -auth-file /tmp/flag-smoke-iWaJm9/auth -config /tmp/flag-smoke-iWaJm9/backends.json -bridge-db /tmp/flag-smoke-iWaJm9/bridge.db -legacy-sqlite-reads -interval 3600
ready=1 http=200
$ curl -sS -u admin:pw -H 'X-Bridge-Dash: 1' http://127.0.0.1:59201/api/flags
rc=0
{"ok":true,"db":"/tmp/flag-smoke-iWaJm9/bridge.db","flags":[{"key":"dash-db-read-shadow","type":"release","owner":"dash","default_value":"off","status":"on","expires_at_ms":1798502399999,"cleanup_lane":"flag-cleanup","cleanup_pointer":"PLAN#flag-cleanup:dash-db-read-shadow","description":"shadow-only unified DB read; legacy JSON+probe remains authoritative","created_at_ms":1797931951953,"updated_at_ms":1797931952214,"metadata_json":"{}"}],"metrics":{"now_ms":1797931952468,"total":1,"live":1,"active":1,"expired":0,"cleanup_pending":0,"by_status":{"on":1},"by_type":{"release":1}}}
```

拒绝面原文：

```text
$ /tmp/bridge-flag flags transition ... -to on -reason 'illegal off->on skip must be rejected'
bridge flags: transition dash-db-read-shadow -> on: bridgedb: invalid flag transition: off -> on
rc=1
$ /tmp/bridge-flag flags kill-switch ... -actor lane-smoke -reason incident -trusted-actor mallory
bridge flags: kill-switch actor "lane-smoke" is not trusted (use -trusted-actor or BRIDGE_TRUSTED_FLAG_ACTORS)
rc=1
$ /tmp/bridge-flag laneq enqueue -db /tmp/flag-smoke-iWaJm9/lane.db -unified-db '' -flags-db /tmp/flag-smoke-iWaJm9/bridge.db -declare-flag ghost-flag@2027-01-01 -dispatch-id smoke-unregistered -agent pi -dir /tmp -prompt smoke
bridge laneq enqueue: intake rejected: featureflags: unregistered flag: ghost-flag (register it with an expiry first)
rc=5
lane_db_exists_after_reject=no
$ /tmp/bridge-flag laneq enqueue ... -declare-flag dash-db-read-shadow@2026-12-28 -dispatch-id smoke-registered ...
rc=0
lane_db_exists_after_accept=yes
```

## 整树门

Command:

```bash
cd /work/bridge-flag-wt
env -u BRIDGE_SESSION_TMP TMPDIR=/tmp go test ./... -count=1
```

结果：`rc=1`，两次独立全量运行各只有一处环境型 flake，且都不在本分支改动
的模块逻辑上；所有其它包均为 `ok`：

- 全量运行 #1：`cmd/acp-remote` 的
  `TestDeferredSessionNewFrameIsSingleLineNDJSON` 报
  `TempDir RemoveAll cleanup: ... directory not empty`。该包随后单独重跑
  `go test ./cmd/acp-remote -count=1`，`rc=0`（`ok ... 177.708s`）。
- 全量运行 #2（`-p 4`）：`internal/dash` 的
  `TestTwoPassiveDashboardsLeaveStateUntouched` 在高负载下因
  `relay_agents` stale 对账降级失败。该用例单独重跑 `rc=0`（`ok ... 21.153s`）。
- 全量命令没有跳过任何包或测试；没有把环境型 flake 写成 PASS，也没有把
  `UNKNOWN` 当通过。两处失败都记录在“新问题节”。

## 全流程节

### 资源清单

- Git worktree：`/work/bridge-flag-wt`，分支
  `fix/trunk-flag-registry-20261222`，基线 `32f79b58`，远端 broker。
- Go 工具链与模块缓存：`/tmp/go/pkg/mod`、构建缓存 `/tmp/.cache/go-build`。
- SQLite 注册表 DB：`flags`、`flag_events`、`deployments`、
  `metrics_samples`、`schema_migrations`。
- PLAN 文件与 `PLAN.lock`（`fslock`）。
- 运行时进程内缓存（TTL + event watermark）。
- dash HTTP：`/api/flags`，basic auth 文件与 `backends.json`。
- lane 队列 DB：只用于 intake 门的正/负路径。
- 本报告：`reports/trunk-flag-registry-20261222.md`。

### 不存在怎么办

- worktree 不存在（本任务多次会话迁移真实发生）：先从 broker
  `git fetch origin fix/trunk-flag-registry-20261222`，再用
  `git worktree add --detach /work/bridge-flag-wt FETCH_HEAD` 和
  `git switch -c fix/trunk-flag-registry-20261222` 重建；从远端 `b4ee0c8a`
  续做，不从头重写。
- 二进制不存在（`/tmp` 被会话迁移清空）：`go build -o /tmp/bridge-flag ./cmd/bridge`，
  rc=0（本次约 4m10s）。
- DB 不存在：只读命令先 `os.Stat` 并失败；dash 返回 503；intake 返回
  `ErrIntakeUnavailable`；写路径 `register` 打开并迁移 DB，不静默造数据。
- PLAN 不存在：`EnsureCleanupTask` 把 `os.ErrNotExist` 当空文件，在锁内创建
  `# PLAN` 后追加；重复 marker 幂等。
- 远端分支不存在：先查 `insteadOf`，再 fetch/`ls-remote`；本次 fetch rc=0，
  未触发该分支。

### 欠账入 PLAN

登记时已写入：

```text
- [ ] flag-cleanup `dash-db-read-shadow` owner=dash expires=2026-12-28T23:59:59.999Z lane=flag-cleanup <!-- flag-cleanup:dash-db-read-shadow -->
```

cleanup 的**派发**归 keeper，不在本仓库实现；PLAN 行就是交接凭据。除此之外
没有未处理的欠账：四项先失败夹具、冒烟和整树门均已执行并记录结果。

## 新问题节

1. **会话迁移清空工作树与 /tmp 产物**（已解决，非产品问题）：多个 turn 开始时
   `/work/bridge-flag-wt`、`/tmp/flag-smoke-*` 或构建缓存不存在。处理：从 broker
   fetch 远端分支 `b4ee0c8a` 重建 worktree，重建二进制并重跑冒烟；代码、提交和
   远端分支均未丢失。未把旧 /tmp 结果当成现状。
2. **整树门在默认 harness env 下的环境型失败**（已定位，非本分支功能）：
   `internal/dash` 的 `TestTwoPassiveDashboardsLeaveStateUntouched` 在并发负载下
   因 `relay_agents` stale 对账降级；单独重跑 rc=0。`cmd/acp-remote` 的
   `TestEnvPairsForSessionTmpFallback` 受 harness 注入的
   `BRIDGE_SESSION_TMP`/`TMPDIR` 影响，deferred NDJSON 用例还出现临时目录清理
   竞态；归一化这两个 env 后 `cmd/acp-remote` 单独重跑 rc=0。
3. 无未决的产品问题。

## 分支与自核

- 只推本分支；不合 beta/main，不部署。
- 基线 `32f79b58`；报告提交前远端头 `b4ee0c8a`（两次 push：
  `32f79b58..f41d4008`、`f41d4008..b4ee0c8a`）。
- DONE 前用 `git ls-remote origin fix/trunk-flag-registry-20261222` 自核：
  头不等于基线且本分支独有提交 > 0。
- Marker: `TRUNK-FLAG-DONE`.
