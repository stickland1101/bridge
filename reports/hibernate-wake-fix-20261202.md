# HIB-WAKE-FIX：挂起唤醒必须真正 re-bind，禁止静默新建会话

日期：2026-12-02
分支：`fix/hibernate-wake-rebind-20261202`
基线：`main` @ `34fec3e368e8878b725986d0fd6eeaad4c5db9df`
实现提交：`869892815d90862f819bf9d6d667c3f9a36d5db3`（本报告落盘前的分支头；
本报告单独提交只新增本文件）
前置提交：`69e6f6558548f2780bc43ddfebde791768e42060`（RC1–RC4 主体）

## 结论

挂起唤醒的三条路径现在都有明确语义：

1. **有持久凭据**：新 `acp-remote` 进程用 `ResumeFrom{SessionID,ResumeToken}` 走
   `ResumeToken` attach；stdin 偏移按执行端 `StdinOff` 重定基，输出水位
   `LastSeen` 持续落盘，旧 adapter 被 SIGCONT 后直接接回。
2. **凭据失效/执行端已销毁**：不再降级成新会话。`unknown_session` /
   `bad_resume_token` 收敛为 `resume_expired`，删除失效凭据并返回明确错误；
   下一次连接走冷恢复。
3. **冷恢复（没有 token）**：`session/load` 转发前先把控制面的 Pi 会话文件推到
   执行端 sessions 根。推不到、或只有空 header，就回
   `resume_context_missing` / `resume_unavailable` JSON-RPC 错误并丢弃该行，
   **绝不把“空会话新建成功”当恢复成功**。

同时修掉唤醒路径上的三个放大器：不可读文件不再 fail-open、`-cwd /tmp` 这类
系统目录不再被当成工作区、被外层超时杀掉的派发不再永久占用 ledger。

## 机制定位（证据链）

### RC1：token 只活在进程内，`acp_disconnect` 后必然丢失

- `internal/sessionclient/pump.go:470`：每次 `Run` 都 `token: randHex(16)`，
  `p.id/p.token` 是纯内存字段。
- `internal/sessionclient/pump.go:1004`：只有 `p.established` 时才把
  `hello.ResumeToken = p.token` 发给执行端。
- 执行端 `internal/server/session.go` 的 `attach`/`thaw` 需要同一 token；
  `acp_disconnect` 杀掉 adapter 进程后，新进程没有任何 token，只能发
  `create-*`，于是“唤醒”变成新建会话。
- 只补 token 仍不够：`internal/server/session.go:1106` 的 Welcome 会带
  `StdinOff`（旧进程已收下的 stdin 总字节），新进程输入日志从 0 开始，
  `pump.go` 旧逻辑会因 `stdin offset N outside retained range [0,end]` 直接
  fatal。所以本次同时补了 stdin 重定基和输出水位持久化。

### RC2：Pi 冷恢复只“拉起进程”不“恢复记忆”

- 旧路径的 transcript 推送是 Claude 专用（`claudeTranscriptReady` /
  `claude-transcript-sync push-session`）；Pi 的上下文在
  `session_sync.go` 的本地会话文件里。
- `session_sync.go:321` `pushSession` 已能推 Pi 文件，但此前只在迁移/延迟绑定
  调用；普通 `session/load` 前没有保证文件已就位。
- 执行端 Pi adapter 的 `loadSession`（`deploy/docker/pi-acp-mcp-patched-dist.js:2734`）
  会先 `sessions.close(sessionId)`，再从会话文件 `restoreSession`，所以
  “文件在 + session/load” 才是真正恢复；只 thaw 进程不算。

### RC3：唤醒路径被不可读文件拖死

- `internal/archive/workspace_manifest.go` 旧行为对 `hashFileSHA256` 的读错误
  fail-open；`internal/archive/tar.go` 的 `walk` 对 `os.Open` 错误也 fail-open。
- 复现里的 `/tmp/certbot-log-7iih62sf: permission denied` 因此没有路径级错误，
  上层只能反复重建 manifest/换后端，最后表现为 420s 静默超时。
- `-cwd /tmp` 时预同步源就是整个 `/tmp`，会把 certbot 日志、socket、别人的
  0600 文件都扫进来。

### RC4：外层超时杀进程，ledger 里的 started 行不清理

- `cmd/acp-remote/inflight.go` 的预留有 TTL，但 `internal/dispatch/ledger.go`
  的 `KindStarted` 行只看 receipt/abandoned；进程被 SIGKILL 后没人写
  abandoned，下一次唤醒被“已有进行中的派发”拒绝。
- `terminal()` 还把所有 abandoned 都当永久终态；自动过期后重新 claim 会被
  误判，所以本次一并改成“abandoned 只终结它之前那条 started”。

## 改动

