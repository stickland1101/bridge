# Dispatch 幂等 + 完成收据 + Unknown（A-v1）

> 依据：`~/workspace/bridge-borrow-investigations/A-dispatch-idempotency-20261127.md`
> （§3 设计、§4 成本、§6 验收）。实现：`internal/dispatch/`、
> `cmd/acp-remote/main.go`、`internal/sessionclient/turnretry.go`、
> `cmd/bridge/tasks.go`、`scripts/codeg_sessions.py` 的 dispatch 子命令。
>
> v1 不依赖 spec 改造。显式 dispatch-id 进 spec（`-dispatch-id` /
> `BRIDGE_DISPATCH_ID`）是 A-v2，依赖 C 调查的 spec driver 化。

## 0. 问题

传输层其实已经做了 80% 的幂等与重发（CommandID 幂等、stdin 字节偏移续发、
输出 seq 重放、1006 重连预算、grace 90s + 冻结 30m），缺的 20% 全在
派发层和 turn 层：

1. **派发层没有 dispatch 身份**。codeg 的 `acp_connect + acp_prompt`
   每次都是新会话、新 trace；两个操作员/两次派发撞上同一任务时，
   bridge 里没有任何东西能认出“这是同一份工作”
   （2026-11-27 13:53 双派撞车 719/707：相差 9 秒、同一 `/work/newapi`
   上两个 qoder 同时做 GAP-012/036，事后只能人工 disconnect 719）。
2. **turn 层重试状态只活在内存里**。B 层（`TurnRetrier`）的 attempts、
   扣住的 rejected 响应、退避计时器全在 acp-remote 进程内存里；
   进程一死，“这个 turn 已经重试过几次、有没有完成”就全丢了。
3. **没有完成收据**。`turn_end` 只存在 transcript 最后一行和操作员的
   肉眼判断里；没有任何一张表能回答“这个 dispatch 到底完成了没有、
   完成的是哪一次”。
4. **没有 unknown 语义**。1006/传输失败后，codeg 看到的是
   `transport_abnormal_close`，而不是“命令可能已执行、结果未知”；
   agent 得不到“先自查、别盲重做”的指令。

## 1. 不变量（A §3.1）

1. 同一个 `dispatch_id` 在 ledger 里最多有一行 `started` 且未终结；
   第二份 claim 必须返回已有的那一行（或其收据），绝不启动第二个 agent。
2. 完成收据一旦写入就不可变；重试复用收据时不重新执行、不重新写 transcript。
3. 已接受（accepted）的命令永不自动重发；只能由 agent 在收到 unknown
   通知后自行决定核查或重试。
4. 未接受（not accepted）的命令可以安全重发——判定标准见 §4，不是凭感觉。
5. 传输层（pump/server）不认识 dispatch；dispatch 层不碰字节流。
   两层之间只通过 `trace` 与 `external_id` 关联。

失败降级一律 **fail-open**：ledger/receipts 写失败时只观测、不拦截——
宁可双派，不可把全部派发卡死。

## 2. 文件与格式

| 文件 | 位置 | 机制 |
|---|---|---|
| ledger | `~/.local/state/bridge/dispatches.jsonl` | append-only JSONL；每次写入 flock（独立 `.lock` 文件，sessionlog/tasklog 同款）；超 8MB 改名 `.1` 只保留一代；损坏行跳过 |
| receipts | `~/.local/state/bridge/receipts.jsonl` | 同机制；只索引 transcript 不复制；按月归档 `receipts-YYYY-MM.jsonl`，保留 90 天；单文件超 8MB 即切月文件 |

环境变量覆盖：`BRIDGE_DISPATCH_LEDGER`、`BRIDGE_DISPATCH_RECEIPTS`
（另有 `BRIDGE_STATE_DIR` 改 state 目录）；测试用临时路径。

### ledger 事件

```json
{"dispatch_id":"gap-012-20261127-01","execution_ref":"<sha256 前 32 hex>","seq":1,
 "ts_ms":1795780000000,"kind":"started","trace":"<acp-remote trace>",
 "agent":"custom:pi-remote","working_dir":"/home/collin/newapi","backend":"colab",
 "external_id":"<codeg external_id，事后补>","prompt_sha256":"<hex 前 16>",
 "attempt":0,"detail":""}
```

