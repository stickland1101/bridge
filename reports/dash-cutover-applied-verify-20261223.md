# Dash cutover applied/diff/timer fail-first verification（DASH-CUTOVER-APPLIED-VERIFY-DONE）

- Branch: `fix/dash-cutover-applied-verify-20261223`
- Marker: `DASH-CUTOVER-APPLIED-VERIFY-DONE`
- Settlement: settled pending merge（只推本支 fix 分支；合并后才算完成）
- Base: `main` = `12e81210`（隔离 clone 起点）；本支只新增验收脚本与本文档
- Predecessor evidence: `fix/dash-cutover-verify-20261223` @ `0ef17a52`（report-only，待 merge 批次）
- Context: `dash_snapshots` 真实行持续增长；本路不重复 writer 实现，只把 `applied` / shadow diff convergence / collect timer 三项仍为 UNKNOWN 的证据路径做成可复跑的 fail-first 脚本并附真实 rc。

## Gate0

| 项 | 证据 | 结论 |
| --- | --- | --- |
| Lease host | `hostname=89d8a1af1ec2`（12 位 hex 只记录，不作为沙箱证明；`workspace_info` control host `hcss-ecs-47d5`） | 记录 |
| `/work` 与目标仓 | `git -C /work/bridge rev-parse --show-toplevel` = `/work/bridge`；`main` = `3bd5903` | PASS |
| Remote + insteadOf | `origin` fetch/push = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp insteadOf` 含 GitHub/CNB 两类 rewrite | PASS |
| 磁盘 | `df -h /work /tmp` → overlay 108G，106G available（≥20G） | PASS |
| 隔离 clone | 经 broker `git clone --single-branch --branch main` 到 `/work/bridge-dashapplied`（rc=0，head `12e81210`）；会话临时目录 `/tmp/dashapplied-session`；未复用共享 checkout | PASS |

未匿名直连 `github.com`；凭据只由 capability broker/credential helper 提供，未写入日志/报告/提交；未使用 `--no-filter` / `--unshallow` / `--find-object`。

## 本路交付

新增 5 个文件（无生产代码改动）：

| 文件 | 作用 |
| --- | --- |
| `scripts/lib/dash_cutover_integrity.py` | 证据完整性门：shadow / marker / ledger 的严格 JSON、字段类型、状态枚举、0600 权限、密钥字段与坏行检查；malformed 一律 exit 2，不当作 PASS/FAIL/UNKNOWN 解释 |
| `scripts/lib/dash_cutover_fixture.sh` | 隔离 fixture：临时 HOME/state、真实 `bridge db collect-dash -once` 建库、真实 `bridge dash` 启动与 `/api/state` 读取；不触碰生产路径 |
| `scripts/verify-dash-cutover-applied.sh` | 断言显式切流开启后 `db_read_shadow.applied=true` 且有持久 marker；当前 RED |
| `scripts/verify-dash-shadow-diff-convergence.sh` | 断言存在可审计的 shadow ledger 且各 pool 收敛到 `match`；当前 RED |
| `scripts/verify-collect-dash-timer-solidify.sh` | 断言首选 systemd timer 形态可被 postdeploy acceptance / freshness verifier 校验；当前 RED |

## 真跑结果（raw sanitized rc）

构建（隔离 clone）：

```text
$ GOMAXPROCS=2 TMPDIR=/tmp/dashapplied-session go build -o /tmp/dashapplied-session/bridge ./cmd/bridge
BUILD_RC=0
```

### 1) applied=true

```text
$ BRIDGE_BIN=/tmp/dashapplied-session/bridge TMPDIR=/tmp/dashapplied-session \
    bash scripts/verify-dash-cutover-applied.sh
