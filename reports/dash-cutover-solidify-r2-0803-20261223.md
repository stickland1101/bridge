# Dash cutover solidify R2（0803）— 部署形态开关透传 + diff 收敛等待

- Branch: `fix/dash-cutover-solidify-r2-0803-20261223`
- Repo: `bridge`；隔离目录 `/work/bridge-dashsolid0803`；会话临时目录 `/tmp/dashsolid0803-01a2a03d`
- Base: `origin/fix/dash-snapshots-applied-r2-20261223` @ `1847281a`（8167 applied-r2；其 ancestry 含 8180 timer-solidify 与 8153 cutover-r2）
- Predecessors checked: 8180 `fix/dash-cutover-timer-solidify-20261223` @ `a9965c0a`；8167 `fix/dash-snapshots-applied-r2-20261223` @ `1847281a`；8079 `fix/dash-cutover-verify-20261223` @ `0ef17a52`
- Marker: `DASH-CUTOVER-SOLIDIFY-R2-0803-DONE`
- Settlement: settled pending merge（只推自己的 fix 分支；合并+部署+接线+真行后才算完成）

## 0. Gate0 正面落点

| 检查 | 证据 | 结论 |
| --- | --- | --- |
| 租约宿主 | `workspace_info` control host `hcss-ecs-47d5`、remote_root `/work/bridge`、remote_home `/tmp`；`hostname=53873d5bd4f2` 只记录，不单独当沙箱证明 | PASS（记录） |
| `/work` 与目标仓 | `git -C /work/bridge rev-parse --is-inside-work-tree` = `true`；`/work/bridge/.git` 存在 | PASS |
| Remote + insteadOf | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp '^url\..*\.insteadof$'` 含 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` 四类 broker rewrite | PASS |
| 磁盘 | `df -h /work /tmp` → overlay 108G，可用 103G（≥20G） | PASS |
| 隔离 checkout | `git clone --single-branch --branch main https://github.com/stickland1101/bridge.git /work/bridge-dashsolid0803`，rc=0（经 insteadOf 到 broker）；未复用共享 checkout | PASS |
| 凭据 | 只用 broker rewrite/credential helper；日志/报告/提交无凭据值；未匿名直连 github.com 私仓 | PASS |
| 生产 systemd/cron/DB/8090 | 租约内无宿主调度视图、无生产 `bridge.db`、`8090` 不可达 | UNKNOWN（不记 PASS） |

## 1. 前序核对（防双修）

- **8180 `dash-cutover-solidify-0703` cancelled 无 marker**：本租约没有该 lane 的转录文件，**转录尾归因 UNKNOWN**，不冒充已核对。可核对的最接近证据是其分支 `fix/dash-cutover-timer-solidify-20261223` @ `a9965c0a`：分支报告尾为 `DASH-CUTOVER-TIMER-SOLIDIFY-DONE`，内容覆盖 marker/ledger/date gate 与 timer 验证脚本；该提交已是 applied-r2 的祖先，未被本支重派或重做。
- **8167 applied-r2**：`fix/dash-snapshots-applied-r2-20261223` @ `1847281a`，报告 marker `DASH-SNAPSHOTS-APPLIED-R2-DONE`，已结算。本支直接以它为 base，不重复其 UNKNOWN 加固（空 freshness、未归属 session）。
- **8079 cutover-verify**：`fix/dash-cutover-verify-20261223` @ `0ef17a52`，报告 marker `DASH-CUTOVER-VERIFY-DONE`，已结算。其「新问题 1」指出非 compose 部署未透传 `BRIDGE_DASH_DB_READ_ENABLE/DISABLED`；本支只修这个仍未闭合的缺口，不重做其证据盘点。
- 跨支核对：对 8180/8153/8079/8134/successor/collect-solidify 六个候选分支执行 `git grep -l BRIDGE_DASH_DB_READ_ENABLE origin/<branch> -- deploy`，全部只在 `deploy/docker/compose.control.yml` 与 `containers.spec.json` 命中；`run-control-docker.sh`、`bridge-dash.service`、`dash-keepalive.sh` 均无。故该缺口未被任何已取回分支修复。

