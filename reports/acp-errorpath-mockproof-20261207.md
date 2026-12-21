# ACP Error-Path Mock Proof — 会话级 mock 补证

- Lane: `verify/acp-errorpath-mockproof-20261207`（branch-only；未合 main、未部署、禁控制面构建）
- 基线: main `19e635ccfc02edc3a7455453b29842e6d7c87986`，tag v0.1.28 → `dd8335e7`
- 远端（显式，未从租约文件推断）: `https://github.com/stickland1101/bridge`
- 先推骨架: 本文件骨架提交 `f7475632beb24d3639f717782a59f6b65d146f7d`，`git push -u` 成功；
  `git ls-remote … refs/heads/verify/acp-errorpath-mockproof-20261207` 回读同一 sha。
- 纪律: 未改网关分组/凭据、未碰生产 `models.json`（只在租约临时 agent dir 写 mock provider 配置）、
  未记录任何真实 token 值、未触发控制面构建。

## Gate0（远端可达）

```
mkdir -p ~/.config/git
cp /work/credstage/.git-credentials ~/.config/git/credentials && chmod 0600 …
git ls-remote https://github.com/stickland1101/bridge main
  → 19e635ccfc02edc3a7455453b29842e6d7c87986   (rc=0)
```

凭据值未打印、未入报告、未提交。

## 方法（全部在租约本地，无控制面写入）

1. `mock_llm.py`：OpenAI 兼容 `/v1/chat/completions`（SSE stream），按 model id 切场景：
   - `mock-exhaust`：call#1 tool call，call#2..#N HTTP 500，其后恢复为正常 200；
   - `mock-freeblock`：call#1 tool call，call#2 HTTP 200 + `chatcmpl-freeblock` / `model=notice` /
     “当前客户端不支持该模型…”，其后恢复为正常 200；
   - `mock-terminal`：每次均 500，无恢复；
   - `mock-stall`（本次新增，用于构造 adapter watchdog 结算点）：call#1 tool call，call#2/#3
     延迟 5s 的 500，call#4 起正常 200。配合 `PI_ACP_RETRY_WATCHDOG_MS=2500` 触发
     pi-acp 的 retry watchdog 提前 `settleTurn()`。
   - 调用日志 `mock_calls.jsonl` 只记时间戳、场景、call 序号、messages 条数，无 token。
2. `acp_driver.py` / `acp_driver_queued.py` / `acp_driver_seq.py`：`node /work/pi-acp-pkg.cjs`
   走 ACP JSON-RPC（`initialize` → `session/new` → `session/prompt`），双向逐行记时间戳到
   `/work/mockproof/acp-*.jsonl`（行号即本报告引用的「转录行号」）。pi 为 `/usr/local/bin/pi`
   v1.8.0；每个场景独立临时 agent dir，`retry.maxRetries=3`，`baseDelayMs=800`。
3. `internal/sessionclient/mockproof_replay_test.go`（随本分支提交）：把真实采到的 ACP 双向流
   喂进生产栈 `TurnRetrier.ObserveClientLine` + `TurnRetryWriter`，检查下游结算次数、HOLD/
   DISCARD/显形日志。默认 `MOCKPROOF_REPLAY` 未设则不跑；`MOCKPROOF_L4_EXHAUST_AT_ERROR=1`
   显式模拟“L4 预算已耗尽、不接管”的生产条件（复现 conv 4045 的判定分支），此注入会在
   日志里明确打 `REPLAY-L4-EXHAUSTED-AT-ERROR`，不是 pi 侧伪造事件。
   Go 工具链为本次下载到 `/tmp/gotool/go`（go1.27.4），不入库。

## A — retry-exhausted 后继续产出

### A1 常规 mock-exhaust（会话 `01a25094-822b-73dc-8c61-3fbada8effe0`，`acp-exhaust.jsonl`）

