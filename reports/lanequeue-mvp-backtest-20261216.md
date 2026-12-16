# Lane 队列一期 MVP beta 内回测与验收补测（2026-12-16）

- 分支：`fix/lanequeue-mvp-backtest-20261216`
- 基线：`beta` @ `f8607c239a766ecbda765b0547366aa4c2efb828`（含 `86a7669d...`，MVP `2e8a0af` 为其祖先）
- Marker：`LANEQUEUE-MVP-BACKTEST-0925-DONE`
- Lane：`lane-lanequeue0925`
- 状态：代码/测试完成，分支已推送（不合并 `beta`、不推 `main`、不部署/不重启/不改生产配置）

## Gate0 / 隔离

- 执行器主机名 `c7f73a69c8ba`（12 位 hex，**未**仅凭主机名判定沙箱）；正面核验 `/work` 存在且可写。
- 磁盘预检：`df` 可用约 `107G`（>= 20G）。
- 隔离目录：仓库 `/tmp/lane-lanequeue0925/repo`（仅单分支 `beta` clone 后本地建分支）；所有临时文件、日志、Go 构建输出都在 `/tmp/lane-lanequeue0925/` 下。
- 凭据：通过 capability broker（`cred-git-helper`）访问远端，未匿名 clone 私仓，未读取/打印真实密钥值；未使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对。

## 基线现状核查

- 远端 `beta` 头 `f8607c239a766ecbda765b0547366aa4c2efb828`；`git merge-base --is-ancestor 2e8a0af beta` 为真，MVP 已在 `beta`。
- 远端存在 `fix/bridge-lane-queue-mvp-20261216 @ 2e8a0af...` 与 `fix/bridge-lane-queue-internal-20261216 @ 0cbf0ab...`；任务前提中的 `feat/bridge-lane-queue-mvp-20261216` 在远端不存在（见「新问题」）。
- 基线定向测试（改动前）通过：`internal/lanequeue` 1.005s、`cmd/bridge` 26.709s、`internal/dash` 12.353s，均 `ok`。

## 发现与修复

### 1. 已修复：pause 开关缺失（验收项 3）

基线 `internal/lanequeue`、`cmd/bridge/laneq.go`、dash 均没有 pause 能力，无法满足“pause 后不再派发”。本分支修复：

- `store.go`：`meta` 表持久化 `paused`/`pause_reason`/`pause_updated_ms`；新增 `PauseStatus`/`IsPaused`/`Pause`/`Resume`，写 `__lanequeue__` 的 `paused`/`resumed` 审计事件；`Stats` 与只读 `ReadView` 带 pause 状态；`ClaimNext`/`ClaimTicket` 在事务内加 `NOT EXISTS(meta.paused='1')` 守卫，即使调用方绕过 Engine 也不能在 pause 后 claim。
- `dispatcher.go`：`Engine.Tick` 先执行过期/僵尸回收，再检查 pause；暂停时直接返回 `Paused=true` 且不 claim/不 dispatch；批内每次后续 claim 前复查 pause（不中断已在途 Dispatch）。
- `cmd/bridge/laneq.go`：新增 `bridge laneq pause` / `resume`（`-pause-reason`/`-resume-reason`、`-json`），`list` 显示 pause 状态，`serve` 输出 `paused=`。
- `internal/dash/page.go`：lane 队列面板显示 `PAUSED` 并置 warn。
- `docs/lane-queue-mvp-20261216.md`：补充 pause/resume 用法与语义。

### 2. 设计要素偏差（未在 beta 实现，列入新问题）

任务前提中的 `target13 / 硬顶18 / 下限8`、done 事件补位 `rate=30s`、护栏内移（100MB 内存门/网关探针/僵尸20min）、`sha1(repo+branch)` 自动幂等键、retry/resume-fix + 审计，在 `beta` 的 `internal/lanequeue`/CLI/dash 中不存在。当前 MVP 实际只有：

