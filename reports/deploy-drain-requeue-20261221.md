# 部署窗口 spawn 丢失根治（6246）

- 分支：`fix/deploy-drain-requeue-20261221`
- 基线：`origin/beta` = `4dfc4903de7b7ceb963d6b6aa4a361fbe542fe45`（隔离 worktree `/work/bridge-drain-0203`）
- 代码 checkpoint：`da795cf5ffd03abee236da4ca04c87d3cf889881`
- 隔离临时目录：`/tmp/lane-deploy-drain-requeue-20261221/`
- 结算标记：`DEPLOY-DRAIN-REQUEUE-DONE`

## 1. 结论

生产 6246 的原始错误链为：

```text
no capability could be issued: capability-only: capability issuance failed:
cred-dispatch: resolve parent lease binding: cred-dispatch: admin socket:
Get "http://unix/v1/capability/self": dial unix /home/collin/.local/state/bridge/cred-broker/admin.sock:
connect: no such file or directory (backend=... trace=1a68d571); refusing static-PAT fallback
```

部署重建容器时 cred-broker 的 admin unix socket 尚未出现（或父租约 token 文件尚未重建），
非 deferred 形态（`BRIDGE_DISPATCH_DEFER=off`，或等待预算为 0 等不走延迟绑定 hold 的路径）
已进入 `runTargets` 的 spawn 循环。凭据/capability 步骤把该部署窗传输错误当成确定性全局
凭据终局，直接走 `capabilityStep` fatal，输出 `capability_unavailable` 并 fail-closed 结束；
codeg 侧只看到 cancelled 空壳，任务派发丢失。

本刀仅把**凭据面部署窗传输失败**（admin socket absent/refused/timeout 或 per-repo 父租约
token 文件尚未重建）接入现有 `handleStepError` → `handleTransientSpawnFailure` →
`spawnRetryBackoff`/`waitSpawnBackoff` 的同一套短熔断退避重试机制：broker 回来后同一目标
自动重试并成功；超出等待预算时显式以 `dispatch_queue_exhausted` 有界失败收场，不再在第一次
尝试就烧成 `capability_unavailable` 并丢任务。未新增第二套机制，未改变 capability 下发、
校验、禁止本地 adapter 回退和禁止静态 PAT 回退的安全语义。

## 2. 根因定位（文件:行）

### 2.1 生产终局路径

- `cmd/acp-remote/main.go:3098` `capabilityStep` 定义：`fatalFormat` 为
  `"no capability could be issued: %v (backend=%s trace=%s); refusing static-PAT fallback"`，
  `adapterStep: true, noLocalFallback: true`。
- `cmd/acp-remote/main.go:3569` 与 `:3603`：spawn 循环中凭据刷新/ capability 下发失败调用
  `r.handleStepError(target, err, "capability_unavailable", i, len(targets), capabilityStep)`。
- `cmd/acp-remote/main.go:3145` `handleStepError`：先查 `spawnBudgetCause()`，再调用
  `isTransientSpawnError(err)`；若不是瞬时错误，则按 `noLocalFallback` 落到
  `cmd/acp-remote/main.go:3201-3205` 的 `decisionf(..., "fatal", ...)`、
  `surfaceFatal(...)` 与 `stepFatal` 终局。该 fatal 即生产 `capability_unavailable`
  cancelled/丢失派发路径。
- 修复前 `cmd/acp-remote/spawn_breaker.go` 的 `isTransientSpawnError` 仅匹配 HTTP 5xx/429
  与一组通用传输字符串（`service unavailable`、`connection reset`、`i/o timeout` 等），
  不包含 Unix admin socket 的 `connect: no such file or directory` / `connect: connection refused`，
  也不包含父租约 token 文件缺失；因此部署窗 transport 错误被判定为确定性 fatal，而不是
  交给 `handleTransientSpawnFailure`。

### 2.2 先失败验收证据（未修基线）

验收脚本：`scripts/acceptance-deploy-drain-requeue-20261221.sh`
夹具：`scripts/acceptance/deploy-drain-requeue-20261221/cred_drain_requeue_fixture_test.go.fixture`
（经 `go test -overlay` 注入 `cmd/acp-remote/zz_acceptance_deploy_drain_test.go`；现网形态：
lease 模式、0600 Unix admin socket、精确 repo token map、真实 broker admin handler、
真实 probe HTTP、真实 refresh 报告 JSON、真实 adapter 脚本、`BRIDGE_DISPATCH_DEFER=off`）。

未修代码上先跑同一脚本，结果为 `=== SUMMARY pass=3 fail=2 ===`（`rc=1`）：

- `f2p_broker_deploy_window_backoff_retry` FAIL：broker socket 缺席 350ms 时立即返回
  `capability_unavailable` JSON-RPC 错误帧，包含 `no capability could be issued ... refusing static-PAT fallback`。
