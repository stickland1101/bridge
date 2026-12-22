# Trunk flag registry rebase onto current beta (2026-12-22)

- Lane/branch: `fix/trunk-flag-rebase-20261222`
- Marker: `TRUNK-FLAG-REBASE-DONE`
- Repo: `bridge`; isolated clone
  `/work/bridge-flagrebase-7861-1797938710-6953`; temp dir
  `/tmp/trunk-flag-rebase-7861.7IoAPD`
- Rebase source: `fix/trunk-flag-registry-20261222` @
  `dacc53583030983954e12b2455ad5d6f075e0eee` (contains `TRUNK-FLAG-DONE`)
- Rebase base: `beta` @ `d40b9539fe4925737b21e3bf217aadc007c5d72f`
  (7931 batch; schema conflicts in `internal/bridgedb`)
- Replayed lineage on top of beta:
  `bbbf0e70` checkpoint → `ddaffaa2` flag registry/intake/runtime/snapshot/CLI
  → `77698725` dash read-only inventory → `773c279e` source settlement.
  This rebase settlement commit follows on the same branch.
- Scope: semantic rebase/conflict resolution only. Pushed only this branch; **NOT
  merged into beta/main**, no deployment, no production DB/PLAN touched.

## 0. Gate0 / isolation

- `hostname=fc7f381feb06` (not the control plane `hcss-ecs-47d5`); `/work`
  exists; `/work/bridge` is a git repo on `main` `2b77471` and was not modified.
- `origin` is the broker URL
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`;
  `git config --get-regexp insteadOf` covers `https://github.com/` and
  `git@github.com:` via the broker. No anonymous direct GitHub access; no
  credential value appears in logs, report, or commits.
- `df -h /work`: overlay size `108G`, available `107G`.
- `/work/bridge-flagrebase` was absent; created isolated clone
  `/work/bridge-flagrebase-7861-1797938710-6953` with unique suffix (session
  tmp dir `/tmp/trunk-flag-rebase-7861.7IoAPD`), no shared checkout.
- `ls-remote` verified source head `dacc5358` and beta head `d40b9539` before
  rebase; no `--no-filter`/`--unshallow`/`--find-object` full comparisons.

## 1. Red-first conflict fixture and semantic resolution

### 1.1 Fail-first fixture

Added `internal/bridgedb/flag_rebase_test.go`
(`TestFeatureFlagRebaseSchemaCoexistence`) before resolving the high-water
collision. It asserts the rebased registry version follows beta's latest
schema allocation, fresh DB has both beta and flag registry tables/indexes, and
a beta-v18-shaped DB upgrades cleanly while preserving beta `docs_numbers`
rows and registering the feature migration at the current version.

Original rebased feature constant `15` collides with beta `trainChanges=15`;
red run before bumping the constant:

```text
$ go test ./internal/bridgedb -run TestFeatureFlagRebaseSchemaCoexistence -count=1
--- FAIL: TestFeatureFlagRebaseSchemaCoexistence (0.00s)
    flag_rebase_test.go:22: featureFlagRegistrySchemaVersion=15 want 19 (next free after beta docs_channel 18)
FAIL
FAIL	github.com/stickland1101/bridge/internal/bridgedb	0.017s
rc=1
```

### 1.2 Conflicting files and resolutions

Beta constants at `d40b9539`: `laneEvents=13`, `pipelineTables=14`,
`trainChanges=15`, `branchEvents=16`, `trunkQueueGate=17`,
`docsChannel=18`. Feature branch's `featureFlagRegistrySchemaVersion=15`
collided with `trainChanges`.

| File | Conflict | Resolution |
|---|---|---|
| `internal/bridgedb/schema.go` | feature flag version `15` vs beta constants through `docsChannel=18` | Kept all beta constants through `18`; allocated next free high-water `featureFlagRegistrySchemaVersion = 19` after `docs_channel`; migration id `20261222064218_feature_flag_registry` remains the immutable timestamp identity. |
| `internal/bridgedb/store.go` | `CurrentSchemaVersion` pointed at feature version | Set `CurrentSchemaVersion = featureFlagRegistrySchemaVersion` (`19`). |
| `internal/bridgedb/schema_v13_test.go` | conflicting expected highest-version assertions | Merged to assert beta versions `14/15/16/17/18` plus `CurrentSchemaVersion == featureFlagRegistrySchemaVersion == 19`. |
| `internal/bridgedb/schema_v9_test.go` | rollback drop order / migration ledger | Feature-flag drops first (`deployments`, `flag_events`, `flags`, delete migration row `20261222064218_feature_flag_registry`), then beta newer tables through v9; updated ordering comment. |
| `internal/bridgedb/schema_verify.go` | HEAD table/index requirements vs flag requirements | Concatenated beta HEAD requirements with flags/flag_events/deployments requirements at version `19`; fixed merge-marker script artifacts (missing `},`, extra `}`) and verified via compiler/tests. |