fixture_collect_rc=0 db=.../fixture/bridge.db
dash_started pid=36550 port=49053
shadow_integrity=OK applied=False read_only=True status=UNKNOWN pools=3
shadow_integrity_rc=0
$ DASH_DB_READ_NOW_DATE=2026-12-28 BRIDGE_DASH_DB_READ_ENABLE=1 bash scripts/dash-db-read-cutover-status.sh
state=enabled date=2026-12-28 enable=1 disabled=0
status_rc=0
marker_path=.../home/.local/state/bridge/dash-db-read-applied.json
marker_integrity=ABSENT (no writer/reader implemented)
GAP applied=False want true after explicit cutover enable; marker_exists=False
APPLIED_VERIFY_RC=1
```

结论：即使切流开关显式开启、状态 CLI 在复核日已是 `state=enabled`，真实 dash 的 `db_read_shadow.applied` 仍硬编码为 `false`，且没有持久 marker writer/reader。`applied=true` 仍为 **UNKNOWN（GAP）**，不是 PASS。

### 2) shadow diff convergence

```text
$ BRIDGE_BIN=/tmp/dashapplied-session/bridge TMPDIR=/tmp/dashapplied-session \
    bash scripts/verify-dash-shadow-diff-convergence.sh
shadow_integrity=OK applied=False read_only=True status=UNKNOWN pools=3
snapshot_status=UNKNOWN pools={"colab": "UNKNOWN", "kaggle": "UNKNOWN", "local": "UNKNOWN"}
window_stats=ABSENT (single snapshot only)
dash_exited_early rc=2
flag provided but not defined: -dash-db-read-shadow-ledger
GAP --dash-db-read-shadow-ledger not wired; dash_rc=2
ledger_integrity=ABSENT (no writer implemented)
GAP no persistent ledger at .../dash-db-read-shadow.jsonl; snapshot_status=UNKNOWN non_match={...}
DIFF_VERIFY_RC=1
```

结论：空 fixture 下三池如实为 `UNKNOWN`（没有把缺失观测猜成 0），但当前只有内存快照 + stderr 节流摘要，没有逐轮 ledger、窗口统计或读取 CLI，7 天 diff 收敛无法回放/审计。仍为 **UNKNOWN（GAP）**。

### 3) collect timer solidification

```text
$ TMPDIR=/tmp/dashapplied-session bash scripts/verify-collect-dash-timer-solidify.sh
python3 deploy/test_collect_dash_cron_install.py
Ran 19 tests in 11.301s
OK
installer_test_rc=0
$ bash deploy/collect-dash-cron/install.sh --ensure --systemd-dir .../systemd --log ... --no-activate
已确保（unit 已写入）：.../systemd
systemd_install_rc=0
unit_integrity=OK timer_keys=6 service_ExecStart_single=1
unit_integrity_rc=0
$ bash deploy/collect-dash-cron/install.sh --check --systemd-dir .../systemd
installed: .../bridge-collect-dash.{service,timer}（与仓库源一致）
Failed to connect to bus: No medium found
timer 未 active：bridge-collect-dash.timer（先 --ensure 激活）
install_check_rc=1
$ bash scripts/acceptance-dash-collect-postdeploy-20261221.sh --systemd-dir .../systemd --db .../no-such.db
unknown argument: --systemd-dir
postdeploy_timer_rc=64
GAP acceptance has no --systemd-dir (rc=64)
$ python3 scripts/verify-collect-cron-freshness.py --systemd-dir .../systemd --db .../no-such.db
verify-collect-cron-freshness.py: error: unrecognized arguments: --systemd-dir ...
freshness_timer_rc=2
GAP freshness verifier has no --systemd-dir (rc=2)
production_scheduler_state=UNKNOWN (lease cannot read the host timer/cron)
TIMER_VERIFY_RC=1
```

结论：仓库形态与隔离安装 PASS，unit 完整性 PASS；`install.sh --check` 在 lease 内因无 systemd bus 如实 rc=1（不冒充 active）。两个 postdeploy 验收入口仍只支持 cron 形态，timer 形态证据链不完整；生产调度实况 **UNKNOWN**。

## Malformed 证据先做 integrity 核查

```text
$ python3 scripts/lib/dash_cutover_integrity.py shadow bad.json
INTEGRITY_FAIL: malformed JSON ...: Expecting property name enclosed in double quotes ...
malformed_shadow_rc=2
$ chmod 0644 marker.json; python3 scripts/lib/dash_cutover_integrity.py marker marker.json
INTEGRITY_FAIL: marker mode 0644 is group/world accessible (want 0600)
marker_mode_rc=2
$ chmod 0600 marker.json; python3 scripts/lib/dash_cutover_integrity.py marker marker.json
marker_integrity=OK applied=True reason=enabled
marker_ok_rc=0
$ python3 scripts/lib/dash_cutover_integrity.py ledger bad-ledger.jsonl
INTEGRITY_FAIL: ledger line 2 applied != false
ledger_bad_rc=2
```

## 相关测试

```text
$ GOMAXPROCS=2 TMPDIR=/tmp/dashapplied-session go test -count=1 \
    -run 'TestDBReadShadow|TestDashDBReadCutover|TestCollectorSnapshotExposesShadow|TestUnifiedDashDomainsNeedExplicitReadSwitch' \
    ./internal/dash
