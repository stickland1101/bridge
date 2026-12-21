# Spawn fatal failover all（20261220）：瞬态后端失败不再致命取消

- 结论标记：`SPAWN-FATAL-FAILOVER-DONE`
- 状态：`settled-pending-merge`（分支已推送，等待合入）
- 交付分支：`fix/spawn-fatal-failover-all-20261220`
- 分支头：`839b21a8596c2d3014a9b188025fd3ba68260035`
- 基线：`main=b2ae06c236b33b5636157762b85b4f2477aec147`（PR #46 已合入）
- 隔离工作区：`/work/bridge-fatal-spawnfatal-20261220013050-6991`；基线对照 worktree：`...-baseline`（`cmd/acp-remote` 取自 `b2ae06c`）
- 未修改共享 `/work/bridge`，未直推 `main`/`beta`。

## 1. 结论

生产形态 `trace=e0978d51 stage=spawn outcome=fatal error_code=mcp_tunnel_failed backend=colab`（`MCP隧道准备失败 503 Service Unavailable: busy`）的缺口是：**MCP 隧道准备等派发前步骤把所有错误同一处理**——有下一个候选时 `outcome=next`，没有下一个候选时直接终局 `outcome=fatal`，不区分可换端的后端局部/瞬态故障（503 busy）与确定性的全局配置/凭据错误，也没有短熔断与退避重试。PR #46 只覆盖了 `artifact_failed` 的短熔断换端。

修复后：

- 后端局部/瞬态失败（HTTP 503/502/504/500/408/429、`busy`、连接重置/超时等）走统一瞬态路径：
  - 还有候选：记短熔断，`outcome=next`，立即换下一个候选；
  - 单候选或最后一个候选：记短熔断，`outcome=queue`，按已观测连续失败次数退避后重试同一候选，不烧掉候选、不终局取消；
  - 熔断窗口复用既有 `artifactBreakerTTL=2m`（短窗口，到期自动重试）；退避基数复用 `BRIDGE_DISPATCH_RECHECK`（默认 1s），时长为 `base × failures`；总等待预算复用现有 `waitBudget`，预算为 0 表示不限；**未新增自造重试次数/槽位上限**。
- 确定性全局配置/凭据错误仍 fail-closed 终局并显式命名（例如 `CRED-DISPATCH-CONFIG-ERR ... BRIDGE_CRED_ADMIN_SOCKET is empty`、`outcome=fatal error_code=cred_refresh_failed`、拒绝静态 PAT 回退）。
- 延迟握手模式下瞬态重试预算耗尽交回既有排队预算处理（`requeueWanted`），不提前发终局帧。

## 2. spawn 致命路径枚举（代码为准）

`runTargets` 派发前链路通过 `handleStepError` 统一处置，终局时写 `dispatch-decision outcome=fatal` + `surfaceFatal` + `endTaskWithCode(1, errCode)`：

| 步骤 | 典型 error_code | stepSpec |
|---|---|---|
| 产物准备 | `artifact_failed` | `artifactStep` |
| agent 配置 | `agent_config_invalid` | `configStep` |
| agent 探针 | `agent_probe_failed` | `probeStep` |
| MCP 隧道准备 | `mcp_tunnel_failed` | `mcpTunnelStep` |
| workspace 推送/同步 | `sync_failed` / `workspace_unreadable` | `pushStep` |
| 凭据刷新 / 凭据面配置 | `pi_cred_ref_failed` / `cred_refresh_failed` / dispatch 配置码 | `credRefreshStep` |
| capability 下发 | `capability_unavailable` | `capabilityStep` |
| env 上传/argv | `env_upload_failed` | `argvStep` |
| 执行端拒绝凭据 | `cred_spawn_rejected` | `credSpawnStep` |

其他 spawn 终局路径：

- 无可用租约/候选：`noTargets` → `no_available_backend`；
- 防御性全失败终局：`all_backends_unavailable`（延迟模式改为回到排队）；
- 迁移前 repo probe 确定性 fail-closed（`migrate.go` / `cred_repo_probe.go`）；
- 会话迁移预算耗尽：`exhaustedCode(noAlt)`（可恢复时带 `_recoverable`）；
- 已开始会话后的异常结束：`resultErrorCode(res)` 终局（传输死亡先尝试迁移）；
- 排队预算耗尽：`dispatch_queue_exhausted`（本次瞬态重试预算耗尽在非延迟模式也显式用该码终局）。

### `mcp_tunnel` 何时 `next`、何时 `fatal`

