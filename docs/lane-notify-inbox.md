# Lane 主动传消息：控制面收件箱约定（LANE-NOTIFY-INBOX）

分支：`fix/lane-notify-inbox-20261212`　合入目标：`beta`
前置调研：`docs/lane-notify-internal-20261212.md`、`docs/lane-notify-oss-20261212.md`

本文是**约定 + 读取口径**，不是新传输层。lane 已经有到控制面的出站 MCP 链路，
缺的是“控制面有一个 lane 可写、主会话可读的收件箱”。本分支把写入收进 MCP 工具
`lane_notify`，并提供参考读者 `deploy/lane_inbox.py`。

---

## 1. 收件箱位置与文件命名

```text
~/.local/state/bridge/lane-inbox/
└── <lane_id>/
    ├── 1-start-20261212T030000Z.json
    ├── 2-milestone-20261212T030400Z.json
    ├── 3-done-20261212T031200Z.json
    ├── .keeper-seen.json        # 读者游标（参考读者 --commit 写）
    └── .lock / .rate.json       # 工具内部状态，读者忽略
```

* **一事件一文件**，绝不把多行 JSONL 写进同一个文件：`lane_notify` 用原子覆写，
  多写者不会互相截断。
* 文件名：`<seq>-<kind>-<ts>.json`
  * `seq`：**每个 lane 内单调**，从 1 开始，由工具分配；
  * `kind`：`start | milestone | done | blocked`；
  * `ts`：UTC 紧凑时间 `YYYYMMDDTHHMMSSZ`（文件名安全；payload 里另有 ISO 时间）。
* `lane_id` 只允许 `[A-Za-z0-9][A-Za-z0-9._-]{0,127}`，目录固定、不接受任何
  调用方路径 ⇒ 该工具无法被用来写控制面其它文件。
  **符号链接也挡**：`<root>/<lane_id>` 必须是 root 下的真实目录；预先指向 root 外
  （或指向 root 内别的 lane）的链接、`.lock`/`.rate.json` 链接、事件文件链接一律拒绝，
  不参与读写/去重/seq 分配。

## 2. 事件格式（v1）

```json
{
  "v": 1,
  "lane_id": "lane-notify-inbox-20261212",
  "external_id": "01a266af-…",
  "seq": 3,
  "kind": "done",
  "marker": "LANE-NOTIFY-INBOX-DONE",
  "summary": "≤400 字摘要（建议）",
  "summary_truncated": false,
  "trace": "BRIDGE_TRACE_ID（用于和 tasks.jsonl 交叉核对）",
  "branch": "fix/lane-notify-inbox-20261212",
  "commit": "<sha>",
  "ts": "2026-12-12T03:12:00Z",
  "ts_compact": "20261212T031200Z",
  "host": "df68e17016da"
}
```

保留字段：`v/lane_id/external_id/seq/kind/marker/summary/trace/branch/commit/ts/host`。
读者忽略未知字段，但**不得**把 `summary` 当事实。

## 3. 去重与幂等

* 去重键：`(lane_id, external_id, seq)`；`done` 另有补写去重键
  `(lane_id, kind=done, commit)`（commit 比较大小写不敏感）。
* 工具收到显式 `seq`（重试场景）时：
  * 同 `external_id` ⇒ **原地覆盖同一文件**，返回 `"dedup": true`，不新增事件；
  * 不同 `external_id` ⇒ 该序号已被占用，工具分配 `max(seq)+1`，绝不覆盖；
* 不给 `seq` ⇒ 自动分配 `max(seq)+1`。
* `done` 不给 `seq`（结算侧补写时常已不知 seq/external_id）：同 lane 已有同
  `commit` 的 `done` ⇒ 复用那一份（原地覆盖），返回 `dedup: true` +
  `dedup_reason: "same lane+commit done already recorded"`，不新增文件、不占限流配额。
* 读者侧同样按 `(external_id, seq)` 去重：同一 seq 出现两个文件时只取排序第一个，
  其余记 `duplicate-seq` 告警，**不重复处理**。

## 4. 限流与大小

* 每 lane 默认 **30 条 / 60 秒**（可用 `LANE_NOTIFY_RATE_PER_MIN` /
  `LANE_NOTIFY_RATE_WINDOW` 调；重发命中去重的请求不占配额）。
