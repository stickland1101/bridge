# MIGRATION-PROBE-TRANSIENT-20261221

- Marker: `MIGRATION-PROBE-TRANSIENT-DONE`
- repo: `bridge`
- 分支: `fix/migration-probe-transient-20261221`（仅推本分支，未推 `main`/`beta`）
- 基线: `f3d96344`（7340 spawn probe transient 已合入）
- 隔离 clone: `/work/bridge-migprobe-1010`
- 未部署；以下均为仓库内测试/夹具证据，不声明线上已生效。

## 定位与未复用原因

- spawn 侧（7340）实现在 `cmd/acp-remote/cred_repo_probe.go`：
  - 分型 `classifyRepoProbeStatus`（`cred_repo_probe.go:270`），transient 只来自传输/超时/5xx/限流一类；
  - 退避 `repoProbeRetryDelay`（`:322`）与 wall-clock 预算 `repoProbeRetryBudget`（`:343`，默认 3m，
    `BRIDGE_REPO_PROBE_RETRY_BUDGET` 可调，另有 `BRIDGE_REPO_PROBE_RETRY_ATTEMPTS` 硬上限）；
  - 重试记账 `beginRepoProbeRetry`（`:385`），预算从本 dispatch 第一次 transient 失败起算。
- 迁移侧调用点：
  - `migrate.go:854` `armDispatchRepoProbe` 在替换租约上重新 arm；
  - `migrate.go:1360` `takeRepoProbeFailure` 消费失败；transient 时撤销 `probe-transient` 并调用同一个
    `beginRepoProbeRetry`；
  - `migrate.go:2125` 迁移会话 `OnWelcome` 里 `verifyDispatchRepoAccess`。
- 失败原文里的 `attempts=2` 是 `repoProbeRetryAttempts()`（`credRepoProbeRetries+1`）：已用掉一次重试后预算耗尽。
- 为什么没复用成功：迁移侧虽然调用了共享的 retry 记账，但 `retry=false` 后直接走
  `repoProbeBlockedResult` 终局；没有 spawn 侧的 wall-clock 候选复用语义，也没有缓存/已有 checkout 的
  降级证据。7340 只修了 spawn 收场，迁移 resume 仍会把 transient 当成不可恢复失败。

## 先失败夹具（修复前原文，rc=1）

夹具 `cmd/acp-remote/migrate_probe_transient_20261221_test.go` 驱动真实 stage7 broker、真实 session server/
adapter、真实 probe HTTP transport，不伪造 `migrateSession`/resume。修复前（checkpoint `3458bb9`）运行：

```
transient probe ended the migration: rc=1 fatal="派发 capability 仓库探测失败（repo probe failed；dispatch blocked）: class=transient attempts=2 repo=stickland1101/bridge.git backend=lease-b lease=lease-mig status=0 denial= hint=\"\" detail=probe transport error: Get \"http://127.0.0.1:33811/v1/git/git/github/stickland1101/bridge.git/info/refs?service=git-upload-pack\": context deadline exceeded"
--- FAIL: TestMigrationProbeTransientThenRecovers
cached known repo did not degrade: rc=1 fatal="派发 capability 仓库探测失败（repo probe failed；dispatch blocked）: class=transient attempts=2 repo=stickland1101/bridge.git backend=lease-b lease=lease-mig status=0 denial= hint=\"\" detail=probe transport error: Get \"http://127.0.0.1:34877/v1/git/git/github/stickland1101/bridge.git/info/refs?service=git-upload-pack\": context deadline exceeded"
--- FAIL: TestMigrationProbePersistentTransientCacheDegrades
--- PASS: TestMigrationProbeDeterministic401Terminal
```

## 修复

- transient：沿用 spawn 侧同一 wall-clock 预算与 `beginRepoProbeRetry`（不新增上限）；预算耗尽后不再终局，
  而是 `CRED-DISPATCH-PROBE-SUSPEND` + 现有迁移挂起/退避窗口（`registerNoAltSuspend`、
  `migrationNoAltBackoff`），每轮重置 probe burst 预算后重试。等待被中断时返回可 resume 结果
  （`Migratable=true`、`ErrorCode=repo_probe_transient`），不再返回裸 `cancelled`。