## 2. 问题与证据

现象：compose 以外的生产入口不把切流/回滚开关传给 `bridge-dash`。操作者即使设置 `BRIDGE_DASH_DB_READ_ENABLE=1`（2026-12-28 后复核通过）或 `BRIDGE_DASH_DB_READ_DISABLED=1`（回滚），dash 进程仍保持默认 OFF/legacy，`applied` 证据会静默失真。

证据（修复前）：
- `deploy/docker/compose.control.yml:186-187` 有 `BRIDGE_DASH_DB_READ_ENABLE/DISABLED`；`deploy/docker/containers.spec.json` 由其生成。
- `deploy/docker/run-control-docker.sh` 的 `docker run bridge-dash` 只有 `BRIDGE_DASH_SNAPSHOTS_WRITE`。
- `deploy/systemd/bridge-dash.service` 只有 `BRIDGE_DASH_INTERVAL`、`BRIDGE_DASH_SNAPSHOTS_WRITE` + `EnvironmentFile`。
- `deploy/dash-keepalive.sh` 只 export `BRIDGE_DASH_SNAPSHOTS_WRITE`。

## 3. Fail-first RED（先失败）

新增 `cmd/bridge/dash_deploy_db_read_test.go`，先于修复提交为 `31df8a87`。

```text
$ cd /work/bridge-dashsolid0803
$ GOMAXPROCS=2 TMPDIR=/tmp/dashsolid0803-01a2a03d go test ./cmd/bridge \
    -run 'TestDashDeployWiresDBReadCutoverSwitch' -count=1
--- FAIL: TestDashDeployWiresDBReadCutoverSwitch (0.00s)
    dash_deploy_db_read_test.go:42: run-control-docker.sh dash container missing "-e BRIDGE_DASH_DB_READ_ENABLE=\"${BRIDGE_DASH_DB_READ_ENABLE:-0}\""
    dash_deploy_db_read_test.go:42: run-control-docker.sh dash container missing "-e BRIDGE_DASH_DB_READ_DISABLED=\"${BRIDGE_DASH_DB_READ_DISABLED:-0}\""
    dash_deploy_db_read_test.go:54: bridge-dash.service must default "Environment=BRIDGE_DASH_DB_READ_ENABLE=0" before dash.env override (envAt=-1 fileAt=942)
    dash_deploy_db_read_test.go:54: bridge-dash.service must default "Environment=BRIDGE_DASH_DB_READ_DISABLED=0" before dash.env override (envAt=-1 fileAt=942)
    dash_deploy_db_read_test.go:64: dash-keepalive.sh missing "export BRIDGE_DASH_DB_READ_ENABLE=\"${BRIDGE_DASH_DB_READ_ENABLE:-0}\""
    dash_deploy_db_read_test.go:64: dash-keepalive.sh missing "export BRIDGE_DASH_DB_READ_DISABLED=\"${BRIDGE_DASH_DB_READ_DISABLED:-0}\""
    dash_deploy_db_read_test.go:71: control.env.example missing documented BRIDGE_DASH_DB_READ_ENABLE
    dash_deploy_db_read_test.go:71: control.env.example missing documented BRIDGE_DASH_DB_READ_DISABLED
FAIL
FAIL	github.com/stickland1101/bridge/cmd/bridge	0.055s
RED_RC=1
```

## 4. 改动（最小修复）

