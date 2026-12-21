# Lane → 主会话主动推送：内部现状与接缝设计（2026-12-12）

分支：`fix/lane-notify-internal-20261212`　本文只做现状取证 + 设计，不含部署动作。
取证环境：Colab 租约 `f3e54d54e0d9`（`/work` 存在，104G 可用），本会话自身
就跑在这条链路上（Pi 1.8.0 + pi-acp bundle sha256 `1477fc85…3f549`，与
`colab-lab/harness/artifacts-colab.json` 的 pin 一致），因此可以对 MCP 链路
做**真实写入探针**，而不是只读代码。

---

## 1. 结论（先看这里）

| 排序 | 方案 | 控制面改动 | lane 侧改动 | 实测/代码延迟 | 一句话评价 |
|---|---|---|---|---|---|
| **P0（主方案）** | MCP `workspace_write` 写 per-lane 收件箱文件 | **0 行代码** | 任务书加一条“里程碑/DONE/BLOCKED 调一次工具” | 实测往返 ≤6s（见 §2.4 探针） | 今天就能落地的最小闭环；弱点靠“控制面已有 turn 级日志交叉核对”补 |
| **P1（加固）** | 新 MCP 工具 `lane_notify`（聚合器内实现，落同一 inbox） | `deploy/codeg-mcp-workspace.py` ~40 行（无 relay 改动） | 同上（工具名更明确） | 同 P0（多一次本地函数调用） | 把“写哪个路径/genre 校验/去重序号/限流”收进工具，杜绝越权写任意控制面文件 |
| **P2（零配合）** | `acp-remote` 侧扫 ACP 流里的 marker 行 + `turn-retry.log` 交叉核对 | `cmd/acp-remote` 一处 hook（~40 行） | **0**（任务书本来就要求结尾 marker） | 每条 prompt 响应即时（`turn-retry.log` 已是逐回合落盘） | lane 忘了调用工具也能收到；与 P0/P1 互补而非替代 |
| P3 | 只盯现有控制面日志（`turn-retry.log` / `tasks.jsonl` / `dispatches.jsonl` / `relay-status.json`） | 0 | 0 | 即时（turn 级）/ 会话级（tasks.jsonl） | 现在就能用，但只有“回合结束/会话结束”，**没有内容** |
| P4 | git 当信箱（push 分支 + 主会话 `ls-remote`） | 0 | 要提交并 push | ≥ 一次 push + 轮询周期 | 仍是轮询，且把控制面变慢；只适合“证据留档”，不适合当通知 |
| P5 | Muse Mail 当最后一公里 | 未知 | 未知 | 未知 | **本 lane 无法取证**（见 §5） |
| P6 | 真推送进 Muse 会话 | — | — | — | **没有文档化的入站机制**；Colab 侧 `PushNotifications=false`（`internal/a2aserver/card.go`） |

**结论**：链路里缺的不是“传输”，而是“控制面没有一个 lane 可写、主会话可读的
收件箱”。MCP 这条路**已经能写控制面文件**（本 lane 实测写入并回读成功），
所以 P0 的“主方案”其实是**接线 + 约定**，不是新基建；P1 只是把同一个动作
收进工具做鉴权/去重/限流。P2 是唯一“lane 不配合也成立”的兜底。

---

## 2. 现状链路（逐段取证）

### 2.1 全景

```text
[Colab 租约 f3e54d54e0d9]                        [控制面 hcss-ecs-47d5]
 lane: pi + pi-acp (ACP adapter, /work)          codeg-server (容器)
   │  ①ACP stdout/stderr (JSON-RPC)                 │
   │──────────────────────────────► bridge acp-remote (go, 在 codeg 容器内)
   │   ②WS/HTTP 长连                   │  ├─ TurnRetrier / receipt / ledger
   │                                   │  ├─ sessionSyncer: 20s + turn_end 拉远端
   │                                   │  │   transcript → 控制面副本
   │                                   │  └─ tap(lineTap/onSessionLine) 观察每条 ACP 行
   │                                   ▼
   │                        ~/.local/state/bridge/{dispatches,receipts}.jsonl
   │                        ~/.local/state/bridge/turn-retry.log
   │                        ~/.local/state/bridge/tasks.jsonl, sessions.jsonl
   │
   │  ③MCP: /usr/local/bin/codeg-mcp (bridge-ws-mcp-client, stdlib)
   │──── wss://colab.uglycat.cc/v1/mcp (Cloudflare) ─► mcp-bridge:18995
   │                                   │ 校验 X-Bridge-Mcp-Secret
   │                                   ▼
   │                         codeg-mcp-relay.py:18990 (容器, pid=host)
   │                                   │ 工具策略/域名/凭据/staged-cred 校验
   │                                   ▼
   │                         codeg-mcp-workspace.py（每连接一个子进程）
   │                           ├─ workspace_* 本地实现（info/resolve/read/write/list/grep[+control_bash]）
   │                           └─ proxy → codeg-mcp（host tools: feedback/sessions/automations/taskboard）
   │                                   │ UDS delegation → codeg
   ▼                                   ▼
 codeg 数据库 / acp-transcripts（在 codeg 进程的 HOME 下，见 §5）
```

