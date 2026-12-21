# `dispatch_repo_probe_failed` 根因修复 20261219：artifact 403 换端与短熔断

- 结论标记：`DISPATCH-PROBE-FAILED-DONE`
- 任务：`fix/dispatch-probe-failed-rootcause-20261219`（PLAN55）
- 交付分支：`fix/dispatch-probe-failed-rootcause-20261219`
- 基线：`main=d8dbf4c3f18d4af72b8efc6891c56318ec0991ac`
- 隔离工作区：`/work/bridge-probefail-20261219-154921-27878`；临时目录：`/tmp/probefail-20261219-154921-27878`
- 共享 `/work/bridge` 在本次会话中已不是 git 仓库，未向共享目录写入；按 Gate0 使用隔离 clone，未直推 `main`/`beta`。
- 与 6591 去重：本次只改 `cmd/acp-remote` 的 `artifact_failed` 换端/短熔断与验收；不修改 6591 的 unicom-win 语义和范围。

## 1. 根因

生产形态 trace：resident `unicom` 后端在工件准备阶段下载/校验工件返回 403（`artifact ensure 失败 (exit=3)`）。旧 `runTargets` 对 `artifact_failed` 直接交给 `handleStepError`；当显式 `-backend` 只有一个目标（或没有其它候选）时，`i == len(targets)-1` 走 fatal，spawn 终止，既不换后端，也无短时跳过，于是错误码表现为 `dispatch_repo_probe_failed` / `artifact_failed` 类 spawn-cancelled 失败。

修复前用生产形态 fixture（owner 授权工件源返回 403、unicom + fallback 两个 resident 执行端、真实 `runTargets` 调用）验收，确认 FAIL：

```text
=== CASE f2p_artifact403_switch rc=1 ===
[dispatch-decision] ... trace=trace-acc-artifact-403 stage=spawn outcome=fatal error_code=artifact_failed backend=unicorn step=工件准备失败 err=artifact ensure 失败 (exit=3)
    zz_acceptance_artifact403_test.go:273: initialize not answered: out= logs=
--- FAIL: TestAcceptanceArtifact403SwitchesResidentBackend (5.07s)
=== RESULT f2p_artifact403_switch FAIL rc=1 ===
=== CASE f2p_artifact403_20_rounds rc=1 ===
--- FAIL: TestAcceptanceArtifact403TwentyConsecutive (5.03s)
=== RESULT f2p_artifact403_20_rounds FAIL rc=1 ===
=== SUMMARY pass=3 fail=2 ===
PREFIX_RC=1
```

## 2. 修复机制

单一机制：`artifact_failed` 时对当前后端写入**独立、短时（120s）的工件熔断**，并立即换到其它可用后端；不污染后端健康/300s 冷却计数，也不触碰 6591 语义。

1. 新增 `cmd/acp-remote/artifact_breaker.go`：状态文件默认 `~/.config/bridge/artifact-breaker.json`（可用 `BRIDGE_ARTIFACT_BREAKER` 覆盖），记录 `until_unix/marked_at_unix/ttl_s/reason/instance_id`；写入走临时文件+fsync+rename，跨进程用 `internal/fslock` 文件锁；过期条目自动清理。
2. `runTargets` 入口与 `remoteTargets` 出口过滤处于熔断窗口内的后端，并把 `artifact_breaker_open backend=... until=... reason=...` 追加到 rejected/trace；显式 `-backend` 命中的目标全部被熔断时，自动以 `Want=""` 从完整候选池重选其它可用后端。
3. `runTargets` 中 `ensureArtifacts` 失败：`markArtifactBreaker` 打开短熔断并打印 `ARTIFACT-BREAKER-OPEN`，过滤后续已熔断目标，调用 `resolveArtifactAlternatives` 追加其它后端候选并打印 `ARTIFACT-BREAKER-SWITCH from=... to=...`，随后仍走原有 `handleStepError`（保留本地回退/终局判定与既有 `TestAdapterStepErrorDoesNotCoolBackend` 语义）。
4. 将 `runTargets` 遍历改为索引循环，允许失败时向目标列表追加重新选出的备选后端；`handleStepError` 看到剩余目标后走 `stepNext`，不再提前 fatal。
5. 验收与冒烟：`scripts/acceptance-dispatch-probe-failed-rootcause-20261219.sh` + overlay fixture；单元测试 `artifact_breaker_test.go`；真二进制冒烟 `artifact_breaker_smoke_test.go`（由 `SMOKE_ACP_BIN` 门控）。

## 3. 验收结果

脚本：`scripts/acceptance-dispatch-probe-failed-rootcause-20261219.sh <repo-dir>`，通过 `go test -overlay` 注入 fixture `scripts/acceptance/dispatch-probe-failed-rootcause-20261219/artifact403_fixture_test.go.fixture`。

### 3.1 FAIL_TO_PASS（修复前 rc=1，修复后 rc=0）

