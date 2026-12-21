# Bridge beta 整提集成结算报告（BRIDGE-BETA-PROMOTE-INTEGRATE-DONE）

- 任务分支：`fix/bridge-beta-promote-integrate-20261219`
- 仓库：`bridge`；隔离 clone：`/work/bridge-beta-promote-integrate-16244`（共享仓 `/work/bridge` 未改）
- 代码集成头：`9db4f7abcf1bc64049c4e6ef9be193e8a08fa823`（merge commit；本报告及候选 manifest 另随文档提交）
- 父提交：`9e5fba8638b73503afca37e5c48ae944168c5c5c`（`origin/main`）+ `b9a5a8d88174b85485e80ffb2959cf1d2df5c82a`（`origin/beta`）
- 合并方式：整提 `git merge --no-ff origin/beta`，无 cherry-pick、未作废 beta 历史；未追工作期间 beta 后续前进，pin 固定为 `b9a5a8d`
- Marker：`BRIDGE-BETA-PROMOTE-INTEGRATE-DONE`
- 证据环境：`/tmp/beta_promote_env`（`CLONE=`、`TMP=`）、`$T/logs/`、`$T/bin/bridge`（版本 `integrate-9db4f7a`）、`$T/manifest-integrate.json`
- 本报告落盘时间（UTC）：2026-12-18T16:58Z（任务分支名沿用 20261219 口令）

## 1. PR 就绪判定（GO/NO-GO）

**PR 就绪：GO（可创建/发起 main PR）。**

理由：
1. `origin/main=9e5fba8` 与 `origin/beta=b9a5a8d` 已完成整提 merge，仅 2 个冲突文件，均已按两套语义解决；`git merge-tree` 复核无残留冲突标记（`NO_MARKERS`）。
2. 隔离 clone 中 `go build ./...` 成功，`cmd/bridge` 可执行文件构建成功；12 个关键 Go 包全部有 PASS 证据；`deploy` 下 58 个 Python 测试通过（1 skipped，属测试预期 skip）。
3. `test/regress.sh` 真启动回归从原 22 PASS / 2 FAIL 修复为 **25 PASS / 0 FAIL**；诊断能力未删除，且新增显式断言“决策诊断仍输出”。
4. 真启动 `dash`（隔离端口 19675）`/healthz` 与 `/api/state` 均 200 且 JSON 完整；`relay`/`serve` 由 `regress.sh` 真启动覆盖。
5. 行级图关系：`origin/main..HEAD=257`、`origin/beta..HEAD=9`；`merge-base(main,beta)=b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0`。集成后工作树与 beta 差异为 13 个文件（main 侧 12 个变更文件 + 本次 `test/regress.sh`；随后 add 2 个报告/manifest 文件）。

**生产部署/提升判定：NO-GO / HOLD（暂不可提升）。**

理由：候选 deploy manifest 五件套中 `bridge_image`、`colab_harness` 仍为 `UNKNOWN`，且 `known_good`、生产 rollback JSON、生产配置键哈希尚未由部署 lane 采集；`deploy/deploy-atomic.py preflight` 返回 `status=UNKNOWN rc=2`，按护栏不得当作 PASS 放行。必须补齐真实 manifest、生产 baseline/rollback 并完成 canary 后另行升级为 GO。

## 2. 冲突解决与接缝核对（重点）

### 2.1 冲突文件（仅 2 个，均在 `cmd/acp-remote`）

1. **`cmd/acp-remote/migrate.go`**
   - 保留 main 的 `migrationNow()`、`suspendDeadline`/`suspendActive`、`registerNoAltSuspend`、`migrationTargetLedgerHB(..., onWait)` 与 `onWait` 心跳机制。
   - 保留 beta 的选路失败原因语义：`if why != "" { noAlt = why }`（空 why 不覆盖上次具体原因）、冷却/无备选分类 `exhaustedCode(noAlt)`（`migration_cooldown` / `no_alternative_lease` / `migration_exhausted`）、`noteMigrationBlocked`/`surfaceFatalExhausted`/`teardownExhausted`/`endTaskWithCode` 结构化终局。
   - 终局可恢复性仍按 main 墙钟判断：`recoverable := nowDone.Before(deadline)`，使用 `doneElapsed`/`doneLedger`/`deadline.Sub(start)` 观测文案；`migrationTargetLedgerHB` 内部保留 main 心跳回调并补 beta 的结构化分类，满足 main 的 `no_alternative_lease` 挂起测试与 beta 的 `migration_cooldown` 结构化测试。