修复前（`b2ae06c`）：

- `mcpTunnelStep.noLocalFallback=true`、`adapterStep=true`；`handleStepError` 只看“是否还有下一个 target”和“是否允许本地回退”。
- 还有下一个 target：`outcome=next`（所以双候选时第一个 503 busy 本来就会落到第二个，基线 B 行为已验证）。
- 没有下一个 target（单候选，或最后一个候选）：立即 `outcome=fatal error_code=mcp_tunnel_failed`，**不区分 503 busy 与确定性错误**；这就是本次生产致命取消的形态。

修复后：

- `isTransientSpawnError` 先于非瞬态分支拦截后端局部/瞬态错误 → `handleTransientSpawnFailure`；
- 有后续候选：`outcome=next reason=transient_failover` + `SPAWN-BREAKER-OPEN`；
- 无后续候选：`outcome=queue reason=transient_backoff` + 退避 + `stepRetry` 重跑该候选；
- 确定性配置/凭据错误不命中瞬态分类，保持原有显式 fatal 文案和错误码。

## 3. 代码改动

- `cmd/acp-remote/spawn_breaker.go`（新增）：
  - 短熔断状态持久化（`BRIDGE_SPAWN_BREAKER` → `~/.config/bridge/spawn-breaker.json` → `/tmp/bridge-spawn-breaker.json`，`fslock` + fsync + rename）；
  - `spawnBreakerOpen` / `markSpawnBreaker` / `clearSpawnBreaker` / `filterSpawnBreakerTargets`；
  - `spawnRetryBackoff`（`BRIDGE_DISPATCH_RECHECK` 或 1s × failures）、`waitSpawnBackoff`（复用 `waitBudget`，0=不限）；
  - `isTransientSpawnError`、`handleTransientSpawnFailure`、`transientRetryExhausted`。
- `cmd/acp-remote/main.go`：
  - 新增 `stepRetry` 与 `transientDeadline`；
  - `handleStepError` 瞬态早路由；
  - 所有 `handleStepError` 调用点接上 `stepRetry`（回到同一/全候选重试）；
  - `runTargets` 入口应用短熔断过滤；全部被熔断时 `outcome=queue` 退避后重试原列表；成功进入会话前清除该后端的熔断并重置退避预算。
- `scripts/acceptance-spawn-fatal-failover-all-20261220.sh` 及 fixture：
  - 503 故障只作用于实际失败操作 `/v1/fs/put`（MCP tunnel secret 上传），不消耗在探针/exec 上。

## 4. FAIL-first 验收与回归

验收脚本：`scripts/acceptance-spawn-fatal-failover-all-20261220.sh`

- 基线（未修复 `b2ae06c`）命令：

```text
cd /work/bridge-fatal-spawnfatal-20261220013050-6991-baseline
scripts/acceptance-spawn-fatal-failover-all-20261220.sh /work/bridge-fatal-spawnfatal-20261220013050-6991-baseline
```

基线 rc=1，`pass=2 fail=3`。关键原文（去敏）：

```text
=== CASE f2p_single_candidate_503_busy_retry rc=1 ===
[acp-remote] MCP-TUNNEL-FAIL trace=trace-acc-spawn-503 上传 secret (/tmp/.bridge-mcp.secret): 503 Service Unavailable: busy
[dispatch-decision] 2026-12-20T02:09:35Z trace=trace-acc-spawn-503 stage=spawn outcome=fatal error_code=mcp_tunnel_failed backend=unicom step=MCP 隧道准备失败 err=mcp tunnel prepare failed: 上传 secret (/tmp/.bridge-mcp.secret): 503 Service Unavailable: busy
    zz_acceptance_spawn_fatal_test.go:230: single candidate 503 busy must backoff/retry, not fatal: code=1 fatal="MCP tunnel (codeg-mcp wrapper) prepare failed: mcp tunnel prepare failed: 上传 secret (/tmp/.bridge-mcp.secret): 503 Service Unavailable: busy (backend=unicom trace=trace-acc-spawn-503); refusing to start session without lane_notify tools (no silent degrade, no local fallback)"
=== RESULT f2p_single_candidate_503_busy_retry FAIL rc=1 ===
```

基线 B（双候选先 503 落第二）行为本身已换端（`outcome=next` + `backend=colab session start`），但失败在新增的短熔断持久化/原因断言，说明缺口是短熔断与单候选退避，而非双候选换端：

