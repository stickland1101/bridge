# lane 主动传消息 inbox 最小闭环（LANE-NOTIFY-INBOX-DONE）

- 分支：`fix/lane-notify-inbox-20261212`（合入目标 `beta`）
- marker：`LANE-NOTIFY-INBOX-DONE`
- 隔离目录：`/work/bridge-lane-notify`；会话临时目录：`/tmp/lane-notify-inbox-20261212/`
- 代码提交：`b9393c8c7ddccf79882c847c29b26650bffbfbe6`
- 分支 head：本报告提交位于该提交之上；push 后以
  `git ls-remote origin refs/heads/fix/lane-notify-inbox-20261212` 为准
- 性质：只在本分支改代码/文档/测试；**未合入、未部署、未重启任何容器/控制器、未改 relay**。

---

## 0. 前置检查（Gate0）

```text
hostname = df68e17016da          # 12 位 hex 沙箱主机
/work    = drwxr-xr-x root root  # 存在
pwd      = /work/bridge-lane-notify
df -h    = overlay 108G，可用 106G（> 20G）
凭据     = /work/gitcred-stage/.git-credentials（staged，非匿名）
```

未落在控制面主机 `hcss-ecs-47d5`；clone 用 `--filter=tree:0 --single-branch --branch beta`，
未用 `--no-filter/--unshallow`，未跑 `--find-object` 或逐文件 blob 比对。

---

## 1. 交付物

| 文件 | 内容 |
|---|---|
| `deploy/codeg-mcp-workspace.py` | 新增 MCP 工具 `lane_notify`（固定 inbox 路径、seq 幂等、限流、kind 校验） |
| `deploy/lane_inbox.py` | 参考读者 + CLI：扫描/去重/缺号/按 kind 分派/`done` 三重校验/游标 |
| `deploy/test_lane_notify_inbox.py` | 7 个单测，覆盖任务书要求的三步回测 + 路径/限流/冲突加固 |
| `docs/lane-notify-inbox.md` | inbox 目录约定、事件格式、去重键、缺号、读取约定（keeper/supervisor）、身份来源、第二步说明 |
| `Makefile` | 新增 `make test-lane-notify` |

未改 `deploy/codeg-mcp-relay.py`（relay 不需要改：默认 deny-list 不含新工具名）。

---

## 2. 开工前要求核实的三项（结论 + 证据）

### 2.1 `workspace_control_bash` 到底哪层过滤

**结论：不是 relay，也不是聚合器；在本仓配置下两层都放行，过滤发生在 relay 之后的 codeg/harness 工具暴露层。**

证据：

* 聚合器：`CONTROL_BASH = os.environ.get("WORKSPACE_ALLOW_CONTROL_BASH", "1") == "1"`
  （`deploy/codeg-mcp-workspace.py:53`），默认开；`tools/list` 会带上它。
* relay：`BLOCKED_TOOLS` 默认只有 `workspace_bash,workspace_sync`
  （`deploy/codeg-mcp-relay.py:41-44`）。
* 部署：`deploy/docker/compose.control.yml` 的 mcp-relay 环境段只设
  `CODEG_MCP_RELAY_LISTEN/SECRET_FILE/LOG/CODEG_MCP_BIN`，**没有**覆盖
  `CODEG_MCP_RELAY_BLOCKED_TOOLS` 或 `WORKSPACE_ALLOW_CONTROL_BASH`。
* 本 lane 的 harness 确实看不到该工具（实际工具面只有 workspace_read/write/
  list/grep/resolve/info），但该过滤不在本仓这两层，无法从 lane 内进一步定位到
  codeg 的具体代码（控制面代码不可读）。

**对设计的影响**：必须假设“控制面 bash 可能对 lane 可达”。因此 `lane_notify`
不接受调用方路径，只写固定目录；不能把安全建立在“lane 没有 bash”上。

### 2.2 `_meta.laneId` 是否真被带上

**结论：没有被带上。relay 只读不写，仓库内没有任何注入方，`LANES` 表实际为空。**

证据：

* `deploy/codeg-mcp-relay.py:274` 的 `_register_lane` 从
  `params._meta.laneId` 或 `params.laneId` 读取；
