# LANEQ dispatch sink 实施报告（`fix/laneq-dispatch-sink-20261219`）

- 目标 marker：`LANEQ-DISPATCH-SINK-DONE`
- 分支：`fix/laneq-dispatch-sink-20261219`
- 基线：`origin/main` = `9e5fba8638b73503afca37e5c48ae944168c5c5c`，从基线切出，未 force-push，仅推送本分支
- 隔离 clone：`/tmp/lane-laneqsink-xQsPGY/bridge`（GOCACHE=`/tmp/lane-laneqsink-xQsPGY/gocache`）
- 代码提交：`d64bb10809fc03eae8d55fe823da676ede3ddd53`（报告提交紧随其后，最终头见交付结算）
- 范围：源级仓库内 HTTP receiver/sink + `bridge laneq` CLI 接线；未部署/未重启生产 codeg、未执行 canary。`dispatcher.go` / `store.go` / `codeg_sessions.py` 均未修改。

## 0. 结论

已实现 `bridge laneq sink`（HTTP 接收端，独立 loopback 监听、与 bridge 同二进制）与 `bridge laneq sink-log`（查询记账），默认 `shadow`，显式 `-sink-mode real` 才真实派发。真实路径按 codeg local API 算法执行 `acp_connect → acp_get_session_snapshot → acp_set_mode(bypassPermissions) → 等待 2s → 再读 snapshot 验证 current_mode_id → acp_prompt`，全过程持有既有项目锁与全局模型锁，切换并校验两份 Pi settings，派发后用 SQLite 新会话行 + transcript 字节增长证明 spawn，随后恢复 settings。未知结果（prompt 已发出但无法证明 spawn/恢复失败）返回 `503 code=unknown`，持久化为 memoizable，不自动重试。

改动面（冲突面）：

| 文件 | 改动 |
|---|---|
| `cmd/bridge/laneq.go` | +197/-2：`sink` / `sink-log` 子命令、flags/env、loopback 校验、HTTP server、graceful shutdown；未改 `serve` 的 fail-closed 派发算法 |
| `internal/laneqsink/*.go` | 新增 8 个实现文件 + 1 个测试文件 |

`cmd/bridge/laneq.go` 是唯一既有文件改动，冲突面仅限同文件的 `laneq` flags/usage/子命令 switch；与 `internal/lanequeue` 的 dispatcher/store 无冲突。

## 1. 接收端与幂等契约

- `POST /dispatch`（也接受 `/`），`Authorization: Bearer <BRIDGE_LANE_DISPATCH_TOKEN>`；`/healthz` 返回 `{"detail":"ok mode=..."}`，不含密钥。常量时间比较，token 永不打印/落盘。代码：`internal/laneqsink/sink.go:215`、`:299-311`。
- 入站 JSON：`ticket_id`、`dispatch_id`、`claim_token`、`agent_type`、`working_dir`、`prompt` / `prompt_ref`、`model`。
- `Idempotency-Key` 与 `dispatch_id` 绑定：`dispatch_id` 为空时取 header；两者都提供但不一致 → 400；两者都空 → 400。`dispatch_id` 最大 128 字符且禁止空白/CRLF。代码：`internal/laneqsink/sink.go:247-273`。
- 去重/记账：持久化 JSONL（默认 `~/.local/state/bridge/laneq-sink.jsonl`），带 `fslock` + `fsync` 追加；启动时 `openLedger` 重放全部行重建序号和 memoizable 表，重启后重复 POST 返回原记录的 status/body/Retry-After，不二次派发。代码：`internal/laneqsink/ledger.go:94-121`、`:130-163`；`sink.go:274-277`。
- `memoizable=true` 仅用于 `shadow`、`accepted`、`unknown`；`400` 校验拒绝、`409` settings 拒绝、`429` 限流/锁忙/暂停/可重试 preprompt 错误不 memoize（不记入或记录但 `memoizable=false`），允许队列重试。未知类 `unknown` 的 503 是 memoizable 的，不会自动重试。
- 暂停检查放在幂等查找之后：新的 dispatch 在 `-sink-paused` 时返回 `429 code=paused` + `Retry-After: 30` 且不写 ledger；已记录 dispatch_id 的重放仍返回原结果。代码：`internal/laneqsink/sink.go:274-288`。