- 动态容量源（`RouterCapacity` 读取 router 健康快照 `FreeSessions`，扣除 `colab-inflight.json` 预留）；
- 队列深度 `max_depth=26`（2×目标13）与硬顶512（深度，不是会话槽位硬顶）；
- `dispatch_id` 由调用方提供并做 UNIQUE/账本幂等（不自动计算 `sha1(repo+branch)`）；
- `dispatched-ttl` 默认 45m 转 `unknown`（不是 20min 僵尸回收）；
- 显式 `complete` 收敛（没有 receipt 自动回调和 retry/resume-fix）。

因此验收项 1/2/4/5 的测试是在现有 seam 上做验收级模拟（容量快照模拟 target13/hard18，`sha1(repo+branch)` 作为 `dispatch_id` 并发入队，20m `DispatchedTTL` 模拟僵尸窗口）；没有伪造不存在的控制面槽位策略。

## 新增验收级测试

新增 `internal/lanequeue/acceptance_test.go`：

| 验收项 | 测试 | 覆盖点 |
| --- | --- | --- |
| 1. 结算后 1 分钟内补位 | `TestAcceptanceRefillAfterSettlementWithinOneMinute` | `Complete` 释放槽位后下一次 3s tick 派发下一条；断言补位时延 <= 60s |
| 2. 双派零发生 | `TestAcceptanceSameIdempotencyKeyConcurrentEnqueueNoDoubleDispatch` | 两个 Store 句柄模拟双进程，24 并发用同一 `sha1(repo+branch)` enqueue；仅 1 条非 dedup、1 条 `enqueued` 事件、1 次 Dispatch；派发后重复 key 仍 dedup |
| 3. pause 后不再派发 | `TestAcceptancePauseBlocksDispatchAndResumeRollsBack` | pause 后 `ClaimTicket`/`ClaimNext` 均返回 nil，连续 tick 不派发、票据保持 queued/attempts=0；`ReadView`/stats 显示 paused；resume 回滚后恢复派发；审计事件含 `paused`/`resumed` |
| 4. 槽位硬顶不超 | `TestAcceptanceSlotHardCapNotExceeded`（`target13`/`hard18` 子测试） | 30 条积压 + 容量快照 13/18，单 tick 最多派发 13/18，其余 queued 且 attempts=0，inflight 预留数等于派发数 |
| 5. 僵尸释放槽位 | `TestAcceptanceZombieReleasesSlot` | 20m 窗口前不回收；21m 回收为 `unknown`（不自动重试）并释放槽位派发下一条；后续 tick 不再派发 A |

补充测试了 pause 的 store 层 claim 守卫和审计事件；CLI 冒烟验证 `enqueue -> pause -> list -json -> resume -> list`。

## 测试命令与结果

### 验收测试（新增）

```bash
go test -count=1 -run 'TestAcceptance' -v ./internal/lanequeue
```

结果：全部 PASS（`TestAcceptanceSameIdempotencyKeyConcurrentEnqueueNoDoubleDispatch` 0.07s、`TestAcceptanceRefillAfterSettlementWithinOneMinute` 0.05s、`TestAcceptancePauseBlocksDispatchAndResumeRollsBack` 0.04s、`TestAcceptanceSlotHardCapNotExceeded/target13` 0.09s、`TestAcceptanceSlotHardCapNotExceeded/hard18` 0.10s、`TestAcceptanceZombieReleasesSlot` 0.04s）。

### 定向回归

```bash
go test -count=1 ./internal/lanequeue ./internal/dash ./cmd/bridge
```

结果：`internal/lanequeue` 2.442s、`internal/dash` 11.654s、`cmd/bridge` 26.080s，均 `ok`。

### 全量回归

```bash
go test -count=1 ./...
```

结果：见 `/tmp/lane-lanequeue0925/final-go-test-all.log`（最终 `rc` 见 `/tmp/lane-lanequeue0925/final-go-test-all.rc`）；全部包 PASS，`ALL_RC=0`。摘要（全部测试包 `ok`）：

