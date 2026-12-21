# Dash DB-read shadow (2026-12-21)

Branch: `fix/dash-db-read-shadow-20261221` (Wave A infrastructure; branch only,
no beta merge, no traffic cutover).
结算标记：`DASH-DB-READ-SHADOW-DONE`

## Result

- Shadow path implemented in `internal/dash/db_read_shadow.go`, exposed as
  `Snapshot.db_read_shadow` (`/api/state` and `/api/snapshot`) and logged as
  `dash: db-read-shadow applied=false ...`.
- Same-input compare covers pools `colab`, `kaggle`, `local` (常驻), metrics
  `components_total`, `components_online`, `sessions`, `live_sessions`, and
  freshness for `components`, `leases`, `sessions`, `events`.
- Missing DB/table/watermark/metric is `UNKNOWN` with nil value, never 0.
  Observed-empty (`source_observations.row_count=0`, revision > 0) is a real 0
  and can match. Legacy `sessions_status=no_data/error` is `UNKNOWN`.
- `applied=false`, `read_only=true` always; no authority switch is flipped and
  `out.Backends` / `out.Overview` remain legacy-derived.
- Read-only access uses `bridgedb.OpenPassiveReadOnly` (`mode=ro&immutable=1`)
  so shadow leaves the live state tree and `-wal`/`-shm` untouched.
- Exit contract embedded in every report: observation start `2026-12-21`,
  minimum 7 days, review `2026-12-28`, legacy retirement no later than
  `2027-01-04`; details in `docs/dash-db-read-shadow-20261221.md`.
- Lifecycle registry row `dash-db-read-shadow` added; validator rc=0.

## Failing-first fixture and tests

1. Red fixture first (before implementation):

```
cd /work/bridge-dashshadow-1703 && go test ./internal/dash -run TestDBReadShadow -count=1
# rc=1, undefined: buildDBReadShadowReport / DBReadShadowStatus...
```

Fixture models real double-caliber mismatch: legacy colab sessions=2 vs DB
active sessions=1; legacy local online=1 vs DB local components=1; kaggle
match; fresh watermarks age<=60s; plus missing DB/schema => all `UNKNOWN`,
observed empty => real 0 match, cold empty unobserved DB => `UNKNOWN`.

2. Green targeted tests:

```
cd /work/bridge-dashshadow-1703 && go test ./internal/dash -run 'TestDBReadShadow|TestCollectorSnapshotExposesShadow' -count=1
# rc=0
ok  	github.com/stickland1101/bridge/internal/dash	0.422s
```

3. Full affected-module gate (includes passive acceptance sidecar check):

```
cd /work/bridge-dashshadow-1703 && go test ./internal/dash ./internal/bridgedb ./cmd/bridge -count=1
# rc=0
ok  	github.com/stickland1101/bridge/internal/dash	28.181s
ok  	github.com/stickland1101/bridge/internal/bridgedb	6.462s
ok  	github.com/stickland1101/bridge/cmd/bridge	50.414s
```

4. Lifecycle registry validator:

```
cd /work/bridge-dashshadow-1703 && python3 scripts/validate-lifecycle-registry.py
# rc=0
GREEN registry=docs/lifecycle-registry.md rows=84 cap=38 dead-code=7 dual-write=10 kill-switch=11 shadow=10 workaround=8
```

## Module smoke: real binary start + real endpoint call

Build:

```
cd /work/bridge-dashshadow-1703 && go build -o /tmp/lane-dashshadow-1703/bridge ./cmd/bridge
# build_rc=0
```

Smoke script (real `bridge` binary; real `bridge dash` HTTP start; real
`/api/state?full=1` Basic-auth call; cold empty DB and real migrated/collected
DB; exact script is `/tmp/lane-dashshadow-1703/smoke/run_smoke.sh`):

```
/tmp/lane-dashshadow-1703/smoke/run_smoke.sh
# rc=0
```

Original rc lines from the run:

```
cold_migrate_rc=0
dash_cold_fetch_rc=0
cold_tests_rc=0
collect_rc=0
dash_real_fetch_rc=0
real_db_readonly_sha_unchanged=true
real_tests_rc=0
```

Cold empty DB (migrate schema v13, no collection watermarks) original shadow
log line (all pools UNKNOWN, DB values null, applied=false):

```
dash: db-read-shadow applied=false status=UNKNOWN colab=UNKNOWN components_online:UNKNOWN components_total:UNKNOWN live_sessions:UNKNOWN sessions:UNKNOWN fresh=UNKNOWN kaggle=UNKNOWN components_online:UNKNOWN components_total:UNKNOWN live_sessions:UNKNOWN sessions:UNKNOWN fresh=UNKNOWN local=UNKNOWN components_online:UNKNOWN components_total:UNKNOWN live_sessions:UNKNOWN sessions:UNKNOWN fresh=UNKNOWN
```

Real DB path: actual CLI `bridge db -db ... migrate` + `bridge db -db ...
collect-dash -once` produced `real.db` with schema v13 and observations
components=3, leases=3, sessions=3, events=7 (all fresh). Real dash process
read it via shadow; original log line:

```
dash: db-read-shadow applied=false status=diff colab=diff components_online:diff(legacy=0,db=2) components_total:diff(legacy=0,db=2) live_sessions:UNKNOWN sessions:UNKNOWN fresh=ok kaggle=UNKNOWN live_sessions:UNKNOWN sessions:UNKNOWN fresh=ok local=diff components_online:diff(legacy=0,db=1) components_total:diff(legacy=0,db=1) live_sessions:UNKNOWN sessions:diff(legacy=0,db=1) fresh=ok
```

Real endpoint JSON excerpt confirmed `"applied": false`, `"read_only": true`,
`"status": "diff"`, freshness sources `ok`, exit dates `2026-12-21` /
`2026-12-28` / `2027-01-04`. Read-only proof: SHA-256 before/after equal,
`real.db.writer.lock` only, no `-wal`/`-shm` created or changed:

```
real_db_sha_before=b87bed186558f4f7ac0f4fd3f8b85c8bb24cc9dd7b212d01d3c6226936da5f87
real_db_sha_after=b87bed186558f4f7ac0f4fd3f8b85c8bb24cc9dd7b212d01d3c6226936da5f87
real_db_readonly_sha_unchanged=true
```

Note: legacy probes were offline in this isolated smoke, so legacy cards/online
were 0 while the real DB collect rows had 2/1; this is a real double-caliber
difference, intentionally exercised as shadow-only (`applied=false`).

## 新问题节

- 会话中途网关中断导致隔离目录丢失 `.git`：按恢复包核查 `.bridge-preserve`
  manifest，`work.patch` / `untracked.txt` 均 0 字节（无未提交工作丢失），
  重新经 broker insteadOf clone beta@`402346e` 并恢复分支；未触碰 `/work/bridge`。
- 首次整包测试触发 `TestTwoPassiveDashboardsLeaveStateUntouched`：
  `mode=ro` 打开 live DB 仍会触碰 `-shm`。已新增
  `bridgedb.OpenPassiveReadOnly`（`mode=ro&immutable=1`）供 shadow 使用，
  复跑该测试与整包 rc=0。
- 原先发现的 `/tmp/lane-watchdog-1547/smoke/bridge.db` 已不在磁盘：没有伪造
  生产对账结果；改用真实二进制 `migrate` + `collect-dash -once` 生成真实
  schema/watermark 的 `real.db` 做只读对账，并验证 SHA 不变。生产实库 7 天
  观察仍为部署后的欠账（见 PLAN）。

## 全流程节（资源/缺失处理/欠账）

碰到/使用的资源：

- `/work/bridge-dashshadow-1703`：隔离 clone（beta@`402346e` →
  `fix/dash-db-read-shadow-20261221`），未改 `/work/bridge`。
- `/tmp/lane-dashshadow-1703/`：red/green/fulltest 日志、恢复目录
  `recovery/.bridge-preserve`、smoke 夹具/DB/脚本/状态 JSON。
- 本分支文件：`internal/dash/db_read_shadow.go`、
  `internal/dash/db_read_shadow_test.go`、`internal/dash/dash.go`、
  `internal/bridgedb/store.go`、`docs/dash-db-read-shadow-20261221.md`、
  `docs/lifecycle-registry.md`、`reports/dash-db-read-shadow-20261221.md`。
- 远端：仅经 broker insteadOf 推送本分支；未推 beta/main，未读/记录任何
  凭据值；未登录 GitHub 直连。
- 未触碰：生产 DB/state 路径、sibling lane clones、任何旧租约执行机制。

资源不存在/异常时怎么办：

- `/work` 缺失、主机 `hcss-ecs-47d5` 或无目标 git 仓 → Gate0 BLOCKED +
  `lane_notify blocked` 零写停（本次 Gate0 通过：hostname 非控制面、df 108G）。
- DB 文件缺失/空文件/schema 表缺失/`source_observations` 未观测 → shadow
  全部 `UNKNOWN` 且值为 `null`，绝不补 0；observed-empty (`row_count=0`) 才
  是真实 0。
- 生产实库候选消失 → 不伪造生产数字，使用真实 CLI 生成真实 DB 冒烟并在
  报告中标明范围；生产 7 天观察写入 PLAN 欠账。
- 真 DB 只读读取不得创建/修改 state tree（`mode=ro&immutable=1` 已验证
  passive acceptance 零 mutation 与 SHA 不变）。

PLAN 欠账（同步记录于 `/tmp/lane-dashshadow-1703/PLAN.md`）：

- 部署后在真实生产 `bridge.db` 上连续观察 shadow 至 2026-12-28，确认三池
  match、四源 freshness ok 且无未解释 diff/UNKNOWN（当前仅验证真实生成的
  DB 冒烟，未做生产 7 天观察）。
- 满足出口条件后另起审批变更显式接线读开关；本分支不切流。未达标
  2026-12-28 删除 shadow 路径；切流后 2027-01-04 前拆 legacy JSON+探活概览。
- 本次未跑全仓 `go test ./...`（仅受影响模块 + `cmd/bridge`）；整树门/CI 复跑。
- 如需在页面面板直接展示 shadow diff（当前 `/api/state` JSON + stderr 日志），
  另立只读 UI 小任务；不得改变 applied=false。
