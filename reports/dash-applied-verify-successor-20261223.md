# Dash applied/diff/timer successor verification（DASH-APPLIED-VERIFY-SUCCESSOR-DONE）

- Branch: `fix/dash-applied-verify-successor-20261223`
- Base: `main` = `12e81210`（隔离 clone 起点；本支只新增本报告，无产品代码改动）
- Predecessor: `fix/dash-cutover-applied-verify-20261223` @ `afc2b058`（fail-first 脚本 + 报告，尚未合入 main）
- Marker: `DASH-APPLIED-VERIFY-SUCCESSOR-DONE`
- Settlement: settled pending merge（只推本支 fix 分支；合并后才算完成）
- 结论口径：`applied` / shadow diff convergence / 生产 timer 实况仍为 **UNKNOWN（GAP）**，不报 PASS。本路复核前序 RED 可复现，并补齐 `8090` 与真实 collect 冒烟证据；`8090` 在租约内不可达，只能记 UNKNOWN。

## 0. Gate0 正面落点

| 检查 | 证据 | 结论 |
| --- | --- | --- |
| 租约宿主 | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`，`BRIDGE_TRACE_ID=26212b46`；`workspace_info` 显示 control host `hcss-ecs-47d5`、remote_root `/work/bridge`、remote_home `/tmp`。`hostname=2d5ac45c732e` 是 12 位 hex，只记录，不作为沙箱证明。 | 记录 |
| `/work` 与目标仓 | `git -C /work/bridge rev-parse --show-toplevel` = `/work/bridge`；`/work/bridge/.git` 存在 | PASS |
| Remote + insteadOf | `origin` fetch/push = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp '^url\..*\.insteadof$'` 含 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` 四类 rewrite | PASS |
| 磁盘 | `df -h /work /tmp` → overlay 108G，可用 101G（≥20G） | PASS |
| 隔离目录 | 独立 clone `/work/bridge-dashapplied-9f3c2a`（`git clone --single-branch --branch main` 经 broker，rc=0，head `12e81210`）；会话临时目录 `/tmp/dashapplied-9f3c2a`；未复用共享 checkout | PASS |
| Git 版本 | `git version 2.43.0` | PASS |
| 生产 8090 / 生产 DB / 宿主 timer | 租约内 `127.0.0.1:8090` 无监听；无生产 `bridge.db`；无宿主 systemd/cron 视图 | UNKNOWN（不记 PASS） |

未匿名直连 `github.com`；凭据只由 capability broker / credential helper 提供，未读取、复制或写入日志/报告/提交；未使用 `--no-filter` / `--unshallow` / `--find-object`。

## 1. 本路与前序的关系

前序 `afc2b058` 已把三项证据做成 fail-first 脚本并得到 RED。本路不重复实现，也不把前序 RED 改写成 PASS：

- 在独立 worktree `/tmp/dashapplied-9f3c2a/pred`（detached `afc2b058`，位于本路隔离目录内）真实重跑三个脚本；
- 二进制由本路 base `12e81210` 构建（与前序同一 main 起点），通过 `BRIDGE_BIN` 注入；
- 额外补齐前序未给的 `8090` postdeploy acceptance 输出与真实 collect 冷启冒烟；
- 生产侧事实（103 行增长、8090 判 C、timer active）不在租约可证范围内，只按任务背景记录，不冒充本路实测。

构建：

```text
$ GOMAXPROCS=2 TMPDIR=/tmp/dashapplied-9f3c2a go build -o /tmp/dashapplied-9f3c2a/bridge ./cmd/bridge
BUILD_RC=0
```

## 2. applied 证据：UNKNOWN（GAP，不报 PASS）

命令：

```text
$ cd /tmp/dashapplied-9f3c2a/pred
$ BRIDGE_BIN=/tmp/dashapplied-9f3c2a/bridge TMPDIR=/tmp/dashapplied-9f3c2a \
    bash scripts/verify-dash-cutover-applied.sh