| 文件 | 改动 |
| --- | --- |
| `cmd/bridge/dash_deploy_db_read_test.go`（新） | fail-first 守卫：compose/spec 已有两键；run-control-docker、systemd（须在 `EnvironmentFile` 前，允许 dash.env 覆盖）、keepalive、control.env.example 必须一致透传，默认 0 |
| `deploy/docker/run-control-docker.sh:118-119` | `docker run bridge-dash` 增加 `-e BRIDGE_DASH_DB_READ_ENABLE/DISABLED`，默认 0 |
| `deploy/systemd/bridge-dash.service:20-21` | `Environment=BRIDGE_DASH_DB_READ_ENABLE=0`、`..._DISABLED=0`，位于 `EnvironmentFile` 之前 |
| `deploy/dash-keepalive.sh:12-13` | export 两键默认 0，保持环境覆盖 |
| `deploy/docker/control.env.example:19-20` | 文档化默认 OFF、复核后开启、DISABLED 回滚优先 |
| `docs/lifecycle-registry.md` | env 两行、shadow 行、kill-switch 行补新部署消费者 file:line |
| `scripts/verify-dash-shadow-diff-convergence.sh` | 快照读取改为有界等待异步 Refresh；持续 UNKNOWN 仍然 FAIL，不放宽 match 判据 |

未改 `BRIDGE_DASH_SNAPSHOTS_WRITE`/collect 调度/生产 compose 值；`containers.spec.json` 无需重生成（compose env 未变，`--check` 仍 PASS）。

## 5. 测试（确切命令 / rc）

```text
$ GOMAXPROCS=2 TMPDIR=/tmp/dashsolid0803-01a2a03d go test ./cmd/bridge \
    -run 'TestDashDeployWiresDBReadCutoverSwitch|TestDashDeployWiresSnapshotWriterEscapeSwitch|TestDashDeployUsesSingleExternalCollectScheduler' -count=1 -v
--- PASS: TestDashDeployWiresDBReadCutoverSwitch (0.00s)
--- PASS: TestDashDeployUsesSingleExternalCollectScheduler (0.00s)
--- PASS: TestDashDeployWiresSnapshotWriterEscapeSwitch (0.00s)
ok  	github.com/stickland1101/bridge/cmd/bridge	0.067s

$ GOMAXPROCS=2 TMPDIR=/tmp/dashsolid0803-01a2a03d go test ./cmd/bridge -count=1
ok  	github.com/stickland1101/bridge/cmd/bridge	141.254s

$ GOMAXPROCS=2 TMPDIR=/tmp/dashsolid0803-01a2a03d go test ./internal/dash -count=1
ok  	github.com/stickland1101/bridge/internal/dash	36.403s

$ GOMAXPROCS=2 TMPDIR=/tmp/dashsolid0803-01a2a03d go test ./internal/bridgedb -count=1
ok  	github.com/stickland1101/bridge/internal/bridgedb	49.928s

$ python3 deploy/test_deploy_agent.py
Ran 22 tests in 11.342s
OK

$ python3 deploy/test_collect_dash_cron_install.py
Ran 21 tests in 8.866s
OK

$ python3 deploy/generate_container_spec.py --check
container spec up to date: 13 services

$ python3 scripts/validate-lifecycle-registry.py
GREEN registry=docs/lifecycle-registry.md rows=110 cap=42 dead-code=7 dual-write=15 kill-switch=23 shadow=15 workaround=8

$ gofmt -l cmd/bridge/dash_deploy_db_read_test.go
（空）
$ bash -n deploy/docker/run-control-docker.sh deploy/dash-keepalive.sh scripts/verify-dash-shadow-diff-convergence.sh
BASH_N_RC=0
$ git diff --check 1847281a..HEAD
DIFF_CHECK_BASE_RC=0
```

诚实记录：首次并行跑 `./internal/dash ./internal/bridgedb` 时 `TestTwoPassiveDashboardsLeaveStateUntouched` 在 30.31s 失败；单独重跑该测试 rc=0（28.817s），随后 `./internal/dash` 全包重跑 rc=0。判为并发负载下的既有抖动，未改产品代码掩盖。

## 6. 冒烟（模块 / 确切命令 / 结果原文脱敏 rc）