* 全仓 `grep -rn laneId` 只有这一处（另加本分支文档/代码），**没有任何写入方**；
* lane 侧客户端 `internal/mcpbridge/client.py` 只发 args 元数据帧 + MCP 字节，
  不注入 `_meta`；codeg 是否注入无法从本仓证明，但 relay 侧没有产生 laneId 的代码。

**对设计的影响**：`lane_notify` 要求显式 `lane_id`，并把它当作**自报身份**而非
鉴权凭据；防伪造仍靠读者验分支、收据、`tasks.jsonl`。不把 `_meta.laneId` 当信任根。

### 2.3 keeper/supervisor 真实实现落点

**结论：不在 bridge 仓内；本仓只有调研文档提到它。Muse 侧 cron 正文不在本 lane 范围，
因此本分支交付“约定 + 可执行参考读者 `deploy/lane_inbox.py`”，而不是改 cron。**

证据：

* `grep -rn keeper --include=*.go --include=*.py --include=*.sh` 在 bridge 仓内
  除本分支的参考读者外**零命中**；只有 `docs/lane-notify-*.md` 提到 keeper/supervisor。
* `/work/colab-lab-beta-main-1212g/harness/rotation_controller.py` 里的
  `_handoff_keeper` 是**租约交接的继任者**（Promotion/handoff），不是“读 lane inbox
  的主会话 cron”，同名不同物。
* 沙箱内没有控制面 crontab/systemd 权限，无法核实 Muse 侧真实脚本路径与周期。

**对设计的影响**：读取约定写成**与实现无关的 CLI/JSON 接口**（`lane_inbox.py --json`），
keeper/supervisor 只需在每轮正文里加一行调用；Muse 侧正文改动留给主会话。

---

## 3. `lane_notify` 实现要点

落点固定：

```text
~/.local/state/bridge/lane-inbox/<lane_id>/<seq>-<kind>-<ts>.json
```

* **路径收紧**：`lane_id` 必须匹配 `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`；
  工具没有 `path` 参数；`../`、绝对路径、空 lane 一律拒绝。
* **kind 校验**：只允许 `start|milestone|done|blocked`（大小写归一）。
* **seq 幂等**：
  * 不给 `seq` ⇒ `max(seq)+1`；
  * 给了 `seq` 且同一 `(external_id)` ⇒ 原地覆盖同一文件，返回 `"dedup": true`；
  * 同一 seq 被另一个 `external_id` 占用 ⇒ 分配新号，绝不覆盖；
  * 同 seq 换 kind ⇒ 删除旧文件，保证一个 seq 只有一份。
* **限流**：每 lane 默认 30 条/60s（`LANE_NOTIFY_RATE_PER_MIN` /
  `LANE_NOTIFY_RATE_WINDOW` 可调）；命中去重的重发不占配额。
* **大小**：summary 4000 字符硬截断（`summary_truncated`），marker 200，
  branch/commit/trace 256；单事件远小于 relay 16MB 行上限。
* **并发**：每 lane `.lock` 上 `flock`，seq 分配、去重、限流、原子写都在锁内；
  写文件复用聚合器的 `_atomic_write`（mkstemp+fsync+os.replace）。
* **身份**：`external_id` 取显式参数 → `CODEG_SESSION_ID` → `BRIDGE_TRACE_ID`
  → `lane_id`；显式传入非法值直接报错，env 非法则回退，不让坏 trace 卡死通知。

工具返回：

```json
{"ok":true,"lane_id":"…","external_id":"…","seq":3,"kind":"done",
 "path":"/home/collin/.local/state/bridge/lane-inbox/<lane>/3-done-…json","dedup":false}
```

---

## 4. 读者约定（`deploy/lane_inbox.py`）

CLI（keeper/supervisor 每轮调用）：

```bash
python3 deploy/lane_inbox.py --json            # 未读事件 + 分派 + 告警，不写盘
python3 deploy/lane_inbox.py --commit --json   # 动作完成后推进 .keeper-seen.json
```

规则：

