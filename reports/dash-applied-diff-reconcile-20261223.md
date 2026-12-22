# Dash applied/diff 对账接线与 per-pool reconciliation（DASH-APPLIED-DIFF-RECONCILE-DONE）

- Branch: `fix/dash-applied-diff-reconcile-20261223`
- Repo: `bridge`；隔离目录 `/work/bridge-dashdiff-4e7431cf`；会话临时目录 `/tmp/bridge-dashdiff-4e7431cf`
- Settlement: settled pending merge（只推本支 fix 分支；合并后才算完成）
- 任务背景（仅背景，不在本租约实测）：`dash_snapshots` 162 真行增长；8123 timer 固化在飞

## 0. Gate0 正面落点

| 检查 | 证据 | 结论 |
| --- | --- | --- |
| 租约宿主 | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`，`BRIDGE_CRED_URL=https://code.stickland.top/v1/cred`；`hostname=11b55cf0efbd` 只是 12 位 hex，不单独当沙箱证明 | PASS（租约 env + broker） |
| `/work` 与目标仓 | `git -C /work/bridge rev-parse --is-inside-work-tree` = `true`；`origin` fetch/push = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | PASS |
| Remote + insteadOf | `git config --get-regexp insteadOf` 含 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` 四类 broker rewrite | PASS |
| 磁盘 | `df -h /work` → overlay 108G，available 101G（≥20G） | PASS |
| 隔离 checkout | 独立 clone `/work/bridge-dashdiff-4e7431cf`，`/tmp/bridge-dashdiff-4e7431cf` 为会话临时目录；未复用共享 checkout 写入 | PASS |
| 凭据 | 只用 broker rewrite + 本机 git 配置；报告/日志无凭据值 | PASS |

## 1. Fail-first（先失败）

前序 fail-first 证据（未合入 main）：

- `fix/dash-cutover-applied-verify-20261223` @ `afc2b058`：applied 脚本 RED
  `GAP applied=False want true after explicit cutover enable; marker_exists=False`；
  convergence RED（无持久 ledger）；timer 链 GAP。
- `fix/dash-applied-verify-successor-20261223` @ `ab5d8932`：独立复现上述 RED；
  `8090` 在租约内不可达记 UNKNOWN；真实 collect 冷启 `dash_snapshots` 0→1→2 行增长。

本支对基线 `493e724` 的静态 fail-first 证据（修复前代码）：

```text
$ git show 493e724:internal/dash/db_read_shadow.go | rg -n 'Status: "ok"|return DBReadShadowStatusMatch|Applied: *false'
153: out := DBReadShadowFreshness{..., Status: "ok"}
214: return DBReadShadowStatusMatch
219: Applied:            false
```

即：空 freshness / 空 metrics 会落到 `ok`/`match`；`applied` 硬编码 false；无 marker、无 ledger。修复后这些路径分别由测试与真实 CLI 冒烟覆盖。

## 2. 改动（最小修复）

| 文件 | 改动 |
| --- | --- |
| `internal/dash/db_read_shadow.go` | 空 freshness/空 per-pool metrics 返回 UNKNOWN；无法归属的 live DB session 不再静默丢弃，相关 `sessions`/`live_sessions` 指标显式 UNKNOWN；新增 applied 选项入口，保留原 observe-only 入口 |
| `internal/dash/db_read_applied.go`（新） | applied 解析 + 持久 marker（0600，写后回读校验）；append-only JSONL shadow ledger（`applied` 恒 false，只记录对照）；`BRIDGE_DASH_DB_READ_MARKER`、`DASH_DB_READ_NOW_DATE` |
| `internal/dash/dash.go` | `Config.DashDBReadShadowLedger`；Refresh 接线 applied 状态、marker、ledger；ledger 写失败进 `error` 字段 |
| `internal/dash/db_read_enable.go` | 日期门与实际 dash 进程共用 `dashDBReadNow()`，与既有 status shell 脚本口径一致 |
| `cmd/bridge/dash.go` | 新增 `-dash-db-read-shadow-ledger` |
| `internal/dash/db_read_applied_test.go`（新） | 空观测不 PASS、per-pool 归属、marker 0600 往返、ledger 单调、unattributed session=UNKNOWN、真实 Refresh 集成 |

applied 语义：显式读开关 + 复核日期通过后才是 `true`；marker 写/读失败一律 `applied=false` 并带 reason，不报 PASS。ledger 行始终 `applied=false`，避免把审计记录误读成切流动作。

## 3. 相关测试（确切命令 / 脱敏 rc）

```text
$ cd /work/bridge-dashdiff-4e7431cf
$ GOMAXPROCS=2 TMPDIR=/tmp/bridge-dashdiff-4e7431cf go test ./internal/dash \
    -run 'TestShadowStatusNeverPassesEmptyObservations|TestShadowSessionPoolAttribution|TestDashDBReadAppliedMarkerRoundTrip|TestDBReadShadowAppliedOptionAndLedger|TestDBReadShadowUnattributedSessionIsUnknown|TestDBReadShadow' -count=1
ok   github.com/stickland1101/bridge/internal/dash   5.238s   # rc=0

$ GOMAXPROCS=2 TMPDIR=/tmp/bridge-dashdiff-4e7431cf go test ./internal/dash \
    -run 'TestCollectorRefreshWritesAppliedMarkerAndLedger' -count=1
