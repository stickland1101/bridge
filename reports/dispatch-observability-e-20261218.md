# DISPATCH-OBSERVABILITY-E-DONE：E 派发可观测性续跑（stderr / error_code / 决策日志 / 隔离证据）

- 分支：`fix/dispatch-observability-e-20261218`
- 工作副本：`/work/obse2-iso-e`（独立 clone；共享 checkout `/work/bridge` 未改动）
- 会话临时目录：`/tmp/lane-obse2/`
- 基线：`beta 873370f`（`main 4ec3e6c`）
- 本分支头：`ecea61d`（含报告提交前的 checkpoint）
- Gate0：hostname `3f4bbb4befb2`（12 位 hex，单独不构成沙箱证明）；`/work/bridge` checkout 存在、`git remote -v` 指向 broker，`insteadOf` 已注入 GitHub→`https://code.stickland.top/...`，隔离 clone 成功；`/work` 可用 105G。判定 **PASS（/work + clone + remote/insteadOf 证据）**。
- 任务性质：调查续跑 + 合并既有未合入修复；有代码改动，因此附冒烟。

## 0. 前置核对（是否已经合入）

`ls-remote` / ancestry 核对结果：

```text
fix/observability-acp-stderr-20261218  b9fa5a6  in beta? rc=1 (NO)
fix/dispatch-decision-log-20261218     1ce8d17  in beta? rc=1 (NO)
fix/dispatch-observability-e-20261218  (起初不存在；本次新建)
beta 873370f  main 4ec3e6c
```

结论：目标 beta **没有**这两条前序分支，不能报 no-op；本次续跑把两条未合入分支合并到自己的 fix 分支上，并补齐验收/证据。未直接推 beta、未推 main。

## 1. 结论摘要

1. **stderr 入日志**：基线 `internal/a2aacp/acp.go` 把 adapter stderr 丢给 `io.Discard`，Initialize 失败只剩 `adapter closed stdout`。已由前序分支修复并合并。
2. **失败必 error_code**：非 0 退出现在统一从 stderr/errText 分类（`model_503` / `path_env` / `adapter_exited` 等），终局记录与无条件 `SESSION-END error_code=...` 都带码。
3. **派发决策日志**：新增 `dispatch-decision.log`（tasks.jsonl 同目录，失败行强制非空 error_code），覆盖 spawn / capability / checkout / sync / migrate / 本地回退等阶段。
4. **隔离证据+自愈**：当前 beta 已把 checkout 隔离记录做成 `(instance_id, repo)` 维度、30 分钟 TTL，就绪探测按 repo 清除；旧 name-keyed 记录迁移为 `UNKNOWN`，对具体新实例不再生效。迁移冷却读取也按实例过滤。本次 probe 在基线与本分支均通过，未发现需要再改的点。
5. 交付：假设表、probe 证据、先失败验收脚本草稿 `scripts/acceptance-dispatch-observability-e.sh`。

## 2. 假设表

| ID | 假设 | 探针 / 证据 | 判定 |
|----|------|-------------|------|
| H1 | adapter 的 stderr 被丢弃，Initialize/模型 503/PATH 错误不可见 | 基线 `cmd.Stderr = io.Discard`；`TestAdapterStderrCapturedAndRedactedOnFailure` 在基线不存在，本分支 PASS | **确认（基线）→ 已修** |
| H2 | 非 0 退出存在空 error_code，控制面只能看到 cancelled/auth_required | 基线无 `SESSION-END error_code=`；`TestEndAttemptAndSessionFailureAlwaysCarryErrorCode` 本分支 PASS | **确认（基线）→ 已修** |
| H3 | 派发决策不可回溯（为什么跳过/冷却/回退） | 基线无 `dispatch-decision.log` 写入器；决策日志测试在基线 `[no tests to run]`，本分支 PASS | **确认（基线）→ 已修** |
| H4 | 隔离/冷却按 backend 名泄漏到新实例，导致“活租约被旧状态挡住” | beta 的 `migrationCooldownUntil` 用 `HealthMatchesInstance` 过滤；quarantine 为 `(instance,repo)`+TTL；`TestQuarantineCheckoutForScopesRepoInstanceAndTTL`、`TestLegacyCooldownAndOldInstanceCooldownDoNotBlockNewInstance` 在基线也 PASS | **对当前 beta 代码不成立（已被实例化修复缓解）**；运维清 name-keyed 池子属于旧状态清理 |
| H5 | 租约死亡迁移时，`/tmp/lane-*`、`/work/bridge-*-uniq` 等隔离目录未推工作丢失 | beta 已有 harvest/restore、`.bridge-preserve/<trace>/iso-manifest.json`、`preserve-isolation-*` 事件；`TestHarvestAndRestoreTarSamePath` 等 PASS | **历史机制确认；当前 beta 已缓解**。源端不可达时只能告警，数据仍在旧主机（见边界） |
| H6 | 迁移耗尽只报 budget_exhausted，看不出 no_alternative_lease 的原因 | beta `exhaustedReason` 输出 `no_alternative_lease: <why>` + ledger（冷却/已试/死亡/预算）；`TestMigrationTargetAllDeadReportsReason`、`TestMigrateSessionAllDeadExhaustedWithReason`、`TestMigrateExhaustionSurfacesACPFrames` PASS | **当前 beta 已缓解** |
| H7 | 可恢复耗尽被记录成 auth_required，误导排障 | beta 有 `recoverable=true` 结构化标注与 `auth_required` 区分测试；`TestMigCool1sCooldownNearRecheckEdgeWaitedNotExhausted` 等 PASS | **部分缓解**；控制面/codeg 侧如何映射该码未在本仓验证 |
| H8 | 决策日志自身也可能写出 `error_code=-` 的失败行 | `decisionFailureOutcome` 覆盖 fail/error/fatal/blocked/quarantine/refuse/next/not_ready，缺失时兜底 `unclassified_failure`；`assertDecisionFailureCodes` 断言 | **已防护** |