| 文件 | 改动 |
|---|---|
| `internal/sessionclient/pump.go` | `Config.ResumeFrom`；首帧带持久 `SessionID+ResumeToken`（无 `create-*`）；`unknown_session`/`bad_resume_token` → fatal `resume_expired`；attach 时按 `Welcome.StdinOff` `Input.RebaseTo`；`OnHead` 上报输出水位 |
| `internal/sessionclient/input.go` | `Input.RebaseTo(base)`：把新进程缓冲整体平移到旧 stdin 偏移之后 |
| `cmd/acp-remote/resume_state.go` | 0600 原子持久化 `{sid, backend, executorSessionID, resumeToken, lastSeen, remoteCwd}`，按 sid 的 sha256 命名；`BRIDGE_RESUME_SESSION_ID` 启动加载；输出水位 2s 节流落盘；`resume_expired` 删除失效凭据 |
| `cmd/acp-remote/main.go` | 新建 runner 时初始化 resume store；Welcome/noteSessionID 持久化；`runSession` 加载 `ResumeFrom`；`OnHead` 持久化；`resume_expired` 丢弃死 token；工作区预同步加 `unsafeWorkspaceRoot`、不可读文件 typed fast-fail、推送起止日志 |
| `cmd/acp-remote/session_load.go` | `session/load` 唤醒门：有持久凭据时先等 thaw 落定（8s），成功则跳过推送；冷恢复才 `pushSession`。失败/无文件/超时回显式 JSON-RPC 错误并丢弃该行；记录 codeg 的 external_id 供下次持久化 |
| `cmd/acp-remote/deferred.go` | 记住本次是 `session/load`；延迟绑定时 `degraded`（空 header）直接 `deferred_bind_failed`，不提交空会话 |
| `internal/archive/workspace_manifest.go` / `tar.go` | `UnreadableFileError{Path,Err}` + `IsUnreadableFile`；仅 EACCES/EPERM 升级为硬失败，EIO 等仍 fail-open |
| `internal/dispatch/ledger.go` | `Event.PID`；`startedLiveAt`（kill(pid,0)+24h 兜底）；每次 claim 先 `reapStaleLocked`；`ExpireStale` 启动清理；`terminal` 改为按最新 started/abandoned 判定 |

未改动 `pump.go` 的队列逻辑、`internal/sched` 的准入/槽位逻辑，L3FIX4 的
`-32602` 重试与超时预算语义保持不变。

## 五项根因逐条回应

1. **Token lost across process**：已持久化 `sessionID+token+lastSeen`，新进程启动
   通过 `BRIDGE_RESUME_SESSION_ID` 恢复并走 `ResumeFrom` attach；同时补了
   `StdinOff` 重定基（否则 attach 会因偏移不重叠 fatal）和 `OnHead` 水位更新。
   `resume_expired` 会删除死 token，避免反复撞墙。
   **codeg 侧仍需一处配合**：`/acp_connect(sessionId=...)` 启动 adapter 子进程时
   注入 `BRIDGE_RESUME_SESSION_ID=<sessionId>`（或把该值放进 adapter env）。
   没有这个环境变量时，bridge 不会猜会话，改走第 3 条冷恢复；不会静默新建。
2. **Pi cold-resume doesn't restore context**：`session/load` 前强制
   `pushSession` 把完整 Pi JSONL 推到 `health.pi_session_dir` 对应的
   `EncodeCwd(remoteCwd)` 目录；验证用例解包实际 tar.gz，确认 header id 与
   CODEWORD 都在文件里。控制面没有文件时显式 `resume_context_missing`，延迟
   绑定路径也不允许用空 header 占位。
3. **Pre-sync on wake critical path**：`UnreadableFileError` 带绝对路径与原因，
   `workspace_unreadable` 直接失败；`/`、`/tmp`、`/var/tmp`、`/home`、`/root`
   等系统根不再作为预同步源；10 分钟推送有 START/OK/FAIL 日志，错误带
   `local -> remote`，不再只剩一个无路径的 420s 超时。
4. **Dispatch leftover poisoning**：started 行带 PID；claim 前自动给死持有者补
   abandoned；`ExpireStale` 在 `runAcp` 启动时清理；只看每个 dispatch 最新的
   started，避免旧 attempt 被反复过期；重新 claim 后 duplicate 语义保持。
5. **Acceptance upgrade**：见下节。控制面原脚本不在本 lease，按任务允许提供
   等价集成测试 + 主 agent 回放步骤；干净 3-park 重测按“每次新牺牲会话、
   follows continues_from、codeword 原文 + turn_end、按 adapter 记 RSS”执行。

## 测试结果

分支上完整测试（go1.27.4）：

```text
$ /opt/go1.27.4/bin/go test ./...
# 全部 ok，0 FAIL（47 个有测试的包 + 无测试包）
```

改动包的 `-race`：

```text
$ /opt/go1.27.4/bin/go test -race ./internal/sessionclient ./internal/dispatch ./internal/archive ./cmd/acp-remote
ok  internal/sessionclient  11.647s
ok  internal/dispatch        1.185s
ok  internal/archive         (cached)
ok  cmd/acp-remote           61.260s
```

新增用例覆盖四类：