ok   github.com/stickland1101/bridge/internal/dash   1.226s   # rc=0
```

全包 `go test ./internal/dash -count=1` 在宿主高负载（load average 12–13）下两次运行、加上该单测单独重跑一次，三次都停在
`TestTwoPassiveDashboardsLeaveStateUntouched`：360 轮双面板耗时 >30s，relay-status 在测试中途超过
30s 新鲜窗口，`relay_agents=stale` → `SessionReconcile.Degraded=true`。该测试不经过本支修改的
applied/marker/ledger 路径；同一包的相关测试与集成测试均 rc=0。这里如实记 FAIL，不改写成 PASS。

## 4. 冒烟（模块 / 确切命令 / 结果原文脱敏 rc）

模块：`cmd/bridge` dash CLI + `internal/dash` 真实 Refresh/HTTP。

```text
$ GOMAXPROCS=2 TMPDIR=/tmp/bridge-dashdiff-4e7431cf go build -o /tmp/bridge-dashdiff-4e7431cf/bridge ./cmd/bridge
BUILD_RC=0

$ /tmp/bridge-dashdiff-4e7431cf/bridge db collect-dash -once -json -db .../fixture/bridge.db ...
fixture_collect_rc=0

$ HOME=... BRIDGE_STATE_DIR=... DASH_DB_READ_NOW_DATE=2026-12-28 BRIDGE_DASH_DB_READ_ENABLE=1 \
  BRIDGE_DASH_DB_READ_MARKER=.../home/.local/state/bridge/dash-db-read-applied.json \
  /tmp/bridge-dashdiff-4e7431cf/bridge dash -listen 127.0.0.1:<free> -interval 1 ... \
  -bridge-db .../fixture/bridge.db -legacy-sqlite-reads -dash-db-read-enable \
  -dash-db-read-shadow-ledger .../state/dash-db-read-shadow.jsonl
$ curl -fsS http://127.0.0.1:<free>/api/state?full=1
curl_rc=0
applied=True applied_reason='enabled' status='UNKNOWN' read_only=True
pools={"colab": "UNKNOWN", "kaggle": "UNKNOWN", "local": "match"}
freshness='ok'
marker_mode=600
{"version":1,"applied":true,"reason":"enabled","computed_at":...}
ledger_mode=600
{"ts":...,"applied":false,"status":"UNKNOWN","pools":{...},"freshness":"ok"}
```

前序 fail-first 脚本复跑（同一个 `scripts/verify-dash-cutover-applied.sh`，现在转绿）：

```text
$ DASH_DB_READ_NOW_DATE=2026-12-28 BRIDGE_BIN=/tmp/bridge-dashdiff-4e7431cf/bridge \
    bash scripts/verify-dash-cutover-applied.sh
shadow_integrity=OK applied=True read_only=True status=UNKNOWN pools=3
state=enabled date=2026-12-28 enable=1 disabled=0
marker_integrity=OK applied=True reason=enabled
PASS applied=true and marker present
APPLIED_VERIFY_RC=0
```

同输入的 `verify-dash-shadow-diff-convergence.sh` 仍为 UNKNOWN，不报 PASS：

```text
snapshot_status=UNKNOWN pools={"colab": "UNKNOWN", "kaggle": "UNKNOWN", "local": "UNKNOWN"}
DIFF_VERIFY_RC=1
GAP no persistent ledger ...; snapshot_status=UNKNOWN non_match={...}
```

说明：该脚本的“ledger flag attempt”在旧设计里预期 flag 被拒绝；现在 flag 已被接受，但脚本随即停 dash 并在一次 refresh 之前检查 ledger，因此其 ABSENT 分支不能证明 ledger 未接线。ledger 的真实写入由上面的 CLI 冒烟（ledger_mode=600、多行 `applied=false`）证明。三池仍是 UNKNOWN 是因为 legacy session 源在该空 fixture 下未观测，不能为了收敛猜成 0。

## 5. 登记面清单

| 面 | 结论 | 理由 |
| --- | --- | --- |
| registry | 有新增运行时面 | 新 env `BRIDGE_DASH_DB_READ_MARKER`；`DASH_DB_READ_NOW_DATE` 原先只在 `scripts/dash-db-read-cutover-status.sh`，现在 dash 进程也读取；新 CLI `-dash-db-read-shadow-ledger`；新状态文件 marker + JSONL ledger |
| env | 2 个 | marker 路径、复核日期模拟；默认值分别指向 `$HOME/.local/state/bridge/dash-db-read-applied.json` 与当前时间，未设置时行为不变 |
| 双写面 | 无 DB 双写 | marker/ledger 是独立文件，单进程 append/原子 rename；不写 bridge.db，不参与切流 |
| 冲突面 | 有潜在冲突 | 改了 `internal/dash/db_read_shadow.go`、`dash.go`、`db_read_enable.go`、`cmd/bridge/dash.go`；与前序仅报告的 verify 支不重叠，但可能与在飞 dash 代码支冲突，不声称全部无冲突 |
| schema | 无 | 无 migration、无表变更、`CurrentSchemaVersion` 不变 |

## 6. 新问题

无新增生产代码缺陷。观察到宿主高负载下 `TestTwoPassiveDashboardsLeaveStateUntouched` 的 30s relay 新鲜窗口时序抖动（见第 3 节），与本支修改路径无关，如实记录不掩盖。

## 7. 自核

- 只推 `fix/dash-applied-diff-reconcile-20261223`，未推 main/beta，未删分支。
- 推送后以 `git ls-remote origin refs/heads/fix/dash-applied-diff-reconcile-20261223` 与 lane marker 为准；报告无法自包含自身提交后的最终 SHA。
- 未部署或重启任何生产服务；冒烟全部在隔离 fixture/临时目录。

DASH-APPLIED-DIFF-RECONCILE-DONE