### 状态码映射

| HTTP | code / outcome | 场景 | Retry-After |
|---|---|---|---|
| 200 | `shadow` / `accepted` | shadow 校验记账，或 real 派发并 spawn 已证 | — |
| 400 | 校验错误 | 不支持 agent_type、未知 working_dir、禁用/未绑定 model、prompt_ref 逃逸/不存在/超大、缺 prompt | — |
| 401 | unauthorized | Bearer 缺失/错误 | — |
| 409 | settings 拒绝 | 设置切换/回读不一致（在调用 codeg 之前），已恢复原文件 | — |
| 429 | `paused` | 逃生暂停开关；不记账 | 30 |
| 429 | `lock_busy` | `/tmp/dispatch-lock-<project>` 被占；不 memoize | 10 |
| 429 | `model_lock_busy` | 全局模型 settings flock 被占；不 memoize | 5 |
| 429 | `codeg_retryable` | prompt 之前的 `acp_connect`/snapshot/set_mode/模式校验失败或确认未发送的连接错误，已恢复 settings；不 memoize | 3 |
| 503 | `unknown` | prompt 已发但 spawn 未证、prompt 调用结果不确定、或恢复 settings 失败；memoizable，不自动重试，交人工/road 3 | — |

## 2. Workdir / folder 映射与项目锁

允许表（未知一律 400，绝不猜测；`internal/laneqsink/lock.go:21-44`）：

| working_dir | project | folderId |
|---|---|---|
| `/work/bridge` | `bridge` | 74 |
| `/work/colab-lab` | `colab-lab` | 91 |
| `/work/okx` | `okx` | 62 |
| `/work/newapi` | `newapi` | 30 |
| `/work/one-agent` | `one-agent` | 31 |
| `/work/management` | `management` | 153 |

- 复用既有 per-project 锁协议：在 `LockRoot`（默认 `os.TempDir()`，即 `/tmp`）原子 `mkdir dispatch-lock-<project>`，写 `owner`（含 owner label、随机 token、pid、时间）；不新建第二套项目锁。释放时核对 owner token，避免误删已被他人回收的锁。代码：`internal/laneqsink/lock.go:65-136`。
- stale 判定：目录或 owner mtime 超过 `ProjectLockTTL`（默认 20 分钟）才可回收，回收前后二次检查。锁忙 → `429 code=lock_busy` + `Retry-After: 10`，不是 5xx/unknown。代码：`lock.go:69-123`、`sink.go:496-507`。
- 全局模型锁：独立非阻塞 `flock` 文件（默认 `<LockRoot>/bridge-laneq-model-settings.lock`，即 `/tmp/bridge-laneq-model-settings.lock`），由 `fslock.TryLock` 获取；忙 → `429 code=model_lock_busy` + `Retry-After: 5`。它不是第二套项目锁，只保护模型 settings 临界区。代码：`lock.go:138-174`、`sink.go:512-518`。
- **残余风险**：人工/k人工 keeper 直接派发若不获取同一 `/tmp/bridge-laneq-model-settings.lock`（或先暂停 sink），可能与 sink 的模型切换竞态。缓解：canary/人工派发前执行 `bridge laneq pause` 或令人工脚本拿同一 flock；此风险无法由 sink 单方面覆盖。

## 3. 模型绑定与硬拒绝

- 绑定结构 `Binding{provider, model, thinking, reserve_tokens}`；`STABLE_MODEL` 默认 `gptload/deepseek-v4.1-flash`、thinking=`xhigh`、reserve=`16384`；`TEMP_MODEL` 默认同 provider/model、thinking=`max`、reserve=`868928`。代码：`internal/laneqsink/model.go:17-55`。
- 模型名来自配置绑定文件（默认 `~/.config/bridge/laneq-model-bindings.json`，CLI `-sink-models` / env `BRIDGE_LANE_SINK_MODELS`；支持 `{"bindings":{...}}` 或顶层 map），启动时与内置占位符合并并逐一校验；无硬编码散落模型名（默认表是单一内置语义来源，生产可用配置覆盖/补充绑定）。代码：`model.go:33-47`、`:109-152`；`sink.go:98-100`、`:147-151`。
- `ticket.model` 契约：空 → `STABLE_MODEL`；先按占位符名解析（大小写/下划线容错，如 `TEMP_MODEL` / `temp-model`）；否则按已配置的 `provider/model` 或已配置的裸 `model` 精确匹配绑定；未匹配 → 400 `ErrUnboundModel`，不猜测。`gptload` 是活网关 provider，允许出现在 provider 位；裸 `gptload` 不能解析为任何绑定模型 → 400。代码：`model.go:154-206`。
- 硬编码拒绝（解析阶段和 `ValidateModel` 双重）：模型/绑定任意部分含 `1214`（覆盖 `deepseek-v4.1-flash-1214` 及大小写/下划线别名）、`apimoor`、`codex`、`gpt`/`gpt-*` provider 或 model、`openai/` model，以及 `deepseek*flash-1214`。在 settings 改动和 codeg 调用前 400 拒绝。代码：`model.go:66-105`、`:164-167`、`:170-172`。

