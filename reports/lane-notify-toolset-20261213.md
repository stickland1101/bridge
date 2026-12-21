# lane_notify 注册进 lane MCP 工具集（LANE-NOTIFY-TOOLSET）

- 分支：`fix/lane-notify-toolset-20261213`（合入目标 `beta`；基线 `00fa5669ec57a5c1253c408e4effa0528ed6aa90`）
- 隔离目录：`/work/bridge-lane-notify-toolset`
- 会话临时目录：`/tmp/lane-notify-toolset/`
- 只推分支；未合入 main/beta，未部署，未重启任何容器/服务。

## Gate0（零写入前通过）

| 项 | 实测 |
|---|---|
| 主机 | `hostname` = `b34b05a7d6b7`（非控制面 `hcss-ecs-47d5`）；不把 12 位 hex 当唯一证据，另核 `/work` 存在且隔离目录正确 |
| 工作目录 | `pwd` = `/work/bridge-lane-notify-toolset`；未使用共享 `/work/bridge`，未碰其他 lane 目录 |
| 磁盘 | `/work` 在 overlay 108G，可用 108G（远大于 2G 门槛） |
| 凭据 | 全局 `credential.helper=store --file=/work/gitcred-stage/.git-credentials`；未匿名克隆、未打印凭据 |
| 远端核查 | `git ls-remote --heads ... main beta fix/lane-notify-toolset-20261213` → `main c09a476e…`、`beta 00fa5669…`、目标分支不存在 |
| 取仓 | `git clone --filter=blob:none --single-branch --branch beta`；无 `--no-filter`、`--unshallow`、`--find-object`、批量 blob 比对 |

## 1. 落点定位（文件 + 行号）

### 1.1 lane MCP 工具集（聚合器侧）

`deploy/codeg-mcp-workspace.py`

| 内容 | 行号 |
|---|---|
| 工具集总表 `WORKSPACE_TOOLS`（`workspace_info/resolve/read/write/list/grep` + `lane_notify` + `workspace_control_bash`） | 620–729 |
| `lane_notify` 的注册项（name/description/inputSchema，kind enum = `LANE_KINDS`） | 684–712 |
| `WORKSPACE_NAMES`（决定 `tools/call` 是否本地处理） | 730 |
| `tools/list` 合并：代理 codeg-mcp 后把 `WORKSPACE_TOOLS` 追加进结果 | 998–1011 |
| `tools/call` 分发：`WORKSPACE_NAMES`/退役名 → 本地处理 | 1013–1022 |
| `lane_notify` 本地分发 | 592–593 |
| `lane_notify` 实现（固定路径、kind 校验、seq 幂等、限流、原子写） | 343–491 |
| inbox 根与 kind 白名单 | 259–260 |
| 退役工具名 `RETIRED_WORKSPACE_TOOLS = {workspace_bash, workspace_sync}` | 493 |

**结论**：lane 能看到的 workspace 工具集就是这份 `WORKSPACE_TOOLS`（由 relay 拉起的
`codeg-mcp-workspace` 聚合器提供）。`lane_notify` 在 beta 基线 `00fa566` 上**已经注册**
（来自 `b9393c8`，即 lane 4669 的合入 `f329fce`），本 lane 不是从零新增。

### 1.2 relay 封禁名单

`deploy/codeg-mcp-relay.py`

| 内容 | 行号 |
|---|---|
| 默认封禁名单 `BLOCKED_TOOLS`（`CODEG_MCP_RELAY_BLOCKED_TOOLS` 覆盖） | 45–51 |
| `tool_policy()`：声明/收权/封禁判定 | 118–137 |
| `filter_client_line()`：拒绝被封禁的 `tools/call` | 286–314 |
| `filter_server_line()`：从 `tools/list` 结果摘除封禁/未声明工具 | 316–340 |
| （可选）严格声明 `CODEG_MCP_RELAY_LANE_DECLARATION`，装载时读一次 | 93 附近 |

### 1.3 两者关系

**两处，叠加，relay 在后且覆盖聚合器。**

1. 聚合器先决定“lane 工具集里有什么”，`tools/list` 里带上 `lane_notify` /
   `workspace_control_bash` 等；
2. relay 再把服务端 `tools/list` 逐行过滤（`filter_server_line`），并从
   `tools/call` 侧二次拒绝（`filter_client_line` → `tool_policy`）；
3. 因此即使聚合器暴露了某工具，只要 relay 名单命中，lane 既看不到也调不动；
4. 生产 compose（`deploy/docker/compose.control.yml` 的 `mcp-relay` 环境段）没有覆盖
   `CODEG_MCP_RELAY_BLOCKED_TOOLS` 或声明文件，所以默认名单生效。

## 2. 本次改动

### 2.1 `deploy/codeg-mcp-workspace.py`（lane_notify 路径收紧）

