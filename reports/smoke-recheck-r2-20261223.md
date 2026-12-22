# Smoke recheck R2 (20261223) — settlement

- Lane: `fix/smoke-recheck-r2-20261223`
- Marker: `SMOKE-RECHECK-R2-DONE`
- Status: **已结算待合**（供 merge 批入队；合入后才算完成）
- 未改任何源支，未合 `beta`，只推本 fix 支。

## Gate0

| 条件 | 证据 | 结论 |
|---|---|---|
| 落租约宿主 | 最终租约 `hostname` = `65c39ba10189`。12 位 hex 主机名不能单独证明沙箱；隔离性以下面的独立 clone/目录为据。 | PASS |
| `/work/bridge` 是 git 仓 | `git rev-parse --is-inside-work-tree` → `true` | PASS |
| remote 经 insteadOf 指向 broker | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`url.https://code.stickland.top/.../github/.insteadof https://github.com/` 存在 | PASS |
| df >= 20G | `df -Pk /work` → 约 103 GiB available | PASS |
| 隔离、非共享 checkout | broker clone 到 `/work/bridge-smoker2`；各支 worktree 在 `/work/bridge-smoker2-worktrees/`；会话临时目录 `/tmp/smoker2-session`；未复用 `/work/bridge` 工作树 | PASS |

凭据经 capability broker（credential helper），未写入日志或本报告。

## 四支头与独有提交

以 `origin/main` 为基线（`git merge-base origin/main origin/<branch>`）：

| 支 | 声明头 | 实测头 | 独有提交数 |
|---|---|---|---|
| 8096 `fix/disk-retention-enable-gate-20261223` | `41fe011` | `41fe011ef837c37e2e0b9a90ec788384d2313077` | 3 |
| 8098 `fix/spawn-orphan-rate-s0-20261223` | `856358a` | `856358a046d6168cf6304746414794903a26fef6` | 2 |
| 8102 `fix/cred-canary-successor-verify-20261223` | `e11d84b` | `e11d84b45d16e352fe05ea25b4606c449be72d1b` | 1 |
| 8090 `fix/dash-cutover-applied-verify-20261223` | `afc2b05` | `afc2b05883025d69fd1ab660dc84bad85b54fd99` | 2 |

最终结算前以 `git ls-remote origin refs/heads/<branch>` 复核，四支头均未变。

## 判定（供 merge 批）

| 支 | 判定 | 说明 |
|---|---|---|
| 8096 disk-retention | **PASS** | 全量验收驱动 `ACCEPT_RC=0`：apply/escape 零写、backups 迁移门、telemetry 真实调用、watermark true-line + consumer 全 PASS。 |
| 8098 spawn-orphan | **PASS（target 口径）** | `--target` 全 PASS rc=0；`--self-test` 按设计 fail-first rc=1（当前坏形态）；空库如实 UNKNOWN、绝不渲染 0%。生产三率仍未被本支修复，属 probe/report 支。 |
| 8102 cred-canary-successor | **UNKNOWN** | 纯报告支：只新增 `reports/cred-canary-successor-verify-20261223.md`，无修改模块可冒烟；报告引用的 gate 脚本不在该树。报告自身记录 live gate FAIL（13 checks / 12 failed，direct route 缺失），是 blocker 证据，不是已修复。 |
| 8090 dash-cutover-applied | **UNKNOWN** | 三支核验脚本均真跑且与报告一致：`applied` 仍 false、shadow ledger 未接线、timer postdeploy 路径不完整，三脚本均 rc=1；定向 Go 测试 rc=0。底层 applied/diff/timer 仍为 GAP/UNKNOWN。 |

## 冒烟节

结果原文已脱敏；`rc` 为真实退出码。

