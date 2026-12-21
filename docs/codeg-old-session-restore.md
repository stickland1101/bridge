# Codeg 旧 Claude 会话恢复超时（Request timed out）

日期：2026-11-22。适用：Codeg 0.47.0 + `@agentclientprotocol/claude-agent-acp` 0.109.x，
Claude CLI 在控制面经 `claude-sched` / `claude-bridge` / `bridge shim` 分流到执行端。

## 现象

在 Codeg 里打开旧的 Claude 会话（或浏览器恢复打开的标签页）时，卡片停在
“Claude Code 连接失败 / Request timed out”。`~/.local/share/codeg/logs/codeg-server.*.log`：

```
[ACP] Agent capabilities: load_session=true, fork=true, resume=true, close=true
[ACP] status_changed session=None Connecting -> Connected
... 60s 内没有任何 [ACP] Drained / session/load 输出 ...
[ACP] dedup_wait connection_id=... session_id=... outcome=timeout elapsed_ms=60000
```

新会话正常；Pi 会话的恢复也正常（日志里有 `[ACP] Drained N historical replay notifications`）。

## 根因（两层，缺一不可）

### 1. Codeg 优先 `session/resume`，而适配器的 v1 resume 不回放历史

- 适配器在 initialize 里宣称 `sessionCapabilities.resume = {}`，Codeg 于是对旧会话调用
  ACP `session/resume`。
- 适配器 v1 的 `resumeSession()` 只启动/挂接 query，**不调用** `replaySessionHistory()`；
  只有 `session/load` 会回放。
- Codeg 的 `/acp_connect` 在恢复会话时等待 “historical replay notifications”（`dedup_wait`），
  等不到就固定 60s 超时。
- Pi 适配器宣称 `resume=false`，Codeg 走 `session/load`，所以一直正常。

### 2. resume 前的 transcript 同步吞掉了 CLI 的初始化控制帧

- `claude-sched` 对 `--resume` 调用 `claude-bridge`；后者在启动 CLI 前同步执行
  `claude-transcript-sync push-session`。
- 该脚本里的 `ssh` / `rsync` 子进程默认**继承 stdin**。OpenSSH 会读取并转发 stdin，
  于是适配器刚写进 CLI stdin 的 `control_request/initialize`（约 676 字节）被同步进程吃掉。
- CLI 永远收不到初始化请求，不产生 `system init`；远端 `bridge session ps` 里该会话
  `STDIN=0 / OUT=0`，`session/load` 一直挂到 Codeg 超时（或 shim 队列超时后 CLI code=1）。
- 新会话走 `agentwrap`，不经过 transcript push，所以不受影响。

## 修复

1. 去掉适配器 v1 的 `resume` 能力，让 Codeg 改用会回放的 `session/load`：

   ```sh
   deploy/codeg-adapter-noresume.sh
   ```

   幂等；修改的是
   `~/.codeg/npm-global/lib/node_modules/@agentclientprotocol/claude-agent-acp/dist/v1/acp-agent.js`。
   适配器按连接起新进程，因此**不需要重启 codeg-server**，后续新连接立即生效。
   **升级/重装 claude-agent-acp 后需要重跑。**

2. transcript 同步不再继承 stdin：

   - `deploy/claude-transcript-sync.py`：所有 `subprocess.run` 加
     `stdin=subprocess.DEVNULL`（`input=...` 的调用除外）。
   - `deploy/claude-bridge`：push 调用改为
     `... >/dev/null 2>&1 < /dev/null`。

   安装：

   ```sh
   install -m 0755 deploy/claude-transcript-sync.py ~/.local/bin/claude-transcript-sync
   install -m 0755 deploy/claude-bridge          ~/.local/bin/claude-bridge
   ```

## 验证

对已知旧会话调用 Codeg 的 RPC（等价于 UI 恢复标签页）：

```sh
curl -sS -X POST http://127.0.0.1:3080/api/acp_connect \
  -H 'Content-Type: application/json' -H "Authorization: Bearer $CODEG_TOKEN" \
  -d '{"agentType":"claude_code","workingDir":"/home/collin/bridge","sessionId":"<sid>"}'
```

期望（2026-11-22 实测，`aad20366...` / `cd3dd68f...`）：

```
[ACP] Agent capabilities: load_session=true, fork=true, resume=false, close=true
[ACP] Drained 627 historical replay notifications
[ACP] dedup_wait ... outcome=ready elapsed_ms=1925 timeout_ms=60000
```

请求耗时从 60s 降到约 2s。另可用 `bridge session ps` 确认远端会话 `STDIN` 不再为 0。

验证完可用 `acp_disconnect` 关闭测试连接，释放执行端会话槽。

## 回滚

- 适配器：恢复同目录下的 `acp-agent.js.orig-*` 备份。
- transcript 同步：还原 `deploy/claude-transcript-sync.py` 与 `deploy/claude-bridge` 并重新 install。

## 运维注意

- 执行端 `bridge serve -max-sessions` 是硬上限；多个失败 attach 留下的会话会占槽。
  若本地内存也紧张（`local full`），恢复会进入 `mode=queue` 并最终
  `SCHED-QUEUE-TIMEOUT`。先清理无主会话（`bridge session ps` / `acp_disconnect`），
  再重试。