| 用例 | 修复前 | 修复后 |
|---|---|---|
| `f2p_artifact403_switch` | FAIL rc=1，`outcome=fatal error_code=artifact_failed` | PASS rc=0 |
| `f2p_artifact403_20_rounds` | FAIL rc=1 | PASS rc=0，20 轮全部 `backend=fallback external_cancelled=0` |

修复后原始输出摘录（去敏）：

```text
repo=/work/bridge-probefail-20261219-154921-27878 head=4b8844fa215ce5d23812e57452a41081c0d23725 branch=fix/dispatch-probe-failed-rootcause-20261219
=== RESULT f2p_artifact403_switch PASS ===
ARTIFACT403-ROUND 1/20 backend=fallback external_cancelled=0
...
ARTIFACT403-ROUND 20/20 backend=fallback external_cancelled=0
--- PASS: TestAcceptanceArtifact403TwentyConsecutive (10.58s)
=== RESULT f2p_artifact403_20_rounds PASS ===
=== RESULT p2p_adapter_step PASS ===
=== RESULT p2p_handle_step PASS ===
=== RESULT p2p_artifact_breaker_unit PASS ===
=== SUMMARY pass=5 fail=0 ===
ACC_RC=0
```

关键断言：工件 403 后日志含 `ARTIFACT-BREAKER-OPEN`、`ARTIFACT-BREAKER-SWITCH ... from=unicorn to=fallback`，会话落在 `fallback`；`unicorn` 的 `session/new` 次数为 0，`fallback` 为 1；日志无 `cancelled`。

### 3.2 PASS_TO_PASS 与相关包回归

| 检查 | 命令 | 结果 |
|---|---|---|
| 既有 adapter step / handleStepError 不回归 | `go test ./cmd/acp-remote -run '^TestAdapterStepErrorDoesNotCoolBackend$|^TestHandleStepError$' -count=1` | PASS |
| 熔断单元测试 | `go test ./cmd/acp-remote -run '^(TestArtifactBreakerShortTTLSkipAndExpiry|TestRemoteTargetsSkipsOpenArtifactBreaker)$' -count=1` | PASS |
| 相关包全量 | `env -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote ./internal/artifact ./internal/preflight ./internal/sched ./internal/router -count=1` | `BROAD_RC=0`；`ok cmd/acp-remote 96.663s`、`ok internal/artifact 0.353s`、`ok internal/preflight 22.737s`、`ok internal/sched 3.317s`、`ok internal/router 7.599s` |

说明：当前测试壳进程环境注入了 `BRIDGE_SESSION_TMP`，会使既有的 `TestEnvPairsForSessionTmpFallback` 在未清理该变量时失败（与本修复无关）；清理该环境变量后相关包全量通过。

## 4. 模块冒烟（真实二进制启动与调用）

不是只编译/单测：构建真实 `cmd/acp-remote` 二进制并作为独立进程启动，提供两个真实 HTTP 执行端与一个真实返回 403 的工件源，向二进制 stdin 发送 `initialize` 与 `session/new`，验证进程实际完成短熔断、从 `unicorn` 切到 `fallback` 并输出 fallback 会话。

| 模块 | 命令 | 去敏结果 / rc |
|---|---|---|
| 构建真实 CLI | `go build -o $TMP/bin/acp-remote ./cmd/acp-remote` | `BUILD_RC=0` |
| 真二进制 403 换端冒烟 | `SMOKE_ACP_BIN=$TMP/bin/acp-remote go test ./cmd/acp-remote -run '^TestSmokeRealBinaryArtifact403Switch$' -count=1 -v` | `SMOKE_RC=0`；`SMOKE-BINARY-OK artifact403_hits=1 switched=unicorn->fallback session=sid-smoke-binary cancelled=0 exit=0`；`ok cmd/acp-remote 1.309s` |
| 验收脚本 | `bash scripts/acceptance-dispatch-probe-failed-rootcause-20261219.sh "$ISO"` | `ACC_RC=0`；`SUMMARY pass=5 fail=0` |

真实二进制关键日志（去敏）：

```text
[acp-remote] artifacts: curl: (22) The requested URL returned error: 403
[acp-remote] trace=smoke-artifact403-binary ARTIFACT-BREAKER-OPEN ... backend=unicorn until=... ttl_s=120 reason=artifact ensure 失败 (exit=3)
[acp-remote] trace=smoke-artifact403-binary ARTIFACT-BREAKER-SWITCH ... from=unicorn to=fallback
[dispatch-decision] ... stage=spawn outcome=next error_code=artifact_failed backend=unicorn step=工件准备失败 err=artifact ensure 失败 (exit=3)
[dispatch-decision] ... stage=spawn outcome=select ... backend=fallback ...
session start backend=fallback ...
SMOKE-BINARY-OK artifact403_hits=1 switched=unicorn->fallback session=sid-smoke-binary cancelled=0 exit=0
```

## 5. 新问题

无。已确认：既有 `TestAdapterStepErrorDoesNotCoolBackend` 仍通过；20 轮连续合成失败路径 external cancelled 均为 0；未发现需另开工单的新缺陷。
