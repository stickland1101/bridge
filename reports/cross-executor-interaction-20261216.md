# 跨执行端交互设计结算报告（2026-12-16）

- lane_id：`7c893fc7`
- 分支：`fix/cross-executor-interaction-20261216`
- 基线：`beta` @ `a6786a234f167fd9c5f69a9ee3949c09f61323f7`
- 设计文档提交：`e542e10e39840fb97a8d3fdd9b95ddc2929a984c`
- 设计文档：`docs/cross-executor-interaction.md`
- 性质：只读调研 + 设计文档；未改运行时代码、未部署、未合并 `beta`/`main`
- 结论标记：`CROSS-EXECUTOR-INTERACTION-1037-DONE`

## 1. Gate0 与隔离

- 主机名：`2396559180fb`（非控制面 `hcss-ecs-47d5`）；`/work` 存在且可写；`df -BG /work` 可用 `108G`（≥20G，通过）。
- 隔离目录：`/work/bridge-xexec-1037`（fresh clone 后建分支）；会话临时目录：`/tmp/lane-xexec-1037`。
- 远端：经 capability broker `cred-git-helper` 访问镜像远端；未打印 token，未匿名克隆私仓，未使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob diff。
- 推送目标：仅 `fix/cross-executor-interaction-20261216`；合并目标是 `beta`，未推 `main`。
- 迁移说明：上一轮租约中断后原 `/work/bridge-xexec-1037` 不在了；本轮按磁盘现状重新 clone/建分支，未重做已完成的调研结论，直接基于已核实的仓内证据成文。

## 2. 交付内容

`docs/cross-executor-interaction.md` 覆盖：

1. **现状通道清单**：git、`lane_notify` 文件收件箱、MCP `workspace_*`、relay WSS 隧道、`a2a-server`、会话迁移、审计/状态文件、dash 事件；逐项列方向、延迟量级、可靠性、鉴权、缺口，并逐条回答 lane 直连、飞行中 handoff、git 之外的共享工件、回测 lane 请求修复 lane、keeper 广播。
2. **目标协议**：控制面统一 DB mailbox；`messages`（id、from_lane、to_lane/topic、kind、correlation、payload_ref、seq、expires/ack_required、trace）、`message_deliveries`、`message_acks`、`topic_subscriptions`、`mailbox_cursors`、`branch_locks`；`lane_id` 与 `lease_id`/`lease_epoch` 分离的 capability 身份；`send/poll/ack/state/subscribe/wake` API 与 MCP 工具；push 经现有 relay 隧道只发 hint + poll 保底；at-least-once + 幂等消费；大工件只走 `git://`/`bundle://`/`object://`/`artifact://` 引用。
3. **交互模式**：request-response（correlation、accepted/done、超时与重复响应）、broadcast（模型切换/暂停、`control_epoch`、粘性暂停、迟到订阅）、handoff（稳定 lane_id、cursor/epoch、旧 epoch ack 拒绝、跨 lane handoff 消息）、backtest→fix 循环（#5471 独立 lane、证据 ref、循环上限）、merge lane 分支锁（fencing token/TTL/过期接管）、keeper 广播与 `lane_notify` 分工。
4. **失败模式**：lease 中途死亡、重复投递、顺序/缺口、背压/限流、standalone 退化、迁移双活、relay/DB 故障、TTL/死信、topic 迟到订阅、工件不可达、身份伪造；给出不变量与验收点。
5. **分期与验收**：P0 契约/schema → P1 存储 → P2 API/身份 → P3 push+poll → P4 模式 → P5 硬化；验收 A–I，包含必做的两个不同 lease 交换消息、kill lease 重投、ack 去重，以及身份、顺序、广播、handoff、分支锁、回测循环、降级测试。

## 3. 验收映射

| 验收项 | 位置 / 证据 |
|---|---|
| 设计文档含 schema/API/patterns | `docs/cross-executor-interaction.md` §2（DDL/API）、§3（5 类模式）、§4（失败模式）、§5（分期/验收） |
| 现状通道清单与问题回答 | 同文档 §1.1–§1.3 |
| 统一 DB #5467 绑定 | 同文档 §0、§2.2–§2.3、§5.1、§6；依赖 #5467 的 schema/迁移，不另建第二套 DB |
| 回测分离 #5471 绑定 | 同文档 §1.3、§3.4、§5.2 H、§6 |
| 分支已推送并 `ls-remote` 核实 | 设计文档先推送：`e542e10e39840fb97a8d3fdd9b95ddc2929a984c refs/heads/fix/cross-executor-interaction-20261216`（见 `/tmp/ls-remote-design.txt`）；报告提交后再次核实最终 head |
| 新问题上报 | 本报告 §4；`lane_notify` 另行上报（见 §5） |
| 未合 main / 未部署 | 仅推 feature 分支；无 `main` 推送、无部署/重启操作 |