## 4. Prompt 来源与隐私

- 契约：内联 `prompt` 优先且权威；仅当 `prompt` 为空时读取 `prompt_ref`。`prompt_ref` 解析到 `PromptRoot`（默认 `~/.local/state/bridge/laneq-prompts`，CLI `-sink-prompt-root` / env `BRIDGE_LANE_SINK_PROMPT_ROOT`）之下：拒绝 NUL、绝对/相对路径 Clean 越界、`EvalSymlinks` 越界/不存在、非普通文件、空文件；上限 1MiB。代码：`internal/laneqsink/sink.go:358-423`。
- 任务全文不落日志/ledger/响应：只记录 `dispatch_id`、提示前 80 runes、字节数、SHA-256；`sink-log` 表格对单元格再清洗换行/制表符并截断 80 runes。上游 codeg 错误 body 不进入 `Error()`/ledger（避免回显任务文本）。代码：`ledger.go:17-43`、`sink.go:337-350`；`codeg.go:29-32`；`cmd/bridge/laneq.go:762-840`。

## 5. 模型切换临界区与 spawn 证明

临界区顺序（`internal/laneqsink/sink.go:494-637` + `settings.go` + `spawn.go`）：

1. `Service.mu`（进程内串行）→ 项目锁 → 模型 flock。
2. 读取两份 settings 原字节快照并验证 JSON；重写 `defaultProvider` / `defaultModel` / `defaultThinkingLevel` / `compaction.reserveTokens`（保留其余键与 compaction 其它键），逐份临时文件 `0600` + fsync + rename 原子写入；逐份回读解析比对目标 `Binding` 且两份跨文件一致；任何一步失败立即恢复原字节并 409 拒绝，**不调用 codeg**。代码：`settings.go:30-62`、`:98-162`、`:167-195`。
3. 取 spawn baseline（`conversation` 最大 id + transcript 目录各文件字节）；调用 codeg：`acp_connect`（`agentType=custom:pi-remote`，`workingDir`，`sessionId=null`）→ `acp_get_session_snapshot` → `acp_set_mode(modeId=bypassPermissions)` → 等 `SetModeSettle` 默认 2s → 再读 snapshot 并校验 `modes.current_mode_id == bypassPermissions` → `acp_prompt(connectionId, folderId, blocks:[{type:"text",text:prompt}])`。代码：`sink.go:553-592`；`codeg.go:194-235`。
4. prompt 返回后立即按原字节恢复两份 settings 并回读确认 byte-equal；然后 `verifySpawn` 轮询（默认 30s / 500ms）：
   - DB 新行：自适应 `conversation` 或 `conversations` 表与可选列（`id` 必需，`title`/`external_id`/`git_branch`/`folder` 可缺省），比较 `id > baseline.max`；按 snapshot `conversation_id`、`external_id`、prompt 前 24 runes 的 title 前缀匹配，或仅有一行时无歧义匹配。代码：`spawn.go:78-255`。
   - transcript：`<TranscriptDir>/<external_id>.jsonl` 相对 baseline 字节增长（`size > base && size > 0`）；候选来自 DB 行 external_id、snapshot external_id，均空时回退到“唯一增长文件”。**`external_id` NULL/空不等于失败**，只要另一路证明成立即 accepted，响应 external_id 取证明到的值。代码：`spawn.go:151-348`、`:351-380`。
   - 超时仍未证明 → `503 code=unknown`，memoizable，不自动重试，记录原因。prompt 已发送但随后 settings 恢复失败同样 `unknown`。prompt 阶段确认未发送（如连接类错误）则恢复后 429 `codeg_retryable` 可安全重试。代码：`sink.go:590-652`。