- `f2p_broker_outage_bounded` FAIL：`outage terminated via old fail-closed capability fatal instead of bounded retry`。
- `p2p_healthy_normal_spawn`、`p2p_existing_capability_fail_closed`、`p2p_lane_notify` 均 PASS。

基线原文（已脱敏）：

```text
=== CASE f2p_broker_deploy_window_backoff_retry rc=1 ===
... "message":"会话中断 (error_code=capability_unavailable ...): no capability could be issued: ... admin socket: ... connect: no such file or directory ... refusing static-PAT fallback"
=== RESULT f2p_broker_deploy_window_backoff_retry FAIL rc=1 ===
=== CASE f2p_broker_outage_bounded rc=1 ===
... outage terminated via old fail-closed capability fatal instead of bounded retry: "no capability could be issued: ... connect: no such file or directory ... refusing static-PAT fallback"
=== RESULT f2p_broker_outage_bounded FAIL rc=1 ===
=== SUMMARY pass=3 fail=2 ===
```

## 3. 最小根治改动

1. `cmd/acp-remote/cred_deploy_hold.go:85` 新增 `isCredPlaneDeployWindowError(err error) bool`：
   - 只识别带 `cred-dispatch` + `admin socket` 的凭据 admin socket 部署窗传输错误，以及
     `lease capability unavailable` + `lease token file` 的文件缺失；
   - 明确排除确定性配置/权限/路径长度/校验/4xx-5xx 拒绝错误（`not configured`、`must be`、
     `not a symlink`、`not a regular file`、`is not 0600`、`mode `、`empty`、
     `exactly one token`、`no lease token`、`differs from declared`、`is not clean`、
     `is larger than`、`unsupported`、`permission denied`、`invalid argument`、
     `file name too long`、`status 4`/`status 5`），这些仍立即 fail-closed；
   - 对真实 `url.Error`/`net.OpError` 链用既有 `credPlaneDialTransient` 判定
     `fs.ErrNotExist`/`ECONNREFUSED`/`EAGAIN`/timeout，同时兼容合成错误串中的
     `connect: no such file or directory`、`connect: connection refused` 等文案。
2. `cmd/acp-remote/spawn_breaker.go:404` 在 `isTransientSpawnError` 中调用上述判定，直接复用
   既有 `handleTransientSpawnFailure`、`markSpawnBreaker`、`spawnRetryBackoff`、
   `waitSpawnBackoff` 与 `transientDeadline`：单目标退避重试，多目标按既有熔断换端逻辑处理；
   broker 恢复后同目标重新走完整 spawn 步骤并成功；预算耗尽走既有
   `transientRetryExhausted` → `dispatch_queue_exhausted`，不产生 `capability_unavailable` 假终局。
3. `cmd/acp-remote/cred_deploy_hold.go:41` `credPlaneUnavailableReason` 增补对
   `LeaseTokenFiles`（per-repo token map）中缺失 token 文件的 hold 原因上报，使 deferred 部署门
   与 lease mode 的父租约 token 重建形态一致；不改变 hold 的等待/预算语义。
4. 新增单元测试 `cmd/acp-remote/deploy_drain_requeue_test.go`：
   - `TestCredPlaneDeployWindowErrorClassification`：真实缺失 unix socket 产生的错误链必须
     transient；生产形态字符串、connection refused、token map 文件缺失必须 transient；
     旧配置错误、`dial refused`、socket not configured、permission denied、token mode 非 0600、
     broker 403 必须保持 fatal。
   - `TestCredPlaneUnavailableReasonReportsMissingLeaseTokenMap`：deferred hold 原因包含 repo 与缺失路径。

未改动任何 capability 签发/校验代码，未加入静态 PAT/本地 adapter 回退，未改部署脚本。

## 4. 修复后验收（PASS / PASS_TO_PASS）

同一验收脚本修复后重跑：

```text
=== CASE f2p_broker_deploy_window_backoff_retry rc=0 ===
=== RESULT f2p_broker_deploy_window_backoff_retry PASS ===
=== CASE f2p_broker_outage_bounded rc=0 ===
=== RESULT f2p_broker_outage_bounded PASS ===
=== CASE p2p_healthy_normal_spawn rc=0 ===
=== RESULT p2p_healthy_normal_spawn PASS ===
=== CASE p2p_existing_capability_fail_closed rc=0 ===
=== RESULT p2p_existing_capability_fail_closed PASS ===
=== CASE p2p_lane_notify rc=0 ===
=== RESULT p2p_lane_notify PASS ===
=== SUMMARY pass=5 fail=0 ===
```

- 命令：`./scripts/acceptance-deploy-drain-requeue-20261221.sh /work/bridge-drain-0203`
- 结果：`rc=0`，`pass=5 fail=0`。
- F2P 恢复路径日志：同一 deployment window 内依次出现 `stage=capability outcome=refuse
  error_code=capability_unavailable` 与 `outcome=queue ... reason=transient_backoff failures=1 wait=40ms`，
  broker 恢复后 `stage=capability outcome=ok`、`stage=spawn outcome=exit exit=0`，且
  `session/new` 只到达已准入 lease 1 次。