| 行 | 时间 | 事件 |
|---|---|---|
| 9 | 12:57:20.933 | `session/prompt` id=3 |
| 12–16 | 12:57:20.998–21.011 | tool_call → completed（有实质产出） |
| 17/18/19 | 12:57:21.069 / 21.880 / 23.488 | `Retrying (attempt 1/3 / 2/3 / 3/3 …)` |
| 22 | 12:57:25.499 | `Pi auto-retry exhausted (attempts 3/3)…` |
| 23 | 12:57:25.499 | `running:false` |
| 24 | 12:57:25.499 | RESP id=3 JSON-RPC error `-32603`（`data.stopReason=error`） |

mock 侧 call#1..#5 停在 12:57:25；随后 20s 静默窗转录 **0 行新增**。即 pi v1.8.0 在
“真实重试全部耗尽”时自己就把 turn 结束，**同一 prompt 内不再发新调用**；A 的原始语义
（耗尽后 agent 循环自行继续）在常规 mock 下不可构造。

### A2 adapter watchdog 提前结算（会话 `01a2509c-5261-76f0-b7c8-aefb11e75919`，`acp-stall.jsonl`）

| 行 | 时间 | 事件 |
|---|---|---|
| 17 | 13:05:58.099 | `Retrying (attempt 1/3, waiting 1s)…` |
| 19 | 13:06:00.600 | `Pi auto-retry exhausted (attempts 1/3)…`（watchdog 触发） |
| 20 | 13:06:00.601 | `running:false`（**错误路径的假终局行**） |
| 21 | 13:06:00.601 | RESP id=3 error `-32603` ← 提前结算 |
| 22 | 13:06:03.920 | `Retrying (attempt 2/3, waiting 2s)…` ← **结算后转录继续增长** |
| 23 | 13:06:05.529 | `FINAL: agent continued after watchdog error settlement; turn complete.` |
| 24 | 13:06:05.529 | `Retry finished, resuming.` |
| 26 | 13:06:05.531 | `running:false`（真终局） |

这是会话级复现的**假关机制**：错误结算 + `running:false` 之后仍有 4.93s 的产出。
但该适配器的 `pendingTurn` 已在 watchdog 里 resolve( error )，不会出现“同一 prompt id 的
最终 `end_turn` 响应”——因此 A 的「最终 end_turn 唯一结算」子断言在会话级不可构造，
按下文映射由泵级单测覆盖，不硬凑 PASS。

泵回放（`MOCKPROOF_L4_EXHAUST_AT_ERROR=1`）：

```
REPLAY-L4-EXHAUSTED-AT-ERROR
REPLAY-BEFORE-FLUSH settlements-so-far=0
REPLAY-LOG SETTLE-GRACE-HOLD id=3 origID=3 stopReason=error quiet=3m0s cap=30m0s
REPLAY-LOG SETTLE-GRACE-RELEASE reason=session-end id=3 origID=3 heldFor=0s   ← 仅回放支架收尾 Flush
```

即：错误结算被扣住，结算后的 thought/文本照常落前台，`running:false` 未放行；
只有支架结束时才 Flush 放行。真机对应条件是 180s 静默 / 30min 上限 / cancel 后等待 / session-end。

### A3 排队 follow-up 变体（`acp-exhaust-queued.jsonl` / `acp-exhaust-seq.jsonl`）

- queued（会话 `01a25096-201e-7100-900c-fb21d9ac8eb9`）：line 19 `12:59:09.030` 发第二条
  prompt id=4；line 25/26/27 为 exhausted 文本 / `running:true` / id=3 error；line 28
  `12:59:11.642` 结算后出现 `FINAL: mock recovered…`；line 31 id=4 `end_turn`。mock call#6
  证明耗尽点后确有新 LLM 调用。
- seq（会话 `01a2509a-c5b6-75bb-8411-6555279a8c34`）：line 24 `13:04:15.986` id=3 error，
  line 25 才发 id=4，line 30 id=4 `end_turn`。