`kind`：`started`（claim 成功）| `duplicate`（第二份 claim 被拒，
detail 含已有的那一行 seq）| `accepted`（Welcome 收到 / claim 被接管）
| `turn_retry`（B 层注入继续 prompt，attempt+1）
| `turn_end`（transcript 见 turn_end，stopReason 附后）
| `receipt`（完成收据写入，receipt_id 附后）
| `unknown`（已接受命令中断，detail 含 unknown 清单）
| `abandoned`（人工放弃，detail 含原因）。

`seq` 为该 dispatch 内的单调序号，从 1 起；check-then-claim 在同一把
flock 内完成（读 + 写 `started` 不跨锁），两路同时 claim 不会都通过。

### 身份

- `dispatch_id`：`^[A-Za-z0-9][A-Za-z0-9._:-]{7,127}$`
  （照抄 SoduWork `clean_dispatch_id`）；推荐 `gap-012-20261127-01`
  这类可读 id，或 `dsp-YYYYMMDD-<12 hex>`（派发脚本自动生成）。
  为空时不享受幂等（只记观测，不做 claim 检查）。
- `execution_ref`：`sha256("bridge-dispatch-v1:" + dispatch_id)` 前 32 hex。
  不含 task/user/credential 数据，可安全记日志。
- v1 claim 键：显式 `dispatch_id` 优先；无显式 id 时用
  `external_id + prompt 哈希`（external_id 从 `session/new` 的
  `sessionId` 取）。prompt 文本一字不同即视为不同派发。
- claim 绑定 token：派发脚本生成 16 hex token，同时写进 ledger
  `started` 行的 detail（`claim-token:<token>`）与 prompt 首行标记
  `[dispatch:<id>:<token>]`；acp-remote 凭 token 认出“这份 started
  就是派给我的那份”，凭 token 不同认出“这是另一路派发”。
  接管时 ledger 追加 `accepted` 行（detail `claim-adopted`）。

### 收据

```json
{"receipt_id":"rcpt-<execution_ref 前 12>-<turn 序号>",
 "dispatch_id":"gap-012-20261127-01","execution_ref":"…","turn":3,
 "trace":"…","agent":"custom:pi-remote","backend":"colab",
 "external_id":"…","stop_reason":"end_turn",
 "transcript_path":"/home/collin/.local/share/codeg/acp-transcripts/pi-remote/<external_id>.jsonl",
 "transcript_lines":1234,"transcript_sha256":"<尾部 64 行的 hash>",
 "working_dir":"/home/collin/newapi","git_head":"<完成时 git rev-parse HEAD，可空>",
 "completed_at_ms":1795780000000}
```

写入条件（缺一不可）：transcript 最后一行是 `turn_end` **且**
`stopReason` 为 `end_turn`；`turn` 序号为该 dispatch 的累计 turn 数。
一个 `dispatch_id` 最多一份收据，先写者胜；已有收据时直接返回已有收据，
不写第二份。复用时校验：transcript 存在、行数 ≥ 收据行数、
turn 序号一致；否则视为无收据、正常派发（ledger 记
`receipt-unverifiable` / `stale-turn`，判“未知”而非“完成”）。
重开任务必须换新 `dispatch_id`，否则复用旧收据。

## 3. 接线点（acp-remote）

