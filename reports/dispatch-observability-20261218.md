# Dispatch Observability — 20261218

ls-remote（报告提交前分支头）:
`7a8a8f164897be8bfec016c14452db2efbcdf56d	refs/heads/fix/dispatch-observability-20261218`

- 任务：`DISPATCH-OBSERVABILITY-DONE`
- 分支：`fix/dispatch-observability-20261218`（基于 `origin/beta@b726996`；未推 `main`，未合 beta）
- 隔离仓：`/work/bridge-lane-ity-20261218`；会话临时目录 `/tmp/lane-ity-20261218/`
- Marker：`DISPATCH-OBSERVABILITY-DONE`

## Gate0 与安全边界

- 当前宿主 `hostname=3d046ec2cb49`（12 位 hex），`workspace_info.control_host=hcss-ecs-47d5` 不一致；按规则未仅凭主机名断言沙箱，补做了正面核验：`/work` 存在，`/work/bridge` 是 git 仓（`rev-parse --is-inside-work-tree=true`），origin 与全局 `url.*.insteadOf` 均指向 broker `code.stickland.top`，`/work` 可用约 105G。
- 共享 `/work/bridge` 未修改：`main...origin/main`，仅有其原有未跟踪 `.pi/mcp.json`。
- 在隔离目录通过 broker rewrite clone；未匿名访问私仓，未写凭据到报告。分支仅推送自己的 `fix/*`。

## 覆盖核对（先查已有机制，只补真实缺口）

- `5859 observability-acp-stderr@b9fa5a6`（beta）：已有 `internal/sessionclient/pump.go`/`observability_test.go`、`internal/a2aacp` stderr 捕获、`internal/tasklog` 的 `RedactSecrets`/`TailText`/`ClassifyStderr`/`Append` 截断限长，以及 `cmd/acp-remote` 的 `endAttempt`/`endTaskWithCode`/`stderrTailText` 写入任务 `error_code` 与 `stderr_tail`。保留复用，不重做。
- `6015 silent-length@ade3cff`：已在当前 beta 经 silent-length 合并进入（`internal/sessionclient/turnretry.go`、`silent_length_test.go`、`internal/sessionfile/tail.go`）。既有 `silent_length_end_turn` / `silent_length_tail_unknown` 错误码、`SETTLE-GRACE` 与 lane-inbox blocked 回调未见缺口。
- 派发决策日志：现有 `internal/preflight` 的 `DecisionLine`（包含 `decision/backend/tier/reason/rejected`）与 `cmd/acp-remote/dispatch_decision_log.go` 已落盘 `dispatch-decision.log`；`bridge exec` 也已输出 `DISPATCH-DECISION` 到 stderr，验收输出见下。
- 僵尸/静默管理：当前 beta 已有 `internal/sched/zombieclose.go`、`cmd/bridge/sched_zombieclose.go`、`sched_zombieclose_accept_test.go` 与 `docs/zombie-session-closeout.md`；本次回归保留。
- **确认缺口在一次性 `cmd/bridge/exec.go` 路径**：`endTask` 原只写 `exit_code`/`error`，不写 `error_code` 与 `stderr_tail`；本地执行/远端执行结束时也不保留 stderr 尾部，导致失败（尤其只往 stderr 报错是 `model 503` 或 `sync_failed` 类场景）在 `bridge tasks show -json` 与 dash `GET /api/tasks` 不可见。

## 修复前失败 fixture（改代码前留证）

脚本：`scripts/acceptance-dispatch-observability-20261218.sh`。它构建真实 `bridge` 二进制，配置 local backend，执行必然退出 1 且 stderr 含 fixture 文本与假密钥的命令，再调用 `bridge tasks show -json` 断言 `error_code=="model_503"`、`stderr_tail` 含原文并按共享规则脱敏。

修复前运行结果（输出展示已临时脱敏；原始文件 `/tmp/lane-ity-20261218/pre-fix.out`）：