* `summary` 硬上限 4000 字符（超出截断并置 `summary_truncated`），`marker` 200，
  `branch/commit/trace` 256。单事件远小于 relay 的 16MB 行上限。
* 事件量本来就小（每 lane 几条），不需要清理策略；需要归档时按目录 mtime 处理。

## 5. kind 语义与读者动作

| kind | 含义 | 读者动作 |
|---|---|---|
| `start` | lane 开工，声明分支/任务 | 更新看板；登记 `external_id` |
| `milestone` | 阶段进展 | 更新看板；不需要验分支 |
| `done` | lane 自报完成（**claim**） | **写时门**：`lane_notify` 先校验 `branch`+`commit`+`marker` 非空、`commit` 形似 head（7–40 位 hex），再用 `git ls-remote --heads origin` 核任务支远端头存在且与 `commit` 相符；缺失/不符/网络错误都拒写并返回可读错误，逼 agent 先推。显式 `report_only=true`（报告型 lane）豁免远端检查并记 `done_gate=report-exempt`；`LANE_NOTIFY_DONE_GATE=shadow` 是 shadow 出口（落盘但标 `shadow-unverified`，不假装 PASS）。**读时门**：读者对存量/手工文件做字段校验，不过 ⇒ `unknown`；`report_only=true` 的事件按显式豁免记 done。再验：`trace` 对应 `tasks.jsonl` 不能有 `error_code`/非零 `exit_code`；结算侧仍用 `git ls-remote` + 收据复核。任一步失败 ⇒ 按 `blocked/unknown` 处理 |
| `blocked` | lane 自报阻塞 | 立刻回报；附原因摘要，事实仍看 `tasks.jsonl`/转录 |

`done` 的降级规则（写时拒写 + 参考读者已实现）：

0. 写时：缺 `branch`/`commit`/`marker` 或 `commit` 不是 7–40 位 hex ⇒
   `lane_notify` 直接拒写（`isError`，错误文本点名缺/坏字段），一字不落；
1. 读时（存量/手工文件）：缺 `branch`/`commit`/`marker` 或 `commit` 格式不对 ⇒
   `unknown`（不是 done），`reason` 点名坏字段；
2. `tasks.jsonl`（按 `trace` 取最后一条）有 `error_code` ⇒ `blocked`；
3. `tasks.jsonl` 的 `phase=end` 且 `exit_code` 非 0 ⇒ `blocked`。

### 5.1 结算侧补写 done（turn_end 漏写时）

背景：多路 lane 已推分支但结算 `turn_end` 时没有 `done` inbox 事件，keeper 只能靠
转录 + `ls-remote` 对账。补写是**幂等**的——同 lane 同 commit 重复补写只保留一份：

首选（MCP 工具还在时）：

```text
lane_notify(kind="done", lane_id="<lane_id>",
            branch="<已推分支>",          # 先 ls-remote 核到 head
            commit="<该分支 head sha，7-40 位 hex>",
            marker="<结尾 marker>", summary="<已推 origin/<branch> @ <sha>>",
            external_id="<session id，可选>", trace="<BRIDGE_TRACE_ID，可选>")
# seq 可省略：同 lane 同 commit 已有 done 时返回 dedup=true，不新增文件。
```

工具不可用时（控制面直写，同一套校验/命名/去重，锁内完成）：

```bash
python3 deploy/lane_inbox.py --backfill-done --lane <lane_id> \
    --done-branch <已推分支> --done-commit <已推 head sha> \
    --done-marker <结尾 marker> [--summary ...] [--external-id ...] [--trace ...]
# 成功：JSON {"ok": true, "seq": N, "path": ".../<seq>-done-<ts>.json", "dedup": false}
# 重复补写（同 lane 同 commit，大小写不敏感）：同上但 dedup=true、seq/path 不变。
# 缺字段/坏 commit/远端无此分支：JSON {"ok": false, "error": "..."}，退出码 2，一字不落。
# 报告型 lane（无代码分支）显式豁免远端检查：
python3 deploy/lane_inbox.py --backfill-done --lane <lane_id> \
    --done-marker <marker> --done-report-only
# 注：--commit 已占用为「推进 keeper 游标」，故补写参数带 done- 前缀。
```