Post-resolution fixture and schema tests:

```text
$ go test ./internal/bridgedb -run 'TestFeatureFlagRebaseSchemaCoexistence|TestSchemaV13|TestSchemaV9' -count=1
ok  	github.com/stickland1101/bridge/internal/bridgedb	2.796s
rc=0
```

`git diff --check` rc=0; no conflict markers remain.

## 2. Rebase result and verification

### 2.1 Whole-tree build/vet

```text
$ go build ./...
GO_BUILD_RC=0
$ go vet ./...
GO_VET_RC=0
$ go build -o <TMP>/bin/bridge ./cmd/bridge
GO_BUILD_BIN_RC=0
```

### 2.2 Related package tests

All commands below were run on the rebased tree with session `TMPDIR`:

| Command | Raw result |
|---|---|
| `go test ./internal/bridgedb ./internal/featureflags -count=1` | `ok .../internal/bridgedb 55.817s`; `ok .../internal/featureflags 3.699s`; rc=0 |
| `go test ./internal/dash -run TestFlagsInventory -count=1` | `ok .../internal/dash 0.831s`; rc=0 |
| `go test ./cmd/bridge -run TestCheckFlagDeclarationsFailsClosed -count=1` | `ok .../cmd/bridge 0.675s`; rc=0 |
| `go test ./internal/dash -count=1` | `ok .../internal/dash 45.988s`; rc=0 |
| `go test ./cmd/bridge -count=1` | `ok .../cmd/bridge 149.286s`; rc=0 |
| `python3 scripts/validate-lifecycle-registry.py` | `GREEN registry=docs/lifecycle-registry.md rows=107 cap=42 dead-code=7 dual-write=14 kill-switch=22 shadow=14 workaround=8`; rc=0 |

Note: an initial combined parallel run with dashboard log output redirected hit
the already-known environment flake `TestTwoPassiveDashboardsLeaveStateUntouched`
(relay stale reconciliation degraded); the full `internal/dash` package rerun
above passed rc=0. No branch logic failure.

## 3. 登记面清单（逐项语义核对）