```text
=== CASE p2p_two_candidates_first_503_to_second rc=1 ===
[dispatch-decision] ... stage=spawn outcome=next error_code=mcp_tunnel_failed backend=unicom step=MCP 隧道准备失败 err=mcp tunnel prepare failed: 上传 secret (/tmp/.bridge-mcp.secret): 503 Service Unavailable: busy
    zz_acceptance_spawn_fatal_test.go:281: short spawn breaker not persisted: open .../spawn-breaker.json: no such file or directory
=== RESULT p2p_two_candidates_first_503_to_second FAIL rc=1 ===
=== CASE p2p_503_breaker_skips_second_spawn rc=1 ===
    zz_acceptance_spawn_fatal_test.go:304: read spawn breaker: open .../spawn-breaker.json: no such file or directory
=== RESULT p2p_503_breaker_skips_second_spawn FAIL rc=1 ===
```

基线 C（旧 `artifact_failed` 验收全部 PASS_TO_PASS，正常 spawn 单测 PASS）：

```text
=== RESULT f2p_resident403_to_colab PASS ===
=== RESULT f2p_breaker_skips_second PASS ===
=== RESULT f2p_all_candidates_fatal PASS ===
=== RESULT p2p_adapter_step PASS ===
=== RESULT p2p_handle_step PASS ===
=== RESULT p2p_artifact_breaker_unit PASS ===
=== SUMMARY pass=6 fail=0 ===
=== RESULT c_old_artifact_acceptance PASS ===
=== RESULT p2p_normal_spawn_units PASS ===
=== SUMMARY pass=2 fail=3 ===
```

- 修复分支命令：

```text
cd /work/bridge-fatal-spawnfatal-20261220013050-6991
scripts/acceptance-spawn-fatal-failover-all-20261220.sh /work/bridge-fatal-spawnfatal-20261220013050-6991
```

修复后 rc=0，`pass=5 fail=0`（外层 5 例；`c_old_artifact_acceptance` 内部 6 例也全 PASS）。关键原文：

```text
=== CASE f2p_single_candidate_503_busy_retry rc=0 ===
[dispatch-decision] 2026-12-20T01:51:44Z trace=trace-acc-spawn-503 stage=spawn outcome=queue error_code=mcp_tunnel_failed backend=unicom step=MCP 隧道准备失败 reason=transient_backoff failures=1 wait=50ms err=mcp tunnel prepare failed: 上传 secret (/tmp/.bridge-mcp.secret): 503 Service Unavailable: busy
=== RESULT f2p_single_candidate_503_busy_retry PASS ===
=== CASE p2p_two_candidates_first_503_to_second rc=0 ===
[dispatch-decision] 2026-12-20T01:52:04Z trace=trace-acc-spawn-503 stage=spawn outcome=next error_code=mcp_tunnel_failed backend=unicom step=MCP 隧道准备失败 reason=transient_failover failures=1 err=mcp tunnel prepare failed: 上传 secret (/tmp/.bridge-mcp.secret): 503 Service Unavailable: busy
=== RESULT p2p_two_candidates_first_503_to_second PASS ===
=== CASE p2p_503_breaker_skips_second_spawn rc=0 ===
=== RESULT p2p_503_breaker_skips_second_spawn PASS ===
=== RESULT c_old_artifact_acceptance PASS ===
=== CASE p2p_normal_spawn_units rc=0 ===
=== RESULT p2p_normal_spawn_units PASS ===
=== SUMMARY pass=5 fail=0 ===
```

说明：

- A（F2P）：单候选 503 busy 修复前 `fatal` 取消，修复后 `outcome=queue reason=transient_backoff` 退避重试成功，无会话取消；
- B（P2P）：双候选第一个 503 busy 落到第二个，修复后同时记录 `reason=transient_failover` 与短熔断；
- 第二次 spawn 在短熔断窗口内跳过故障后端（`SPAWN-BREAKER-SKIP`/`SPAWN-BREAKER-OPEN`）；
- C：旧 `artifact_failed` 6 项验收与正常 spawn 单测无回归。

验收日志：`/tmp/bridge-fatal-spawnfatal-20261220013050-6991/baseline-acc.log`（rc=1）、`acc-final.log`（rc=0）。

## 5. 改造模块冒烟（真实二进制 + 合成后端）

模块：`cmd/acp-remote`（真实构建的 `acp-remote` 二进制，合成 resident 后端 + 本地 relay，运行三类真实 spawn）。

构建命令与结果：

```text
cd /work/bridge-fatal-spawnfatal-20261220013050-6991
go build -o /tmp/bridge-fatal-spawnfatal-20261220013050-6991/acp-remote ./cmd/acp-remote
rc=0
```