```text
EXEC_RC=1
TASKS_SHOW_JSON={
  "phase": "end",
  "trace": "obs-exec-130717",
  ...
  "exit_code": 1
}
FAIL: error_code=None (want 'model_503'); stderr_tail missing fixture text: ''; stderr_tail not redacted with shared rule: ''
（脚本进程 FIXTURE_RC=1）
```

## 修复内容（commit `7a8a8f1`）

仅修改 `cmd/bridge/exec.go`，新增 `cmd/bridge/exec_observability_test.go`，复用既有唯一机制：

- `endTask` 在失败时填入稳定 `error_code`：优先采用显式 `ErrorCode`，否则用 `sessionclient.ClassifyExitError(code, stderr+err)` 推断（如 `model_503`、`adapter_exited`）。
- 本地 `runLocalExecObserved` 用 `io.MultiWriter(os.Stderr, tasklog.NewTail(4096))`：stderr 仍透传到 codeg/bridge 日志，同时保留有界尾部。
- 远端 `execRemote` 的 `err` 事件同样写入 `tasklog.NewTail(4096)`，随 `remoteStats.StderrTail` 写回 `tasklog.Record.StderrTail`；`tasklog.Append` 按共享规则统一脱敏并截到 4096。
- 失败/带错误码时在 stderr 输出 `[bridge] EXEC-END trace=... error_code=... exit=... stderr=<redacted>`。
- `startAttempt` 清零 `StderrTail`，避免跨 attempt 残留。
- 既有 `DISPATCH-DECISION`、`tasklog`、`sessionclient` 分类与脱敏全部复用，未新增观测子系统。

## 冒烟（真二进制、真实调用、脱敏原始输出）

1) 黑盒验收脚本（`FIXTURE_RC=0`）：

```text
EXEC_RC=1
[bridge] DISPATCH-DECISION trace=obs-exec-130922 decision=selected backend=local tier=resident ... rejected=""
TASKS_SHOW_TEXT_BEGIN
trace              obs-exec-130922
...
exit_code          1
error_code         model_503
stderr_tail        upstream model 503 service unavailable
OPENAI_API_KEY=<redacted>
TASKS_SHOW_TEXT_END
TASKS_SHOW_JSON={"phase":"end","trace":"obs-exec-130922",...,"exit_code":1,"error_code":"model_503","stderr_tail":"upstream model 503 service unavailable\nOPENAI_API_KEY=<redacted>\n"}
PASS: error_code and redacted stderr_tail visible via bridge tasks
```

2) 真实启动 `bridge dash` 并以 HTTP Basic 调用 `GET /api/tasks?n=5`（`CURL_RC=0 HTTP=200`）：

```json
{"enabled":true,"err":"","ok":true,"tasks":[{"phase":"end","trace":"smoke-exec-1","kind":"exec","backend":"local","mode":"local",...,"exit_code":1,"error_code":"model_503","stderr_tail":"upstream model 503 service unavailable\nOPENAI_API_KEY=<redacted>\n"}]}
```

模块/命令：`cmd/bridge`（`bridge exec` 写入、`bridge tasks show -json` 查询、`bridge dash` 服务真启动 + `/api/tasks` 查询）。真实 stderr 中的假密钥在原始运行输出存在（透明透传语义），任务记录/API 输出已按共享规则脱敏，报告均不记录明文。

3) 回归测试（全部 `rc=0`）：

```text
go test ./cmd/bridge ./internal/tasklog ./internal/sessionclient ./internal/a2aacp ./internal/sched -count=1  # ok
go test ./cmd/acp-remote -run 'Decision|Stderr|Sync|EarlySpawn|CredSpawn|Observability' -count=1               # ok
```

## 新问题

无。未发现需要新的修复的代码问题；仅记录上述 Gate0 环境观测：宿主名与 `workspace_info.control_host` 不一致，已用 `/work` git 仓与 broker rewrite 正面证据核验后继续，并在本报告留痕。

## 后续边界

- 未推送 `main`；未经批准不合并 `beta`。
- 待人审/批准后再考虑合入 beta；源分支删除按规则仅在明确指示后执行，若 403 只记录一次不重试、不放宽权限。