2. **`cmd/acp-remote/migrate_preserve_source.go`**
   - 事件解码统一为 `isoEventText(ev.D)`：兼容真实 `T=out/err` 的 base64 协议、beta fake 的 `D=base64` 且 `T==""`，以及旧明文事件；未采用 `execEventText`（它在 `T==""` 时返回原文，会破坏 `TestIsoExecDecodesRealProtocolBase64`）。
   - `isolationDiscoveryScript` glob 在 main 基础上补 `/work/*`：最终为 `/tmp/lane-* /work/lane-* /work/bridge-* /work/*-* /work/*`，覆盖 `/work/okx` 等无连字符目录，同时满足 `migrate_clone_preserve_test.go` 对 `/work/*;` 的断言；保留 `argv := append([]string{"/bin/sh", "-c", isolationDiscoveryScript, "sh"}, args...)`。

### 2.2 迁移挂起/快照与 beta 迁移代码接缝的真跑测试（单列）

执行命令（最终聚焦重跑，含隔离扫描/解码用例）：

```text
$ go test -count=1 -timeout=180s ./cmd/acp-remote -run 'Test(NoAlt|LiveShape.*Clone|IsolationDiscoveryCoversPlainWorkRepoDirs|IsoExecDecodesRealProtocolBase64|MigCool|FICooldown|MigrationNoAlt|SimulatedMigrationPreservesUncommittedWork|HarvestWorktreeProbeFailExportsRecoveryCheckpoint|RestoreGitSnapshot|F2PRemoteGitSnapshot|RemoteGitSnapshot|SmokeSessionGitSnapshotAndRestore|SessionGitSnapshot|CaptureGitSnapshot|WriteGitSnapshot)'
ok  	github.com/stickland1101/bridge/cmd/acp-remote	10.530s
SEAM_RC=0
```

覆盖并实际跑过的接缝测试族（来自 `$T/logs/acp-list.txt` / 测试源）：
- **main 挂起/心跳接缝**：`TestMigrationNoAltWaitsForReplacementAndResumes`、`TestMigrationNoAltBudgetExhaustedWritesStructuredBlocked`、`TestNoAltSuspendShrunkBudgetResumesWhenLeaseAppears`、`TestNoAltSuspendVirtual15MinHeartbeatAndResume`、`TestNoAltSuspendVirtualCapExhaustedStructuredBlocked`、`TestNoAltSuspendEnvMappingAndCapRegistry`、`TestNoAltRouterFailureCooldownTextStillSuspends`、`TestNoAltHeartbeatCallbackInsidePreflightWaitLoop`。
- **beta 冷却/分类接缝**：`TestMigCool1sCooldownNearRecheckEdgeWaitedNotExhausted`、`TestMigCool1sCooldownAtBudgetEdgeWaited`、`TestMigCoolCooldownBeyondBudgetTerminatesWithDetail`、`TestMigCoolReserveScalesForSecondLevelCooldown`、`TestMigCoolAttempts0TraceWaitsOutCooldownThenSelects`、`TestMigCoolAllTriedNotFastFailedByUnrelatedCooldown`、`TestMigCool5881ExpiredCooldownHalfOpenProbe`、`TestMigCool5881ReopenedCooldownStructured`、`TestMigCoolCombinedGateCooldownFailsFastWithGrace`、`TestMigCoolSourceCooldownDoesNotDriveWait`、`TestMigCoolUnrelatedCooldownDoesNotDriveRecheckWait`、`TestMigCoolRollingCooldownStopsBeforeEatingBudget`、`TestFICooldownCandidateWaitedNotBurned`、`TestFICooldownSkipsToHealthyCandidate`。
- **克隆/隔离发现/恢复接缝**：`TestLiveShapeCleanClonePreservedAcrossTwoMigrations`、`TestLiveShapeClonePreservedThroughRealServerClient`、`TestIsolationDiscoveryCoversPlainWorkRepoDirs`、`TestIsoExecDecodesRealProtocolBase64`、`TestSimulatedMigrationPreservesUncommittedWork`、`TestHarvestWorktreeProbeFailExportsRecoveryCheckpoint`。
- **迁移快照/恢复接缝**：`TestF2PRemoteGitSnapshotLandsInPeriod`、`TestSessionGitSnapshotIntervalEnv`、`TestRemoteGitSnapshotCaptureAndStore`、`TestRemoteGitSnapshotDiffCap`、`TestRemoteGitSnapshotDoesNotGrabOtherLane`、`TestRestoreGitSnapshotIsolation`、`TestRestoreGitSnapshotHeadMismatchDegrades`、`TestSmokeSessionGitSnapshotAndRestore`、`TestCaptureGitSnapshot`、`TestWriteGitSnapshot`（全包测试还覆盖 `TestSessionSyncerGitSyncRemoteSnapshotPeriodic` 等）。