| 时机 | 动作 |
|---|---|
| 启动，preflight 之前 | `BRIDGE_DISPATCH_ID` 设置时查 ledger/收据：有可复用收据 → 写 tasks.jsonl `receipt-reuse` 记录、exit 0；有未终结 claim → exit 2 + 文案 + `duplicate` 行；其余继续。无该环境变量时跳过（首个 prompt 前不知道 external_id 与 prompt 文本） |
| 首个 `session/prompt` 到达时（stdin 分帧回调里，行尚未进 Input） | 先查收据（可复用 → `receipt-reuse` + exit 0），再 `Claim`：duplicate → 写 tasks end 记录（exit 2）+ 文案 + `os.Exit(2)`（只有立刻退出才能保证 prompt 永不送达 agent）；通过则恢复 TurnRetrier attempts、装 unknown 清单 |
| Welcome 收到时 | 存 Welcome（`stdin_off`/`resumed`/`head`），claim 后写 `accepted` 行 |
| `TurnRetrier` 注入排期前 | 查收据（已有收据不注入）；注入成功后落盘 `turn_retry` 事件（含 attempt）；进程重启后从 ledger 恢复 attempts（超过 3 次不再注入——只恢复次数，不恢复 held 响应） |
| 会话结束时（`endTask` 与异常结束路径） | transcript 最后一行是 `turn_end` 即记 `turn_end` 行；满足收据条件即写收据（codeg 刷 transcript 可能慢半拍，最多等 2 秒） |
| 会话异常结束时 | accepted 且原因是 `resume_expired` / `transport_abnormal_close` / `abnormal close (1006)` → 记 `unknown` 行（detail 为未闭合 turn 的 tool_call 清单） |

`bridge tasks show <trace>` 显示收据复用相位（`dispatch_id` /
`receipt_id` 两行 + 一行说明）；`bridge dispatch show <dispatch_id>`
读 ledger + 收据，纯展示（状态 completed / running / abandoned /
ended-no-receipt / unknown）。

## 4. Unknown 判定矩阵（A §3.6）

| 情况 | 事实（pump/server 已有） | 判定 | 处置 |
|---|---|---|---|
| 从未连上 | `NeverConnected=true`，`Fallback=true`（无输出 + 输入从 0 字节完整） | not accepted | 可安全重发同一 dispatch_id；不产生 unknown |
| 连上了但 Welcome 丢了 | `CommandID` 幂等接回同一会话 | not accepted（进程未启动） | 接回，不重发 prompt |
| Welcome 收到、stdin 已收下（`StdinOff` > prompt 末尾偏移）或已有输出 seq > 0 | `established=true`，`hasOutput` 或 `seen > 0` | **accepted** | 进入 unknown 分支（下行） |
| accepted + 传输断开 + 90s grace 内重连成功 | pump 1006 预算内接回 | accepted，但已恢复 | 正常继续，不产生 unknown |
| accepted + grace 过 / 冻结 30m 过 / `resume_expired` / 1006 预算耗尽 | `Result.Reason` 含 `resume_expired` / `abnormal close (1006) after N retries` / `transport_abnormal_close` | **accepted + outcome unknown** | 写 ledger `unknown` 行；重派必须是 resume/continue，prompt 首段即 unknown 通知（下文） |
| accepted + turn 以 rejected/error 结束且含 504/502/503/429 | B 层 `IsRetryableTurnFailure` 为真 | accepted + 失败原因已知 | 走 B 层（已实现），不走 unknown；unknown 清单为空 |
| transcript 已有 turn_end（end_turn） | `liveFromTranscripts` 判定为结束 | completed | 写收据，不重派 |

> v1 近似：acp-remote 用“Welcome 已收到且至少一个 prompt 已转发”
> 作为 accepted 信号；`StdinOff` 与 prompt 末尾偏移的精确比较未做
> （Welcome 通常比首个 prompt 先到，首个 Welcome 的 `StdinOff`
> 还看不到 prompt）。

### unknown 通知模板（注入“继续”prompt 的首段）

> 上一次执行在传输中断时丢失联系，以下命令**可能已经执行、结果未知**，
> 请勿直接重做：
> - tool_call \<id\> (\<title\>)
> - …（清单取自 transcript 尾部未闭合的 turn，截至最后可见帧，可能不全；
>   请先读全 transcript 尾部再动手。）
> 请先只读核查（`git status`、相关文件是否存在与内容、相关进程是否还在），
> 然后如实报告：哪些已完成、哪些未完成、哪些无法确认；只对确认未完成的做
> 下一步；对无法确认的，说明你是怎么判断的，不要猜。destructive 命令
> （删除、覆盖、提交、推送、部署）禁止在 unknown 状态下凭推测重做，
> 须先报出计划等下一条指令。

agent 自查流程：① 只读核查（`git status` / `git diff --stat`、清单里的
文件是否存在、内容是否已改、相关进程/端口是否还在）；② 分类报告
（已完成 / 未完成 / 无法确认，三类分开写，无法确认的写判断依据）；
③ 只做确认未完成的部分；④ 自查结果本身追加进 transcript
（它是下一个 turn 的事实源）。