## 4. 新问题

1. **#5467 统一 DB 设计在 `beta`/远端不可见，设计只能先以契约形式落地**：开工检查 `beta@a6786a2` 没有 `docs/bridge-unified-db-design.md` 或 `internal/bridgedb/`，远端也没有对应 unified-db/dbdesign 分支；本设计因此把 `messages`/delivery/ack/cursor/branch_locks 作为 #5467 的必需输入，而不是引用已存在表。影响：P1 不能直接按现有迁移写代码，需先由 #5467 集成方确认方言、事务和迁移目录，否则可能重复建表或与统一 DB 冲突。建议：把本文档 §2.3 作为 #5467 的 schema review 输入，合并时只落一份 migration。
2. **#5471 回测分离的会话上下文不可读，lane/租约命名与证据目录未固化**：本环境无法取得 #5471 的原始会话/设计产物，仓内也没有把回测分离后的 lane 命名、租约来源、证据目录写成文档。设计按任务书口径采用“独立 lane/lease + git/artifact ref”，并在 §3.4 给出接口约束。影响：回测→修复验收 H 需要 #5471 侧确认 `lane_id`、capability 注入点和证据路径；否则实现阶段可能各写一套。建议：派发实现 lane 前由控制面确认 5471 的 lane 身份/证据约定。
3. **会话迁移再次丢失工作树，且迁移只保 transcript/部分工作区，不保 mailbox 状态**：本轮开始前 `/work/bridge-xexec-1037` 已不存在，只能重新 clone；`docs/lease-migration-work-1808-audit.md` 也记录 `remoteCwd` 外隔离目录（如 `/work/share-bundle-*`）可能丢、执行端未回流提交不可见。当前 `session.ReadCursor` 只覆盖 ACP transcript，`lane_notify` 的读者游标在控制面 `.keeper-seen.json`，都不是 lane 自己的跨租约 mailbox cursor。影响：如果不在统一 DB 按 `lane_id` 保存 cursor/ack，handoff 后未读消息和未 ack 状态无法恢复。建议：P1 必须先落 `mailbox_cursors`/`message_acks`，P4 再接迁移 epoch；迁移前强制 push/上传 ref。
4. **lane 身份目前是自报，`_meta.laneId` 没有写入方**：`docs/lane-notify-inbox.md` §7.1 已核实 relay 的 `LANES` 表实际为空，`lane_notify` 的 `lane_id` 只是自报，防伪靠读者验证 branch/receipts/tasks。目标协议要求“只能以自己身份发送/读自己收件箱”，但当前派发参数/acp-remote 没有注入可信 lane capability。影响：P2 的 capability 鉴权缺少签发/下发路径；在补齐前 mailbox 只能做到“控制面绑定 + 旧 epoch 拒绝”，不能做到完全抗伪造。建议：先定派发参数或 acp-remote 绑定注入 lane token（0600），再接 `mailbox_send/poll/ack`。
5. **relay 目前没有应用级 push 到 agent 的现成端点**：现有 relay 是 lease 出站注册、控制面经隧道访问执行端 HTTP/WS；`a2a-server` 的 `PushNotifications=false`，且 TaskStore 在 runtime 本地，租约死即丢；MCP 工具是请求/响应，不能主动唤醒空闲 agent。设计把 push 定义为“经 relay 到 lease 本地 `/v1/mailbox/wake` 的 hint，正文仍靠 poll”，但该 helper 挂点（lease 本地 helper 还是 acp-remote 目标侧）尚未实现/验证。影响：P3 需要先做端点原型并确认无 agent 运行时 hint 落盘方式；不能把 push 当唯一投递路径。建议：P3 先做“无 push 也能完整验收”的 poll 版本，再灰度 push。
6. **`workspace_control_bash` 的暴露面与文档不一致**：`docs/lane-notify-inbox.md` 记录 relay 与聚合器默认放行 `workspace_control_bash`，但当前 lane 工具面观察不到它（过滤发生在更后层）；这与“lane 无控制面 bash”的安全假设不一致。影响：mailbox 的发送身份不能靠工具面不可见来兜底，必须在服务端做 capability 校验；同时需要复核是否应在 relay/聚合器默认封禁。建议：安全侧单独确认默认封禁名单， mailbox 鉴权不依赖工具可见性。
7. **分支锁只有接入 push/merge 授权才不是 advisory**：`branch_locks` 能串行化守规矩的 merge lane，但如果 credbroker/merge 工具不校验 `fencing_token`，另一个 lane 仍可直接 push 受保护 ref。影响：多 merge lane 并发时仍可能绕过锁。建议：P4 把 `branch_locks` 校验接到 merge 工具和 credbroker 的受保护 ref push 授权路径，并保留 `ls-remote`/快进检查为最终事实。
8. **本轮执行端无可用的 lane_notify MCP 通道**：当前容器是 pi 直连执行端，`/tmp/.pi/mcp.json` 里的 codeg-mcp socket 与 relay 端口（`127.0.0.1:18991`）均不存在/拒绝连接，`/usr/local/bin/codeg-mcp` 也不存在；无法通过聚合器的 `lane_notify` 工具写入控制面 `~/.local/state/bridge/lane-inbox/7c893fc7/`。影响：设计完成事件未能实际送达控制面 inbox，只能在结算报告中记录应上报 JSON 和失败原因。建议：需要控制面/派发侧确认 pi lane 的 lane_notify 通道（或由调度器代写），否则 pi 会话的完成事件对 keeper 不可见。