### 哪个 settings 文件是 Pi 实际读取的

- `~/.pi/agent/settings.json`：仓库内`internal/sessionfile/sessionfile.go:281-283` 复刻 pi-acp 读取 `agentDir/settings.json`；`internal/piauth/piauth.go:26` 的同步清单显式包含 `settings.json`，`internal/piauth/piauth.go:253` 的 `Sync` 把控制面 `~/.pi/agent` 推到远端，说明控制面权威文件是 `~/.pi/agent/settings.json`。
- `~/.config/bridge/pi-sync/settings.json`：按 ticket 要求作为第二镜像文件同步写入并参与逐份/跨文件回读校验；仓库内未检索到该路径的读写方（见「新问题」观察项），部署时需确认镜像消费方。
- `~/.claude/settings.json`：**完全不触碰**。它是 `acp-remote` 的 Claude 配置（`cmd/acp-remote/main.go:132-143`，优先级 `ACP_REMOTE_SETTINGS > ~/.claude/settings.json`），与 Pi sink 无关。默认 settings 路径定义于 `internal/laneqsink/settings.go:12-23`。

## 6. Shadow 模式与暂停关系

- 默认模式为 `shadow`（`New` 中空值默认 shadow；CLI 默认 `-sink-mode shadow` / env `BRIDGE_LANE_SINK_MODE=shadow`）。选择默认 shadow 是安全部署原则：新接收端上线先验证契约/记账/锁结果，不碰 settings、不调用 codeg、不产生 spawn；真实派发必须显式 `-sink-mode real` 且配置了 `CODEG_TOKEN`（否则启动 fail-closed）。
- shadow 行为：完整鉴权与校验（agent/workdir/model/prompt），实际探测 per-project lock 并立即释放，记录 `outcome=shadow`、解析后的 model/folder/project/lock_result、prompt 元数据，返回 200 `external_id=""`；不写 settings、不调 codeg、不验证 spawn。代码：`internal/laneqsink/sink.go:443-472`。
- 结果可查：`bridge laneq sink-log [-sink-ledger FILE] [-sink-log-limit N] [-json]`，keeper 可读取同一 JSONL 或登录机查 `~/.local/state/bridge/laneq-sink.jsonl`（0600）。
- 暂停关系：
  - `bridge laneq pause` = 队列层暂停（现有 `laneq` 子命令，ticket 不再入队/不派发）；`resume` 恢复。
  - `bridge laneq sink -sink-paused`（env `BRIDGE_LANE_SINK_PAUSED=1`）= 接收端逃生开关，队列若继续 POST 新任务则收到 `429 code=paused` + `Retry-After: 30`，不入账、不改变 settings、不调 codeg；已接受 dispatch_id 的重放仍返回原结果。二者独立，可叠加用于维护窗口；暂停 drill 先 `laneq pause` 再开 `-sink-paused`，确认无新派发后再做维护。

## 7. CLI、flags 与环境变量

接入为 `bridge laneq sink` 与 `bridge laneq sink-log`（用法更新于 `cmd/bridge/laneq.go:177-200`）。`-sink-listen` 强制 loopback（`localhost`、`127.0.0.1`、`[::1]` 或任意 loopback IP），非 loopback 退出码 2；HTTP server 设置 ReadHeader/Read/Write/Idle 超时与 SIGINT/SIGTERM 10s 优雅退出（`cmd/bridge/laneq.go:666-760`）。