* 一事件一文件；同 seq 两个文件 ⇒ 只取第一个，报 `duplicate-seq`；
* `[1, max(seq)]` 缺号 ⇒ `seq-gap` 告警；
* `start/milestone` ⇒ `board`；`blocked` ⇒ `blocked`；
* `done` **三重降级**：
  1. 缺 branch/commit ⇒ `unknown`；
  2. `tasks.jsonl`（按 `trace` 取最后一条）有 `error_code` ⇒ `blocked`；
  3. `phase=end` 且 `exit_code` 非 0 ⇒ `blocked`；
  只有都通过才返回 `done`，且 reason 明确写“claim only，仍需 git ls-remote/收据验证”。
* 游标按 `(external_id, seq)` 存储，重复推进安全（幂等）。

事件格式、目录树、任务书 2 行约定、部署步骤见 `docs/lane-notify-inbox.md`。

---

## 5. 测试与结果（全部通过）

```text
$ python3 deploy/test_lane_notify_inbox.py
Ran 7 tests in 0.143s
OK

$ python3 deploy/test_codeg_mcp_workspace_socket.py   # 既有部署测试回归
Ran 10 tests in 0.015s
OK

$ python3 -m py_compile deploy/codeg-mcp-workspace.py deploy/lane_inbox.py
OK
```

覆盖任务书要求的三步：

1. **假 lane 写 3 行事件，验分派与去重**
   `test_three_events_dispatch_and_dedupe`：
   写 seq 1/2/3（start/milestone/done）→ 读者返回 `board/board/done`；
   同 seq 重发返回 `dedup:true` 且文件数仍为 3；`--commit` 后第二轮 `unseen=[]`；
   提交后再次重发仍不重复处理。
2. **删一个 seq，验缺号告警**
   `test_missing_seq_warns`：删除 seq 2 → `warnings[type=seq-gap].missing=[2]`，
   事件数 2。
3. **篡改 tasks.jsonl，验判 blocked 不判 done**
   `test_tampered_tasks_blocks_done`：done 事件 + `error_code=transport_abnormal_close`
   → `decision=blocked`；干净 end 行 → `done`；缺 branch/commit → `unknown`。

额外加固用例：

* `test_rejects_bad_lane_id_and_kind`：`../evil`、非法 kind、缺 lane_id 均报错，
  且没有在 inbox 根之外创建文件；
* `test_rate_limit`：限额 2 时第三条被拒，错误含 `rate limited`；
* `test_seq_collision_other_external_id_gets_new_seq`：同 seq 不同 external_id
  → 新号 2，两个事件都保留；
* `test_duplicate_seq_file_is_warned_not_double_processed`：手工制造的重复 seq
  只处理一次并报警。

**未跑 Go 测试**：本沙箱没有 Go 工具链（`go: command not found`，`/usr/local/go`
不存在）。本分支**没有改任何 Go 文件**，`cmd/acp-remote` 未动；合入后仍需在 CI/
控制面重跑 `go test ./...`（见回测清单）。

---

## 6. “真 lane 验 keeper 真读到”的验证程度

**已验到**：在隔离 HOME 下，用 `lane_notify` 真实写盘 → `lane_inbox.py` 真实扫描
→ `--commit` 游标生效，全链路（事件文件、去重、缺号、tasks 交叉核对）都通过；
CLI 在临时控制面布局上跑通（见 §5）。

**未验到**：真实 keeper/supervisor cron 读取。原因：

* `lane_notify` 还没部署到控制面 `~/.local/bin/codeg-mcp-workspace`，也未触发
  `workspace-mcp.reload`（任务书禁止部署/重启）；
* 本 lane 的 MCP 工具面还没有 `lane_notify`（工具是新增的，需重载后才可见）；
* keeper/supervisor 是 Muse 侧 cron，不在仓内，沙箱无权读其正文。

**合入后的验证方法（主会话执行）**：

1. 部署工具（`install` + `touch ~/.local/state/bridge/workspace-mcp.reload`）；
2. 裸 MCP 握手确认 `tools/list` 含 `lane_notify`；
3. 在任一 lane 任务书里加 2 行约定，让 lane 调一次 `start` 和一次 `done`；
4. 控制面执行 `python3 deploy/lane_inbox.py --json`，确认 `unseen` 有与该 lane
   的 `external_id` 对应的事件；再 `--commit`，确认第二轮 `unseen=[]`；