与 B 层的关系：B 层“继续”prompt 已有“不要从头重做、已写入磁盘的内容
以磁盘现状为准”，但没有 unknown 清单、没有分类报告要求、只在 504 时触发。
v1 不改 B 层判定，只做两处扩展：`continuePromptText` 增加可选 unknown
清单参数（无清单时文案不变，防回归）；`TurnRetrier` 注入前先查收据与
ledger（恢复 attempts、装 unknown 清单）。

## 5. v1 盲区（不可宣称已根治双派）

- **两路 prompt 文本差一个字、或 external_id 不同，v1 回退键就不等。**
  719/707 当时就是两路不同 external_id：只靠回退键拦不住，必须两路用
  同一个显式 `dispatch_id`（同一份派发任务只生成一次 id，脚本重试时
  复用 `--dispatch-id`）才能拦住。显式 id 进 spec 是 A-v2。
- **接管窗口**：派发脚本写 `started` 行到 acp-remote 首个 prompt
  claim 之间有毫秒到秒级窗口；token 绑定已把窗口内的误认关掉
  （第二路 token 不同即拒），但脚本写 ledger 失败时（磁盘满等）
  保护降级为只观测。
- **收据只认 transcript**：transcript 被删/轮转后收据即失效，
  复用判定为“未知”而非“完成”，走正常派发（可能重复执行）。
  codeg 写 transcript 比 acp-remote 退出慢半拍时，收据可能漏写
  （会话结束时最多等 2 秒；漏写只影响复用，不影响执行本身）。
- **turn 恢复按 dispatch 计**：resume 后的首个新 turn 会继承已耗尽的
  B 层预算（宁可少重试一次，不多重试一次）；held 响应不恢复。
- **unknown 清单可能不全**：只取 transcript 尾部未闭合 turn 的
  tool_call；agent 自查第一步必须先读全 transcript 尾部。

## 6. 验收

单测（A §6 T1–T5）：

- T1：同一 dispatch_id 两次 claim，第二次返回已有行且不启动
  （`duplicate` 行可查）；脚本预写行可被带 token 的 claim 接管。
- T2：flock 下 10 并发 claim，只有一行 `started`。
- T3：收据写入条件——`stopReason=rejected` 不产生收据；
  `end_turn` + turn 序号错不复用（`stale-turn`）。
- T4：transcript 删除后收据复用失败，返回“未知”而非“完成”
  （`unverifiable`）。
- T5：`IsRetryableTurnFailure` 回归（504 重试、401 不重试）。

集成探针（A §6 P2/P3/P5/P7/P6/P8）**本次未做**，只列标准：

- P2（L2 双派）：同一 dispatch_id 起两个 acp-remote，第二路在
  preflight 前退出，退出文案含已有 dispatch_id 与 trace；
  ledger 有 `duplicate` 行；执行端只有一个 agent 进程。
- P3（1006 恢复）：relay 重启致 1006，pump 3 次 5/15/30s 内接回，
  transcript 行数单调增、无重复 prompt 行。
- P5（B 层 504 合成）：固定 504 文本的 fake agent 走一遍 turn，
  3 次重试后 `turn_retry` 事件落盘 3 条；进程 kill -9 后重启，
  attempts 从 ledger 恢复为 3，不再注入第 4 次。
- P7（收据复用）：同一 dispatch 完成后再派一次，进程直接复用收据退出
  （退出码 0），不启动 agent，`tasks.jsonl` 有 `receipt-reuse` 相位。
- P6（unknown）：accepted 后 grace 过期（90s）再重派，prompt 首段含
  unknown 清单与分类报告要求；agent 只读核查后报告三类结果，
  不盲重做 destructive 命令（需人工审自查报告，不只看退出码）。
- P8（轮转后不双派）：Colab 租约轮转后，用旧 dispatch_id 重派，
  ledger 仍认得它（控制面文件未丢），不产生第二个 agent。

验收门：T1–T5 全绿 + P2/P3/P5/P7 实测通过，方可宣称
“双派与 turn 重试已落盘”；P6 需人工审 agent 的自查报告。