| flag | env | 默认 | 说明 |
|---|---|---|---|
| `-sink-listen` | `BRIDGE_LANE_SINK_LISTEN` | `127.0.0.1:8791` | 仅 loopback |
| `-sink-mode` | `BRIDGE_LANE_SINK_MODE` | `shadow` | `shadow` / `real` |
| `-sink-paused` | `BRIDGE_LANE_SINK_PAUSED` | `false` | 逃生暂停 |
| `-sink-ledger` | `BRIDGE_LANE_SINK_LEDGER` | `~/.local/state/bridge/laneq-sink.jsonl` | 记账 JSONL |
| `-sink-models` | `BRIDGE_LANE_SINK_MODELS` | `~/.config/bridge/laneq-model-bindings.json` | 模型绑定 |
| `-sink-token-env` | — | `BRIDGE_LANE_DISPATCH_TOKEN` | 指定入站 token 的环境变量名（值不落盘） |
| `-sink-codeg-base-url` | `BRIDGE_LANE_SINK_CODEG_BASE_URL`（另容忍 `CODEG_PORT` 未设时默认 3080） | `http://127.0.0.1:3080/api` | codeg API |
| `-sink-codeg-token-env` | — | `CODEG_TOKEN` | codeg token 环境变量名 |
| `-sink-codeg-timeout` | — | `120s` | 单次 codeg HTTP 超时 |
| `-sink-set-mode-settle` | — | `2s` | bypass 模式后复核等待 |
| `-sink-spawn-timeout` | — | `30s` | spawn 证明超时 |
| `-sink-spawn-poll` | — | `500ms` | spawn 轮询间隔 |
| `-sink-settings` | `BRIDGE_LANE_SINK_SETTINGS` | 两份默认 Pi settings（逗号分隔可覆盖） | 同步文件列表 |
| `-sink-prompt-root` | `BRIDGE_LANE_SINK_PROMPT_ROOT` | `~/.local/state/bridge/laneq-prompts` | prompt_ref 根 |
| `-sink-lock-root` | `BRIDGE_LANE_SINK_LOCK_ROOT` | `os.TempDir()`（`/tmp`） | 既有项目锁根 |
| `-sink-lock-ttl` | — | `20m` | 项目锁 stale 阈值 |
| `-sink-model-lock` | `BRIDGE_LANE_SINK_MODEL_LOCK` | `<lock-root>/bridge-laneq-model-settings.lock` | 全局模型 flock |
| `-sink-codeg-db` | `BRIDGE_LANE_SINK_CODEG_DB` | `~/.local/share/codeg/codeg.db` | spawn DB |
| `-sink-transcript-dir` | `BRIDGE_LANE_SINK_TRANSCRIPT_DIR` | `~/.local/share/codeg/acp-transcripts/pi-remote` | spawn transcript |
| `-sink-log-limit` | — | `30` | `sink-log` 最近 N 条 |

## 8. 证据（file:line / 测试 / 冒烟）

### 8.1 FAIL_TO_PASS（先写测试，实施前失败 → 实施后通过）

实施前（package 不存在）：`go test ./internal/laneqsink -count=1` 编译失败：`undefined: Config`、`undefined: New`、`undefined: Binding`、`undefined: ReadRecords`（测试先落盘，无实现）。

实施后：`go test ./internal/laneqsink -count=1 -v` → `PASS ok ... 0.692s`（最终全量回归为 `0.961s`），10/10：

| 测试 | 覆盖 | 结果 |
|---|---|---|
| `TestShadowQueueTickAccountsWithoutCodeg` (`sink_test.go:266`) | shadow 入队/tick 记账、0 codeg 调用、lock 结果 | PASS |
| `TestRealDispatchExternalNullVerifiedAndIdempotent` (`:347`) | external_id NULL 仍由 DB+transcript 证明、重复 POST 幂等不二次派发 | PASS |
| `TestRealLockBusy429RetryAfterAndTransient` (`:457`) | 项目锁忙 429+Retry-After，pre-prompt 暂态 429 可重试 | PASS |
| `TestValidateModelRejectsBannedAndAcceptsSubq` (`:522`) | 1214/gptload-like 禁用形态拒绝；配置绑定的 `gptload/deepseek-v4.1-flash` 接受 | PASS |
| `TestTwoModelConcurrentSerialized` (`:567`) | 两个模型并发派发串行化，settings/模型切换不交错 | PASS |
| `TestSpawnVerifyTimeoutIsUnknownIdempotent` (`:652`) | spawn 未证 503 unknown、memoizable 不自动重试 | PASS |
| `TestSettingsFailureRejectsBeforeCodeg` (`:688`) | 设置写/回读失败在 codeg 前拒绝并恢复原文件 | PASS |
| `TestPromptRefTraversalRejected` (`:734`) | prompt_ref 越界/符号链接逃逸拒绝，prompt 元数据脱敏 | PASS |
| `TestModelLockBusyAndPausedReturn429` (`:767`) | 全局模型锁忙 429+Retry-After；paused 429 不记账 | PASS |
| `TestUnknownWorkdirRejected` (`:820`) | 未映射 working_dir 400，0 codeg 调用 | PASS |