- 两者泵回放均为 **2 次 prompt 结算**（id=3 error + id=4 end_turn）：第二条 prompt 会
  `resetTurnStateLocked()`／放行 L4 扣留，因此它们是 codeg 侧两个 turn，不是“同一 prompt
  只结算一次且最终为 end_turn”的证据。记录为机制边界，不计入 A 的 PASS。

## B — freeblock 型空响应/横幅后恢复

会话 `01a25095-3850-7628-92eb-6e044c08c426`，`acp-freeblock.jsonl`：

| 行 | 时间 | 事件 |
|---|---|---|
| 9 | 12:58:07.520 | `session/prompt` id=3 |
| 12–16 | 12:58:07.586–07.599 | tool_call → completed |
| 17 | 12:58:07.648 | `当前客户端不支持该模型，请升级客户端后再试。`（notice 横幅） |
| 19 | 12:58:07.651 | `running:false` |
| 20 | 12:58:07.651 | RESP id=3 `end_turn` |

mock 侧 call#2 为 `chatcmpl-freeblock` + `model=notice`，之后 **无 call#3**；15s 静默窗
转录 0 行新增。pi-acp 把横幅当普通 assistant 文本结束 turn，不会产生 freeblock 错误结算，
故“freeblock 终局消息后 agent 循环继续再最终 end_turn”在 pi v1.8.0 会话级不可构造。

泵回放（真实横幅帧喂入）确认可见性与单次结算：

```
REPLAY-LOG TURN-RETRY-VISIBLE-ERROR code=provider_freeblock …（freeblock/billing 显形，停止重试循环）
REPLAY-LOG TURN-RETRY-SKIP stopReason=end_turn rule=not-failed fatal=provider_freeblock …
REPLAY lines=16 … id=3 stop=end_turn（恰好一次）
```

下游收到一次可见 fatal 文本，结算仅一次 `end_turn`，无 error 误判。

## C — 持续 500 真终局（对照）

会话 `01a25095-ac05-7676-89d7-695cabaff968`，`acp-terminal.jsonl`：

| 行 | 时间 | 事件 |
|---|---|---|
| 9 | 12:58:37.165 | `session/prompt` id=3 |
| 12/13/14 | 12:58:37.232 / 38.040 / 39.650 | 三次 retry banner |
| 15 | 12:58:41.655 | `Retry failed: 500 …` |
| 17 | 12:58:41.656 | `Pi auto-retry exhausted (attempts 3/3)…` |
| 18 | 12:58:41.657 | `running:false` |
| 19 | 12:58:41.658 | RESP id=3 合法 JSON-RPC error `-32603`（唯一结算） |

line 19 之后 15s 静默窗 **0 行**新增；mock call#1..#4 止于 12:58:41，无 call#5。
转录中仅一次 JSON-RPC error，无 rejected 提前结算，错误文本在 line 15/17/19 可见。

泵回放（默认 L4 与 L4 耗尽两种条件）：

```
MOCKPROOF_REPLAY=acp-terminal.jsonl            → 1 次 prompt 结算：id=3 / -32603
MOCKPROOF_L4_EXHAUST_AT_ERROR=1 同文件          → REPLAY-LOG TURN-RETRY-OUTCOME exhausted attempts=3/3 rule=code:500
                                                  仍 1 次合法 error，无 stopReason:error 出下游
```

## 断言与覆盖映射

| 断言 | A | B | C |
|---|---|---|---|
| prompt 只结算一次，且为最终 `end_turn` | 会话级不可构造（watchdog 结算后无同 id 响应；queued 变体是两条 prompt、两次结算）→ 单测覆盖 | 会话级不可构造（横幅即 turn 终局）；单测覆盖 | 不适用（真终局应为唯一合法 error，已满足） |
| 无 rejected/error 提前结算 | A2 会话级**复现了提前结算**（脚本原始缺陷）；修复后泵回放 HOLD，未提前结算 | 无 error 结算，满足 | 满足（唯一 error 即真终局） |
| DB 全程 `in_progress` | **未核到**（控制面不可达） | **未核到** | 不适用 |
| 耗尽点后转录继续增长 | A2 已证（line 21 → 22/23/24） | 不可构造（pi 在横幅处结束） | 不满足（符合真终局预期） |
| DB 仅在真终局取消 | — | — | **未核到**（控制面不可达） |
| 错误文本可见 | A2 line 19/21 | 横幅 line 17 + 泵显形日志 | line 15/17/19 |