**关键点：`bridge acp-remote` 与控制面同机（在 codeg 容器里），ACP 的每一条字节都
先过控制面再进 codeg**。所以“控制面能不能看见 lane 说了什么”这个问题的答案是
“能看见，但没人读”。

### 2.2 证据（代码）

| 断言 | 证据 |
|---|---|
| ACP 的 prompt 响应（含 stopReason）在控制面被解析 | `cmd/acp-remote/main.go:2017` `notePromptResponse(fwd)`；`cmd/acp-remote/fatal.go:18` |
| 每个 prompt 响应的 stopReason 已逐回合写日志 | 实测 `~/.local/state/bridge/turn-retry.log`：`TURN-RETRY-NO-RETRY stopReason=end_turn … session=01a266a6-…`、`TURN-RETRY-VISIBLE-ERROR code=provider_billing_blocked` |
| 会话结束（start/end、exit code、error_code）写 `tasks.jsonl` | 实测行含 `phase=start`/`phase=end`、`trace`、`dur_ms`、`error_code`（如 `transport_abnormal_close`） |
| 远端 transcript 每 20s + 每个 turn_end 增量拉回控制面 | `cmd/acp-remote/session_sync.go:44` `sessionSyncInterval=20s`；同文件注释与 `syncOnce("turn_end")` |
| transcript 增长/turn_end **不是投递证据** | `internal/session/state.go`（`IsDeliveryEvidence`：只认带 lease/sessionId/fingerprint 的 receipt） |
| 收据要求 transcript 末行 `turn_end` + `stopReason=end_turn` | `internal/dispatch/receipt.go`；`docs/dispatch-idempotency.md:123` |
| 收据/派发都落 JSONL（现有 ledger 可当“信箱底座”） | `internal/dispatch/ledger.go`（`dispatches.jsonl` flock+8MB 轮转、`receipts.jsonl` 月度、90 天） |
| turn_end 可能“假结束”（旧 bundle 退避期无条件 settle） | `tests/test_piacp_retry_settled.py`；`internal/sessionclient/turnretry.go:422` `end_turn_silent_retry_marker`（会重试，说明 end_turn 不等于“任务完成”） |
| terminal 错误走 JSON-RPC error（`result.stopReason=error` 会让 codeg 反序列化崩） | `internal/sessionclient/turnretry.go:6-7,455,522`；`tests/test_piacp_retry_settled.py` |
| lane 的 MCP 客户端是 stdlib WS 桥，不是 SSH -R | `deploy/codeg-mcp-relay-client.py` 头注释；租约实测 `/usr/local/bin/codeg-mcp` 首行 `# bridge-ws-mcp-client`，`/tmp/.bridge-mcp.url` = `wss://colab.uglycat.cc/v1/mcp` |
| MCP 入口与安全边界 | `docs/mcp-tunnel.md:14-30,55,76`（Cloudflare ingress → 18995 → 18990；secret 在 WS 头） |
| relay 的封锁面很窄：默认只封 `workspace_bash`、`workspace_sync` | `deploy/codeg-mcp-relay.py:41-45` `BLOCKED_TOOLS`；`compose.control.yml` 的 mcp-relay 环境变量段**没有** `CODEG_MCP_RELAY_BLOCKED_TOOLS` / `…_LANE_DECLARATION` 覆盖 ⇒ 走默认值 |
| relay 有“按工具收回/严格声明”机制，但**装载时读一次** | `codeg-mcp-relay.py:79-94`（`CODEG_MCP_RELAY_TOOL_STATES` 文件，import 时读取；`revoke_tool()` 无调用方）⇒ 收紧需重启 relay |
| 聚合器 `workspace_write` 是“纯控制面原子覆写” | `deploy/codeg-mcp-workspace.py:298-303` → `_atomic_write`（`233-249`，mkstemp+fsync+os.replace）；`172,413` 明示 no executor push |
| `workspace_control_bash` 默认在聚合器里、由环境变量控制 | `codeg-mcp-workspace.py:446-461`（`CONTROL_BASH` 才保留）；本 lane `workspace_info` 返回 `control_bash=true` |