- **load rebind 成功**：`TestPumpResumeFromCarriesPersistedCredentials`
  （Hello 带 `exec-1/tok-1`、无 `create-*`、`Welcome.Resumed=true`；新进程输入
  在旧 stdin 偏移 500 之后续发）。
- **thaw 无槽位**：执行端 `thaw` 的 `已恢复,暂不计入槽位` 分支未被改动；
  attach 成功路径由上述用例覆盖，槽位账本仍归 HIB-SCHED-ACCT。
- **session destroyed**：`TestPumpResumeFromUnknownSessionFailsExplicitly`
  （`unknown_session` → `resume_expired`，只拨一次，不 create 重试）。
- **超时/无执行端**：`TestPrepareSessionLoadNoClientFailsExplicitly`、
  `TestPrepareSessionLoadPushTimeoutFailsExplicitly`（显式 `resume_unavailable`
  + `context deadline exceeded`，1s 内返回）。

验收等价用例：

```text
$ /opt/go1.27.4/bin/go test ./cmd/acp-remote -run TestPrepareSessionLoadPushesPiCodeword -v
--- PASS: TestPrepareSessionLoadPushesPiCodeword
```

该用例在控制面造一条含 `CODEWORD ORCHID-7788` 的 Pi 会话，模拟新 adapter
没有 attach，调用 `session/load` 门，然后解包实际发往执行端的 tar.gz，
断言 header id 与 codeword 都在。等价于原 repro 的 `CODEWORD FOUND`。

## 验收/回放步骤

### A. 等价集成测试（本 lease 已执行）

```bash
cd /work/hibwake-20261202-1745/repo
/opt/go1.27.4/bin/go test ./cmd/acp-remote -run 'TestPrepareSessionLoad|TestResume|TestPersist' -v
/opt/go1.27.4/bin/go test ./internal/sessionclient -run TestPumpResumeFrom -v
/opt/go1.27.4/bin/go test ./internal/dispatch -run 'TestClaimReapsDeadOwner|TestExpireStale' -v
```

### B. 主 agent 控制面回放（有 `/tmp/hibernate-wake-repro.py` 时）

1. 在 park 前记录 conv 的 `external_id`、控制面 Pi 会话文件
   （`~/.pi/agent/sessions/.../<ts>_<sid>.jsonl`）行数与最后一条 user 文本。
2. `acp_disconnect`，等待 150s（冻结）与 420s（冻结 TTL 边缘）各一次。
3. `acp_connect(sessionId=<原 external_id>)`：
   - 期望日志先出现 `RESUME-STATE-LOAD ...`，随后
     `RESUME-ATTACH-OK` 或 `SESSION-LOAD-PUSH-OK`；
   - 失败时必须是 `resume_expired` / `resume_unavailable` /
     `resume_context_missing`，不能出现新 `external_id` 且 `conversation_id=null`。
4. 发 codeword 提问，断言返回原文 codeword + `turn_end`。
5. 干净 3-park 重测：每次 park 用一条新的牺牲会话，沿 `continues_from` 链
   判断保真；记录每个 adapter 的 RSS 归因；三次全部 PASS 才算验收。

### C. codeg 侧精确改法（token thaw 生效所需）

在 codeg 的 ACP adapter 启动处（`/acp_connect` 携带 `sessionId` 的分支），
把 sessionId 注入子进程环境：

```text
BRIDGE_RESUME_SESSION_ID=<sessionId>
```

只对 `agentType` 为 Pi 的连接注入。bridge 侧已实现读取；未注入时不会猜会话，
会走上面第 3 条的文件冷恢复（codeword 仍可命中，只是没有省掉 adapter 冷启动）。

## 部署与回滚

部署：

1. 构建 `cmd/bridge` 与 `cmd/acp-remote`（go1.27.4）。
2. 先替换执行端 `acp-remote`，再替换控制面 bridge；新二进制对旧执行端兼容
   （旧执行端没有 `pi_session_dir` 时回退 `RemoteSessionsRoot`）。
3. 若 codeg 已能注入 `BRIDGE_RESUME_SESSION_ID`，确认
   `~/.local/state/bridge/resume/`（或 `BRIDGE_RESUME_STATE_DIR`）出现 0600
   状态文件；否则只依赖冷恢复，不报错。

回滚：

- 直接回退到上一版 `acp-remote`/`bridge` 二进制即可；状态文件是无害缓存，
  旧版本不读取。
- 不需要清 `~/.local/state/bridge/resume/`；如需强制冷恢复，删除对应
  `<sha256(sid)>.json`。
- 本次未改执行端会话冻结/TTL 参数，回滚不涉及数据迁移。

## 分支自证

```text
$ git ls-remote origin refs/heads/fix/hibernate-wake-rebind-20261202
869892815d90862f819bf9d6d667c3f9a36d5db3	refs/heads/fix/hibernate-wake-rebind-20261202
$ git rev-parse HEAD
869892815d90862f819bf9d6d667c3f9a36d5db3
```

仅推送分支，未触碰 `main`。

HIB-WAKE-FIX-DONE
