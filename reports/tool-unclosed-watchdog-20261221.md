# Tool-unclosed watchdog + dead auto-reclaim — 结算报告

- Lane: `bridge-watchdog-1547`
- Branch: `fix/tool-unclosed-watchdog-20261221`
- Marker: `TOOL-UNCLOSED-WATCHDOG-DONE`
- Base: `db7bb3a8` (7512 `fix/lane-outcome-verify-gate-20261221`，叠加以便复用 7512 outcome 分类/表，不造第二套标准)
- Work dir: `/work/bridge-watchdog-1547`；scratch: `/tmp/lane-watchdog-1547`

## Gate0
| 检查 | 结果 |
|---|---|
| hostname | `9eeab00b4166`，非控制面 `hcss-ecs-47d5`（中途 executor 迁移；新宿主重新验证 Gate0） |
| `/work` 及目标仓库 | `/work` 存在；`/work/bridge-watchdog-1547` 为 git 仓库，分支 `fix/tool-unclosed-watchdog-20261221` |
| remote `insteadOf` | 全局 rewrite GitHub→`https://code.stickland.top/v1/cred/v1/git/git/github/` 存在；无匿名直连 github.com；请求经 capability broker |
| 磁盘 | `df -h /work`: 108G total, 3.0G used, 105G available |
| 凭据 | 未打印/复制/提交任何凭据值 |

## 交付内容
1. **心跳携带未闭合工具状态**（7414 帧向后兼容：全部 `omitempty`）
   - `internal/proto/resume.go` `Heartbeat` 增加 `tool_call_id/current_tool/tool_elapsed_ms/waiting_token/progress`；`proto.SessionInfo` 同步字段 + `heartbeat_at`。
   - `internal/sessionlog` `Event` 增加同名字段 + `ts_ms`；新增 `HeartbeatState`、`EmitHeartbeat`，`BuildSessionsAt` 在 HEARTBEAT 时快照当前工具/耗时/waiting_token。
   - `internal/sessionclient`: `TurnRetrier.observeToolStateLocked` 复用既有 ACP 行观察路径（`tool_call` 开，`tool_call_update` 终态 / `tool_result` / `turn_end` / 新 prompt 关），`waiting_token` 递归深度≤5；`HeartbeatFields` 锁内快照，`Progress` 区分数据面进展与仅存活心跳；`PumpConfig.HeartbeatState` 在 keepalive 中覆盖 7414 帧字段且不阻塞。
   - `internal/server/session.go`: 接收心跳时保存工具状态并映射到 `/v1/sessions` (`info()`)。
   - `cmd/acp-remote`: runner 的 `HeartbeatState` 与 sessionlog `EmitHeartbeat` 接线（`main.go` / `migrate.go` / `session_sync.go`）。
2. **未闭合工具 watchdog**（`internal/toolwatch/watchdog.go`）
   - 三态：`alive | suspect | dead`。
   - 阈值来源已测量：`SuspectAfter=10m`（= `lanequeue.DefaultSettleAfter`）、`ToolTimeout=10m`、`DeadAfter=30m`（= `execstate.StaleAfter` / sched remote queued 1800s）、`HeartbeatStaleAfter=75s`（= 3×`PingEvery` 25s）。`Thresholds{}` 零值→默认；非零结构体按原值、字段 0 = UNLIMITED 关闭该项。
   - 连接态证据：`relay_no_session`、`lease_dead`、`lease_expired`、`executor_dead[:reason]`（execstate 未过期死亡标记）、`session_end_failed`（DISCONNECT 或 END fail/非零 code）、或心跳/数据面无进展超过 `DeadAfter`。
   - `waiting_token` 豁免超时/静默；显式连接死亡仍优先。
   - 长工具不误杀：心跳新鲜+进度新鲜→alive；心跳新鲜但进度陈旧或耗时超阈值→仅 `suspect`；只有心跳缺失/过期超过阈值才可能 `dead`。
   - 分类读取 `dispatch.InspectTranscript` 的 `OpenTools/WaitingTokens`；缺失文件视为 UNKNOWN，不当作死亡证据。