### 2.3 现状的延迟与丢失点

| 段 | 机制 | 延迟 | 会丢什么 |
|---|---|---|---|
| lane → codeg（ACP） | 长连 WS | 亚秒 | 断线即丢未确认的 stdout（有 `TurnRetryWriter` 重放/重试兜底） |
| codeg → transcript | 远端 JSONL 落盘 | 无保证 | 租约被回收时最后一段永不落盘 |
| transcript → 控制面副本 | 20s tick + 每个 turn_end | 0–20s（turn_end 即时） | 半个 turn（`TailInterrupted`/`HeaderLine`）、租约死亡时最后 20s |
| 控制面副本 → 主会话 | **主会话自己 SSH 里 grep/数行** | 轮询周期 + 每次 SSH | 只看到“行数变了”，看不到“为什么结束” |
| 会话结束 → 收据 | `endTask` 时尝试写，最多等 2s | 会话级 | 租约暴死 ⇒ 无 receipt，只有 ledger `unknown/abandoned` |
| codeg 会话状态 | 实测常见只到 `in_progress`（无 `completed`） | — | 主会话无法靠 codeg 状态判定“任务完成”，只能靠 marker/收据/分支 |

补充（推翻任务书里的两条判断）：

* 「`workspace_control_bash` 全被 relay 堵死」——**代码不支持**：relay 默认只封
  `workspace_bash`/`workspace_sync`，聚合器也把 `workspace_control_bash` 编进了
  `tools/list`（`workspace_info.control_bash=true` 是实测）。本 lane 的 harness
  **没有**把该工具暴露给我，但到底是 relay 过滤、还是 codeg/pi 侧过滤，本 lane
  无法区分（见 §5-U4）。设计上必须假设“控制面 bash 可能对 lane 可达”，因此
  `lane_notify` 的落点不能是“能被 bash 任意写的路径”，要么走新工具，要么给
  `workspace_write` 加路径白名单。
* 「turn_end 是唯一可靠信号」——只对**“pi 是否把该回合写进 JSONL”**成立
  （`session_sync.go` 注释）。控制面另有 `turn-retry.log` 的 prompt 响应
  stopReason（逐回合、即时、结构化），它才是“本回合结束”的权威信号；
  turn_end 的不可靠性影响的是**transcript 完整性**，不是“回合是否结束”。

### 2.4 实测探针（本 lane 自己做的写入）

```text
lease_before=2026-12-11T20:03:46Z
MCP workspace_write → /home/collin/.local/state/bridge/lane-inbox/probe2-notify-internal-20261212.jsonl
控制面 mtime = 2026-12-11 20:03   （文件 184 bytes，回读内容一致）
lease_after=2026-12-11T20:03:52Z
```

* 往返 **≤6s**（含 harness 调度开销；relay→聚合器都在控制面本地，真实落盘是毫秒级）。
* 工具返回 `(push failed: outside workspace)` —— 这是 harness 附注，聚合器本身
  只写控制面（`codeg-mcp-workspace.py:172`），**不影响控制面文件已落地**。
* 第一发探针 `probe-notify-internal-20261212.jsonl`（242 bytes，mtime 20:02）同样成功。
* 探针文件留在 `~/.local/state/bridge/lane-inbox/`，清理：
  `rm -rf /home/collin/.local/state/bridge/lane-inbox`（由主会话执行，本 lane 不删）。

⇒ **“lane 主动写控制面文件”这条能力今天就是通的**，缺的只是“主会话去读哪个目录”
和“lane 什么时候写”的约定。

---

## 3. 五个 piggyback 接缝逐条评估

统一约定：收件箱行格式（建议）

```json
{"v":1,"lane_id":"lane-notify-internal-20261212","external_id":"01a266af-…",
 "trace":"<acp trace>","dispatch_id":"","seq":3,"kind":"milestone|done|blocked|error",
 "marker":"LANE-NOTIFY-INTERNAL-20261212-DONE","summary":"≤400 字",
 "branch":"fix/…","commit":"<sha>","ts":"2026-12-12T03:00:00Z","host":"f3e54d54e0d9"}
```