### 8.2 PASS_TO_PASS（既有回归，最终提交上运行）

- `go test ./internal/lanequeue -count=1` → `ok github.com/stickland1101/bridge/internal/lanequeue 3.856s`
- `go test ./cmd/bridge -count=1` → `ok github.com/stickland1101/bridge/cmd/bridge 31.247s`（含既有 laneq/CLI 全部测试）
- `go test ./internal/laneqsink -count=1` → `ok github.com/stickland1101/bridge/internal/laneqsink 0.961s`
- `go vet ./internal/laneqsink ./internal/lanequeue ./cmd/bridge` → 退出码 0
- `gofmt -l cmd/bridge/laneq.go internal/laneqsink` → 空

### 8.3 冒烟（隔离 fake codeg + 临时目录，非生产）

脚本：`/tmp/laneqsink_smoke_run.sh`（始终在隔离 clone 内 build；fake codeg 仅 loopback HTTP + 临时 SQLite/transcript）。最近一次运行 `SMOKE_RC=0`，完整日志：`/tmp/lane-laneqsink-xQsPGY/smoke/smoke-output.txt`。关键观察：

- shadow sink `/healthz` → `{"external_id":"","detail":"ok mode=shadow"}`；`laneq enqueue` 生成 ticket `lq-20261218-fa637ed07aeb0d85`；`laneq serve -once` `attempted=1, dispatched=1, free_slots=4`；`sink-log`：`shadow/outcome=shadow/http=200/prompt_bytes=15/prompt_head=SMOKE-DISPATCH`；codeg 调用数 `0`，DB rows `0`。
- 真模式 enqueue `smoke-real-1` + `serve -once`：`dispatched=1`，ticket 带 `external_id: ext-smoke-1`；`sink-log`：`real/accepted/http=200/external_id=ext-smoke-1/lock_result=acquired/spawn_verified=true`。
- fake codeg 调用序列 5 次：`acp_connect`（payload `agentType=custom:pi-remote, workingDir=/work/bridge, sessionId=null`，当时两份 settings 均为 `gptload/deepseek-v4.1-flash/xhigh/16384`）→ snapshot → `acp_set_mode` (`modeId=bypassPermissions`) → snapshot → `acp_prompt` (`folderId=74`，prompt 前 80 字），并在 prompt 时再次确认两份 settings；之后无额外调用。
- spawn 证明：DB 新行 `(1, ext-smoke-1, 74, ...)` + transcript `ext-smoke-1.jsonl` 293 bytes 增长；settings 恢复：`pi/agent restored=yes`、`pi-sync restored=yes`（`cmp` 字节一致）。
- 幂等重放直接 POST `smoke-real-1` → 200 原 JSON `external_id=ext-smoke-1`，codeg 调用数保持 5；禁用模型 `deepseek-v4.1-flash-1214` → 400 且未调 codeg；未知 workdir `/work/not-mapped` → 400；预置 `dispatch-lock-bridge` 被外部 owner 占用 → 429 + `Retry-After: 10`；最终 codeg 调用总数仍为 5；ledger JSON 3 行（shadow、accepted、lock_busy 429）。

未执行：生产部署、生产 codeg 调用、真实 canary。所有 token 均为测试临时值，无秘密打印。

## 9. 上线顺序、Canary 计划（未执行）与回滚

### 上线顺序

1. 评审/合并本分支；准备 `~/.config/bridge/laneq-model-bindings.json`（如需覆盖默认绑定）、`~/.local/state/bridge/laneq-prompts`、两份 Pi settings 备份与 `0600` env 文件（`BRIDGE_LANE_DISPATCH_TOKEN`、`CODEG_TOKEN`）。
2. 部署新二进制但不切流；启动 `bridge laneq sink -sink-mode shadow`（127.0.0.1:8791），把 `laneq serve` 的 `-dispatch-url` 指到 `http://127.0.0.1:8791/dispatch`、`-dispatch-token-env` 指到同一 token 环境变量。
3. **先暂停队列**（`bridge laneq pause`）再切配置；观察 shadow `sink-log` 有校验/锁结果，错误率为 0，codeg 调用数为 0。
4. 进入 canary（见下）；通过后再逐步放量。
5. 注意 `laneq serve` 既有 `-dispatch-timeout` 默认 15s，而 sink 的 `-sink-spawn-timeout` 默认 30s；真实启用时应将 serve `-dispatch-timeout` 设为 60s（或把 sink `-sink-spawn-timeout` 调至 <15s），避免客户端先超时。未改 dispatcher 默认值（范围约束）。

### Canary 计划（**未执行**）

1. 保持队列 pause，将 sink 重启为 `-sink-mode real`（显式），确认 `CODEG_TOKEN` 存在且 `/healthz` 显示 `mode=real`；先 `-sink-paused` 演练：新 dispatch 应 429 `paused` + Retry-After 且 ledger 不增；解除 paused。
2. 入队一个低成本 canary ticket（固定 `dispatch_id`、`working_dir=/work/bridge`、`model=STABLE_MODEL`，短 prompt），执行一次 `serve -once`，核验 `sink-log` `outcome=accepted/spawn_verified=true` 且 HTTP 200。
3. 取证：query `codeg.db` 看到新 conversation 行（folder=74）；检查 `~/.local/share/codeg/acp-transcripts/pi-remote/<external_id>.jsonl` 字节增长；在该 transcript 的首轮事件核对 `first_turn_model` 为 `gptload/deepseek-v4.1-flash` 且 thinking/reserve 与绑定一致；确认两份 settings 恢复为 canary 前字节。
4. 幂等演练：同 `dispatch_id` 再 POST，确认返回原 external_id/body 且无新会话行/无新 transcript 增长。
5. 暂停 drill：`bridge laneq pause`（并可选 `-sink-paused`）→ 再 enqueue 不派发/被 429；resume 后恢复；确认无绕过 pause 的派发。
6. 成功后再切换到常规队列流量；若 step 2–4 任一步失败，执行回滚。

### 回滚

1. 立即 `bridge laneq pause`；必要时以 `-sink-paused` 重启 sink（返回 429，不记账）或停止 sink、停止 `laneq serve` 的指向。
2. 若 settings 处于中途异常状态：sink 正常路径会自动恢复；进程被 SIGKILL 时使用上线前备份原子恢复 `~/.pi/agent/settings.json` 与 `~/.config/bridge/pi-sync/settings.json` 并校验内容一致。
3. 将 sink 切回 `-sink-mode shadow` 或停用新二进制并回退到旧部署版本（不删除 ledger，保留幂等/审计证据；若需完全重置幂等状态，仅在确认无 inflight 后归档 ledger）。
4. 不触碰 `~/.claude/settings.json`；不修改 codeg 数据。

## 10. 新问题

无阻塞问题。观察项（非本次范围、已在上面记录）：

1. `~/.config/bridge/pi-sync/settings.json` 在仓库内未找到读写方；已按 ticket 与 `~/.pi/agent/settings.json` 同步写入并双重回读，部署时需确认该镜像的实际消费方。
2. `laneq serve` 既有 `-dispatch-timeout` 默认 15s 小于 sink `-sink-spawn-timeout` 默认 30s；真实上线建议按第 9 节调参（未改 dispatcher/store）。
3. 人工/k人工 keeper 直接派发若未获取 `/tmp/bridge-laneq-model-settings.lock` 或未先 pause，仍存在与 sink 模型切换的残余竞态；需运维流程约束或后续 road 任务接入同一锁。
4. 未知类 `unknown` 仅记账并返回 503 memoizable，不自动重试；后续人工/road 3 结算需按 ledger 的 `dispatch_id`/`external_id` 处理。

## 11. 交付标记

- Marker: `LANEQ-DISPATCH-SINK-DONE`
- Base: `9e5fba8638b73503afca37e5c48ae944168c5c5c`
- Code head: `d64bb10809fc03eae8d55fe823da676ede3ddd53`
- 最终分支头：报告提交后的 `git rev-parse HEAD`（交付结算中给出）
