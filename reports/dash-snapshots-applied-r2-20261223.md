# dash applied R2 — applied/diff/timer 单一切面（DASH-SNAPSHOTS-APPLIED-R2-DONE）

- Branch: `fix/dash-snapshots-applied-r2-20261223`
- Repo: `bridge`；隔离目录 `/work/bridge-dashapplied2`；会话临时目录 `/tmp/lane-dashapplied2-49851`
- Base: `origin/fix/dash-cutover-verify-r2-20261223` @ `72df66d4`（8153 cutover-r2；含 `a9965c0a` timer-solidify lineage）
- Predecessor: `origin/fix/dash-applied-diff-reconcile-20261223` @ `79463c0c`（8134 applied/diff reconcile）
- Marker: `DASH-SNAPSHOTS-APPLIED-R2-DONE`
- Settlement: settled pending merge（只推本支 fix 分支；合并后才算完成）
- 任务背景（仅背景，不在本租约实测）：生产 `dash_snapshots` 267 真行增长（06:35 核）；本轮只做 applied/diff/timer 一个切面，UNKNOWN 不报 PASS。

## 0. Gate0 正面落点

| 检查 | 证据 | 结论 |
| --- | --- | --- |
| 租约宿主 | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；`BRIDGE_CRED_URL=https://code.stickland.top/v1/cred`；`hostname=07b3821ddae3` 只是 12 位 hex，不单独当沙箱证明 | PASS（租约 env + broker） |
| `/work` 与目标仓 | `git -C /work/bridge rev-parse --is-inside-work-tree` = `true`；`/work/bridge` 是既有 checkout | PASS |
| Remote + insteadOf | `git config --get-regexp '^url\..*\.insteadof$'` 含 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` 四类 broker rewrite；隔离 clone 的 raw `remote.origin.url=https://github.com/stickland1101/bridge.git`，`git remote get-url origin` 实际展开为 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | PASS |
| 磁盘 | `df -h /work` → `overlay 108G 3.8G 104G 4%`（available ≥20G） | PASS |
| 隔离 checkout | 新建独立 clone `/work/bridge-dashapplied2`（broker rewrite，rc=0）；`/tmp/lane-dashapplied2-49851` 为会话专属临时目录；未向共享 `/work/bridge` 写入 | PASS |
| 凭据 | 只用 broker rewrite 与本机 credential helper；日志/报告/提交无凭据值；未匿名直连 github.com 私仓 | PASS |

## 1. Fail-first（先失败，再修复）

基线是本支起点 `72df66d4`（已含 cutover-r2/timer lineage）。新增的两个断言在未加固代码上真实 RED：

```text
$ cd /work/bridge-dashapplied2
$ GOMAXPROCS=2 TMPDIR=/tmp/lane-dashapplied2-49851 \
    go test ./internal/dash \
    -run 'TestShadowStatusNeverPassesEmptyObservations|TestDBReadShadowUnattributedSessionIsUnknown' -count=1

--- FAIL: TestShadowStatusNeverPassesEmptyObservations (0.00s)
    db_read_applied_r2_test.go:17: empty freshness=ok want UNKNOWN
--- FAIL: TestDBReadShadowUnattributedSessionIsUnknown (0.18s)
    db_read_applied_r2_test.go:57: pool colab sessions={Legacy:0x3a2a3a437840 DB:0x3a2a3a437848 Delta:0x3a2a3a437850 Status:diff Detail:}, want UNKNOWN unattributed
FAIL
FAIL	github.com/stickland1101/bridge/internal/dash	0.203s
RED_RC=1
```

修复后同一命令：

```text
=== RUN   TestShadowStatusNeverPassesEmptyObservations
--- PASS: TestShadowStatusNeverPassesEmptyObservations (0.00s)
=== RUN   TestDBReadShadowUnattributedSessionIsUnknown
--- PASS: TestDBReadShadowUnattributedSessionIsUnknown (0.09s)
PASS
ok  	github.com/stickland1101/bridge/internal/dash	0.113s
GREEN_RC=0
```