补写默认同样过远端硬门（`git ls-remote` 核分支 head == `commit`）；只有显式
`--done-report-only` 才跳过。别在分支推成功前补写。

> 防伪造：inbox 只是**线索**。lane 能写控制面文件，也能写假摘要；因此任何
> “完成/阻塞”事实都以分支、收据（`receipts.jsonl`）、`tasks.jsonl` 为准。
> 不要根据 inbox 摘要直接合并、部署或宣告完成。
>
> 另：`workspace_control_bash` 在 relay 与聚合器两层**默认都是放行的**
> （relay 只默认封 `workspace_bash/workspace_sync`；`compose.control.yml` 没有
> 覆盖 `WORKSPACE_ALLOW_CONTROL_BASH`）。本 lane 观察不到它，过滤发生在
> relay 之后的 codeg/harness 工具暴露层。所以不能假设“lane 没有 bash”就安全：
> `lane_notify` 的写入路径必须是固定的，不能是“任何可被 bash 写的路径”。

## 6. 缺号处理

`seq` 是每 lane 连续整数。读者扫描 `[1, max(seq)]`：

* 有缺号 ⇒ 发 `seq-gap` 告警（列出缺失 seq）；
* 缺号不等于 lane 死了：可能是事件在写盘前租约被回收，或工具被限流拒绝；
* 交叉核对顺序：`turn-retry.log`（回合级）→ `tasks.jsonl`（会话级）→
  `dispatches.jsonl`（派发级）→ transcript 副本；
* 若最后一条是 `start/milestone` 且租约已消失，按“中断”处理，不要等 `done`。

## 7. lane 侧约定（任务书加 2 行）

任务书模板里加：

```text
开工时调用 lane_notify(kind="start", lane_id="<lane>", external_id="<session id>",
                       trace="<BRIDGE_TRACE_ID>", branch="<branch>", summary="…")。
里程碑/收尾调用 lane_notify(kind="milestone|done|blocked", …同一组 id…,
                       marker="<结尾 marker>", commit="<sha>")；失败重试一次并复用同一 seq。
```

`lane_id` 与 `external_id` 建议直接用任务书里的 lane id 和 codeg session id；
`trace` 用 `BRIDGE_TRACE_ID`，这样读者能把它和 `tasks.jsonl` 对上。
对 `done`：`branch`/`commit`（已推 head 的 sha）/`marker` 三者必填，缺一会被
工具拒写（见 5.1 补写路径）。

### 7.1 lane 身份来源（核实结论）

* relay 的 `_register_lane` 只**读** `_meta.laneId` / `params.laneId`
  （`deploy/codeg-mcp-relay.py:274`），仓库里没有任何写入方：
  lane 侧客户端 `internal/mcpbridge/client.py` 只发 args 元数据帧，不注入 `_meta`。
  ⇒ **`_meta.laneId` 当前不会被带上，relay 的 `LANES` 表实际为空**。
* 因此 `lane_notify` 要求显式 `lane_id`，并把它当**自报身份**（不是鉴权凭据）；
  防伪造仍靠读者验分支/收据/`tasks.jsonl`，不靠 laneId。
* 若以后要在 relay 侧做严格 lane 鉴权，需要先有可信下发通道（派发参数或
  codeg 注入 `_meta`），这是本分支之外的改动。

## 8. keeper / supervisor 读取约定

keeper/supervisor 是 **Muse 侧 cron**，不在本仓；本分支只交付约定 + 参考读者。

每轮顺序（**先读 inbox，再看 transcript**）：

```bash
# 1) 机器可读扫描：未读事件 + kind 分派 + 缺号/重复告警
python3 /home/collin/bridge/deploy/lane_inbox.py --json

# 2) 确认处理完后再推进游标（写 <lane>/.keeper-seen.json）
python3 /home/collin/bridge/deploy/lane_inbox.py --commit --json

# 3) 只处理某一 lane
python3 /home/collin/bridge/deploy/lane_inbox.py --lane lane-notify-inbox-20261212
```