另：完整 `cmd/acp-remote` 包测试 `go test -count=1 -timeout=300s ./cmd/acp-remote` 返回 `ok ... 124.222s`（见第 3 节），证明两套接缝在整包范围未回归。

## 3. 构建、Go/Python 测试与真启动冒烟证据

### 3.1 构建

```text
$ go build ./...
BUILD_OK
RC=0
$ CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.Version=integrate-9db4f7a" -o "$T/bin/bridge" ./cmd/bridge
BIN_OK
BIN_RC=0
$ "$T/bin/bridge" version
bridge integrate-9db4f7a
```

另有编译级验证：`go test -run '^$' ./cmd/acp-remote ./cmd/bridge ./internal/preflight` 返回 `rc=0`（1m15s）。

### 3.2 12 个关键 Go 包

聚合命令（日志 `$T/logs/key-go-tests.txt`）：

```text
$ go test -count=1 -timeout=300s ./cmd/bridge ./cmd/acp-remote ./internal/sched ./internal/lanequeue ./internal/lanelledger ./internal/credbroker ./internal/credgate ./internal/dash ./internal/deploymanifest ./internal/relay ./internal/archive ./internal/server
```

结果原文（关键行）：

```text
ok  	github.com/stickland1101/bridge/cmd/bridge	41.272s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	124.222s
ok  	github.com/stickland1101/bridge/internal/sched	5.236s
ok  	github.com/stickland1101/bridge/internal/lanequeue	17.019s
ok  	github.com/stickland1101/bridge/internal/lanelledger	1.253s
ok  	github.com/stickland1101/bridge/internal/credbroker	90.929s
ok  	github.com/stickland1101/bridge/internal/credgate	0.302s
ok  	github.com/stickland1101/bridge/internal/dash	17.308s
ok  	github.com/stickland1101/bridge/internal/deploymanifest	0.143s
--- FAIL: TestStreamDropTunnelClosedPerStream (3.31s)   # 聚合跑时 2 核宿主并行负载下的计时抖动
FAIL	github.com/stickland1101/bridge/internal/relay	6.231s
ok  	github.com/stickland1101/bridge/internal/archive	0.052s
ok  	github.com/stickland1101/bridge/internal/server	29.516s
FAIL
GO_TEST_RC=1
```

单包重跑与聚焦重复（日志 `$T/logs/relay-rerun.txt`、`$T/logs/relay-focus.txt`）：

```text
$ go test -count=1 -timeout=120s ./internal/relay
ok  	github.com/stickland1101/bridge/internal/relay	2.747s
RELAY_RC=0

$ go test -count=5 -timeout=120s -run '^TestStreamDropTunnelClosedPerStream$' ./internal/relay
ok  	github.com/stickland1101/bridge/internal/relay	1.524s
RELAY_FOCUS_RC=0
```

结论：12 个包均已有 PASS 证据；`internal/relay` 的失败仅在聚合高负载计时下复现，单包及 5 次聚焦均通过，记录为观察项（见第 8 节），不掩盖初次失败。

### 3.3 `deploy` Python 测试

```text
$ python3 -m unittest deploy/test_deploy_manifest.py deploy/test_manifest_compare.py deploy/test_deploy_atomic.py deploy/test_deploy_canary_gate.py deploy/test_canary_gate_rollback_dryrun.py
...
Ran 58 tests in 23.073s
OK (skipped=1)
PY_RC=0
```

### 3.4 `test/regress.sh` 修复与真启动回归

**根因修复方式（最小、不删诊断）**：`test/regress.sh` 新增 `strip_exec_diag()`，按稳定结构化前缀剥离 stderr 诊断行 `^\[bridge\] (DISPATCH-DECISION|EXEC-END)( |$)` 后再做精确 stdout/stderr 断言；同时保留原输出并新增 `ckin "决策诊断仍输出" "$EXEC_ECHO" "[bridge] DISPATCH-DECISION "`，证明 beta 新增诊断能力仍工作。未改 `cmd/bridge` 诊断输出，也未关闭诊断。