判读：空 freshness / 空 per-pool metrics 原先落到 `ok` / `match`；无法归属的 live DB session 原先被静默丢弃（或落到 device 归因），都可能让池子看起来是绿的。现在两者都显式 UNKNOWN，未被猜成 0 或 PASS。

## 2. 改动（最小修复）

| 文件 | 改动 |
| --- | --- |
| `internal/dash/db_read_shadow.go` | `shadowFreshness`：无 source 时初始 UNKNOWN，有 source 才从 `ok` 起算；`aggregateShadowPoolStatus`：空 metrics 返回 UNKNOWN；新增 `shadowSessionPool`（不走 `overviewPoolOf` 的 device 兜底）；无法归属的 live session 计入 `unattributedSessions`，并把 `sessions`/`live_sessions` 两个指标标为 UNKNOWN + `unattributed=N` |
| `internal/dash/db_read_applied_r2_test.go`（新） | 空观测不 PASS、未归属 session 必须 UNKNOWN、pool 归因（配置优先、名称回退、未知不归因） |

与 8134 分支的关系：8134 的 `db_read_applied.go` 与本支 base 的 `db_read_cutover.go` 都实现 marker/ledger，合并会产生重复符号与两个 writer。本支 base 的实现更严格（flock、malformed marker fail-closed、rollback 清除 marker、ledger 单调且 `applied=false`），因此本支只移植 8134 的 UNKNOWN 加固，不合并其重复 marker/ledger 文件。

## 3. 相关测试（确切命令 / rc）

```text
$ GOMAXPROCS=2 TMPDIR=/tmp/lane-dashapplied2-49851 go test ./internal/dash -count=1
ok  	github.com/stickland1101/bridge/internal/dash	19.168s
FULL_DASH_RC=0

$ GOMAXPROCS=2 go test ./internal/dash \
    -run 'DBRead|DashDBRead|CollectorSnapshotExposesApplied|Shadow' -count=1
ok  	github.com/stickland1101/bridge/internal/dash	0.604s
RC=0

$ GOMAXPROCS=2 go vet ./internal/dash
VET_RC=0

$ GOMAXPROCS=2 go test ./cmd/bridge -run 'DashDeploy|DashTasks|ControlCompose' -count=1
ok  	github.com/stickland1101/bridge/cmd/bridge	0.054s
CMD_DASH_RC=0

$ python3 deploy/test_collect_dash_cron_install.py
Ran 21 tests in 2.028s
OK
CRON_TEST_RC=0

$ python3 deploy/test_deploy_agent.py
Ran 22 tests in 3.456s
OK
DEPLOY_AGENT_RC=0

$ python3 deploy/generate_container_spec.py --check
container spec up to date: 13 services
CONTAINER_SPEC_RC=0

$ python3 scripts/validate-lifecycle-registry.py
GREEN registry=docs/lifecycle-registry.md rows=110 cap=42 dead-code=7 dual-write=15 kill-switch=23 shadow=15 workaround=8
REGISTRY_RC=0

$ gofmt -l internal/dash/db_read_shadow.go internal/dash/db_read_applied_r2_test.go
（空）
$ git diff --check
（空，rc=0）
```

## 4. 冒烟（模块 / 确切命令 / 结果原文脱敏 rc）

二进制：`GOMAXPROCS=2 go build -o /tmp/lane-dashapplied2-49851/bridge-r2 ./cmd/bridge` → `BUILD_RC=0`。所有冒烟均在隔离 fixture / 临时目录，未改生产配置、未部署、未重启服务。

### 4.1 Module: applied cutover（`bridge dash` + `/api/state` + marker + rollback）