分派规则：`board`（start/milestone）只更新看板；`done` 必须走第 5 节的三重校验；
`blocked` 立刻回报；`unknown` 记一条待人工核对。**游标必须在动作完成后推进**，
否则事件会丢；重复推进是安全的（去重键幂等）。

cron 正文的最小改动（Muse 侧，本分支不改）：

```text
每轮先跑 lane_inbox.py --json；unseen 非空按 decision 分派；
有 seq-gap / duplicate-seq 告警时同时看 turn-retry.log 与 tasks.jsonl；
最后跑 --commit 推进游标。
```

## 9. 第二步（acp-remote marker tap）——本分支未做，原因如下

计划：在 `cmd/acp-remote/session_sync.go` 的 `onSessionLine`（每条 ACP 行都过）
里扫 `agent_message_chunk` 的 marker 行，命中就写同一 inbox，覆盖“lane 忘了调
工具”的失效路径。

**未实现的原因（不是时间，是缺身份来源）**：

* `acp-remote` 里没有 lane id：`cfg.lane` 是**资源画像 lane 类**（内存准入用），
  `dispatchExternalID` 是 codeg session id，二者都不是任务书里的 `lane_id`；
* 若用 marker 猜 lane id（如 `LANE-NOTIFY-INBOX-DONE` → `NOTIFY-INBOX`），
  会和 `lane_notify` 写的目录对不上，去重键也拼不出来，反而制造两份收件箱；
* 正确做法是先定一个控制面可信的 lane 身份来源（派发参数/`_meta.laneId` 真正
  下发），再在 tap 里复用同一 `LANE_INBOX_ROOT` 与同一写盘函数。

因此第二步**留作后续**；当前失效路径的兜底是第 6 节的 `turn-retry.log` /
`tasks.jsonl` 交叉核对，不依赖 lane 配合。

## 10. 部署与回测

工具在 `deploy/codeg-mcp-workspace.py`；`compose.control.yml` 将它从同一
checkout 只读挂到 `/usr/local/bin/codeg-mcp-workspace-override` 并设置
`CODEG_MCP_BIN`，保留 `CODEG_MCP_RELAY_BLOCKED_TOOLS` 三件套（放行 `lane_notify`）。
缺挂载或缺工具定义时拒绝监听，不再依赖旧 checkout 或手工 override。

在包含本修复的 checkout 根目录重建 mcp-relay（前置条件见
[`README.control-compose.md`](../deploy/docker/README.control-compose.md#mcp-relay-重建固化-lane_notify-override)）：

```bash
python3 deploy/check_mcp_relay_override.py
sudo docker compose -f deploy/docker/compose.control.yml --env-file deploy/docker/control.env build mcp-relay
sudo docker compose -f deploy/docker/compose.control.yml --env-file deploy/docker/control.env up -d --force-recreate mcp-relay

# 自动校验：只读 bind 来源、容器内文件哈希、工具表、BLOCKED_TOOLS
sudo python3 deploy/check_mcp_relay_override.py --live

# 读者
python3 deploy/lane_inbox.py --json
```

全栈重建用 `bash deploy/docker/run-control-compose.sh`（末尾自动跑同一校验）。
回测清单见 `reports/lane-notify-inbox-20261212.md`。

## 10.1 codeg-mcp/delegation socket 不可用时的行为（LANE-NOTIFY-SOCKET-V2）

`lane_notify` 与 `workspace_*` 由 workspace 聚合器本地实现，不依赖
codeg delegation socket。socket 缺失或原生 `codeg-mcp` 子进程退出时：

- 聚合器记 `MCP-SOCKET-MISSING` / `MCP-DEGRADED` 并继续服务；
  `initialize`、`tools/list`、`lane_notify` 仍可用；
- broker/native 工具返回明确错误，不再让整个 MCP server 消失；
- acp-remote 在 wrapper 已生效却丢了 `codeg-mcp` 条目时 fail-closed：
  bootstrap 记 `MCP-LANE-PROVIDER-FAIL` 拒绝 `session/new`，迁移接管记
  `MIGRATE-TAKEOVER-MCP-FAIL` 拒绝 `session/load`。

事件落盘本身仍是 `~/.local/state/bridge/lane-inbox/<lane_id>/`；若聚合器
整体不可用（relay 未下发），报告里必须写明 lane_notify 不可用。