```text
ok  	github.com/stickland1101/bridge/cmd/a2a-server	0.152s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	82.956s
ok  	github.com/stickland1101/bridge/cmd/bridge	25.233s
ok  	github.com/stickland1101/bridge/cmd/cred-key	2.540s
ok  	github.com/stickland1101/bridge/cmd/cred-lease	0.054s
ok  	github.com/stickland1101/bridge/cmd/wscheck	0.024s
ok  	github.com/stickland1101/bridge/internal/a2a	0.066s
ok  	github.com/stickland1101/bridge/internal/a2aacp	0.030s
ok  	github.com/stickland1101/bridge/internal/a2aserver	0.225s
ok  	github.com/stickland1101/bridge/internal/agentenv	0.004s
ok  	github.com/stickland1101/bridge/internal/agents	0.106s
ok  	github.com/stickland1101/bridge/internal/archive	0.064s
ok  	github.com/stickland1101/bridge/internal/artifact	0.582s
ok  	github.com/stickland1101/bridge/internal/auth	0.004s
ok  	github.com/stickland1101/bridge/internal/branchcleanup	0.367s
ok  	github.com/stickland1101/bridge/internal/client	3.454s
ok  	github.com/stickland1101/bridge/internal/config	0.005s
ok  	github.com/stickland1101/bridge/internal/credbroker	48.475s
ok  	github.com/stickland1101/bridge/internal/credgate	0.027s
ok  	github.com/stickland1101/bridge/internal/credtools	0.103s
ok  	github.com/stickland1101/bridge/internal/dash	9.483s
ok  	github.com/stickland1101/bridge/internal/dispatch	0.076s
ok  	github.com/stickland1101/bridge/internal/docbundle	0.011s
ok  	github.com/stickland1101/bridge/internal/enroll	0.007s
ok  	github.com/stickland1101/bridge/internal/execstate	1.688s
ok  	github.com/stickland1101/bridge/internal/executor	0.055s
ok  	github.com/stickland1101/bridge/internal/executorlink	0.120s
ok  	github.com/stickland1101/bridge/internal/fsinfo	0.009s
ok  	github.com/stickland1101/bridge/internal/fslock	0.045s
ok  	github.com/stickland1101/bridge/internal/keepersnap	0.024s
ok  	github.com/stickland1101/bridge/internal/lanequeue	0.825s
ok  	github.com/stickland1101/bridge/internal/logx	0.005s
ok  	github.com/stickland1101/bridge/internal/mcpbridge	0.101s
ok  	github.com/stickland1101/bridge/internal/mcpregistry	0.010s
ok  	github.com/stickland1101/bridge/internal/memtune	0.003s
ok  	github.com/stickland1101/bridge/internal/metrics	0.004s
ok  	github.com/stickland1101/bridge/internal/mode	0.004s
ok  	github.com/stickland1101/bridge/internal/pathmap	0.004s
ok  	github.com/stickland1101/bridge/internal/pathrewrite	0.008s
ok  	github.com/stickland1101/bridge/internal/piauth	0.138s
ok  	github.com/stickland1101/bridge/internal/placement	0.362s
ok  	github.com/stickland1101/bridge/internal/preflight	18.971s
ok  	github.com/stickland1101/bridge/internal/procsample	0.010s
ok  	github.com/stickland1101/bridge/internal/procutil	0.048s
ok  	github.com/stickland1101/bridge/internal/proto	0.004s
ok  	github.com/stickland1101/bridge/internal/relay	1.548s
ok  	github.com/stickland1101/bridge/internal/relayctl	0.044s
ok  	github.com/stickland1101/bridge/internal/remotepath	0.003s
ok  	github.com/stickland1101/bridge/internal/router	7.601s
ok  	github.com/stickland1101/bridge/internal/sched	3.840s
ok  	github.com/stickland1101/bridge/internal/server	32.113s
ok  	github.com/stickland1101/bridge/internal/session	0.020s
ok  	github.com/stickland1101/bridge/internal/sessionclient	10.947s
ok  	github.com/stickland1101/bridge/internal/sessionfile	0.068s
ok  	github.com/stickland1101/bridge/internal/sessionlog	0.426s
ok  	github.com/stickland1101/bridge/internal/sessiontmp	0.016s
ok  	github.com/stickland1101/bridge/internal/skills	0.087s
ok  	github.com/stickland1101/bridge/internal/sysprobe	0.017s
ok  	github.com/stickland1101/bridge/internal/tasklog	0.013s
ok  	github.com/stickland1101/bridge/internal/taskqueue	0.291s
ok  	github.com/stickland1101/bridge/internal/tunnel	5.681s
ok  	github.com/stickland1101/bridge/internal/v1ref	0.246s
ok  	github.com/stickland1101/bridge/test/a2a	9.577s
ALL_RC=0  # 63 ok, 8 [no test files], 0 FAIL
```