泵级单测对应（`internal/sessionclient/errorpath_falseclose_test.go`，step6 已 3/3 PASS）：

| 单测 | 覆盖的会话级缺口 |
|---|---|
| `TestErrorPathFalseCloseRetryExhaustedThenFinalEndTurn` | A2 的“error 结算后循环继续”；额外注入同会话第二次终局错误仍扣住、最终 `end_turn` 唯一结算、静置 20min 不重放 |
| `TestErrorPathFalseCloseProviderFreeblockContinues` | B 的“freeblock 可见文本只显形一次 + 后续 error/rejected 扣住 + 最终 end_turn 唯一结算” |
| `TestErrorPathTrueTerminalStillSettlesLegalError` | C 的“无后续活动时静默窗到期放行合法 `-32603`，`stopReason:error` 不出下游；合法 end_turn 逐字节放行” |

结论：A 的**假关机制**已在会话级复现（A2），A/B 的**最终结算形态**在本 pi 版本下不可
会话级构造，只能由上述确定性泵级单测覆盖；C 在会话级完整通过。

## 控制面核对阻塞点（未伪称完成）

- `~/.ssh` 不存在、`/root/.ssh` 只有 `environment`；`bash -c '</dev/tcp/8.219.203.228/22'` 不通。
- `bridge status -v` 报 `/root/.config/bridge/backends.json` 不存在；`bridge agent list` 报
  `未找到 CODEG_TOKEN`（环境变量与 `/tmp/codeg/.env` 均不可用）。
- `codeg-mcp` 包装器 initialize 多次超时；`https://colab.uglycat.cc/v1/mcp` 返回 401。
- 因此：控制面 `~/.local/share/codeg/acp-transcripts/pi-remote/` 的增量转录、
  `/home/collin/.local/share/codeg/codeg.db` 的 `conversation.status`/`turns`（A/B 全程
  `in_progress`、C 仅真终局取消）**均未读到**；也未能创建/删除控制面临时 agent，
  agent 列表回读只得到上述“未找到 CODEG_TOKEN”。租约上查到的 `codeg.db*` 均为既有
  备份/对账产物（`/tmp/sbgzip-*`），与目标会话无关，不作为本次证据。

## 收尾

- 已 kill 本 lane 的 mock server（pid 文件进程），`curl http://127.0.0.1:18765/healthz` 失败确认关闭。
- 已删除本 lane 的 4 个临时本地 agent dir（`agentdir-mock-exhaust/-freeblock/-terminal/-stall`）。
- 未创建控制面临时 agent（控制面不可达）；未残留本 lane 的 pi-acp/python 驱动进程
  （`ps … | grep mockproof` 为空）。
- 采集文件保留在租约 `/work/mockproof/`：`acp-*.jsonl`、`mock_calls.jsonl`、`mock_llm.py`、
  `acp_driver*.py`；含 ACP 会话 id 与时间戳，不含 token 值。

## 提交内容

- 本报告；`internal/sessionclient/mockproof_replay_test.go`（回放支架，仅按 env 显式运行）。
- 未改 `internal/sessionclient/turnretry.go` 等生产代码；未改网关配置/凭据。

ACP-ERRORPATH-MOCKPROOF-BLOCKED: 控制面不可达，DB status/turns 轨迹与临时 agent 回读无法执行；A/B 的「同 prompt 最终 end_turn 唯一结算」在 pi v1.8.0 会话级不可构造（假关机制本身已在 A2 复现并映射到泵级单测），C 会话级通过。