构建：`GOMAXPROCS=2 TMPDIR=/tmp/dashsolid0803-01a2a03d go build -o /tmp/dashsolid0803-01a2a03d/bridge ./cmd/bridge` → `BUILD_RC=0`。

### 6.1 applied=true + marker + rollback（真实 dash 进程、真实 collect）

```text
$ BRIDGE_BIN=/tmp/dashsolid0803-01a2a03d/bridge TMPDIR=/tmp/dashsolid0803-01a2a03d \
    bash scripts/verify-dash-cutover-applied.sh
fixture_collect_rc=0 db=/tmp/dashsolid0803-01a2a03d/dash-applied-verify-pp9NQg/fixture/bridge.db
dash_started pid=50323 port=58647
shadow_integrity=OK applied=True read_only=True status=match pools=3
state=enabled date=2026-12-28 enable=1 disabled=0
marker_integrity=OK applied=True reason=enabled
PASS applied=true and marker present
dash_started pid=50464 port=40647
PASS rollback applied=false reason=rollback_disabled
APPLIED_VERIFY_RC=0
```

### 6.2 diff 收敛（先 RED，后有界等待）

修复前连续两次：

```text
$ BRIDGE_BIN=... bash scripts/verify-dash-shadow-diff-convergence.sh
shadow_integrity=OK applied=False read_only=True status=UNKNOWN pools=3
snapshot_status=UNKNOWN pools={"colab": "UNKNOWN", "kaggle": "UNKNOWN", "local": "UNKNOWN"}
ledger_integrity=OK rows=1
GAP snapshot not converged: status=UNKNOWN non_match={"colab": "UNKNOWN", "kaggle": "UNKNOWN", "local": "UNKNOWN"}
DIFF_VERIFY_RC=1
```

修复后：

```text
$ BRIDGE_BIN=/tmp/dashsolid0803-01a2a03d/bridge TMPDIR=/tmp/dashsolid0803-01a2a03d \
    bash scripts/verify-dash-shadow-diff-convergence.sh
dash_started pid=54875 port=59443
snapshot_wait_status=match
shadow_integrity=OK applied=False read_only=True status=match pools=3
snapshot_status=match pools={"colab": "match", "kaggle": "match", "local": "match"}
ledger_integrity=OK rows=1
window_stats rows=1 ts_first=1797985923087 ts_last=1797985923087 statuses=['match'] all_match=True
PASS shadow converged to match
DIFF_VERIFY_RC=0
```

说明：ledger 行按设计永远 `applied=false/read_only=true`，它只证明 diff 收敛，不借用 live 切流权限；`applied=true` 由 6.1 的 marker 证明。

### 6.3 collect timer / compose 形态（真实安装器，非生产激活）

```text
$ BRIDGE_BIN=/tmp/dashsolid0803-01a2a03d/bridge TMPDIR=/tmp/dashsolid0803-01a2a03d \
    bash scripts/verify-collect-dash-timer-solidify.sh
Ran 21 tests in 6.610s
OK
installer_test_rc=0
systemd_install_rc=0
unit_integrity=OK timer_keys=6 service_ExecStart_single=1
PASS    systemd.bridge-collect-dash.service bridge-collect-dash.service matches repo source
PASS    systemd.bridge-collect-dash.timer bridge-collect-dash.timer matches repo source
UNKNOWN db.present   .../no-such.db absent (not deployed/accessible here)
UNKNOWN dash.api     --dash-url not given
SUMMARY pass=2 fail=0 unknown=2
postdeploy_timer_rc=2
freshness_timer_rc=1
production_scheduler_state=UNKNOWN (lease cannot read the host timer/cron)
TIMER_VERIFY_RC=0
```

判读：仓库 unit 形态/隔离安装/完整性 PASS；生产 timer 是否 active、生产 DB 是否新鲜在租约内不可证，保持 UNKNOWN；missing DB 的 FAIL 是诚实 no_data，未改写为 PASS。