### 构建与 CLI 冒烟

```bash
CGO_ENABLED=0 go build -o /tmp/lane-lanequeue0925/bridge ./cmd/bridge
```

冒烟结果：`enqueue` 成功创建 1 条 queued；`pause -pause-reason 'backtest pause'` 输出 `paused=true`，`list -json` 显示 `paused=true`、`pause_reason=backtest pause`；`resume` 后 `list` 显示 `paused: false`。

## 部署后线上回测清单（仅清单，本 lane 未部署）

1. **补位时延**：线上跑 `bridge laneq serve`（3s tick）；用一条可观测任务执行 `complete`/真实回执后，检查下一条 queued 的 `dispatched_at_ms - settlement_ms`，目标 <= 60s（若线上按设计 30s rate 则记录实际并核对）。观察 dash lane 队列 queued 数下降、router session 数上升。
2. **双派检查**：并发提交同一 `dispatch_id`（线上按 `sha1(repo+branch)` 生成）至少 10 次；核对队列仅 1 张票、`events` 仅 1 条 `enqueued`/`dispatched`、dispatch 账本无 duplicate、执行端仅 1 个 session。抽查 `unknown` 不自动重试。
3. **槽位对账**：对照 dash/router 的 `Sessions`/`MaxSessions`、`colab-inflight.json` 预留、lane 队列 `dispatched` 与 `queued`；在积压时确认单 tick 派发数不超过容量快照，且配置侧实际硬顶（若执行端 max sessions > 18，需要额外策略确认，见「新问题」）。同时核对 `pause` 前后状态。
4. **pause 回滚**：`bridge laneq pause -pause-reason ...` 后连续观察多个 tick：`dispatched` 不增加、queued 票据 attempts 不变；在途 session 可完成；`bridge laneq resume` 后下一 tick 恢复派发，`events(__lanequeue__)` 有 `paused`/`resumed` 审计。dash 显示 PAUSED 告警。
5. **僵尸/异常**：模拟执行端失联超过配置窗口（当前 `-dispatched-ttl` 默认 45m；若要 20m 需显式传参），确认转 `unknown`、不自动重试、释放预留槽位；核对 `dispatched` 与实际 session 数不漂移；`429` 后按 `Retry-After` 退避、5xx/超时进 `unknown`、连接拒绝可重试。
6. **回滚演练**：保留 `pause` 作为应急开关；记录 SQLite WAL 文件与备份，验证 `serve` 单实例锁（第二实例退出）以及 dash 只读视图不修改队列。

## 未覆盖项

- 未部署 beta、未重启服务、未修改生产配置；线上真实网关/执行端 HTTP 派发未端到端验证（测试用 fake Dispatcher/Capacity 与 CLI 冒烟）。
- 未实现控制面 `target13 / hard18 / floor8`、done 事件 30s 补位、护栏内移（100MB 内存门/网关探针/20min 僵尸）、`sha1(repo+branch)` 自动键、retry/resume-fix + 审计；这些属于后续设计/实现工作，不应按已交付宣称。
- 并发双派测试使用同一进程内两个 Store 句柄模拟双进程（真实 SQLite WAL 跨进程未在控制面实际部署中跑 soak）；未做长时间高并发/磁盘满/进程崩溃恢复 soak。
- `unknown` 票据的人工核对/重新入队流程、receipt/session 自动回调接线、`bridge branch cleanup` 的合并后清理均未在本次覆盖。
- 未验证 dash 前端浏览器实际渲染 PAUSED（仅编译/测试与 JSON stats）。