```text
$ BRIDGE_BIN=/tmp/lane-dashapplied2-49851/bridge-r2 bash scripts/verify-dash-cutover-applied.sh

fixture_collect_rc=0 db=/tmp/lane-dashapplied2-49851/dash-applied-verify-uLkkb2/fixture/bridge.db
dash_started pid=60606 port=57407
shadow_integrity=OK applied=True read_only=True status=match pools=3
shadow_integrity_rc=0
bad_date=not-a-date rc=0 state=shadow_window_until_2026-12-28 date=invalid enable=1 disabled=0
bad_date=9999-99-99 rc=0 state=shadow_window_until_2026-12-28 date=invalid enable=1 disabled=0
bad_date=2026-02-30 rc=0 state=shadow_window_until_2026-12-28 date=invalid enable=1 disabled=0
bad_date=2026-12-28x rc=0 state=shadow_window_until_2026-12-28 date=invalid enable=1 disabled=0
pre_review_rc=1 state=shadow_window_until_2026-12-28 date=2026-12-27 enable=1 disabled=0
rollback_rc=1 state=rollback_disabled date=2026-12-28 enable=1 disabled=1
state=enabled date=2026-12-28 enable=1 disabled=0
status_rc=0
marker_path=/tmp/lane-dashapplied2-49851/dash-applied-verify-uLkkb2/home/.local/state/bridge/dash-db-read-applied.json
marker_integrity=OK applied=True reason=enabled
marker_integrity_rc=0
PASS applied=true and marker present
dash_started pid=60700 port=44407
PASS rollback applied=false reason=rollback_disabled
APPLIED_VERIFY_RC=0
APPLIED_R2_RC=0
```

### 4.2 Module: shadow diff convergence + persistent ledger

```text
$ BRIDGE_BIN=/tmp/lane-dashapplied2-49851/bridge-r2 bash scripts/verify-dash-shadow-diff-convergence.sh

fixture_collect_rc=0 db=/tmp/lane-dashapplied2-49851/dash-diff-verify-JqZKsx/fixture/bridge.db
dash_started pid=60754 port=39057
shadow_integrity=OK applied=False read_only=True status=match pools=3
snapshot_status=match pools={"colab": "match", "kaggle": "match", "local": "match"}
dash_started pid=60774 port=38423
unexpected: ledger flag accepted
ledger_integrity=OK rows=1
ledger_integrity_rc=0
window_stats rows=1 ts_first=1797980004806 ts_last=1797980004806 statuses=['match'] all_match=True
PASS shadow converged to match
DIFF_VERIFY_RC=0
DIFF_R2_RC=0
```

注：`unexpected: ledger flag accepted` 是前序脚本在 ledger 未接线时的旧文案；现在 flag 已接线，脚本随后仍真实校验 ledger（rows=1）与三池收敛，故不是产品 FAIL。

### 4.3 Module: collect-dash timer / compose

```text
$ BRIDGE_BIN=/tmp/lane-dashapplied2-49851/bridge-r2 bash scripts/verify-collect-dash-timer-solidify.sh

Ran 21 tests in 1.365s
OK
installer_test_rc=0
systemd_install_rc=0
bridge-collect-dash.service
bridge-collect-dash.timer
unit_integrity=OK timer_keys=6 service_ExecStart_single=1
unit_integrity_rc=0
installed: /tmp/lane-dashapplied2-49851/collect-timer-verify-BeDMu1/systemd/bridge-collect-dash.{service,timer}（与仓库源一致）
Failed to connect to bus: No medium found
timer 未 active：bridge-collect-dash.timer（先 --ensure 激活）
install_check_rc=1
PASS    systemd.bridge-collect-dash.service bridge-collect-dash.service matches repo source
PASS    systemd.bridge-collect-dash.timer bridge-collect-dash.timer matches repo source
UNKNOWN db.present                     /tmp/lane-dashapplied2-49851/collect-timer-verify-BeDMu1/no-such.db absent (not deployed/accessible here)
UNKNOWN dash.api                       --dash-url not given
SUMMARY pass=2 fail=0 unknown=2
postdeploy_timer_rc=2
leases: no_data rows=- observed_rows=- revision=- age=-
sessions: no_data rows=- observed_rows=- revision=- age=-
events: no_data rows=- observed_rows=- revision=- age=-
supply(keeper): no_data table=pool_watermark rows=- age=-
RESULT: FAIL
freshness_timer_rc=1
production_scheduler_state=UNKNOWN (lease cannot read the host timer/cron)
TIMER_VERIFY_RC=0
TIMER_R2_RC=0
```