`lane_notify` 原来只靠 `lane_id` 正则挡 `../`/绝对路径，**预置符号链接可以逃逸**：
`~/.local/state/bridge/lane-inbox/evil -> /任意目录` 时，旧实现会把事件写到 root 外
（已实测复现）。本分支补上：

- 新增 `_lane_dir_contained()`（290–306）：lane 目录必须是 root 下的真实目录
  （非符号链接），`realpath(<root>/<lane_id>)` 必须严格等于
  `realpath(<root>)/<lane_id>`；指向 root 外或指向 root 内**别的 lane** 都拒绝。
- `lane_notify` 在 `makedirs` 后与拿锁后各核一次（377–398），防 `makedirs` 与 `open`
  之间被换链。
- `.lock` 用 `os.open(..., O_NOFOLLOW)` 打开；预置的 `.lock` 符号链接直接拒绝。
- `.rate.json` 是符号链接时拒绝，不读不写。
- `_lane_events()`（308–341）只把 lane 目录内的**常规文件**当事件；符号链接事件
  文件不参与 seq/去重/删除，避免读取 root 外文件。

**未改**：`lane_notify` 的 kind 校验、seq 幂等、限流、原子写、事件格式、inbox 路径
约定；`lane_notify` 的注册项本身（基线已有）。

### 2.2 `deploy/codeg-mcp-relay.py`（封禁名单：动过，见下）

把默认 `BLOCKED_TOOLS` 从 `workspace_bash,workspace_sync` 改为
`workspace_bash,workspace_sync,workspace_control_bash`。

**原因**：任务要求 lane 工具集里三件套都保持封禁，且回归测试要证明没放宽。基线上
`workspace_control_bash` 在聚合器默认暴露、relay 默认名单不含它（生产上它被
codeg/harness 暴露层挡住，不在本仓）。为了在**本仓可回归、可执行**地锁住“三件套
封禁”，把 `workspace_control_bash` 补进 relay 默认名单：

- 这是**收紧**，没有放行任何原本被封的工具；
- `lane_notify` 不在名单里，照常穿透到聚合器；
- 运行期仍可用 `CODEG_MCP_RELAY_BLOCKED_TOOLS` 显式覆盖（既有语义未变）。

若后续确认某条远端会话确实需要控制面 bash，应由该会话的严格声明单独放行，而不是
把默认名单改回去。

### 2.3 测试

| 文件 | 改动 |
|---|---|
| `deploy/test_lane_notify_inbox.py` | 新增 7 个用例：工具集注册、事件文件名/字段、lane 目录符号链接逃逸、指向其他 lane 的链接、`.lock` 链接、`.rate.json` 链接、符号链接事件文件 |
| `deploy/test_codeg_mcp_relay_filter.py` | 断言三件套在 `tools/list` 被摘除、`tools/call` 被拒（`tool-blocked`），`lane_notify` 在两层都放行 |
| `deploy/test_codeg_mcp_workspace_socket.py` | 断言聚合器 `WORKSPACE_TOOLS/WORKSPACE_NAMES` 含 `lane_notify` |
| `deploy/test_codeg_mcp_relay_sandbox.py` | 去掉写死的**别的 lane** 临时目录默认值（原先默认 `/tmp/lane-01a264a0…`，跨 lane 依赖）；改为 `GUGU_LANE_TMP` 或自建临时目录 |

## 3. 测试结果（本轮实跑）

```text
$ python3 -m py_compile deploy/codeg-mcp-workspace.py deploy/codeg-mcp-relay.py deploy/lane_inbox.py
COMPILE-OK

$ python3 deploy/test_lane_notify_inbox.py
Ran 14 tests in 0.415s
OK

$ python3 deploy/test_codeg_mcp_relay_filter.py
... 18 项 PASS ...
FAILS: []

$ python3 deploy/test_codeg_mcp_workspace_socket.py
Ran 10 tests in 0.016s
OK

$ GUGU_LANE_TMP=/tmp/lane-notify-toolset python3 deploy/test_codeg_mcp_relay_sandbox.py
... 15 项 PASS ...
FAILS: []
```

补充：`python3 -m unittest discover -s deploy -p 'test_*.py'` 会报 2 个 import error，
原因是 `test_codeg_mcp_relay_filter.py` / `test_codeg_mcp_relay_sandbox.py` 是
**脚本式**测试（模块顶层调用 `sys.exit`），discover 无法导入；其余 44 个用例通过。
这两个脚本按各自文件头的方式直接运行即为绿（见上）。

## 4. 约束验证对照