3. **dead 自动回收**（`internal/toolwatch/reclaim.go`）
   - outcome：调用 7512 `lanelledger.RecordOutcomeWithState(ctx, laneID, lanelledger.StateStalled, ...)`（仅内存分类覆盖，不改 `lanes`/`lane_queue`），写 `lane_outcomes` 的 `zombie` 行并共享 7512 缓存/证据口径。
   - payload 回收：按 trace/session/external/dispatch/ticket/lane 键查找 `~/.local/state/bridge/session-git` 控制面 WIP 快照（只目录列举+stat，不读大 diff）；原子写 checkpoint `~/.local/state/bridge/tool-watchdog/reclaim-<lane>-<hash>.json`。
   - 重派工单：原 ticket + checkpoint + 快照路径 + 明确 UNKNOWN 只读核对指引写入 prompt；确定性 id `reclaim-<hash>` 保证重复 tick 幂等。
   - **shadow 默认**：只生成 outcome + checkpoint + ticket 计划，不入队；active 必须 `-activate -activation-reason`（或 API `Activate+ActivationReason`），否则返回 `ErrActivationNotReviewed`。出口条件复用 `lanelledger.OutcomeShadowExitConditions`（≥7d shadow 行、无未解释 PASS_TO_PASS 误分、远端头/祖先校验对账、与 keeper/inbox 对账、单 refspec 有界缓存、独立 reviewed activation change）。
4. **工具级超时**：见上；心跳存在即不杀，仅无心跳升级。
5. **STREAM-DROP 关联**
   - `dispatch.InspectTranscript` 改为开/关配对并暴露结构化 `OpenTools` / `WaitingTokens`（保留原 `UnclosedToolCalls`）。
   - 新增 `dispatch.ToolFailureUpdateLines`：生成 `session/update` + `tool_call_update`，`status:"failed"`、`_meta.bridgeUnknown:true`、文案注明 `result UNKNOWN, not completed`，不伪造成功结果。
   - `cmd/acp-remote.maybeWriteUnknown` 在 stream-drop/abnormal close 时向 raw stdout 链补写显式 failure update（尽力而为；失败仅日志 `DISPATCH-TOOL-FAIL-RETURN-ERR`），成功日志 `DISPATCH-TOOL-FAIL-RETURN`；`KindUnknown` 账本事件继续记录 items。
6. **CLI**：`bridge tool-watchdog` / `bridge toolwatch`（`cmd/bridge/toolwatch.go`），默认 shadow；支持 `-json`、`-activate -activation-reason`、阈值 flags（0=unlimited）、`-db/-queue/-sessions/-snapshot-dir/-reclaim-dir/-executor/-dead-path/-lane-id/-state`。

## 失败夹具（先写测试）
`internal/toolwatch/toolwatch_test.go`：
- `frozen_batch_unclosed_and_connection_dead_is_dead`：未闭合工具+lease 过期/14h 心跳 → dead (`connection_dead`, `lease_expired`)。
- `frozen_batch_no_heartbeat_progress_dead_without_lease`：无 lease 但心跳/数据面 2h 无进展 → dead (`heartbeat_no_dataplane_progress`, `heartbeat_stale`)。
- `7487_stop_long_with_heartbeat_is_suspect_not_killed`：45m 工具+3s 心跳、无进展 → suspect，不杀。
- `long_go_test_heartbeat_alive_not_miskilled`：25m `go test`+新鲜心跳+新鲜进度 → alive；仅进度陈旧→suspect 不 dead。
- `waiting_token_exemption`：4h 工具+旧心跳但 `waiting_token` → alive；叠加 `LeaseDead` → dead。
- `zero_threshold_is_unlimited_escape`：`DeadAfter=0` 关闭死亡升级。
- `TestCollectEvidenceAndStreamDropFixture`：真实 transcript/sessionlog 证据采集 + `ToolFailureUpdateLines` 内容。
- `TestReclaimShadowThenActiveWithRealLedgerAndQueue`：真实临时 `lanelledger`+`lanequeue` 破库：shadow 写 zombie/shadow outcome、找到 snapshot、checkpoint、不入队；active 无理由拒绝；有理由入队且 prompt 含原 prompt/checkpoint/snapshot/原 ticket。
- 新增心跳助手测试：`internal/sessionclient/heartbeat_state_test.go`、`internal/sessionlog/heartbeat_state_test.go`。