- 有界断连路径日志：反复 `outcome=queue reason=transient_backoff` 后到
  `stage=capability outcome=fail error_code=dispatch_queue_exhausted ...
  reason=transient_retry_budget_exhausted`，无旧 `no capability could be issued` fatal。
- P2P：正常 broker 在线 spawn 无 `SPAWN-BREAKER-OPEN`/`CRED-DISPATCH-REFUSE`；既有
  `TestCapabilityFailureTerminalNoLocalFallback`、`TestCredRefreshFailureStepsToNextLease`、
  `TestCredFailureInDeferredModeRequeues`、`TestDispatchProofRequiredBeforeIssuerContact`
  全 PASS；`python3 deploy/test_lane_notify_inbox.py` PASS。

单元测试（clean harness env，避免宿主注入的 `BRIDGE_SESSION_TMP` 干扰既有
`TestEnvPairsForSessionTmpFallback`）：

```text
$ env -u BRIDGE_SESSION_TMP -u TMPDIR go test ./cmd/acp-remote ./internal/credbroker -count=1
ok   github.com/stickland1101/bridge/cmd/acp-remote   104.959s
ok   github.com/stickland1101/bridge/internal/credbroker 67.645s
rc=0
```

定向单测 `go test ./cmd/acp-remote -run
'^(TestCredPlaneDeployWindowErrorClassification|TestCredPlaneUnavailableReasonReportsMissingLeaseTokenMap)$'`
亦 `PASS`。

## 5. 冒烟（模块 + 确切命令 + 结果原文/脱敏/rc）

### 5.1 修改模块：`cmd/acp-remote`（真实构建 + 真启动二进制 + 真 broker/admin socket 接口）

- 构建命令：
  `go build -o /tmp/lane-deploy-drain-requeue-20261221/bin/acp-remote ./cmd/acp-remote`
  → `BUILD_RC=0`；二进制 `sha256` 前缀 `2e1f93786a78d33b`。
- 真二进制冒烟命令（夹具经 `-overlay` 注入，`SMOKE_ACP_BIN` 指向上面的真二进制）：

```text
cd /work/bridge-drain-0203
SMOKE_ACP_BIN=/tmp/lane-deploy-drain-requeue-20261221/bin/acp-remote \
  go test -overlay /tmp/lane-deploy-drain-requeue-20261221/overlay.json \
  ./cmd/acp-remote -run '^TestSmokeRealBinaryDeployDrainRequeue$' -count=1 -v
```

- 真实链路：启动编译后的 `acp-remote` 进程，读取 0600 env 文件，连接真实 HTTP 假 lease
  （health 返回 `bridge_version` + cred plane 能力），使用真实 0600 Unix cred-broker
  `AdminHandler()`（admin socket 在启动后 1500ms 才出现），真实 probe HTTP 与 refresh 报告，
  发送 `initialize` / `session/new`。
- 结果原文（脱敏，rc=0）：

```text
SMOKE-BINARY-DEPLOY-DRAIN-OK broker_hits=4 session_new=1 decision=[dispatch-decision] ... trace=smoke-binary-deploy-drain stage=capability outcome=ok ... stage=spawn outcome=exit error_code=- backend=lease-acc-drain exit=0 reason=
--- PASS: TestSmokeRealBinaryDeployDrainRequeue (1.71s)
PASS
SMOKE_RC=0
```

### 5.2 修改模块：`cmd/acp-remote`（既有真实接口验收脚本）

- 命令：`./scripts/acceptance-deploy-drain-requeue-20261221.sh /work/bridge-drain-0203`
- 结果原文：`=== SUMMARY pass=5 fail=0 ===`，`SCRIPT_RC=0`；包含真实 broker admin
  Unix socket 调用、真实 lease HTTP、`session/new` 真转发与 `python3 deploy/test_lane_notify_inbox.py`
  真实 lane_notify 入箱脚本调用。

说明：除 `cmd/acp-remote` 外没有修改其他生产模块；未执行部署、未推 `main`/`beta`，
未做生产现网 canary；现网 broker/admin 端不可直接观测部分仅以本地同形真实 socket/HTTP
与夹具覆盖，不冒充生产数据面验证。

## 6. 新问题

无。

## 7. 结算

- 仅推送分支 `fix/deploy-drain-requeue-20261221`，未直推 `main`/`beta`，未部署。
- 已推送代码 checkpoint `da795cf5ffd03abee236da4ca04c87d3cf889881`，本报告随分支追加提交
  推送；最终远端头以 `git ls-remote origin refs/heads/fix/deploy-drain-requeue-20261221`
  自核为准。
- 结算标记：`DEPLOY-DRAIN-REQUEUE-DONE`