## 7. 登记面清单

| 面 | 结论 | 理由 |
| --- | --- | --- |
| registry | 已更新 | `docs/lifecycle-registry.md` 的 `BRIDGE_DASH_DB_READ_ENABLE`、`BRIDGE_DASH_DB_READ_DISABLED`、`dash-db-read-shadow`、`dash-db-read-disabled` 行补 `run-control-docker.sh:118-119`、`bridge-dash.service:20-21`、`dash-keepalive.sh:12-13`、`control.env.example:19-20`；validator GREEN rows=110 |
| env | 无新增 env | 沿用既有 `BRIDGE_DASH_DB_READ_ENABLE/DISABLED`，只是让所有部署形态都透传；默认仍 0，`BRIDGE_DASH_DB_READ_DISABLED` 仍优先 |
| 双写面 | 无 | 只改部署环境透传与验证脚本；未改 `bridge.db` writer、marker/ledger 写路径或 collect 双写 |
| 冲突面 | 有潜在文档冲突 | 基于 applied-r2；`deploy` 文件与 8180/collect-solidify 同区但新增的是不同 env 行；`docs/lifecycle-registry.md` 文本与其他在飞 dash 支可能冲突；未声称对所有分支无冲突 |
| schema | 无 | 无 migration、无表变更，`CurrentSchemaVersion` 不变 |

## 8. 新问题

1. **生产 applied/diff/timer 仍不可证（既有，非本支引入）**
   - 现象：租约无生产 `bridge.db`、无宿主 systemd/cron 视图，`8090` 不可达；只能证明隔离 fixture 的 applied=true 与 diff match。
   - 证据：6.1/6.2 PASS；6.3 `production_scheduler_state=UNKNOWN`。
   - 影响：生产是否已真正切流、timer 是否 active、`dash_snapshots` 357 真行增长无法在本租约复核。
   - 建议：在控制面宿主执行只读 `systemctl --user list-timers bridge-collect-dash.timer`、`bash scripts/dash-db-read-cutover-status.sh`、真实 DB 的 `bridge snapshot`，并把 rc/原文登记；UNKNOWN 不得写成 PASS。
2. **`TestTwoPassiveDashboardsLeaveStateUntouched` 并发抖动（既有测试）**
   - 现象：并行跑 `./internal/dash ./internal/bridgedb` 时 30.31s 失败；单独与全包重跑均 PASS。
   - 影响：并行 CI 可能误红；非本支改动引入。
   - 建议：给该测试更宽的时间/资源预算或串行标记，另开小支处理。
3. **`verify-dash-shadow-diff-convergence.sh` 旧文案 `unexpected: ledger flag accepted`（既有）**
   - 现象：ledger flag 已接线成功，脚本仍打印“unexpected”，但后续 integrity/收敛断言真实执行。
   - 影响：仅误导日志，不影响 rc。
   - 建议：后续清理为 `ledger flag accepted`，并把 else 分支保留为 GAP。

## 9. 自核

- 本报告提交前的本地 head 为 `c871ebc4`；最终分支头以推送后 `git ls-remote` 为准（报告不能自包含自身提交后的 SHA）。只推 `fix/dash-cutover-solidify-r2-0803-20261223`。
- `git ls-remote origin refs/heads/fix/dash-cutover-solidify-r2-0803-20261223 refs/heads/main refs/heads/beta`：

```text
c871ebc49107ea32d115fb7c6cd8782836ae7d9d	refs/heads/fix/dash-cutover-solidify-r2-0803-20261223
493e724629e2f02c3265e2dbcece36e639317e60	refs/heads/main
d8bae8d26546fe53a5fedae41e4f0a721c48da0f	refs/heads/beta
LS_REMOTE_RC=0
```

- 未直推 main/beta，未删分支，未改生产配置，未部署/重启服务。结算只是已结算待合；合并后才算完成。

DASH-CUTOVER-SOLIDIFY-R2-0803-DONE