判读：仓库 unit 形态、隔离安装、unit 完整性 PASS；租约内无 systemd bus，active 状态与生产调度实况保持 UNKNOWN，不冒充 PASS。`RESULT: FAIL` 是对不存在的 DB 的诚实 no_data 结果，不是被改写成 PASS。

### 4.4 Module: dash_snapshots 真实行增长（背景交叉验证）

结果原文（节选；长 payload / UUID 用 … 省略，字段名与状态保留）：

```text
$ BRIDGE_BIN=/tmp/lane-dashapplied2-49851/bridge-r2 bash scripts/dash-snapshots-realrows-coldstart-smoke.sh

db_before=ABSENT
collect_round_1_rc=0
count backends=2
count leases=2
count sessions=1
count events=3
count source_observations=4
count dash_snapshots=1
reader dash_snapshots={"age_s": 0, ..., "status": "ok", "total": 1}
collect_round_2_rc=0
count_after_round2 dash_snapshots=2
collect_round_off_rc=0
kill_switch backends=2 dash_snapshots=0
kill_switch_reader={"status": "no_data"}
stale_reader={"age_s": 1800, ..., "status": "stale"}
missing_db_reader={"status": "no_data"}
RESULT=PASS dash_snapshots_realrows_coldstart
SNAP_SMOKE_RC=0
```

判读：隔离冷启下真实 collect 入口让 `dash_snapshots` 0→1→2 行增长，kill switch 只停 snapshot 行。生产 267 行增长只能在生产 DB 复核，本租约无该 DB，**生产行数 UNKNOWN，不冒充本路实测**。

## 5. 登记面清单

| 面 | 结论 | 理由 |
| --- | --- | --- |
| registry | 本支 delta 无新增 | 只改既有 shadow 读侧判定与测试；base 已登记 marker/ledger/timer 相关 env/dual-write/kill-switch。`validate-lifecycle-registry.py` GREEN rows=110 |
| env | 无新增 | 未新增或修改 env；沿用 base 的 `BRIDGE_DASH_DB_READ_MARKER`、`BRIDGE_DASH_DB_READ_SHADOW_LEDGER`、`DASH_DB_READ_NOW_DATE`、`BRIDGE_DASH_DB_READ_ENABLE/DISABLED` |
| 双写面 | 无 | 本支 delta 只改读侧 UNKNOWN 分类；不改 DB writer、marker/ledger 写路径。base 的 marker/ledger 是 sidecar 文件（marker 0600 + flock + 原子 rename；ledger append-only 且 `applied=false`），不是 bridge.db 双写 |
| 冲突面 | 有潜在冲突 | 与 `fix/dash-applied-diff-reconcile-20261223` 在 `internal/dash/db_read_shadow.go` 有同源 hunk（本支只移植 UNKNOWN 加固）；其 `db_read_applied.go` 未合并以避免重复 marker/ledger writer。与其它在飞 dash 支不声称无冲突 |
| schema | 无 | 无 migration、无表变更，`CurrentSchemaVersion` 不变 |

## 6. 新问题

无新增阻塞产品缺陷。生产侧 applied/diff/timer 实况、生产 `dash_snapshots` 267 行增长、8090 监听与宿主 timer 均在本租约不可证，保持 **UNKNOWN**，不报 PASS。4.2 中的旧文案 `unexpected: ledger flag accepted` 已在前序脚本存在，本支未扩大范围修改脚本，后续 ledger 校验与收敛断言均通过。

## 7. 自核

- 只推本支 `fix/dash-snapshots-applied-r2-20261223`，未推 main/beta，未删分支。
- 未修改生产配置、未部署或重启任何服务；所有冒烟在隔离 fixture/临时目录。
- 未使用 `--no-filter` / `--unshallow` / `--find-object`。
- 推送后以 `git ls-remote origin refs/heads/fix/dash-snapshots-applied-r2-20261223` 与 `lane_notify(kind=done)` 为准；本报告无法自包含自身提交后的最终 SHA。

DASH-SNAPSHOTS-APPLIED-R2-DONE