## 3. 本次实际改动（合并 + 对齐）

本分支在 `beta 873370f` 上依次合并：

```text
6653980 Merge origin/fix/observability-acp-stderr-20261218
a81da75 Merge origin/fix/dispatch-decision-log-20261218
ecea61d test(dispatch): align merged observability expectations + acceptance draft
```

冲突解决原则（关键，避免把 beta 的新语义回退）：

1. `cmd/acp-remote/main.go` checkout 门：保留 beta 的 **实例+repo 维度** API
   `ActiveCheckoutQuarantine` / `QuarantineCheckoutFor` / `clearCheckoutQuarantineFor`，
   同时叠加决策日志分支的 `decisionf("checkout", ...)`。没有采用旧分支的
   name-keyed `QuarantineCheckout(backend,...)`。
2. `NoteRemoteSuccess` 采用 beta 的 `NoteRemoteSuccessFor(healthName, instanceID)`。
3. 本地回退采用 beta 的 `runLocalFallbackCaptured()`（能捕获 stderr），保留决策日志的 `errCode` 文案。
4. `endAttempt` 同时保留 stderr 脱敏（`cleanErr`）与 `normalizeFailureCode(...)`，并让 `SESSION-END` 打印归一化后的码。
5. `tasklog` 合并后删除不再使用的 `bufio` import。
6. 决策日志测试原先断言空码必须落成 `remote_session_failed`；合并后分类器给出更具体的 `adapter_exited`。测试改为断言“非空稳定码 + 决策日志与任务记录一致”，不削弱目的（失败必有码）。

## 4. Probe 证据

### 4.1 先失败验收脚本（基线 vs 本分支）

```bash
# 基线 worktree（beta）
git worktree add --detach /tmp/lane-obse2/baseline origin/beta
./scripts/acceptance-dispatch-observability-e.sh /tmp/lane-obse2/baseline
# => acceptance: pass=5 fail=11  (rc=1)

./scripts/acceptance-dispatch-observability-e.sh
# => acceptance: pass=16 fail=0  (rc=0)
#    DISPATCH-OBSERVABILITY-E-ACCEPTANCE-DONE
```

基线失败项原文（节选）：

```text
FAIL  adapter stderr not discarded        # 基线仍 cmd.Stderr = io.Discard
FAIL  stderr capture: a2aacp
FAIL  stderr capture: task record          # [no tests to run]
FAIL  stderr capture: local fallback       # [no tests to run]
FAIL  error_code: endAttempt               # [no tests to run]
FAIL  error_code: subprocess exit          # [no tests to run]
FAIL  error_code: unconditional SESSION-END
FAIL  decision log: early gates            # [no tests to run]
FAIL  decision log: stages                 # [no tests to run]
FAIL  decision log: checkout/sync          # [no tests to run]
FAIL  decision log: failure fallback code  # dispatch_decision_log.go 不存在
```

基线已通过项（说明隔离面不是本次新修）：

```text
PASS  isolation: scoping
PASS  isolation: harvest/restore
PASS  isolation: unreachable is loud
PASS  isolation: instance-scoped quarantine
PASS  isolation: ready probe clears quarantine
```

### 4.2 迁移耗尽原因

```bash
go test ./cmd/acp-remote \
  -run 'TestMigrationTargetAllDeadReportsReason|TestMigrateSessionAllDeadExhaustedWithReason|TestMigrateExhaustionSurfacesACPFrames|TestMigCool1sCooldownNearRecheckEdgeWaitedNotExhausted|TestMigCoolAllCoolingWaitsShortestThenSucceeds' \
  -count=1
# ok  github.com/stickland1101/bridge/cmd/acp-remote  0.637s   (rc=0)
```

## 5. 先失败验收脚本草稿

路径：`scripts/acceptance-dispatch-observability-e.sh`（本次新增，可执行）。