真跑命令（隔离端口，日志 `$T/logs/regress.txt`）：

```text
$ RELAY_PORT=19671 BACKEND_PORT=19672 TMPDIR="$T/regress-tmp" bash test/regress.sh "$T/bin/bridge"
```

结果原文（节选完整通过项）：

```text
[2] exec 基础 / 流分离 / 退出码
  ok   决策诊断仍输出
  ok   echo
  ok   stdout
  ok   stderr
  ok   exit=42
  ok   任务历史 start
  ok   任务历史 end
[3] 超时与输出上限
  ok   timeout=124
  ok   截断 1048576
[4] 安全边界
  ok   越权 cwd
  ok   未签名 401
  ok   错误签名 401
[5] 会话双工与路径映射
  ok   回显
  ok   自动推送
  ok   会话退出码
[6] 文件同步
  ok   pull 内容
  ok   pull 子目录
  ok   跳过 node_modules
[7] tar 穿越防护
  ok   穿越包被拒 (400)
  ok   未逃逸
[8] 断联空载即不生效，回落本地
  ok   断联后后端 503
  ok   空载时本地兜底
[9] 长静默会话保活（WS ping，经反向隧道）
  ok   静默 4s 后仍可用

===== 通过 25 / 失败 0 =====
REGRESS_RC=0
```

### 3.5 `dash` 真启动冒烟（隔离端口 19675）

命令：隔离目录 `$T/dash-smoke` 启动 `$T/bin/bridge dash`（监听 `127.0.0.1:19675`），访问 `/healthz` 与 `/api/state`。结果原文（日志 `$T/logs/dash-smoke.txt`）：

```text
health_rc=200
{"ok":true}

state_http=200 bytes=20769
json_keys= ['backends', 'codeg_connections', 'data_sources', 'events_err', 'failures', 'history_err', 'me', 'overview', 'queue', 'rev', 'session_reconcile', 'session_transcripts', 'sessions', 'three_pool', 'ts', 'version']
backends_len= 0
generated_at_present= True
dash_log:
bridge dash 已启动: http://127.0.0.1:19675/  采集 2s · 历史 90 点 · 认证 关闭（仅回环）
  日志源: 8 配置 · 0 自动发现
```

（`backends_len=0` 是隔离环境未挂后端配置的预期形态；`/api/state` 完整返回且包含 `generated_at`/各数据面键。）

## 4. Manifest 五件套现状（UNKNOWN 不得视作 PASS）

候选 manifest：`reports/bridge-beta-promote-integrate-20261219-manifest.json`（sha256 `9a2239d44f7c94ea9c2a6b30de5faf563ab29c13a7631adb8648a4c456e97af7`），release_id `integrate-beta-9db4f7a`。

| 组件 | 当前字段 | 状态 |
|---|---|---|
| `bridge_image` | `tag=UNKNOWN`, `sha256=UNKNOWN` | **UNKNOWN** |
| `acp_remote` | `version=9db4f7a`, `sha256=c389a885228e52900fc55be60d1375de12012e97d8e0dd49cba3492eedc60a42` | PASS（本地产物哈希） |
| `lease_bin` | `version=9db4f7a`, `sha256=c10efb19702f1ca08e774f81d012cde80f193fa13e204d8b47f9327068e1d363` | PASS（本地产物哈希） |
| `local_bin` | `version=integrate-9db4f7a`, `sha256=b08d801a6033f658aad3bf0a2f45a3257478124c052af62bd8dcf3c133d8d55e` | PASS（本地产物哈希） |
| `colab_harness` | `tag=UNKNOWN`, `sha256=UNKNOWN` | **UNKNOWN** |

预检真跑（`--manifest` + `--observe-dir`；证据由隔离临时目录生成）：

```text
$ python3 deploy/deploy-atomic.py preflight --manifest "$T/manifest-integrate.json" --observe-dir "$T/obs-integrate" --json
{
  "status": "UNKNOWN",
  "release_id": "integrate-beta-9db4f7a",
  "reason": "component bridge_image: tag missing or UNKNOWN; component bridge_image: sha256 missing or UNKNOWN; component colab_harness: tag missing or UNKNOWN; component colab_harness: sha256 missing or UNKNOWN",
  "readback": { "summary": {"PASS": 3, "FAIL": 0, "UNKNOWN": 2} }
}
rc=2
```