## 5. lane_notify 上报

- **未能通过工具送达**：尝试检查执行端通道时，relay 端口 `127.0.0.1:18991` 拒绝连接，`/tmp/.pi/mcp.json` 指向的 `/tmp/codeg-delegation-8.sock` 不存在，`/usr/local/bin/codeg-mcp` 不存在，`/tmp/.bridge-mcp.secret` 不存在；因此没有可调用的 `lane_notify` MCP 工具，也没有控制面 inbox 可写。
- 以下是本应写入控制面 inbox 的事件（`kind=done`，`lane_id=7c893fc7`，`external_id` 用当前会话 id，**未伪造已送达**）；控制面恢复通道后可由派发器/人工补写：

```json
{
  "v": 1,
  "lane_id": "7c893fc7",
  "external_id": "01a27cb6-dcba-704d-b5c3-71a3f7dbc8b8",
  "seq": 1,
  "kind": "done",
  "marker": "CROSS-EXECUTOR-INTERACTION-1037-DONE",
  "summary": "完成 docs/cross-executor-interaction.md：跨执行端 mailbox 设计（统一 DB schema/API、5 类交互模式、失败模式、分期与验收）；分支已推送但 lane_notify MCP 通道不可用，新问题见 reports/cross-executor-interaction-20261216.md §4。",
  "summary_truncated": false,
  "trace": "7c893fc7",
  "branch": "fix/cross-executor-interaction-20261216",
  "commit": "e542e10e39840fb97a8d3fdd9b95ddc2929a984c",
  "ts": "2026-12-16T03:05:00Z",
  "ts_compact": "20261216T030500Z",
  "host": "2396559180fb"
}
```

- 已将上述失败与补写建议写入本报告 §4 新问题第 8 条和 §6 执行记录。

## 6. 执行记录

- 设计文档推送后 `ls-remote`：`e542e10e39840fb97a8d3fdd9b95ddc2929a984c refs/heads/fix/cross-executor-interaction-20261216`（已核实分支存在）。
- 报告提交 `8f7e35706b349330eef814e6bf45819bdcf0fc68` 推送后 `ls-remote`：`8f7e35706b349330eef814e6bf45819bdcf0fc68 refs/heads/fix/cross-executor-interaction-20261216`（已核实快进推送成功）。
- 本记录补丁提交后最终 head：以结算回复中的 `git ls-remote --heads origin refs/heads/fix/cross-executor-interaction-20261216` 输出为准（分支只做普通 fast-forward 推送，未 force-push）。
- `lane_notify` 待补写事件保存在执行端 `/tmp/lane-xexec-1037/lane-notify-pending-done.json`；控制面 inbox 未写入（原因见 §4.8、§5）。
- 未执行：任何 `main` 推送、`beta` 合并、部署、服务重启、数据库迁移。

---

CROSS-EXECUTOR-INTERACTION-1037-DONE