- 用法：`scripts/acceptance-dispatch-observability-e.sh [repo-root]`
- 设计：`run_test` 要求至少一行 `--- PASS`，所以基线“测试不存在”也算 FAIL，而不是空洞的 `ok [no tests to run]`；静态检查要求基线缺失的代码存在、要求 `io.Discard` 消失。
- 覆盖：stderr 捕获、失败必有码、决策日志落盘、隔离 harvest/restore、实例级隔离自愈。
- 已知边界：这是草稿，按测试名/源码不变量验收；未做真实 codeg↔acp-remote 端到端，也未注入真实租约死亡。

## 6. 隔离证据与自愈（调查结论）

代码证据（`internal/sched/checkout.go`、`internal/sched/colab.go`、`cmd/acp-remote/main.go`）：

1. 隔离记录是 `CheckoutQuarantineRecord{Repo, InstanceID, Since, ExpiresAt, Reason}`，按 `(instance_id, repo)` 匹配；`QuarantineCheckoutFor` 写 30 分钟 TTL。
2. `ActiveCheckoutQuarantine` 对具体实例只认自己的 instance+repo；`ExpiresAt` 到点后视为不阻塞，由 placement gate 重新探测。
3. 旧文件里的 name-keyed 记录被标成 `UNKNOWN` 并附 `legacy_note`；`HealthMatchesInstance` 明确 `UNKNOWN != 具体新实例`。
4. 就绪探测成功会 `clearCheckoutQuarantineFor(backend, instanceID, repo)`，即按 repo 自愈，不清别的 repo。
5. 迁移冷却 `migrationCooldownUntil` 也用 `HealthMatchesInstance` 过滤，旧实例冷却不会挡住新实例。
6. 隔离目录迁移有 `iso-manifest.json`、`preserve-isolation-warn/failed` 事件和恢复 prompt 说明；源不可达不会静默。

probe：见 4.1 的 5 条 isolation PASS（基线与本分支一致）。结论：**当前 beta 的隔离键与自愈路径成立，本次没有再改**。

## 7. 冒烟（代码改动，必填）

- 模块：`cmd/acp-remote`（真实启动二进制，走 preflight→无可用远端→本地回退→任务/决策日志）。
- 确切命令（在 `/tmp/lane-obse2/smoke`，`HOME` 指向临时目录）：

```bash
printf '{"backends":[]}\n' > backends.json
printf '#!/bin/sh\necho "fake adapter stderr boom" >&2\nexit 4\n' > adapter.sh && chmod +x adapter.sh
HOME=/tmp/lane-obse2/smoke BRIDGE_TASKS=/tmp/lane-obse2/smoke/tasks.jsonl \
  /tmp/lane-obse2/acp-remote -log -config backends.json -adapter /nonexistent \
  -local-adapter ./adapter.sh -cwd /tmp/lane-obse2/smoke -sync none \
  -tasks /tmp/lane-obse2/smoke/tasks.jsonl -env-from '' -settings '' -trace smoke-e < /dev/null
# rc=4（假 adapter 的退出码，符合预期）
```

- 结果原文（脱敏，节选）：

```text
[acp-remote] DISPATCH-DECISION trace=smoke-e decision=no_candidate backend=- tier=- reason="no_admissible_candidate" rejected=""
[dispatch-decision] ... trace=smoke-e stage=spawn outcome=local_fallback error_code=no_available_backend reason= adapter=/tmp/lane-obse2/smoke/adapter.sh
[acp-remote] trace=smoke-e SESSION-END error_code=adapter_exited exit=4 stderr=fake adapter stderr boom
{"phase":"end",...,"exit_code":4,"error":"exit=4 stderr: fake adapter stderr boom","error_code":"adapter_exited","stderr_tail":"fake adapter stderr boom\n"}
```

- 判定：PASS。真实进程启动、派发决策、本地回退、stderr 捕获、error_code、tasks.jsonl 落盘均被实际调用。

## 8. 回归

```bash
go test ./internal/tasklog ./internal/sessionclient ./internal/a2aacp \
  ./cmd/a2a-server ./cmd/acp-remote ./internal/server ./internal/sessionlog -count=1
# 全绿（cmd/acp-remote ok 80.9s）
```

`go build ./cmd/acp-remote ./cmd/a2a-server` 通过。

## 9. 未覆盖 / 边界

1. 未复现 2026-12-18 12:19 colab-h 1006 的真实租约死亡；没有当时的会话文件/任务记录，只能按代码路径与合成 probe 判断。
2. 未验证 codeg/控制面把 `no_alternative_lease_recoverable` 映射成什么 stop reason；`auth_required` 是否仍会出现取决于上层，不在本仓。
3. 隔离 harvest 依赖源租约 executor 可达；不可达时只告警并写恢复提示，未推数据仍在旧主机上，需要人工/后续同步。
4. stderr 只保留尾部 4096 字节，长噪声可能挤掉根因。
5. 验收脚本是草稿，未做真实 codeg↔acp-remote 端到端，也未注入真实租约死亡。

## 10. 新问题

无。（合并时发现旧分支的 name-keyed checkout 调用会回退 beta 的实例级隔离语义，已按 beta 语义解决，不属于新产品问题。）

DISPATCH-OBSERVABILITY-E-20261218-DONE