- 降级：仅 transient 且仅迁移 resume 生效。证据为同 broker+repo 的已知成功缓存，或目标工作区已是同一
  repo 的 checkout（origin 归一化相等、HEAD 可读；不做 origin 网络探测）。必须显式记录
  `CRED-DISPATCH-PROBE-DEGRADED ... degraded=true reason=...`，并写入 `MIGRATE-OK probe_degraded=...`；
  不存在静默假 OK。
- deterministic（401/403/仓不存在等）：不降级、不重试、不烧预算，仍终局 structured blocked。
- harvest 失败保持独立：`isoHarvest.Unreachable` 只报告给用户并出现在 SUSPEND 日志
  `harvest_unreachable=true`，不改变 probe 分类或重试预算。
- spawn 路径不降级：`setRepoProbeMigration` 把证据降级严格限定在迁移 resume；7340 spawn 语义不变。

## 三态冒烟（真实组件，rc 与关键行原文）

命令：`go test ./cmd/acp-remote -run '^TestMigrationProbe(...)$' -count=1 -v`

1. transient 后恢复（`--- PASS`，`SMOKE-STATE transient-then-recovers resumed=true rc=0`）：

```
CRED-DISPATCH-PROBE-TRANSIENT trace=t-mig-probe backend=lease-b lease=lease-mig repo=stickland1101/bridge.git id=85aee2c43ccb class=transient status=0 code= hint="" detail=probe transport error: Get "http://127.0.0.1:36623/v1/git/git/github/stickland1101/bridge.git/info/refs?service=git-upload-pack": context deadline exceeded
CRED-DISPATCH-PROBE-RETRY trace=t-mig-probe backend=lease-b lease=lease-mig repo=stickland1101/bridge.git class=transient attempt=2/32 wait=1ms budget=60ms remaining=60ms status=0 code= detail=probe transport error: Get "http://127.0.0.1:36623/v1/git/git/github/stickland1101/bridge.git/info/refs?service=git-upload-pack": context deadline exceeded
CRED-DISPATCH-PROBE-SUSPEND trace=t-mig-probe backend=lease-b lease=sched-lease-b repo=stickland1101/bridge.git class=transient wait=100ms n=1 elapsed=323ms remaining=7.677s harvest_unreachable=true
MIGRATE-OK trace=t-mig-probe from=lease-a to=lease-b dur=654.344568ms load=8.377244ms degraded=false probe_degraded= exited=true code=0
```

2. transient 持续 + 已知仓缓存降级（`--- PASS`，`SMOKE-STATE persistent-transient-cache-degrade resumed=true rc=0`）：

```
CRED-DISPATCH-PROBE-DEGRADED trace=t-mig-probe backend=lease-b lease=lease-mig repo=stickland1101/bridge.git id=be8d11b5405b class=transient degraded=true reason=known_repo_cache_hit status=0 code= hint="" detail=probe transport error: Get "http://127.0.0.1:41065/v1/git/git/github/stickland1101/bridge.git/info/refs?service=git-upload-pack": context deadline exceeded
MIGRATE-OK trace=t-mig-probe from=lease-a to=lease-b dur=215.984711ms load=7.139342ms degraded=false probe_degraded=known_repo_cache_hit exited=true code=0
```

   已有 checkout 证据同样显式（`--- PASS`，`SMOKE-STATE existing-checkout-degrade resumed=true rc=0`）：

```
CRED-DISPATCH-PROBE-DEGRADED trace=t-mig-probe backend=lease-b lease=lease-mig repo=stickland1101/bridge.git id=4f3c2670e873 class=transient degraded=true reason=existing_checkout:origin_matches head_ok=true status=0 code= hint="" detail=probe transport error: Get "http://127.0.0.1:36319/v1/git/git/github/stickland1101/bridge.git/info/refs?service=git-upload-pack": context deadline exceeded
MIGRATE-OK trace=t-mig-probe from=lease-a to=lease-b dur=265.357249ms load=7.03018ms degraded=false probe_degraded=existing_checkout:origin_matches head_ok=true exited=true code=0
```

3. deterministic 401 终局（`--- PASS`，`probes=2`，无 RETRY/SUSPEND）：

```
SMOKE-STATE deterministic-401-terminal rc=1 fatal="派发 capability 仓库探测失败（repo probe failed；dispatch blocked）: class=denied attempts=1 repo=stickland1101/bridge.git backend=lease-b lease=lease-mig status=401 denial=capability-revoked hint=\"token revoked\" detail=HTTP 401 code=capability-revoked hint=token revoked" probes=2
CRED-DISPATCH-PROBE-BLOCKED trace=t-mig-probe backend=lease-b lease=lease-mig repo=stickland1101/bridge.git id=f9e1624eefaf class=denied status=401 code=capability-revoked hint="token revoked" detail=HTTP 401 code=capability-revoked hint=token revoked
```