## 新问题

1. **设计要素与 beta 实现不一致（重要）**：任务书描述的 executor-lane-queue 设计（槽位 target13/硬顶18/下限8、done 事件 30s 补位、护栏内移 100MB/网关探针/20min 僵尸、`sha1(repo+branch)` 自动幂等键、retry/resume-fix + 审计）在 `beta` 的 `internal/lanequeue`、CLI、dash 中不存在；现有 MVP 是动态 router 容量 + max_depth26/512 + 调用方 dispatch_id 幂等 + 默认 45m dispatched-ttl + 手工 complete。影响：线上若按“硬顶18/20min 僵尸”预期运行会出现偏差（槽位硬顶依赖执行端 max sessions，僵尸窗口默认 45m）。建议：另开设计/实现 lane 补齐，或在部署时显式配置/确认容量与 TTL 并调整验收口径。
2. **分支前提不一致**：远端不存在 `feat/bridge-lane-queue-mvp-20261216`；实际存在 `fix/bridge-lane-queue-mvp-20261216 @ 2e8a0af...` 与 `fix/bridge-lane-queue-internal-20261216 @ 0cbf0ab...`。影响：按旧分支名查找/合入会失败；本 lane 已基于 `beta` 工作，未改其他分支。
3. **本会话没有 `lane_notify` MCP 工具，无法投递控制面收件箱**：当前 harness 工具面只有文件/命令工具，无 `mcp__codeg_mcp__lane_notify`；`HOME=/tmp`，控制面 `/home/collin/.local/state/bridge/lane-inbox` 不存在。影响：控制面收件箱缺少本 lane 的 done 事件；按 `docs/lane-notify-inbox.md` 的降级约定，已用仓内同一 `lane_notify()` 实现在隔离 HOME 下写本地留痕 `/tmp/lane-lanequeue0925/home/.local/state/bridge/lane-inbox/lane-lanequeue0925/1-done-20261216T021014Z.json`（`seq=1`、`kind=done`、marker `LANEQUEUE-MVP-BACKTEST-0925-DONE`），不冒充控制面投递；分支、提交、本报告与远端头仍可交叉核验。建议恢复 MCP wrapper/secret 或提供不依赖 MCP 的事件转发通道。
4. **无其他新发现问题**：本次 pause 缺失已在本分支修复并加回归；未发现其他阻塞性缺陷。

## 交付与远端复核

- 仅推送分支 `fix/lanequeue-mvp-backtest-20261216`，未合入/推送 `beta`、未推 `main`，未部署、未重启服务、未改生产配置。
- 代码/测试提交：`1310531aee67200ad66c565f70857f182ac3d41c`。推送后 `git ls-remote <capability-url> refs/heads/fix/lanequeue-mvp-backtest-20261216` 返回 `1310531aee67200ad66c565f70857f182ac3d41c`，与本地 HEAD 一致。
- 本报告修订提交位于代码/测试提交之上，最终远端头以 `ls-remote` 复核结果为准。
- 未执行 merge/branch cleanup；本分支基于 `beta` @ `f8607c239a766ecbda765b0547366aa4c2efb828`，工作期间远端 `beta` 前进到 `503225c3ab694437c4c409d81260d12ab3f043c8`（未 rebase，合入前由 keeper 按常规 rebase/merge）。
- lane 通知降级：本会话无 `lane_notify` MCP 工具；已写隔离 HOME 本地留痕（`1-done-20261216T021014Z.json`，见「新问题」3），未冒充控制面收件箱投递。