## 测试 / 构建证据
- `go test ./internal/toolwatch` → `ok github.com/stickland1101/bridge/internal/toolwatch` (首次 0.288s；随后重复通过)
- `go test ./internal/sessionclient ./internal/sessionlog ./internal/proto ./internal/dispatch ./internal/toolwatch ./internal/lanelledger` → 全部 `ok`，rc=0（sessionclient 13.525s，lanelledger 3.621s）
- `go test ./internal/server` → `ok github.com/stickland1101/bridge/internal/server 34.771s`，rc=0
- `go test ./cmd/bridge` → `ok github.com/stickland1101/bridge/cmd/bridge 66.901s`，rc=0
- `go build ./cmd/acp-remote ./cmd/bridge` → 无错误输出
- 已知非本 lane 回归：`go test ./cmd/acp-remote` 中 `TestEnvPairsForSessionTmpFallback` 失败（`sessiontmp_test.go:18`，期望 `TMPDIR=/tmp`，实际环境/函数返回 `/tmp/.pi/agent/sessions/tmp`）；该包其余测试通过，失败与本 lane 改动文件无调用关系，属于既有环境敏感测试，未修改。

## 模块冒烟（真实组件 + synthetic session，命令与 rc 原文）
隔离目录 `/tmp/lane-watchdog-1547/smoke`；脚本 `/tmp/lane-watchdog-1547/run_smoke.sh`；完整日志 `/tmp/lane-watchdog-1547/smoke.log`。
真实组件：`bridge` 二进制、真实 SQLite `lanes/lane_outcomes`（`bridge lane-ledger register/outcomes`）、真实 `lanequeue`（`bridge laneq enqueue/list`）、真实 transcript 解析、真实 sessionlog JSONL、真实 checkpoint 文件；synthetic session 事件/rc 注入。无生产 DB/lease/session 写入。

命令（脚本内实际执行，rc 逐字）：
```
go build -o /tmp/lane-watchdog-1547/bridge ./cmd/bridge
# rc=0（无错误输出）

bridge laneq enqueue -db queue.db -dispatch-id disp-orig-frozen -agent pi -dir $PWD/work -lane-id lane-frozen -prompt 'original smoke task body' -env-tier prod
# rc=0; ticket lq-20261221-54baf565e3921829

bridge tool-watchdog -db bridge.db -queue queue.db -sessions sessions.jsonl -snapshot-dir snap -reclaim-dir reclaim -skip-remote -skip-exec-dead
# shadow_rc=0
# scanned=14 alive=2 suspect=1 dead=11 reclaimed=11 errors=0
# lane-7487 suspect stop_long_heartbeat_present
# lane-gotest alive tool_running_heartbeat_present
# lane-wait alive waiting_token_exempt
# lane-frozen dead connection_dead [session_end_failed] checkpoint:reclaim/reclaim-lane-frozen-...
# lane-frozen-11 dead connection_dead [lease_expired] checkpoint...
# 其余 frozen-02..10 dead connection_dead [session_end_failed] checkpoint...

bridge tool-watchdog ... -json
# shadow_json_rc=0

bridge tool-watchdog ... -activate -lane-id lane-frozen
# active_no_reason_rc=1
# stderr: tool-watchdog: toolwatch: active reclaim requires reviewed shadow exit conditions and a non-empty activation reason

bridge tool-watchdog ... -activate -activation-reason 'smoke reviewed 7512 shadow exit conditions' -lane-id lane-frozen
# active_rc=0
# lane-frozen dead connection_dead [session_end_failed] enqueued:reclaim-30860816b1f6e814
# scanned=1 alive=0 suspect=0 dead=1 reclaimed=1 errors=0

bridge lane-ledger outcomes -db bridge.db
# outcomes_rc=0: 11 × zombie（lane-frozen active，其余 10 shadow）

bridge laneq list -db queue.db -json
# queue_list_rc=0: 原 ticket + active reclaim ticket reclaim-30860816b1f6e814（prompt 含 original smoke task body + checkpoint + snapshot）
# checkpoint_count=11
```

### 验收指标（合成 11 个 frozen batch 僵尸 + 3 个防误杀对照；`/tmp/lane-watchdog-1547/smoke/metrics.json`）
| 指标 | 结果 |
|---|---|
| zombie survival duration P90 | **13h**（11 个 synthetic connection-drop 年龄 2h/5h/6h/7h/8h/9h/10h/11h/12h/13h/14h，nearest-rank ceil(0.9×11)=第 10 个=13h；仅合成样本，非生产统计） |
| false kills | **0**（lane-gotest/lane-7487/lane-wait 均未被 reclaim；7487 仅 suspect） |
| reclaim rate | **11/11 (100%)**：11 个 dead 均得到 zombie outcome + checkpoint + shadow 重派计划；snapshot 找到 11/11 |
| shadow 不真派发 | **0** 个仅 shadow 重派 ticket 入队；active 仅 lane-frozen 入队 1 个，确定性 id 复用 shadow 计划 |
| active 拒绝门 | 无 reason rc=1 且未入队；有 reason rc=0 入队 |