```

结果原文（脱敏；路径为隔离 fixture）：

```text
fixture_collect_rc=0 db=/tmp/dashapplied-9f3c2a/dash-applied-verify-PyPJ5w/fixture/bridge.db
dash_started pid=87620 port=33261
shadow_integrity=OK applied=False read_only=True status=UNKNOWN pools=3
shadow_integrity_rc=0
state=enabled date=2026-12-28 enable=1 disabled=0
status_rc=0
marker_path=/tmp/dashapplied-9f3c2a/dash-applied-verify-PyPJ5w/home/.local/state/bridge/dash-db-read-applied.json
marker_integrity=ABSENT (no writer/reader implemented)
GAP applied=False want true after explicit cutover enable; marker_exists=False
APPLIED_VERIFY_RC=1
```

判读：真实 dash `/api/state` 的 `db_read_shadow.applied` 仍为 `false`，持久 marker 不存在。即使状态 CLI 在模拟复核日显示 `state=enabled`，也不能证明实际切流已 applied。**applied = UNKNOWN（GAP），非 PASS。**

## 3. shadow diff convergence：UNKNOWN（GAP，不报 PASS）

命令：

```text
$ cd /tmp/dashapplied-9f3c2a/pred
$ BRIDGE_BIN=/tmp/dashapplied-9f3c2a/bridge TMPDIR=/tmp/dashapplied-9f3c2a \
    bash scripts/verify-dash-shadow-diff-convergence.sh
```

结果原文（脱敏）：

```text
shadow_integrity=OK applied=False read_only=True status=UNKNOWN pools=3
snapshot_status=UNKNOWN pools={"colab": "UNKNOWN", "kaggle": "UNKNOWN", "local": "UNKNOWN"}
window_stats=ABSENT (single snapshot only)
dash_exited_early rc=2
flag provided but not defined: -dash-db-read-shadow-ledger
GAP --dash-db-read-shadow-ledger not wired; dash_rc=2
ledger_integrity=ABSENT (no writer implemented)
GAP no persistent ledger at /tmp/dashapplied-9f3c2a/dash-diff-verify-O4tqZy/dash-db-read-shadow.jsonl; snapshot_status=UNKNOWN non_match={"colab": "UNKNOWN", "kaggle": "UNKNOWN", "local": "UNKNOWN"}
DIFF_VERIFY_RC=1
```

判读：三池如实为 `UNKNOWN`（缺失观测未被猜成 0），但当前没有持久 ledger / 窗口统计 / 读取 CLI，7 天 diff 收敛无法回放审计。**diff convergence = UNKNOWN（GAP），非 PASS。**

## 4. timer 证据：仓库形态 PASS；生产实况与验证链 UNKNOWN

命令：

```text
$ cd /tmp/dashapplied-9f3c2a/pred
$ TMPDIR=/tmp/dashapplied-9f3c2a BRIDGE_BIN=/tmp/dashapplied-9f3c2a/bridge \
    bash scripts/verify-collect-dash-timer-solidify.sh
```

结果原文（脱敏）：

```text
Ran 19 tests in 11.208s
OK
installer_test_rc=0
已确保（unit 已写入）：/tmp/dashapplied-9f3c2a/collect-timer-verify-LHPgNZ/systemd
systemd_install_rc=0
unit_integrity=OK timer_keys=6 service_ExecStart_single=1
unit_integrity_rc=0
installed: /tmp/dashapplied-9f3c2a/collect-timer-verify-LHPgNZ/systemd/bridge-collect-dash.{service,timer}（与仓库源一致）
Failed to connect to bus: No medium found
timer 未 active：bridge-collect-dash.timer（先 --ensure 激活）
install_check_rc=1
unknown argument: --systemd-dir
postdeploy_timer_rc=64
GAP acceptance has no --systemd-dir (rc=64)
verify-collect-cron-freshness.py: error: unrecognized arguments: --systemd-dir /tmp/dashapplied-9f3c2a/collect-timer-verify-LHPgNZ/systemd
freshness_timer_rc=2
GAP freshness verifier has no --systemd-dir (rc=2)
production_scheduler_state=UNKNOWN (lease cannot read the host timer/cron)
GAP timer form installed in isolation but postdeploy verification path is incomplete
TIMER_VERIFY_RC=1
```

判读：仓库 unit 形态、隔离安装、unit 完整性 PASS；租约内无 systemd bus，`--check` 如实 rc=1，不冒充 active；两个 postdeploy 验收入口仍不支持 timer 形态；生产调度实况 **UNKNOWN**。

## 5. 8090 冒烟补齐：UNREACHABLE → UNKNOWN，不报 PASS

先在隔离 fixture 起真实 dash（临时端口），再分别对本地端口与 `8090` 运行 postdeploy acceptance。

```text
$ bash scripts/acceptance-dash-collect-postdeploy-20261221.sh \
    --db <fixture>/bridge.db --cron-file <tmp>/no-such.cron \
    --dash-url http://127.0.0.1:60825
...
PASS    dash.api                       http://127.0.0.1:60825
UNKNOWN dash.colab                     supply_status=stale relay unobserved
UNKNOWN dash.kaggle                    supply_status=stale relay unobserved
UNKNOWN dash.local                     supply_status=stale relay unobserved
PASS    dash.device                    no_data without relay_agents
SUMMARY pass=7 fail=0 unknown=9
LOCAL_ACCEPT_RC=2

