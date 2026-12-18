# 僵尸会话只读审计：5663 / 5699

- Lane/task：`fix/zombie-session-audit-20261218`
- Marker：`ZOMBIE-SESSION-AUDIT-DONE`
- 结论：**两者都是真僵尸（卡在未结束的 turn 中），不是 length 静默。**
- 范围：只读审计；本 lane **未改 DB、未 cancel 任何会话、未改 5663/5699 线上状态**。
- 基线：`origin/main@ade3cff`（隔离 worktree `fix/zombie-session-audit-20261218`）。

## Gate0

| 检查 | 结果 |
|---|---|
| hostname ≠ `hcss-ecs-47d5` | `149677ec7b0a`（12 位 hex 不单独作为沙箱依据） |
| `/work` 存在 | 是 |
| 目标仓 checkout 可建 | 是，独立 worktree + 新分支成功 |
| `df /work` ≥ 20G | 108G 总量，可用约 100G |

控制面（`workspace_info`）：`control_host=hcss-ecs-47d5`，`local_root=/home/collin/bridge`，
`remote_root=/work/bridge`，本 executor 的 `/work` 是隔离副本。

## 会话迁移说明

上一个 turn 因网关错误（会话迁移）中断。迁移后核对磁盘：旧
`/work/bridge-wt-zombie-audit-*` 与 `/tmp/lane-audit-*` 已不存在，主仓仍在。
本报告是在新的隔离 worktree 中重新落盘的；没有假设旧 worktree 的未提交内容还在。
下面的只读证据来自控制面遗留审计产物，可独立复核，不依赖旧 worktree。

## 证据来源与访问边界（只读）

1. codeg 的 DB 与转录在控制面 codeg 进程的 HOME 下：
   `~/.local/share/codeg/codeg.db`、
   `~/.local/share/codeg/acp-transcripts/<registry-id>/<external_id>.jsonl`
   （见 `docs/transcript-retention.md`、`docs/lane-notify-internal-20261212.md`）。
   本 lane 以非 root 运行，`/root/.local/share/codeg` 是 `Permission denied`，
   **无法直接读 DB 或转录**。
2. bridge 统一 DB 只在控制面：
   `/home/collin/.local/state/bridge/bridge.db`（本 lane 通过 codeg MCP 的
   workspace 工具确认存在）。本 executor 没有这个 DB 实体文件。
3. 本 lane 的 `workspace_info` 显示 `control_bash=true`，但工具列表里
   **没有** `workspace_control_bash`；因此不能在控制面执行 shell。
4. 因此本次审计复用控制面上的旧审计产物（只读）：
   - `/tmp/p5.out`：2026-12-18T04:22:18Z 运行的 504 个 `custom:pi-remote`
     conversation 的普查输出；
   - `/tmp/audit5991_p5.py`：生成 p5 的脚本。它以
     `sqlite3.connect("file:.../codeg.db?mode=ro", uri=True)` **只读**打开 DB，
     逐行读 ACP 转录，统计 `turn_end`、尾部 `sessionUpdate`、未完成
     `tool_call`（started−completed）等，不写 DB；
   - `/tmp/p6.out`：同一时期的控制面进程/环境快照。
   以上文件通过 codeg MCP `workspace_read` 读取；没有写入控制面。

p5 的时间显示是控制面本地时间（UTC+8），而 `CUTOFF_UTC` 是 UTC；本报告统一换算为 UTC。

## 5663 / 5699 的审计事实

| 字段 | 5663 | 5699 |
|---|---|---|
| folder | 74 | 74 |
| conversation status | `in_progress` | `in_progress` |
| agent type | `custom:pi-remote` | `custom:pi-remote` |
| selector model | `apimoor/gpt-6.2-sol` | `apimoor/gpt-6.2-sol` |
| git branch | `fix/cred-multirepo-gpt62sol-20261216` | `fix/capmint-acp-remote-placement-20261216` |
| transcript bytes | 14,600,894 | 8,037,088 |
| 最后一条记录 | `k=update`，`sessionUpdate=tool_call_update` | 同左 |
| 整个转录的 `turn_end` 数 | **0** | **0** |
| 最后 turn_end 的 stopReason | 无（不存在） | 无（不存在） |
| 未完成 tool_call（started−completed） | 28 | 11 |
| 最后 usage ctx | 100,166 / 128,000 | 105,230 / 128,000 |
| 转录最后写入 | 2026-12-16T15:37:46Z（显示 12-16 23:37:46 +08） | 2026-12-16T15:33:54Z（显示 12-16 23:33:54 +08） |
| 审计快照时停长 | 2204.5 min ≈ 36h44m | 2208.4 min ≈ 36h48m |
| p5 分类 | `STALE_no_turn_end_tail_tool_call_update_tool_incomplete` | 同左 |

按 p5 快照的 mtime 推算，到本报告重建时（2026-12-18T09:41Z）停长已超过 42h。
本 lane 无法读取当前转录 mtime，**现网 API 复核前不把 42h 当作最终状态**。

5663/5699 是 p5 中该 STALE 分类里**仅有的两个 `in_progress`**；同分类另外两个
（5778、5815）已经是 `cancelled`。

## 判定：真僵尸，不是 length 静默

本仓库对“length 静默”的可观测定义是：ACP 转录**有** `turn_end`，且
`stopReason=end_turn`，但最后一次工具之后没有最终 assistant 消息
（`msg_after_tool` 很小/为 0）；根因再通过 pi 原生会话尾的
`stopReason=length/max_tokens` 确认（`internal/sessionfile/tail.go`，
PR #34）。p5 里对应的类别是 `SILENT_end_turn_no_final_msg`（13 个）。