冒烟命令（overlay 注入，不改仓库工作树）：

```text
cd /work/bridge-fatal-spawnfatal-20261220013050-6991
SMOKE_ACP_BIN=/tmp/bridge-fatal-spawnfatal-20261220013050-6991/acp-remote \
  go test -overlay /tmp/bridge-fatal-spawnfatal-20261220013050-6991/smoke/overlay.json \
  ./cmd/acp-remote -run '^(TestSmokeRealBinaryArtifact403Switch|TestSmokeRealBinaryMCP503Failover|TestSmokeRealBinaryCapabilityFatal)$' \
  -count=1 -v
```

结果：`rc=0`（日志 `/tmp/bridge-fatal-spawnfatal-20261220013050-6991/smoke.log`），三类均 PASS：

```text
=== RUN   TestSmokeRealBinaryArtifact403Switch
    artifact_breaker_smoke_test.go:194: SMOKE-BINARY-OK artifact403_hits=1 switched=unicorn->fallback session=sid-smoke-binary cancelled=0 exit=0
--- PASS: TestSmokeRealBinaryArtifact403Switch (1.32s)
=== RUN   TestSmokeRealBinaryMCP503Failover
SMOKE-MCP503-PASS hits=1 decision=[dispatch-decision] ... trace=smoke-mcp503-binary stage=spawn outcome=next error_code=mcp_tunnel_failed backend=unicorn step=MCP 隧道准备失败 reason=transient_failover failures=1 err=mcp tunnel prepare failed: 上传 secret (/tmp/.bridge-mcp.secret): 503 Service Unavailable: busy
... backend=fallback ... session start backend=fallback ...
--- PASS: TestSmokeRealBinaryMCP503Failover (1.64s)
=== RUN   TestSmokeRealBinaryCapabilityFatal
SMOKE-CAPABILITY-FATAL-PASS ... [acp-remote] trace=smoke-capability-fatal-binary CRED-DISPATCH-CONFIG-ERR trace=smoke-capability-fatal-binary err=BRIDGE_CRED_DISPATCH=on but BRIDGE_CRED_ADMIN_SOCKET is empty
[dispatch-decision] ... trace=smoke-capability-fatal-binary stage=capability outcome=fatal error_code=cred_refresh_failed backend=fallback step=凭据刷新失败 err=credential dispatch unavailable: BRIDGE_CRED_DISPATCH=on but BRIDGE_CRED_ADMIN_SOCKET is empty
acp-remote: credential refresh failed: credential dispatch unavailable: BRIDGE_CRED_DISPATCH=on but BRIDGE_CRED_ADMIN_SOCKET is empty (backend=fallback trace=smoke-capability-fatal-binary); refusing static-PAT fallback
--- PASS: TestSmokeRealBinaryCapabilityFatal (1.53s)
PASS
ok  	github.com/stickland1101/bridge/cmd/acp-remote	4.592s
```

## 6. 全量单测与新增问题（new-issues）

- 相关单测子集全部 PASS（`TestHandleStepError`、`TestAdapterStepErrorDoesNotCoolBackend`、`TestMCPTunnelFailureStepsToNextLease`、`TestMCPTunnelFailureTerminalExplicitNoLocalFallback`、`TestCredRefreshFailureStepsToNextLease`、`TestCredRefreshFailureTerminalNoLocalFallback`、`TestSurfaceFatalDrainSkipsAnsweredIDs`、`TestArtifactBreakerShortTTLSkipAndExpiry`、`TestRemoteTargetsSkipsOpenArtifactBreaker` 等）。
- `go test ./cmd/acp-remote -count=1` 首次在会话环境下运行 176s，2042 行日志中仅 3 项失败，均为调用环境导致而非代码回归：
  1. `TestEnvPairsForSessionTmpFallback`：外层 harness 泄露 `BRIDGE_SESSION_TMP=/tmp/.pi/agent/sessions/tmp`；
  2. `TestAwaitAdmissionHoldsDuringCredBrokerDeployWindow` / `TestAwaitAdmissionFailsAfterCredBrokerOutageBudget`：长会话 `TMPDIR` 使测试 Unix socket 路径超过 108 字节（`EINVAL`），`credPlaneDialTransient` 正确将其视为配置错误。
- 使用短的会话专属 `TMPDIR` 并 `unset BRIDGE_SESSION_TMP` 重跑这 3 项全部 PASS（`ok ... 0.445s`）。
- **新增问题（new-issues）：无。**