配置与回滚指针现状：`config.keys=[]`（尚未传入生产 config env 文件/键）；`known_good=UNKNOWN`；`rollback={}`（未传 production previous manifest/rollback JSON）。均不得按 PASS 放行。

**部署时补齐方法（部署 lane 执行，需真实值，禁止伪造或用 UNKNOWN 通过）**：
- `bridge_image`：用实际构建/发布的镜像 ref，传入真实 `--image-ref`（无 observe-dir 模式走 `docker image inspect --format '{{.Id}}'` 得 sha256；或提供真实镜像产物的 tag/version sidecar + 镜像内容摘要），把 tag 与 digest 写入 manifest。
- `colab_harness`：提供实际 `colab-lab/harness` 制品/目录（或 `--colab-harness`/`COLAB_HARNESS_PATH`）及其版本 sidecar/tag，由脚本计算真实目录/文件 sha256；不得留 UNKNOWN。
- `known_good` 与 rollback：用生产当前 known-good/previous manifest 生成 rollback JSON（`--previous-manifest`/`--rollback-point-json`），确认 `previous_manifest_sha256` 为真实 64 位 sha256；采集生产 `sha-b4ce142`/当前部署 manifest。
- 配置键：用生产实际 config env 文件/键（`--config-env-file`/`--config-key`）生成每个键的 hash（脚本不存值，报告不泄密）。
- 完成后重新生成候选 manifest 并重跑 `deploy-atomic.py preflight`，直到 `status=PASS` 且 `UNKNOWN=0`，再执行 canary/切换。

## 5. 回滚点

- 集成前 `origin/main`：`9e5fba8638b73503afca37e5c48ae944168c5c5c`（当前线上代码/PR 合并前回滚基线；本次未改远端 main）。
- `origin/beta` pin：`b9a5a8d88174b85485e80ffb2959cf1d2df5c82a`（不删除、不改写 beta）。
- 生产线上版本：`sha-b4ce142`（对应提交 `b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0`）；若当前正在部署/已提升 `9e5fba8`，则上一已知可回滚线上点为 `sha-b4ce142`。部署实际执行前必须以生产 manifest/rollback JSON 核对，不能只凭报告标签；本报告未访问生产，生产 manifest sha/previous_manifest 仍属 UNKNOWN，部署时补采。
- 本集成分支可回滚点：`9db4f7abcf1bc64049c4e6ef9be193e8a08fa823`；若集成 PR 合并后需回滚，按 main merge revert 或回退至合并前 `9e5fba8`，不删除 beta/集成分支。

## 6. 部署后回测清单（部署 lane 执行，本次未执行）

1. **四仓 canary**：对 `bridge`、`colab-lab`、`one-agent`、`newapi` 做四仓只读/按仓能力边界 canary；核对 `four_repo_read`、`capability_exact_repo`（精确仓可读、他仓拒绝）、`insteadof` 重写、spawn/transcript/DB 记录；出现 `UNKNOWN` 按既有策略 stop 不推进，禁止跳过。
2. **dash 会话数**：部署前后对比 `/healthz`、`/api/state`，记录 `sessions` 总数、`queue`/`session_reconcile`/`failures`/`events_err`、`generated_at` 刷新；确认无异常掉会话或积压。
3. **删支路径**：在授权 canary 分支验证 beta 集成后源分支清理/删除（静态 gate + ancestry proof、broker 权限边界），确认只删目标源分支、拒绝越权仓库；严禁删 `main`/`beta`/其他 lane 分支。
4. **session-backups retention**：验证按 count/age/total bytes 上限清理与 `settled-session` 门控；未 settled/活跃会话不得被删，dry-run/实际删除计数与日志可回放。
5. **STREAM-DROP 4 小时对比**：对比部署前/后各 4 小时 `STREAM-DROP`/tunnel 断开分类日志（含 `class=tunnel-closed`、abnormal/1006 等按类计数、流恢复率）；结合本机 `internal/relay` 计时抖动观察项，确认无异常增长或持续漏判。

## 7. 并行支合入顺序 / rebase 建议