5663/5699 与这个特征相反：

- 整个转录 **0 个 `turn_end`**，所以没有 `stopReason` 可判，也没有“静默的 end_turn”；
- 尾部是 `tool_call_update`，且分别有 28/11 个 tool_call 从未完成；
- ctx 分别为 100k/105k，低于 128k 上限（这不是决定性证据，但也不支持 length）；
- 36h+ 零增长、DB 行仍 `in_progress`，是“回合中途卡死”的形态。

**保留的不确定性**：ACP 转录只能证明 turn 没有结束，不能证明底层模型当时的
stopReason。若要百分百归因 length，需要 pi 原生会话文件；该文件不在本 lane
可读范围。但这不影响收口判定：没有 `turn_end`、没有增长、没有活连接时，它属于
僵尸回合，不能靠“继续等”恢复，也**不应**用 cancel 增长中的转录去赌。

## 连接证据

- 任务书给定：5663/5699 “无活连接”。
- 本 lane **不能独立调用** `acp_list_connections`（codeg HTTP API 在控制面
  loopback，本 executor 无入口；控制面 shell 工具未暴露）。
- 可复核的旁证：`/tmp/p6.out` 的进程快照里，列出的 `acp-remote` 进程都是
  12-18 当天启动的（同快照里的 `gpt-load` 为 Dec17），没有 12-16 启动的
  进程；转录 36h+ 零增长也与此一致。
- 结论：连接状态证据等级为“任务书给定 + 旁证”，**收口前必须用官方 API 再核一次**。

## 为什么现有 `sched reap` 收不了它们

`internal/sched/reap.go:1041 reclaimZombieConnections` 只在
`acp_list_connections` 返回的连接集合里遍历：适配器进程没了才
`DisconnectConnection`。5663/5699 的连接早已从列表消失，但 codeg 的
conversation 行仍停在 `in_progress`；旧逻辑够不着这种“无连接的空壳行”。
`internal/sched/codegapi.go` 目前也只有 `ListConnections` /
`GetSessionSnapshot` / `DisconnectConnection`，没有 conversation 状态更新接口。

## 推荐收口方案（官方 API，fail-closed）

不直接改 SQLite。使用 codeg 官方 HTTP API：

1. 枚举：`POST /api/list_all_conversations`
   （`status:"in_progress"`, `includeChildren:true`）。
2. 只读核对每个候选：
   - `POST /api/acp_list_connections`：必须没有任何连接绑定到该 conversation；
   - `POST /api/acp_get_session_snapshot`：连接快照读失败即整体放弃（fail-closed）。
3. 同时满足以下 5 条才允许收口：
   1. conversation 仍是 `in_progress`；
   2. `updated_at` 停长 ≥ 6h（安全下限 1h）；
   3. 转录文件存在，且 mtime 停长 ≥ 同一阈值；
   4. 间隔 30s（下限 1s）两次 `stat`，size 与 mtime 完全不变；
   5. 无活 ACP 连接绑定；任何列表/连接/快照读失败都跳过，不猜。
4. 收口调用：`POST /api/update_conversation_status`
   `{"conversationId": <int>, "status": "cancelled"}`。
5. 保护措施：默认 dry-run；单次最多 5 条、最旧优先；更新后回读必须为
   `cancelled`；每次运行写审计 JSONL（`event=zombie-close`、
   `conversation_id`、`status_before/after`、`result`、原因与证据摘要）。
6. 顺序：dry-run 盘点 → 人工核对 5663/5699 的 action 与连接快照 →
   `-apply` → 回读 → 再 dry-run 确认不再列为候选。

仓库内已有并行 lane 的未合入实现
（`fix/zombie-session-close-20261218`，报告
`reports/zombie-session-close-20261218.md`，命令
`bridge sched close-zombies`，含 11+3 个单测和 fake codeg server 冒烟）。
建议主会话复用/合入该实现，而不是在本审计 lane 重写一遍。

失败处理：若线上 codeg 没有 `/api/update_conversation_status`，命令应
fail-closed（HTTP 4xx/404），保持 `in_progress`，不退回改 DB；升级 codeg 或
提供端点版本后再试。

## 冒烟

**纯报告 lane**：本 lane 未新增或修改可执行代码，因此没有 `go test`、构建或
CLI 冒烟，也没有 rc 可附。实际执行的是只读操作：`git status/log`、`rg`
定位文档与小段读取、codeg MCP `workspace_read` 读取 `/tmp/p5.out`、
`/tmp/audit5991_p5.py`、`/tmp/p6.out`。未在控制面重跑 p5（本 lane 不能执行
控制面 shell，也不允许写控制面）。

## 新问题

1. PLAN 文档不在仓库中，无法直接读 PLAN §1；只能按任务书与仓库文档交叉核对。
2. codeg DB/转录位于 `/root/.local/share/codeg`，本 lane 用户不可读，无法做实时复核。
3. bridge 统一 DB 只在控制面，本 executor 没有实体文件，无法本地查询。
4. 本 executor 没有 `sqlite3` CLI（有 python3 sqlite3，但 DB 不可达）。
5. `workspace_info` 显示 `control_bash=true`，但本 lane 的工具列表没有
   `workspace_control_bash`，控制面只读核对能力受限。
6. `/tmp/p5.out` 本身不记录 `acp_list_connections`，所以“5663/5699 无活连接”
   不能只靠 p5 复现；需要收口前的官方 API dry-run 再核。
7. p5 的会话时间用控制面本地时间显示（UTC+8），与 `CUTOFF_UTC` 的 UTC 混在同一份
   输出里，极易误读；本报告已显式换算。

ZOMBIE-SESSION-AUDIT-DONE