| 模块 | 确切命令（cwd） | 结果原文 / rc |
|---|---|---|
| 8096 telemetry rotation + 全量验收 | `bash scripts/acceptance/disk-retention-enable-gate-20261223/run.sh`（disk worktree） | `GATE0 ... PASS`；全部 `CASE ... PASS`；`SMOKE telemetry-rotation rc=0 TELEMETRY_SMOKE_OK records=4 rotated=4 corruption=detected`；`TEST internal/telemetry rc=0 ok ... 0.041s`；`ACCEPT_RC=0` |
| 8098 三率 probe | `go build -o /tmp/smoker2-session/bridge-spawn ./cmd/bridge`；`BRIDGE_BIN=... bash scripts/acceptance/spawn-orphan-rate-s0-20261223/run.sh --self-test` | `BUILD_RC=0`；`SUMMARY pass=9 fail=4 unknown=0 overall=FAIL rc=1`（fail-first，含 `rate.orphan 3/11 rate=0.2727`） |
| 8098 target 形态 | `BRIDGE_BIN=... bash scripts/acceptance/spawn-orphan-rate-s0-20261223/run.sh --target` | `SUMMARY pass=13 fail=0 unknown=0 overall=PASS rc=0` |
| 8098 空库不得 0% | `BRIDGE_BIN=... bash scripts/acceptance/spawn-orphan-rate-s0-20261223/run.sh --db <migrated-empty.db>` | `UNKNOWN rate.orphan 0/0 denominator=0 (missing source, not 0%)`；`SUMMARY pass=5 fail=0 unknown=5 overall=FAIL rc=1` |
| 8102 纯报告 | `git diff --name-only $(git merge-base origin/main HEAD) HEAD`；`ls scripts/cred-direct-canary-final-gate.py scripts/test-cred-direct-canary-final-gate.py` | 仅 `reports/cred-canary-successor-verify-20261223.md`；两个脚本均 `No such file or directory`。**无冒烟**（无修改模块，报告引用的 CLI 不在该树） |
| 8090 applied 核验 | `BRIDGE_BIN=/tmp/smoker2-session/bridge-dash bash scripts/verify-dash-cutover-applied.sh`（dash worktree） | `shadow_integrity=OK applied=False read_only=True status=UNKNOWN pools=3`；`marker_integrity=ABSENT`；`GAP applied=False want true`；`APPLIED_VERIFY_RC=1` |
| 8090 diff 收敛核验 | `BRIDGE_BIN=... bash scripts/verify-dash-shadow-diff-convergence.sh` | `snapshot_status=UNKNOWN pools={"colab": "UNKNOWN", "kaggle": "UNKNOWN", "local": "UNKNOWN"}`；`flag provided but not defined: -dash-db-read-shadow-ledger`；`GAP ... dash_rc=2`；`DIFF_VERIFY_RC=1` |
| 8090 timer 固化核验 | `TMPDIR=/tmp/smoker2-session bash scripts/verify-collect-dash-timer-solidify.sh` | `Ran 19 tests ...`；`installer_test_rc=0`；`systemd_install_rc=0`；`unit_integrity=OK timer_keys=6 service_ExecStart_single=1`；`install_check_rc=1`（租约内无 systemd bus，如实不冒充 active）；`postdeploy_timer_rc=64`；`freshness_timer_rc=2`；`production_scheduler_state=UNKNOWN`；`TIMER_VERIFY_RC=1` |
| 8090 dash 定向测试 | `GOMAXPROCS=2 TMPDIR=/tmp/smoker2-session go test -count=1 -run 'TestDBReadShadow\|TestDashDBReadCutover\|TestCollectorSnapshotExposesShadow\|TestUnifiedDashDomainsNeedExplicitReadSwitch' ./internal/dash` | `ok github.com/stickland1101/bridge/internal/dash 2.667s`；`TEST_RC=0` |

## 登记面清单节

| 面 | 是否有改动 | 说明 |
|---|---|---|
| registry | 无 | 四支未改 registry。 |
| env | 无 | 未新增生产 env 契约；脚本只读既有 `BRIDGE_BIN`/`TMPDIR`/`DASH_*`/`BRIDGE_DASH_DB_READ_*` 约定。 |
| 双写面 | 无 | 未改双写路径；dash 支只新增核验脚本。 |
| 冲突面 | 无 | 四支改动文件互不重叠（telemetry / spawn 脚本 / cred 报告 / dash 脚本与报告）。 |
| schema / migration | 无 | 未改数据库 schema 或 migration。 |

理由：8096 只改 telemetry rotation 错误处理与验收；8098/8090 为验收脚本；8102 仅报告。

## 新问题节

无。8090 的 applied/ledger/timer GAP 与 8102 的 direct-route 缺失均为各支报告已记录的既存问题，本次复核未发现新问题。

## 结算

- 四支头与任务给定短 SHA 一致，独有提交已核。
- 未改源支、未合 `beta`、未删任何分支。
- 结论：**已结算待合**。建议 merge 批按 8096 PASS、8098 probe PASS、8102/8090 UNKNOWN（带 GAP）入队；8102/8090 不得当作已修复。