去重/顺序：`(lane_id, external_id, seq)` 唯一；文件按 `lane_id` 分目录、每事件一个
新文件（`<seq>-<kind>-<ts>.json`），**避免 `workspace_write` 的整文件覆写导致并发
丢行**；读者按 `ts` 归并，`seq` 缺号即告警。

### (a) 新 MCP 工具 `lane_notify`（+ 现成 `workspace_write` 兜底）

* **机制**：在聚合器里新增第 7 个 workspace 工具，`kind/marker/summary` 入参，
  服务端补 `lane_id/external_id/trace/ts`，落到
  `~/.local/state/bridge/lane-inbox/<lane_id>/…json`，返回 `{"ok":true,"inbox_seq":n}`。
* **调用方**：lane 里的 agent（pi）自己，作为任务书的一条硬要求。
* **鉴权**：relay 的 staged secret + `_meta.laneId/_meta.sessionId`
  （`codeg-mcp-relay.py:271-278` `_register_lane`，`LANES` 已存在但**没有代码往
  `_meta` 里塞 laneId**，需同时在 codeg-mcp 客户端侧传；否则只能靠入参自报）。
* **消息格式**：见上；工具内部补全，agent 只给 `kind/marker/summary/branch/commit`。
* **去重/顺序/丢失**：工具内 `(lane_id, external_id, seq)` 自增（seq 记在
  `~/.local/state/bridge/lane-inbox/<lane_id>/.seq`，flock 更新）⇒ 重试幂等
  （同 seq 覆盖同文件）。丢失面：lane 忘了调（靠 P2 兜底）、写失败（工具返回错误、
  任务书要求重试一次）、租约死亡（无心跳行 ⇒ 读者以 `turn-retry.log`/`tasks.jsonl`
  判活）。
* **lane 侧改动**：任务书模板一条（“里程碑/收尾各调 `lane_notify` 一次”）。
* **控制面改动**：`deploy/codeg-mcp-workspace.py`：`WORKSPACE_TOOLS` 加 schema
  （`:381-459`）+ `handle` 分支（`:298` 旁）+ 工具名进 `WORKSPACE_NAMES`（`:462`
  自动）；**relay 不用改**（deny-list 模式，新名字默认放行；只有开了
  `…_LANE_DECLARATION` 才需要在声明里加名字）。部署注意：relay 实际执行的是
  `CODEG_MCP_BIN=/home/collin/.local/bin/codeg-mcp-workspace`
  （`compose.control.yml:225`），改完要同步该文件并触发 `workspace-mcp.reload`
  （`codeg-mcp-workspace.py:53,653`），**不是**改仓库里的 `deploy/*.py` 就生效。
* **防洪/防伪**：工具内限流（每 lane 每分钟 ≤N 条、单条 summary ≤4KB）；路径固定，
  不接受用户给路径 ⇒ 天然免疫“写任意控制面文件”。读者仍要把 inbox 当**不可信
  线索**：payload 只作展示，事实以 `dispatches.jsonl`/分支/收据交叉验证。
* **inbox 满/租约死**：目录配额（>N MB 或 >M 天归档）；租约死时 lane 写不了，
  读者以“最后一条 seq + 控制面 `tasks.jsonl` end 行”判定中断。

### (b) ACP 原生：`session/update` / turn_end / marker 行

* **机制**：`acp-remote` 的 tap（`main.go:2017`/`session_sync.go:589`
  `onSessionLine`）已经是“每条 ACP 行都过一遍”的位置。在同一个 hook 里扫
  `agent_message_chunk` 文本中的 marker 行（任务书本来就要求结尾写
  `LANE-…-DONE` 与摘要），命中就写 inbox 行，payload 直接取该 chunk 的文本。
* **调用方**：无需 lane 配合；调用方是控制面进程自己。
* **鉴权**：天然可信（控制面自己观察到的字节，不是 lane 自报），这是它相对 (a)
  的最大优势。
* **消息格式**：与 (a) 同一份 inbox 格式，`kind` 由 marker 正则决定。
* **去重/顺序/丢失**：`(external_id, turn)` 去重；顺序天然（单会话单流）。
  丢失面：marker 跨多个 chunk 被切断（`LineFilter` 已处理半行，但文本 chunk 内部
  拼接需缓冲窗口）⇒ 实现上用“按 session 的滑动窗口 ≤8KB”。会话中途 lease 死亡时
  最后一个 chunk 可能没到 ⇒ 与 (a) 同样的兜底。