5. 在该 lane 的 cron 正文加一行扫描命令，观察一轮 cron 后看板/回报是否按 kind 分派。

---

## 7. 回测清单

### 合入 beta 后必须重跑

```bash
python3 deploy/test_lane_notify_inbox.py
python3 deploy/test_codeg_mcp_workspace_socket.py
python3 -m py_compile deploy/codeg-mcp-workspace.py deploy/lane_inbox.py
go test -count=1 ./...            # CI / 控制面（本沙箱无 Go 工具链）
```

### 部署后线上复验

1. `tools/list` 含 `lane_notify`，且 `workspace_control_bash` 的暴露情况与改前一致
   （本分支没有改 `CONTROL_BASH` 逻辑）。
2. 同一 `(lane_id, external_id, seq=1)` 调两次：第二次 `dedup=true`，目录仍 1 个文件。
3. 限流：`LANE_NOTIFY_RATE_PER_MIN=2` 时第三条报 `rate limited`；
   恢复默认后正常。
4. 路径安全：`lane_id="../x"` 被拒；inbox 根之外无新文件。
5. 读者：`lane_inbox.py --json` 能看到事件；`--commit` 后不重复；删一个 seq
   出现 `seq-gap`。
6. 交叉核对：对一条 `done` 事件，`tasks.jsonl` 写入 `error_code` 后读者必须判
   `blocked`；再恢复干净行判 `done`。
7. 真 lane：按 §6 的 5 步验 keeper 读到；若 keeper 尚未改正文，至少确认控制面手工
   扫描能看到真 lane 的事件。
8. 观察 24h：`lane-inbox/<lane>/.rate.json` 不异常增长；无 `lane_notify: ... error`
   出现在 `workspace-mcp.log`。

---

## 8. 第二步（acp-remote marker tap）状态

**未完成，留作第二步。** 不是时间问题，是**缺可信 lane 身份来源**：

* `acp-remote` 没有任务书里的 `lane_id`：`cfg.lane` 是资源画像 lane 类
  （`loadAcpConfig` 从 `BRIDGE_LANE` 读，用于内存准入），`dispatchExternalID`
  是 codeg session id；两者都不能和 `lane_notify` 的目录对齐。
* 若从 marker 文本猜 lane id（`LANE-NOTIFY-INBOX-DONE` → `NOTIFY-INBOX`），
  会写出第二个收件箱目录，去重键也对不上，反而制造重复。
* 正确前置：先有控制面可信的 lane 身份下发（派发参数或 codeg 真正注入
  `_meta.laneId`），再在 `onSessionLine` 里复用同一 `LANE_INBOX_ROOT` 与写盘函数。

当前失效路径的兜底：`turn-retry.log`（回合级）+ `tasks.jsonl`（会话级）+
`dispatches.jsonl`（派发级）交叉核对，不依赖 lane 主动调用。

---

## 9. 已知限制与风险

* **inbox 可伪造**：lane 能写假摘要/假 done；读者已把 done 降级为 claim，但最终
  合并决策仍必须看分支/收据。工具本身不做签名（lane 无控制面密钥）。
* **lane 忘调工具**：仍会缺事件；靠缺号告警 + 控制面日志兜底，第二步 tap 未做。
* **租约暴死**：最后一条事件可能没写下去；缺号/最后 kind 非终态时按中断处理。
* **relay 部署面**：线上执行的是 `~/.local/bin/codeg-mcp-workspace`，不是仓库里的
  `deploy/*.py`；合入后必须人工同步 + reload，本分支未做。
* **限流按 lane 分目录**：同一 lane 多个并发 session 共享配额；事件量小，默认 30/min
  足够，极端重试可能被拒，需重试。

---

## 10. 结论

* `lane_notify`：固定路径、kind 校验、seq 幂等、限流、路径收紧，已实现并测试。
* inbox 约定 + keeper/supervisor 读取约定：已写入 `docs/lane-notify-inbox.md`，
  并提供可执行参考读者 `deploy/lane_inbox.py`。
* 任务书三步回测全部通过；真 keeper 读取需部署后按 §6 验证。
* 第二步 marker tap 未做，原因与前置条件已写明。
* 未合入、未部署、未重启、未改 relay。

`LANE-NOTIFY-INBOX-DONE`