| 登记面 | 核对项 | 结果 | 证据 |
|---|---|---|---|
| `flags` | 唯一真相源表与主键/类型/owner/status/expiry/cleanup 字段 | 通过 | `migration_20261222064218_feature_flag_registry.go`、`flags.go`；fresh DB fixture 校验表 |
| `flag_events` | append-only 审计，状态变更与事件同一 SQLite 事务；事件失败回滚 | 通过 | `flags.go` transaction; `TestKillSwitchTrustedIdentityAndAtomicAudit`; smoke events output |
| `deployments` | 内容摘要快照版本、重复 id/摘要不符拒绝 | 通过 | `RecordDeployment`; `TestDeploymentSnapshotVersionMustMatchContent` |
| 指标登记 | 复用共享 `metrics_samples`，`source='flags'`, `subject='registry'`，含 total/live/active/expired/cleanup/status | 通过 | `FlagMetrics`/`RecordFlagMetrics`; `TestFlagMetricsReuseMetricsSamples`; smoke `metrics -record` rc=0 |
| schema 高水位 | 新迁移分配在 beta `docsChannel=18` 之后为 `19`；migration id/version 一致；旧 `Version 1..13` 冻结 | 通过 | `schema.go`: `featureFlagRegistrySchemaVersion=19`; `store.go`; `TestSchemaV13`/`TestSchemaV9` rc=0 |
| schema 校验面 | `schema_verify` 登记 3 张表与 6 个索引，顺序/版本与迁移一致 | 通过 | `schema_verify.go`; `TestFeatureFlagRebaseSchemaCoexistence` 校验表、索引、迁移账本 |
| 升级/回滚面 | beta v18 形态 DB 干净升级到 19，保留 beta `docs_numbers` 行；v9 rollback 顺序覆盖 flag 表与迁移行 | 通过 | `flag_rebase_test.go`; 红→绿夹具 rc=0 |
| 生命周期登记文档 | `docs/lifecycle-registry.md` 既有 `dash-db-read-shadow` 行，owner=`dash`、expiry=`2026-12-28`、shadow-only/legacy JSON+probe 权威、default OFF | 通过 | 文档行未丢失；lifecycle validator rc=0；smoke 使用同一 owner/expiry |
| 登记 owner 必填 | 缺 `-owner` 拒绝注册；已登记 `dash-db-read-shadow.owner=dash` 与文档/PLAN 一致 | 通过 | smoke `-owner` 缺失 rc=1；注册 JSON/`flags list` owner=`dash` |
| shadow 出口 | 显式状态机允许 `shadow -> off\|canary\|cleanup\|removed`，不允许 `shadow -> on` 跳步；进入 shadow/canary/on 必须有未过期 expiry 与 cleanup pointer | 通过 | `flagTransitions`; smoke `off->on` rc=1、`shadow->on` rc=1、`shadow->off` rc=0 |
| shadow 指标语义 | `shadow` 计入 `active` 仅表示生命周期 active，不代表强制生效；`dash-db-read-shadow` 真实 `status=shadow`、`applied=false`、legacy JSON+probe 仍权威 | 已澄清 | smoke `/api/flags` 返回 `status=shadow`, `active=1`；不改变既有测试语义 |
| cleanup 指针 | `PLAN#flag-cleanup:<key>` 指针与 PLAN marker 幂等；注册失败补偿；派发归 keeper | 通过 | smoke PLAN 真实行；`TestCleanupPlanIsIdempotentAndCompensated` |
| intake 门 | 未登记 flag 入队拒绝且不建 lane DB；已登记 flag 接受 | 通过 | smoke `ghost-flag` rc=5 / `lane_db_exists_after_reject=no`；已登记 rc=0 |
| env/CLI | `BRIDGE_DB`/`BRIDGE_PLAN`/`BRIDGE_ACTOR`/`BRIDGE_TRUSTED_FLAG_ACTORS`、`bridge flags ...`、`laneq -declare-flag/-flags-db` 均在 rebased tree 可用 | 通过 | smoke 实跑；`cmd/bridge` full test rc=0 |
| dash 只读投影 | `/api/flags` 需要显式 `-legacy-sqlite-reads` 与 `-bridge-db`，缺一返回 503；真实 DB 读取行与指标 | 通过 | `TestFlagsInventoryRefusesLiveSQLiteWithoutExplicitRead`；smoke HTTP 200 真实 JSON |
| 冲突/错误面 | 重复 key、removed 后再变更、非法转移、缺 audit、非受信 kill-switch 均 fail closed | 通过 | `flags_test.go`; smoke `off->on`/`shadow->on`/untrusted kill-switch rc=1 |

## 4. 冒烟（真实 CLI + 真实 dash HTTP）

隔离目录 `SMOKE=/tmp/trunk-flag-rebase-7861.7IoAPD/smoke`（不写生产 DB/PLAN，
不部署）。注册的是 `docs/lifecycle-registry.md` 既有 shadow flag
`dash-db-read-shadow`，到期日沿用 `2026-12-28`，owner=`dash`。输出为原文节选，
仅将临时路径替换为 `<TMP>`/`<SMOKE>`、认证口令脱敏。