## 全流程 / 资源触及与缺失行为
- 新增/修改资源：
  - 新增 `internal/toolwatch/{watchdog.go,reclaim.go,toolwatch_test.go}`、`cmd/bridge/toolwatch.go`、测试 `internal/sessionclient/heartbeat_state_test.go`、`internal/sessionlog/heartbeat_state_test.go`。
  - 修改 `internal/proto/{resume.go,sessions.go}`、`internal/sessionlog/sessionlog.go`、`internal/sessionclient/{turnretry.go,pump.go}`、`internal/server/session.go`、`internal/dispatch/receipt.go`、`cmd/acp-remote/{main.go,migrate.go,session_sync.go}`、`internal/lanelledger/outcome.go`、`cmd/bridge/main.go`。
- 资源不存在时的行为：
  - transcript/sessionlog/executor-dead 缺失：UNKNOWN，不作为死亡证据；不会因缺失误杀。
  - session-git snapshot 缺失：checkpoint/outcome 仍生成，snapshot `status=missing`，重派 prompt 明确 UNKNOWN；不伪造快照。
  - 心跳/waiting_token 缺失：按阈值与连接证据保守分类（缺失不是死亡证明）。
  - DB/queue 无法打开：CLI 非零退出；active 缺 ledger/queue 返回 `ErrActivationNotReviewed` 系错误；shadow 仅尝试打开已存在 queue。
  - 旧 peer 不识别新心跳字段：全部 `omitempty`，旧端忽略；server 老逻辑仍回 RTT。
- 生产资源：未改生产 DB/lease/session，未部署，未合并 beta/main（约束：只推本分支）。done 口径限定为本 lane 分支提交推送+marker+ls-remote 自验；**未 merged/deployed**，因为 lane 约束禁止推 beta/main。

## Debts（写入 PLAN/后续）
1. `relay_no_session` 证据已有 `Evidence.RelayNoSession` 与分类/证明分支，但 CLI 尚未接 relay API provider；当前生产可依赖 lease/executor/sessionlog 证据。需在 relay 侧接真实“无 session”查询后补 CLI 接线与测试。
2. shadow→active 生产提升按 7512 `OutcomeShadowExitConditions` 执行：需 ≥7 天 shadow outcome 行、与 keeper/inbox 对账、独立 reviewed activation change；本 lane 只实现 gate/默认 shadow 与隔离 active 冒烟。
3. 实时周期调度：当前可运行入口为 `bridge tool-watchdog`（一次性/可由外部 cron/serve 循环调用）；未纳入 `serve` 常驻 loop，避免越界改动服务生命周期。
4. STREAM-DROP 补写走 raw stdout 链，远端进程已彻底消失时无法写出，只能依赖 `DISPATCH-UNKNOWN` 账本记录；为诚实 UNKNOWN。
5. P90 指标来自 11 个合成夹具，不是生产历史采样；上线 shadow 运行后才能得到真实 P90。

## New Problems
1. 中途 executor 迁移/gateway 错误导致旧宿主未提交工作区丢失；本报告内容已在新宿主按会话摘要重建并全部重测，无旧文件残留依赖。
2. `cmd/acp-remote` 既有单测 `TestEnvPairsForSessionTmpFallback` 在迁移后环境失败（`/tmp/.pi/agent/sessions/tmp` 与 `/tmp` 差异），与本 lane 修改无关，未改该测试；其余 `cmd/acp-remote` 测试通过、构建通过。
3. `internal/server` `TestRunRecordsTombstoneOnExit` 曾在并发负载下偶发失败一次，单独重跑与整包重跑均通过；未改动 orphan 逻辑。
4. 无其他新发现的仓库级故障；生产未触及。

## UNKNOWN
- 生产环境 zombie 的 `relay_no_session` 实时证明未接入，生产中该证据来源仍 UNKNOWN/待接。
- STREAM-DROP 真实网络中断下 raw stdout 补写可达性（远端已死时）未端到端验证；已记录 best-effort 与账本 items。
- 真实生产 session-git 快照目录键名/稀疏性未做生产扫描；仅隔离目录验证。
- 真实 P90 survival / 生产 false-kill 数需 shadow 实跑后统计；本报告仅合成验收。