ok  github.com/stickland1101/bridge/internal/dash  1.578s
TEST_RC=0
```

## 冒烟节

| 模块 | 确切命令 | 结果原文（脱敏） |
| --- | --- | --- |
| 构建 | `go build -o /tmp/dashapplied-session/bridge ./cmd/bridge` | `BUILD_RC=0` |
| applied 核验（真实 dash + HTTP） | `BRIDGE_BIN=... bash scripts/verify-dash-cutover-applied.sh` | `shadow_integrity=OK applied=False read_only=True status=UNKNOWN pools=3`；`APPLIED_VERIFY_RC=1`（GAP） |
| diff convergence 核验（真实 dash + ledger flag） | `BRIDGE_BIN=... bash scripts/verify-dash-shadow-diff-convergence.sh` | `snapshot_status=UNKNOWN`；`flag provided but not defined: -dash-db-read-shadow-ledger`；`DIFF_VERIFY_RC=1`（GAP） |
| timer 固化核验（真实 installer + 两个 verifier） | `bash scripts/verify-collect-dash-timer-solidify.sh` | `Ran 19 tests ... OK`；`systemd_install_rc=0`；`unit_integrity=OK`；`postdeploy_timer_rc=64`；`freshness_timer_rc=2`；`TIMER_VERIFY_RC=1`（GAP） |
| 完整性负面用例 | `python3 scripts/lib/dash_cutover_integrity.py ...`（见上） | malformed shadow / 0644 marker / bad ledger 均 `rc=2`；合法 marker `rc=0` |
| dash 定向测试 | `go test ... ./internal/dash`（见上） | `ok ... 1.578s`，`rc=0` |

## 登记面清单

| 面 | 结论 | 理由 |
| --- | --- | --- |
| registry | 无新增 | 未新增运行时 env/kill-switch/dual-write/shadow/workaround；本支只加验收脚本，不改生产行为 |
| env | 无新增 | 脚本只读取既有 `BRIDGE_BIN`/`TMPDIR`；marker/ledger 路径是未来接线约定，当前未实现 |
| 双写面 | 无 | 未改任何 writer/reader 或 DB 写路径 |
| 冲突面 | 无文件重叠 | 本支 5 个新文件与 `fix/dash-cutover-verify-20261223`（仅 report）、`fix/collect-dash-cron-solidify-20261223`（部署/registry/report 等）均不同名；不声称与所有在飞分支无冲突 |
| schema | 无 | 无 migration/表变更，`CurrentSchemaVersion` 不变 |

## 新问题

无新增问题。三项缺口（`applied` 无持久 marker、shadow 无持久 ledger、postdeploy/freshness 不识别 systemd timer）均为前序报告已列，本路用真实 rc 复现并固化；未发现新的生产代码缺陷。

## 自核

推送后以 `git ls-remote origin refs/heads/fix/dash-cutover-applied-verify-20261223` 与 `lane_notify(kind=done)` 为准；报告无法自包含自身提交后的最终 SHA。