（第三态 rc=1 是测试断言的终局 blocked；测试本身 PASS。）

## 回归与真实 broker 冒烟

- 相关 go tests：
  `go test ./cmd/acp-remote -run 'RepoProbe|MigrationNoAlt|MigrationIntegrationDualLeases|MigrationProbe|ResumableProbeSuspend' -count=1`
  → `ok github.com/stickland1101/bridge/cmd/acp-remote 5.725s`。
- 7340 spawn probe 验收：`bash scripts/acceptance-spawn-probe-transient-20261221.sh /work/bridge-migprobe-1010`
  → 外层 `SUMMARY pass=7 fail=0`，内层 `SUMMARY pass=6 fail=0`（f2p transient 候选复用/预算有界、
  deterministic 401/403、normal 200、7264 breaker/rootfix2 全 PASS）。
- 真实 broker 冒烟：`go build -o /tmp/cred-broker-migprobe ./cmd/cred-broker` 后
  `BRIDGE_SMOKE_BROKER_BIN=/tmp/cred-broker-migprobe go test ./cmd/acp-remote -run '^TestSmokeRealBrokerRepoProbe' -count=1 -v`
  → 两个 smoke 均 PASS；关键行：

```
SMOKE-SUCCESS CRED-DISPATCH-PROBE trace=smoke-trace backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git id=723c415e8ee3 class= ok=true status=200 code= hint="" dur=4ms
SMOKE-MISMATCH CRED-DISPATCH-PROBE trace=smoke-mismatch backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git id=cc4f100a53df class=denied ok=false status=403 code=repo-not-allowed hint="capability is bound to a different repository" dur=4ms
SMOKE-TRANSIENT-RETRY-SUCCESS CRED-DISPATCH-PROBE trace=smoke-transient-trace backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git id=017d93a98716 class=transient ok=false status=0 code=probe transport error: Get "http://127.0.0.1:46463/v1/git/git/github/stickland1101/colab-lab.git/info/refs?service=git-upload-pack": context deadline exceeded hint="" dur=83ms
```

## 改动文件

- `cmd/acp-remote/cred_repo_probe.go`：known-repo 缓存、迁移范围内的显式降级、burst 预算重置；共享分型不变。
- `cmd/acp-remote/main.go`：runner 证据/缓存/降级字段；`probeCheckoutFacts` 与 `probeCheckout` 拆分（证据不探 origin）。
- `cmd/acp-remote/migrate.go`：迁移 probe 预算耗尽后的挂起/退避、可 resume 结果、checkout 证据接线、
  `MIGRATE-OK probe_degraded=`。
- `cmd/acp-remote/migrate_cooldown.go`：`repo_probe_transient` 的 exhausted code。
- `cmd/acp-remote/cred_repo_probe_test.go`：降级只在迁移范围生效、缓存/证据/开关单测。
- `cmd/acp-remote/migrate_probe_transient_20261221_test.go`：三态 + 已有 checkout 降级 + 可 resume 单测。

## 线上回测建议（部署后）

- 合成 WS 断连迁移 canary：在 canary lane 上人为制造 `transport_abnormal_close`，同时让 repo probe 上游短时
  超时/延迟，验证出现 `CRED-DISPATCH-PROBE-SUSPEND` 且不出现 `dispatch_repo_probe_failed` 终局，会话最终
  在原 sid 上继续。
- 已知仓/已有 checkout canary：同一 broker+repo 先成功一次，再在迁移窗口注入 transient，验证
  `degraded=true reason=...` 与 `MIGRATE-OK probe_degraded=...` 成对出现，且不是静默 OK。
- deterministic canary：注入 401/403，验证仍一次即终局、无 RETRY/SUSPEND、probe 总数不增长。
- 观察结算：迁移中 probe transient 的 lane 应以 `repo_probe_transient` 可恢复状态结算，而不是
  `cancelled`；同时对比 harvest-unreachable 计数与 probe 失败计数，确认没有互相放大。
- 未部署前不声明任何线上效果；以上仅是部署后的回测方案。
