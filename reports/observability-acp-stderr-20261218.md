# OBSERVABILITY-ACP-STDERR-DONE：ACP 子进程 stderr 捕获与失败分类

- 分支：`fix/observability-acp-stderr-20261218`
- 工作副本：`/work/bridge-observability-0033`（独立 clone，不碰共享 checkout）
- 基线：`4c29f40`（main）
- 实现提交：`8d10ba3`
- Gate0：host `f5d503d1d7cd` ≠ `hcss-ecs-47d5`；`/work` 存在且 df 可用 105G；通过 broker 重写克隆成功（/work + clone 证明为准）。

## 根因（单一机制 E）

1. `internal/a2aacp/acp.go` 启动 adapter 时 `cmd.Stderr = io.Discard`，第三方 adapter 往 stderr 打印的 Initialize 失败原因（模型 503、PATH/env、脚本报错）全部丢失，调用方只看到 `adapter closed stdout`。
2. `cmd/acp-remote` 远端会话的 stderr 帧虽然能进 `os.Stderr`，但没有稳定进入 `tasks.jsonl` 的 `stderr_tail`，非 0 退出/本地回退失败时任务记录 `error_code` 为空，控制面无法按错误类聚合。
3. 非 0 失败路径没有统一从 stderr/reason 推导 `error_code`，也没有不受 `-log` 门控的直接错误日志。

## 机制实现（统一复用 tasklog，不新建子系统）

- `internal/tasklog/tasklog.go`
  - 集中唯一密钥脱敏规则 `secretKV`，导出 `RedactSecrets`、`HasSecretKV`。
  - `TailText` 统一限长（stderr tail 4096 字节）。
  - `RedactingWriter`：按行缓冲并对 `KEY=VALUE` 脱敏，跨帧拆分的密钥也能整 token 脱敏；`Flush` 输出末行。
  - `ClassifyStderr`：从 stderr 文本识别 `model_503`（HTTP 503/overloaded/capacity 等）与 `path_env`（node/python/command not found/fork-exec no such file 等）。
  - `Append` 写入前统一对 `Error`/`Reason`/`StderrTail` 脱敏并限长。
- `internal/sessionclient/pump.go`
  - `Result` 新增 `StderrTail`；pump 从 `TypeStderr` 帧实时收集脱敏限长 tail。
  - `ClassifyErrorWithStderr` 结合 reason + stderr 分类，同时保留显式协议/执行端 code（如缺失 adapter 仍为 `adapter_start_failed`，不误判 `path_env`）。
  - `ClassifyExitError` 为非 0 exit 帧给出稳定 code（识别不出时回退 `adapter_exited`，不返回空串）。
- `internal/a2aacp/acp.go`
  - 去掉 `cmd.Stderr = io.Discard`，改为脱敏限长 tail；`Config.Stderr` 可选接入运维日志（`cmd/a2a-server` 传 `os.Stderr`）。
  - `cmd.Start` 失败、Initialize、`session/load`、`session/new`、`session/set_config_option` 等失败统一 `annotate`，错误文本带 `[error_code=... stderr=...]`（脱敏、限长）。
- `cmd/acp-remote/main.go` / `migrate.go`
  - runner 使用统一 `stderrSink()`（`os.Stderr` + `errTail`，经 `RedactingWriter`）接收远端 stderr；读入 `res.StderrTail` 合并到 tail。
  - 本地回退子进程 stderr 经同一 sink 捕获（不再裸继承 stderr）。
  - 所有非 0 `endAttempt` 都从 stderr/errText 推导并写入 `error_code`；非 0/有 code 的终局额外输出不受 `-log` 门控的 `SESSION-END error_code=... exit=... stderr=...` 直接错误日志。
  - `acp-remote` 原有脱敏函数改为委托 `tasklog.RedactSecrets/HasSecretKV`，全仓共用一套 regexp。

## FAIL_TO_PASS（先写测试，修复前记录失败）

新增测试：
- `cmd/acp-remote/observability_stderr_test.go`
  - `TestNonZeroExitTaskRecordHasErrorCodeAndSanitizedStderr`
  - `TestLocalFallbackCapturesStderrAndClassifiesPathEnv`
  - `TestLocalFallbackLaunchFailureRecordsPathEnvCode`