```text
$ <TMP>/bin/bridge flags register -db <TMP>/smoke/bridge.db -key dash-db-read-shadow -type release -owner dash -expiry 2026-12-28 -cleanup-lane flag-cleanup -description 'shadow-only unified DB read; legacy JSON+probe remains authoritative' -actor lane-smoke -reason 'rebase smoke existing shadow flag' -json
{
  "event": {
    "event_id": 1,
    "flag_key": "dash-db-read-shadow",
    "kind": "register",
    "from_status": "",
    "to_status": "off",
    "actor": "lane-smoke",
    "reason": "rebase smoke existing shadow flag",
    "payload_json": "{\"expires_at_ms\":1798502399999,\"cleanup_pointer\":\"PLAN#flag-cleanup:dash-db-read-shadow\"}",
    "created_at_ms": 1797939951333
  },
  "flag": {
    "key": "dash-db-read-shadow",
    "type": "release",
    "owner": "dash",
    "default_value": "off",
    "status": "off",
    "expires_at_ms": 1798502399999,
    "cleanup_lane": "flag-cleanup",
    "cleanup_pointer": "PLAN#flag-cleanup:dash-db-read-shadow",
    "description": "shadow-only unified DB read; legacy JSON+probe remains authoritative",
    "created_at_ms": 1797939951333,
    "updated_at_ms": 1797939951333,
    "metadata_json": "{}"
  },
  "ok": true,
  "plan": "<TMP>/smoke/PLAN.md"
}
rc=0

$ <TMP>/bin/bridge flags register -db <TMP>/smoke/bridge.db -key ownerless.flag -type ops -expiry 2027-01-01 -actor lane-smoke -reason 'owner required test' -json
bridge flags: register needs -key, -owner and -expiry
rc=1

$ <TMP>/bin/bridge flags transition -db <TMP>/smoke/bridge.db -key dash-db-read-shadow -to on -actor lane-smoke -reason 'illegal off->on skip' -json
bridge flags: transition dash-db-read-shadow -> on: bridgedb: invalid flag transition: off -> on
rc=1

$ <TMP>/bin/bridge flags transition -db <TMP>/smoke/bridge.db -key dash-db-read-shadow -to shadow -actor lane-smoke -reason 'smoke enter shadow' -json
{
  "event": {
    "event_id": 2,
    "flag_key": "dash-db-read-shadow",
    "kind": "transition",
    "from_status": "off",
    "to_status": "shadow",
    "actor": "lane-smoke",
    "reason": "smoke enter shadow",
    "payload_json": "{}",
    "created_at_ms": 1797939951935
  },
  "flag": {
    "key": "dash-db-read-shadow",
    "type": "release",
    "owner": "dash",
    "default_value": "off",
    "status": "shadow",
    "expires_at_ms": 1798502399999,
    "cleanup_lane": "flag-cleanup",
    "cleanup_pointer": "PLAN#flag-cleanup:dash-db-read-shadow",
    "description": "shadow-only unified DB read; legacy JSON+probe remains authoritative",
    "created_at_ms": 1797939951333,
    "updated_at_ms": 1797939951935,
    "metadata_json": "{}"
  },
  "ok": true
}
rc=0

$ <TMP>/bin/bridge flags transition -db <TMP>/smoke/bridge.db -key dash-db-read-shadow -to on -actor lane-smoke -reason 'illegal shadow->on skip' -json
bridge flags: transition dash-db-read-shadow -> on: bridgedb: invalid flag transition: shadow -> on
rc=1

$ <TMP>/bin/bridge flags kill-switch -db <TMP>/smoke/bridge.db -key dash-db-read-shadow -actor lane-smoke -reason incident -trusted-actor mallory
bridge flags: kill-switch actor "lane-smoke" is not trusted (use -trusted-actor or BRIDGE_TRUSTED_FLAG_ACTORS)
rc=1

$ <TMP>/bin/bridge flags metrics -db <TMP>/smoke/bridge.db -record -json
{
  "metrics": {
    "now_ms": 1797939953041,
    "total": 2,
    "live": 2,
    "active": 1,
    "expired": 0,
    "cleanup_pending": 0,
    "by_status": {"off": 1, "shadow": 1},
    "by_type": {"ops": 1, "release": 1}
  },
  "ok": true
}
rc=0

$ <TMP>/bin/bridge laneq enqueue -db <TMP>/smoke/lane.db -unified-db '' -flags-db <TMP>/smoke/bridge.db -declare-flag ghost-flag@2027-01-01 -dispatch-id smoke-unregistered -agent pi -dir <TMP>/smoke -prompt smoke
bridge laneq enqueue: intake rejected: featureflags: unregistered flag: ghost-flag (register it with an expiry first)
rc=5
lane_db_exists_after_reject=no

$ <TMP>/bin/bridge laneq enqueue -db <TMP>/smoke/lane.db -unified-db '' -flags-db <TMP>/smoke/bridge.db -declare-flag dash-db-read-shadow@2026-12-28 -dispatch-id smoke-registered -agent pi -dir <TMP>/smoke -prompt smoke
ticket: lq-20261222-56f634961aa1d3ad
dispatch_id: smoke-registered
state: queued
position: 1
depth: 1/0
deadline: 2026-12-22T12:30:53Z
db: <TMP>/smoke/lane.db
rc=0
lane_db_exists_after_accept=yes
```

另一条独立 fixture `smoke.shadow-exit` 实跑 `off -> shadow -> off`（shadow
出口）两步均 `rc=0`；PLAN 同时追加了两条幂等 cleanup 指针：