* **turn_end 不可靠性有多大影响**：小。控制面已有 `turn-retry.log` 的
  `stopReason`（逐回合、即时）；turn_end 只用来“补齐 transcript 副本”，
  而收据写入还额外要求末行 `turn_end`+`end_turn`（`internal/dispatch/receipt.go`）。
  真正的坑是**旧 bundle 的假 turn_end**（`tests/test_piacp_retry_settled.py`），
  本租约上的 bundle sha 与 colab-lab pin 一致（已修），但不保证所有 lane 都是。
* **lane 侧改动**：0。**控制面改动**：`cmd/acp-remote` 一个新文件 + hook 一行。

### (c) git 当信箱

* **机制**：lane push `lane-notify/<lane_id>` 分支，内容是一行 JSON（或 commit
  message）；主会话 `git ls-remote`/`fetch` 后读。
* **实测现状**：本 lane 的 staged 凭据只能到 `github.com/stickland1101`
  （CNB 私库匿名 clone 失败：`could not read Username`），push 分支是可行的，
  但**每次都是一次网络往返 + 仓库写**。
* **诚实评价**：仍是**轮询**（主会话不问就不动），且把“通知”塞进版本库会污染
  分支空间、带来凭据与保留策略问题；延迟取决于主会话轮询周期（往往几分钟）。
  唯一的真价值：**不可否认的证据**（commit sha 可验证 lane 真的产出了东西）。
  ⇒ 定为 P4，只作证据留档，不作通知通道。

### (d) Muse Mail 当最后一公里

* **本 lane 无法取证**：仓库里没有 mailbox/mail 相关代码或文档
  （`grep -ri "muse mail|mailbox"` 零命中），Muse 的收件人/owner 校验、审核流、
  时延都在主会话侧。⇒ 见 §5-U2。
* **能说的**：即使 Muse Mail 可用，它解决的是“控制面进程/人 → Muse”，
  仍需要 §3(a)/(b) 先把 lane 的事件送到控制面。若 Mail 有稳定 API，它可以把
  “主会话轮询 inbox”换成“inbox 变化 → 发一封 Mail”，延迟从“轮询周期”降到
  “推送延迟”，但**不是**替代品。

### (e) 真推送进 Muse 会话

* 仓库内**没有任何文档化的入站 webhook / handoff API**（`grep handoff` 只命中
  测试函数名与报告里的“交接”字样）。
* 反方向倒是有：`internal/a2aserver`（控制面提供 A2A 服务，Muse 可调）以及
  lane 侧的 `check_user_feedback`（控制面 → lane 的反馈通道）。**“lane → Muse”
  这一向没有产品化入口。**
* 结构限制与任务书一致：Muse VM 常被替换、Cloudflare 挡出网 IP、无稳定 ingress。
  再加上 Colab 侧 `PushNotifications: false`（`internal/a2aserver/card.go`，
  测试断言），**结论：不存在可直接调用的入站推送机制**。不要再往这个方向投入，
  除非拿到 Muse 侧文档。

---

## 4. 推荐排序与主方案最小闭环

排序理由：先看“今天能不能通”“lane 要不要改任务书”“主会话要不要写新代码”。

1. **P0 收件箱约定（0 行代码）**：lane 用现成 `workspace_write` 写
   `~/.local/state/bridge/lane-inbox/<lane_id>/<seq>-<kind>-<ts>.json`；主会话的
   keeper/supervisor 每一轮**先 `ls` 这个目录**，再看 transcript。
2. **P1 `lane_notify` 工具**：同一落点，包成工具，加 seq 幂等、限流、路径固定。
3. **P2 marker 扫描**：`acp-remote` tap 里认 marker 行，把“lane 忘调工具”这条
   失效路径补上，并让 inbox 有“控制面亲见”的可信行。
4. **P3 现有日志当心跳**：inbox 缺行时，用 `turn-retry.log`（回合级）+
   `tasks.jsonl`（会话级）+ `dispatches.jsonl`（派发级）判“活着/结束了/失败了”。
5. P4/P5/P6：不作为通道。

### 主方案最小闭环（可回测）

* **lane 任务书**（每份任务书模板加 2 行）：
  * 开工时：`workspace_write` 写 `kind=start`（含 `external_id`、分支名）。
  * 里程碑/收尾：写 `kind=milestone|done|blocked`（含 marker、≤400 字摘要、分支、commit）。
  * 结尾 marker 行照旧写进转录（P2 用它兜底）。