- `internal/tasklog/observability_test.go`：`TestAppendSanitizesAndBoundsDiagnostics`
- `internal/sessionclient/observability_test.go`：`TestPumpExitErrorCodeClassifiedFromSubprocessStderr`
- `internal/a2aacp/stderr_test.go`：`TestAdapterStderrCapturedAndRedactedOnFailure`

修复前原始失败输出（已脱敏；测试用假密钥，长重复 x/z 串以 `[long-run omitted]` 省略）：

```text
--- FAIL: TestNonZeroExitTaskRecordHasErrorCodeAndSanitizedStderr (0.01s)
    observability_stderr_test.go:77: error_code = "", want model_503; record=map[adapter:claude-agent-acp agent:claude cwd:/work ... error:exit=1 stderr: xxxxx...[long-run omitted]... error_code:<none> exit_code:1 ... stderr_tail:xxxxx...[long-run omitted]...]

--- FAIL: TestLocalFallbackCapturesStderrAndClassifiesPathEnv (0.03s)
    observability_stderr_test.go:110: error_code = "", want path_env; record=map[adapter:x agent:claude backend:local cwd:/work ... exit_code:7 kind:acp mode:local phase:end reason:session start failed: dial ...]

--- FAIL: TestLocalFallbackLaunchFailureRecordsPathEnvCode (0.01s)
    observability_stderr_test.go:127: error_code = "", want path_env; record=map[adapter:x agent:claude backend:local cwd:/work ... exit_code:1 kind:acp mode:local phase:end reason:workspace push failed ...]

--- FAIL: TestAppendSanitizesAndBoundsDiagnostics (0.00s)
    observability_test.go:25: tasklog 泄露密钥: {Phase:end ... Error:spawn failed ANTHROPIC_AUTH_TOKEN=<redacted-test-secret> ... StderrTail:HTTP 503 model overloaded
        PASSWORD=<redacted-test-secret>
        zzzz...[long-run omitted]}...

--- FAIL: TestPumpExitErrorCodeClassifiedFromSubprocessStderr (0.09s)
    --- FAIL: .../model-503 (0.04s)
        observability_test.go:40: ErrorCode="" want "model_503" (reason="" stderr="HTTP 503 model overloaded\n")
    --- FAIL: .../path-env (0.04s)
        observability_test.go:40: ErrorCode="" want "path_env" (reason="" stderr="env: node: No such file or directory\n")
    --- FAIL: .../generic (0.01s)
        observability_test.go:40: ErrorCode="" want "adapter_exited" (reason="" stderr="boom\n")

--- FAIL: TestAdapterStderrCapturedAndRedactedOnFailure (0.00s)
    stderr_test.go:39: 错误中应带 adapter stderr 尾部以便定位 Initialize 失败: "a2aacp: initialize: adapter closed stdout"
```

修复后：上述所有 FAIL_TO_PASS 测试全部 PASS（包含脱敏断言：无明文假密钥，含 `<redacted>`，tail ≤ 4096，`error_code` 为 `model_503`/`path_env`/`adapter_exited`）。

## PASS_TO_PASS / 回归

- 相关包：`go test ./internal/tasklog ./internal/sessionclient ./internal/a2aacp ./cmd/a2a-server ./cmd/acp-remote ./internal/server ./internal/sessionlog -count=1` 全绿。
- 全仓：`go test ./... -count=1` 全部包 ok（仅无测试文件包显示 `[no test files]`）。
- 特别回归：`TestCredSpawnRefusalIsNotBusyOrOrdinaryStartFailure` 保持 `adapter_start_failed`，未因新 `path_env` 分类改变既有协议语义。
- `git diff --check` 通过。

## 未覆盖 / 边界

1. stderr 只保留尾部 4096 字节；若失败前有 >4KiB 的噪声输出把真正报错挤出窗口，诊断仍可能缺失（受长度限制契约约束）。
2. 测试使用 shell 假 adapter 覆盖 `model_503`/`path_env`/generic 与 Initialize 失败，未在真实 claude/gemini/nvm 环境做端到端复现。
3. 本次只保证日志与 tasks.jsonl 记录可查、`error_code` 可聚合；未改 codeg/UI 展示层。
4. 脱敏基于 `KEY=VALUE` 模式（TOKEN/KEY/SECRET/PASSWORD/AUTH）；非该模式的敏感文本不在正则覆盖范围。
5. 仓库内未定位到 “5766/PLAN §4” 原文文件，本实现依据任务说明与现有代码完成。

## 新问题

无。