当前远端观测（read-only）：
- `origin/fix/retention-delete-to-main-20261219` = `97ad6c843714751cb8969bfc05c5d58f8a441939`，`merge-base(main, 该支)=9e5fba8`，基于当前 main，ahead main=4 / behind main=0；4 提交涉及 `Makefile`、`cmd/bridge/branch*.go`、`deploy/session-backups-retention*`、`internal/branchcleanup`、`internal/credbroker`（bundle/capability/gitrelay/ancestry 等）、文档与报告。`git cherry origin/beta` 对比显示 `d0a178d`、`985b4a8`、`21162ff` 已在 beta 中有等价补丁（`-`），`97ad6c8` 与 beta `00fdc40` 同名但 `internal/credbroker/{bundle,capability,gitrelay}.go` 内容哈希不同，仍需按增量核对；对本集成树 `merge-tree` 已出现 `Makefile` 冲突与 `reports/session-backups-retention-20261218.md` add/add 冲突。
  - **建议顺序**：先落本 beta 整提集成 PR（当前 GO），再把 retention 支 **rebase 到合并后的 main**，按 patch/语义丢弃已由 beta 集成覆盖的等价提交，仅重放真实增量（如 `97ad6c8` 的 credbroker 修正）；解决 Makefile/报告冲突后重跑 `go test ./internal/credbroker ./internal/branchcleanup ./cmd/bridge`、`deploy` retention Python 测试及授权删支 canary。若业务坚持 retention 先入 main，则本集成分支必须先重 merge 新 main 并重解同样 2 处冲突、重跑全部门禁，成本更高，不推荐。
- `origin/fix/p0-integrate-quarantine-zombie-20261219` = `3d4b88626cf8723319661c347fd7edd2eaf8b6df`，基于 `b4ce142`（落后当前 main 8 个提交），ahead main=15（含 merge commits）；涉及 `cmd/acp-remote/migrate.go`、`cmd/acp-remote/cooldown_terminal_resume_test.go`、`cmd/bridge/sched*.go`、`internal/sched/{codegapi,colab,zombieclose}.go`、文档/夹具。对本集成树 `merge-tree` 仅报 `cmd/acp-remote/migrate.go` 内容冲突（其余 sched/zombie 文件可自动合并但必须做语义复核）。
  - **建议顺序**：不要基于旧 `b4ce142` 直接合 main；先落 beta 整提集成 PR，再把 quarantine/zombie 支 rebase 或 merge 到提升后的 main（或先叠在本集成头上做验证）。冲突解决时必须以集成后的挂起/心跳+beta 冷却分类为基线，再合入其 terminal cooldown backoff（`maxMigrationTerminalBackoffs`、`ledger.thaw`/`rearm`、`tryTerminalResume`）与确定性夹具改动，不能把 `migrate.go` 回退到 `b4ce142`；重跑 `cmd/acp-remote` 的 cooldown/no-alt/FI 测试、`internal/sched` zombie/cooldown 测试及 regress，并核对它与 beta 已有等价补丁避免重复提交。

（beta 独有提交分族理由引用 `6220` 报告 `@69cdf68` 结论，不在本报告重做全量审计；仅在本次新 pin 上重新验证接缝与门禁。）

## 8. 新问题、风险与 UNKNOWN 清单

- **UNKNOWN（部署阻塞）**：候选 manifest 的 `bridge_image` tag/sha256、`colab_harness` tag/sha256；`known_good=UNKNOWN`、生产 rollback/config 键未采集；`preflight status=UNKNOWN rc=2`。部署 lane 按第 4 节补齐并复检前不得放行。
- **观察项（非代码阻塞）**：`internal/relay` 的 `TestStreamDropTunnelClosedPerStream` 在本机 2 核且并行 lane 构建负载下聚合跑超时（等待 `class=tunnel-closed` 2s 窗口），单包重跑 `2.747s` PASS、聚焦 `-count=5` `1.524s` PASS；建议 CI/发布验证避免与高 CPU 任务并发，必要时单独重跑确认。
- **工具面注意**：`lane_notify` 的 `external_id` 不接受斜杠，本任务使用 `fix-bridge-beta-promote-integrate-20261219`（hyphen-only）；首次 `git push` 遇到 HTTP 502 `RPC failed`/sideband packet，重试成功；均不影响仓库结果。
- **未执行项**：未创建 main PR、未合并 main/beta、未部署、未删除任何远端分支、未改共享 `/work/bridge`；上述部署后回测（第 6 节）须由部署 lane 在生产/ canary 真跑补证。
- 证据引用：`$T/logs/{build.txt, acp-seam-final.txt, key-go-tests.txt, relay-rerun.txt, relay-focus.txt, deploy-pytests.txt, regress.txt, dash-smoke.txt}`，候选 manifest 见 `reports/bridge-beta-promote-integrate-20261219-manifest.json`。

BRIDGE-BETA-PROMOTE-INTEGRATE-DONE