$ bash scripts/acceptance-dash-collect-postdeploy-20261221.sh \
    --db <fixture>/bridge.db --cron-file <tmp>/no-such.cron \
    --dash-url http://127.0.0.1:8090
...
UNKNOWN dash.api                       not reachable: <urlopen error [Errno 111] Connection refused>
SUMMARY pass=5 fail=0 unknown=7
ACCEPT_8090_RC=2
```

判读：`8090` 在本租约内没有监听（`curl` 同样 connection refused），因此“8090 判 C 的冒烟”无法在此复核，只能记 **UNKNOWN**；本地临时端口可证明 acceptance 脚本的 HTTP 路径真实可跑。没有把 `8090` 的不可达写成 PASS 或 FAIL。

## 6. dash_snapshots 真实行冒烟

命令：

```text
$ cd /work/bridge-dashapplied-9f3c2a
$ BRIDGE_BIN=/tmp/dashapplied-9f3c2a/bridge TMPDIR=/tmp/dashapplied-9f3c2a \
    bash scripts/dash-snapshots-realrows-coldstart-smoke.sh
```

结果原文（节选，脱敏）：

```text
db_before=ABSENT
collect_round_1_rc=0
count backends=2
count leases=2
count sessions=1
count events=3
count source_observations=4
count dash_snapshots=1
collect_round_2_rc=0
count_after_round2 dash_snapshots=2
collect_round_off_rc=0
kill_switch backends=2 dash_snapshots=0
kill_switch_reader={"status": "no_data"}
stale_reader={"age_s": 1800, "observed_at_ms": 1797968124028, "status": "stale"}
missing_db_reader={"status": "no_data"}
RESULT=PASS dash_snapshots_realrows_coldstart
SNAP_SMOKE_RC=0
```

判读：隔离冷启下真实 collect 入口让 `dash_snapshots` 由 0→1→2 行增长，kill switch 只停 snapshot 行。任务背景所述生产 `103` 真行增长只能在生产 DB 复核，本租约无该 DB，**生产行数 UNKNOWN，不冒充本路实测**。

## 7. 相关测试

```text
$ GOMAXPROCS=2 TMPDIR=/tmp/dashapplied-9f3c2a go test -count=1 \
    -run 'TestDBReadShadow|TestDashDBReadCutover|TestCollectorSnapshotExposesShadow|TestUnifiedDashDomainsNeedExplicitReadSwitch' \
    ./internal/dash
ok  github.com/stickland1101/bridge/internal/dash  2.825s
TEST_RC=0
```

单测通过不等于证据路径已接线：`applied` 仍固定 false、ledger 仍缺失、timer 验证链仍不完整，故上述 UNKNOWN 保持。

## 8. 登记面清单

| 面 | 结论 | 理由 |
| --- | --- | --- |
| registry | 无新增 | 本支只加报告，未新增运行时 env / kill-switch / dual-write / shadow / workaround 行；registry 校验未因本支改变 |
| env | 无新增 | 未新增或修改环境变量；报告只引用既有 `BRIDGE_DASH_DB_READ_ENABLE` / `BRIDGE_DASH_DB_READ_DISABLED` / `BRIDGE_DASH_SNAPSHOTS_WRITE` 等 |
| 双写面 | 无 | 未改 writer/reader 或 DB 写路径；collect 双写行为沿用 main |
| 冲突面 | 无文件重叠 | 本支只新增 `reports/dash-applied-verify-successor-20261223.md`；与前序 `fix/dash-cutover-applied-verify-20261223`（脚本+报告）、`fix/dash-cutover-verify-20261223`（报告）不同名。不声称与所有在飞分支无冲突 |
| schema | 无 | 无 migration/表变更，`CurrentSchemaVersion` 不变 |

## 9. 新问题

无。三项缺口（applied 无持久 marker、shadow 无持久 ledger、postdeploy/freshness 不支持 timer）均为前序报告已列，本路只是独立复现并把 `8090` 与 collect 冒烟补齐；未发现新的生产代码缺陷。

## 10. 自核

推送后以 `git ls-remote origin refs/heads/fix/dash-applied-verify-successor-20261223` 与 `lane_notify(kind=done)` 为准；报告无法自包含自身提交后的最终 SHA。只推本支 fix 分支，未推 main/beta，未删分支，未部署或重启任何服务。

DASH-APPLIED-VERIFY-SUCCESSOR-DONE