| 约束 | 结论 | 证据 |
|---|---|---|
| 写入锁死在 `~/.local/state/bridge/lane-inbox/<lane_id>/` | 生效 | `lane_id` 正则 + `_lane_dir_contained` + `O_NOFOLLOW`；`../evil`、绝对路径、lane 目录/锁/限流文件符号链接均被拒（测试） |
| seq 幂等：同 `(lane_id, external_id, seq)` 只落一份 | 生效 | `test_three_events_dispatch_and_dedupe`：重发返回 `dedup=true`，文件数不变 |
| 限流 | 超限直接拒绝：返回 `isError`，文本含 `rate limited (...); retry in Ns`；命中去重的重发不占配额 | `test_rate_limit` |
| kind 校验 | 只接受 `start/milestone/done/blocked`；其他值报错且不落盘 | `test_rejects_bad_lane_id_and_kind`；`inputSchema.enum == LANE_KINDS` |
| 三件套仍封禁 | 生效 | `RETIRED_WORKSPACE_TOOLS` 本地拒绝 bash/sync；relay 默认名单摘除并拒绝三件套；`test_codeg_mcp_relay_filter.py` 全 PASS |
| `lane_notify` 不被封 | 生效 | relay 名单不含它；`call-passthrough-lane_notify` PASS |

## 5. 事件落盘格式（实测断言）

文件名：`<seq>-<kind>-<ts_compact>.json`，如 `1-start-20261212T182735Z.json`。
payload 字段：`v=1`、`lane_id`、`external_id`、`seq`、`kind`、`marker`、`summary`、
`summary_truncated`、`trace`、`branch`、`commit`、`ts`、`ts_compact`、`host`。

## 6. 回测清单（合入/部署后执行）

前置：把宿主 `/home/collin/bridge` 更新到含本分支的 beta，并让聚合器重载
（`touch ~/.local/state/bridge/workspace-mcp.reload`，或重连 relay）；relay 需重启才
能加载新 `BLOCKED_TOOLS`（本 lane 未重启）。

1. **工具可见**：真 lane 裸 MCP `tools/list` 含 `lane_notify`；三件套
   `workspace_bash/workspace_sync/workspace_control_bash` 不在列表里。
2. **start/done 落盘**：真 lane 调 `lane_notify(kind="start", lane_id=<lane>,
   external_id=<session>, branch=…)` 与 `kind="done"`；控制面
   `ls ~/.local/state/bridge/lane-inbox/<lane>/` 看到
   `1-start-*.json`、`2-done-*.json`，字段齐全。
3. **幂等**：同 `(lane_id, external_id, seq)` 再调一次，返回 `dedup=true`，目录仍 1 个文件。
4. **路径安全**：`lane_id="../x"` 被拒；手工把 `<root>/<lane>` 换成符号链接后再调，
   返回 `escapes inbox root`，root 外无新文件。
5. **限流**：`LANE_NOTIFY_RATE_PER_MIN=2` 下第 3 条报 `rate limited`。
6. **封禁回归**：三件套 `tools/call` 均返回 `tool-blocked`；`lane_notify` 正常。
7. **读者约定**：控制面 `python3 deploy/lane_inbox.py --json` 能看到该 lane 事件；
   keeper/supervisor 按约定并入后验分派：`done` 先验 `branch`+`commit`+`ls-remote`
   与 `tasks.jsonl`；`blocked` 立刻点名；缺号只记 `seq-gap`，不判死。
8. 观察 24h：无 `lane_notify: ... error`，`lane-inbox/<lane>/.rate.json` 不异常增长。

## 7. 已知边界

- **codeg/harness 暴露层不在本仓**：本仓能保证聚合器注册与 relay 放行；真 lane 最终
  能否看到 `lane_notify` 还取决于部署时聚合器文件是否已更新（宿主 repo 版本）与
  连接是否重载。第 6 节第 1 条是判定点。
- inbox 事件只是线索：`done` 必须由读者再验分支/收据/`tasks.jsonl`，不能凭摘要合并。
- 限流是“拒绝”而非排队；被限流的调用需由 lane 重试（复用同一 seq）。

## 8. 改动文件清单

```text
deploy/codeg-mcp-workspace.py          # lane_notify 路径收紧（符号链接逃逸）
deploy/codeg-mcp-relay.py              # 默认封禁名单补 workspace_control_bash（收紧）
deploy/test_lane_notify_inbox.py       # +7 用例（注册/格式/符号链接）
deploy/test_codeg_mcp_relay_filter.py  # 三件套拒 + lane_notify 放行
deploy/test_codeg_mcp_workspace_socket.py # lane_notify 注册断言
deploy/test_codeg_mcp_relay_sandbox.py # 去掉别的 lane 的临时目录默认值
docs/lane-notify-inbox.md              # 补充符号链接拒写约定
reports/lane-notify-toolset-20261213.md # 本报告
```

封禁名单：**动过**——默认名单新增 `workspace_control_bash`，原因见 §2.2；未移除任何
封禁项，`lane_notify` 未加入名单。

LANE-NOTIFY-TOOLSET-DONE