```text
- [ ] flag-cleanup `dash-db-read-shadow` owner=dash expires=2026-12-28T23:59:59.999Z lane=flag-cleanup <!-- flag-cleanup:dash-db-read-shadow -->
- [ ] flag-cleanup `smoke.shadow-exit` owner=lane-smoke expires=2027-01-01T23:59:59.999Z lane=flag-cleanup <!-- flag-cleanup:smoke.shadow-exit -->
```

dash 真启动并读同一 DB 的 `/api/flags`：

```text
$ <TMP>/bin/bridge dash -listen 127.0.0.1:<PORT> -auth-file <SMOKE>/auth -config <SMOKE>/backends.json -bridge-db <SMOKE>/bridge.db -legacy-sqlite-reads -interval 3600
ready=1 http=200
$ curl -sS -u <redacted> -H 'X-Bridge-Dash: 1' http://127.0.0.1:<PORT>/api/flags
rc=0 http=200
{"ok":true,"db":"<SMOKE>/bridge.db","flags":[{"key":"dash-db-read-shadow","type":"release","owner":"dash","default_value":"off","status":"shadow","expires_at_ms":1798502399999,"cleanup_lane":"flag-cleanup","cleanup_pointer":"PLAN#flag-cleanup:dash-db-read-shadow","description":"shadow-only unified DB read; legacy JSON+probe remains authoritative","created_at_ms":1797939951333,"updated_at_ms":1797939951935,"metadata_json":"{}"},{"key":"smoke.shadow-exit","type":"ops","owner":"lane-smoke","default_value":"off","status":"off","expires_at_ms":1798847999999,"cleanup_lane":"flag-cleanup","cleanup_pointer":"PLAN#flag-cleanup:smoke.shadow-exit","description":"","created_at_ms":1797939952320,"updated_at_ms":1797939952718,"metadata_json":"{}"}],"metrics":{"now_ms":1797939961814,"total":2,"live":2,"active":1,"expired":0,"cleanup_pending":0,"by_status":{"off":1,"shadow":1},"by_type":{"ops":1,"release":1}}}
```

## 5. 全流程资源、缺失路径与 PLAN 欠账

- Git 隔离 clone `/work/bridge-flagrebase-7861-1797938710-6953`；session tmp
  `/tmp/trunk-flag-rebase-7861.7IoAPD`；构建工具链缓存均在 tmp/session 环境。
- 冒烟 DB 位于 session tmp：`flags`/`flag_events`/`deployments`/
  `metrics_samples`/`schema_migrations`；PLAN 与 `PLAN.lock` 同目录；dash 真
  HTTP 监听临时端口；认证文件 `0600` 且未在报告中输出口令。
- 缺失路径：clone 不存在时先核 `insteadOf`/broker 再重新隔离 clone；DB 不存在
  时只读命令先 stat 并失败、dash 返回 503、intake 返回 `ErrIntakeUnavailable`；
  PLAN 不存在时 `EnsureCleanupTask` 在锁内创建；二进制重建用 `go build ./cmd/bridge`。
- PLAN 欠账：冒烟只写隔离 PLAN，`dash-db-read-shadow` 的真实
  `PLAN#flag-cleanup:dash-db-read-shadow` 指针/到期日已有
  `docs/lifecycle-registry.md` 登记；cleanup 派发归 keeper，本 lane 未改生产
  PLAN。

## 6. 新问题节

- 新发现产品问题：无。
- 既有/环境观察（非本 lane 新问题）：并行整包跑 `internal/dash` 时偶发
  `TestTwoPassiveDashboardsLeaveStateUntouched` 因 relay 观测 stale 对账降级；
  单独全包重跑 rc=0，与源 lane 报告已记录的环境型 flake 一致。`FlagMetrics.Active`
  把 `shadow` 计入 active 的语义已在登记面清单澄清为“生命周期 active，不代表
  强制生效”，未改变既有测试语义。

## 7. 分支与自核

- 只推 `fix/trunk-flag-rebase-20261222`；不推 `beta`/`main`，不删分支。
- 基线与源：source `dacc5358` rebased onto beta `d40b9539`；实现/结算头
  `773c279e` 已随本分支推送，本报告提交随后推送。
- DONE 前用 `git ls-remote origin fix/trunk-flag-rebase-20261222` 自核远端头
  等于本分支 HEAD 且不同于 beta/source；未对 main/beta 直接推送。
- Marker: `TRUNK-FLAG-REBASE-DONE`.