* **inbox 格式**：§3 的 JSON 行；目录 `~/.local/state/bridge/lane-inbox/<lane_id>/`，
  文件名 `<seq>-<kind>-<ts>.json`（新文件=不覆写=不改控制面代码）。
* **控制面代码点**：P0 阶段 **0 处**；P1 只动
  `deploy/codeg-mcp-workspace.py`（schema + handler + 名字集），部署时同步
  `~/.local/bin/codeg-mcp-workspace` 并 touch `workspace-mcp.reload`。
* **keeper/supervisor 读法**：每轮 `ls -t lane-inbox/*/` → 取未见过的 seq →
  按 `kind` 分派（`done` 才去验分支/收据；`blocked` 立刻回报；`milestone` 只更新
  看板）→ 用 `(lane_id, external_id, seq)` 落地位（`.keeper-seen`）。**绝不**把
  inbox 的 summary 当事实，事实仍取 `git ls-remote`/收据/`tasks.jsonl`。
* **e2e 回测（不用真 Colab）**：
  1. 在控制面起一个假 lane：直接往 inbox 目录写 3 行（seq 1/2/3，含一条 `done`），
     验证 keeper 一轮内读到并按 `kind` 分派、重复写入只处理一次。
  2. 删除 seq 2，验证缺号告警。
  3. 只写 `start` 不写 `done`，同时篡改 `tasks.jsonl` 一行 `error_code`，验证
     keeper 判 `blocked/unknown` 而不是 `done`。
  4. 真 lane 回测（下一次任务书）：`workspace_write` 探针已在 §2.4 验证写入通路，
     只需再验证“keeper 真读到”。

---

## 5. 未核实清单（附需要的材料，不猜）

| # | 未核实项 | 需要的材料（主会话执行） |
|---|---|---|
| U1 | codeg 会话状态是否存在 `completed`（只有 `in_progress` 是实测印象） | `sqlite3 /root/.local/share/codeg/codeg.db ".schema conversations"` 与 `select status,count(*) from conversations group by 1`（本 lane 对 `/root/.local/share/codeg` 是 `Permission denied`） |
| U2 | Muse Mail 的发件人/owner 校验、审核流、时延 | Muse 侧文档或一次实测：一封信从“控制面脚本”到“Muse 读到”的耗时与鉴权要求；是否有 API 而非 UI 脚本 |
| U3 | keeper / branch-merge-supervisor 的真实实现与周期 | 主会话侧脚本路径 + crontab 行（`crontab -l`、systemd unit），以及它现在到底读什么（transcript 行数？分支？） |
| U4 | 本 lane 为什么没有 `workspace_control_bash`（是 relay 过滤、codeg 过滤，还是 harness 过滤） | 控制面 `docker exec bridge-mcp-relay env`（筛 `CODEG_MCP`）的实际值 + 一次裸 MCP `tools/list`（用 `python3 internal/mcpbridge/client.py` 手动握手） |
| U5 | codeg 自己那份 transcript 的真实路径（`/root/.local/share/codeg/acp-transcripts/pi-remote/<external_id>.jsonl` 是否仍在用） | 控制面 `ls -lt /root/.local/share/codeg/acp-transcripts/pi-remote/`（看最新几项）+ 本 lane 同样无权所以需 root |
| U6 | `workspace_write` 在 relay 侧的 **MAX_LINE/大小上限** 对“大 inbox”是否够 | relay `MAX_LINE=16MB`（`codeg-mcp-relay.py:46`）已读；需确认 WS 客户端 `LINE_MAX`/`PENDING_MAX`（`1MB`）是否会截断大 payload ⇒ 设计上单行 ≤8KB 即可规避，无需再证 |
| U7 | 是否有别的 lane 已经在写 `lane-inbox`/类似约定（避免撞名） | `ls ~/.local/state/bridge/` 全量 + `grep -rn "lane-inbox" ~/bridge` |
| U8 | `_meta.laneId` 是否真的会被 codeg 的 MCP 客户端带上（`LANES` 表为空还是非空） | 控制面 `python3 -c` 读 relay 的 `/proc/<pid>/…`? 更简单：`grep -c '"laneId"' ~/.local/state/bridge/mcp-relay.log` |

---

## 6. 本 lane 的实际动作边界

* 只在本分支加本文档；未改任何控制面代码/配置；未重启容器；未要求控制面 SSH key。
* 唯一的控制面写入是 §2.4 的两个探针文件（`lane-inbox/probe*.jsonl`），清理命令见该节。
* 未 push CNB；未部署。
