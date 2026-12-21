# Bridge beta 批22合入结算报告（MERGE-BRIDGE-BETA-221433-DONE）

- lane_id: `lane-mergebridge221433`
- 目标分支: `beta`
- marker: `MERGE-BRIDGE-BETA-221433-DONE`
- 合并前基线 beta: `9e0e278480940fb6927977c3c723f73d8aa3f028`（本 lane `ls-remote` 实测；已由任务时点 `b79f2d5` 经批21推进至此，以最新 beta 为基线）
- 合入后 HEAD（报告提交前）: `e536fc0dc2408f2094ef18c0cba78d6de2d2ff4a`
- 隔离 worktree: `/tmp/lane-mergebridge221433/wt-mergebridge221433`（本地分支 `lane-mergebridge221433-beta`，附唯一后缀）
- 会话临时目录: `/tmp/lane-mergebridge221433/`
- 约束: 只合入/推送 `beta` 一次，非 force，不直推 `main`，不部署/重启/改配置

## Gate0

- hostname: `cc61fe157537`（12 位 hex，未单独作为沙箱证明；非控制面 `hcss-ecs-47d5`）
- 正面核验: `/work` 与 `/work/bridge` 存在且可写；`origin` 为 capability broker URL
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（目标仓 `stickland1101/bridge`），`ls-remote` 可达
- 磁盘预检: `df` 可用约 106G（>= 20G），未拒绝
- 凭据: 走 capability broker，未匿名 clone 私仓，未读取/打印密钥值
- 抓取方式: 显式分支 fetch（`beta`、两支源分支）；未使用 `--no-filter` / `--unshallow` / `--find-object`，未做批量 blob 比对；分支核查只用 `ls-remote` + 本地对象

## 分支核查与合并

合并前逐支 `ls-remote` 核实远端头均与任务指定短 sha 一致，并以 `git merge-base --is-ancestor` 判定对最新 beta（`9e0e278`）的祖先关系；两支 merge-base 均为 `faf48f5eab15dfba517d26efcf10fd9574d11d06`。按任务顺序逐支 merge：

| # | 源分支 | 远端头 | 合并前 beta 祖先判定 | 处置 |
|---|---|---|---|---|
| 1 | `fix/double-heartbeat-20261216` | `227ee6a52cb44d637adffe1e43e02f7cc45e36fc` | NOT_ANCESTOR | **冲突跳过**（已 `merge --abort`，未强解） |
| 2 | `fix/cross-executor-mailbox-20261216` | `1ac3dd120602e8ba19e02c4f0dda1ab3b1a100d9` | NOT_ANCESTOR | 无冲突合入，merge commit `e536fc0` |

### 第 1 支冲突详情（双心跳 vs beta 已合入 envsep lanequeue）

`git merge 227ee6a` 自动合并失败，唯一 `UU` 文件 `internal/lanequeue/store.go`，4 处 content 冲突（标记行约 48 / 178 / 433 / 826）：

- 常量块：beta HEAD 的 backtest 深度配额常量（`DefaultMaxBacktestDepth` 等）vs 该支的 `DefaultProgressHeartbeatTTL`
- `Ticket` 结构体：beta 的 env-tier/lane 隔离字段（`EnvTier/LaneID/SessionTmp/MaxMemMB/MaxCPUPct/MaxDiskMB/MaxRuntimeS`）vs 该支的双心跳字段（`ClaimToken/LeaseHeartbeatAtMS/LeaseExpiresAtMS/ProgressHeartbeatAtMS/ProgressExpiresAtMS` 及 `LeaseHeartbeatMS/ProgressHeartbeatMS` 类型）
- schema 版本：beta 注释/值 env-tier v3 vs 该支 lanequeue schema `2`
- `ticketCols` / `scanTicket`：列集与扫描目标互斥（自动合并区已互相掺入对方列名，须人工 union 后才可成立）

按规则已 `merge --abort` 回到 `9e0e278`，未保留冲突现场、未改冲突内容、未强行解决；`lane_notify` milestone（seq 2）已上报现象/证据/影响/建议。冲突现场副本曾存会话目录 `/tmp/lane-mergebridge221433/conflict-heartbeat-lanequeue-store.go.txt`（不随仓库交付）。

### bridgedb schema 版本对接核对

- 第 2 支 mailbox 在 beta（bridgedb schema v1）上干净落地为 v2：`schemaV2`（mailbox 六表）+ migration `{Version:2, Name:"cross_executor_mailbox_v1"}` + `CurrentSchemaVersion=2`，无冲突。
- 第 1 支 heartbeat 同样自称 bridgedb schema v2（`double_heartbeat_lane_claim`，lane_queue 加列）且 lanequeue schema `2`。两支同名 `schemaV2`/同 version 2 但 SQL 不同，不能同为 v2。
- 因第 1 支已因 lanequeue 冲突跳过，本批 beta 以 mailbox v2 为准，当前 `go build`+测试全过，不存在同版双名共存。

## 验收与回测

环境：`go version go1.27.5 linux/amd64`；工作树为上述隔离 worktree，基线 HEAD `e536fc0`（含 mailbox 合入、不含 heartbeat）。

```text
go build ./...                                        -> exit 0
go test ./internal/mailbox/ ./internal/bridgedb/ ./internal/lanequeue/
  ok  github.com/stickland1101/bridge/internal/mailbox    0.542s
  ok  github.com/stickland1101/bridge/internal/bridgedb   1.262s
  ok  github.com/stickland1101/bridge/internal/lanequeue  0.830s
TEST_EXIT=0
```

说明：`internal/lanequeue` 为合入后 beta 版本回归测试（heartbeat 相关 `TestLaneDoubleHeartbeatExpirySemantics` 等随第 1 支未合入，见「新问题」）。

## 推送与合入后核验

- push 前再次 `ls-remote` + `fetch origin beta` 复核远端仍为 `9e0e278`；随后单次非 force push `HEAD:refs/heads/beta`（本报告 docs-only commit 随同一次 push，未推 `main`）。
- push 后以 `ls-remote` 核验 beta 新头与本地 HEAD 一致，并复核祖先关系：`1ac3dd1` IN beta；`227ee6a` OUT beta（冲突跳过）。逐项结果见结算消息 / `lane_notify done`。
- push 后对已合入源分支 `fix/cross-executor-mailbox-20261216` 尝试删除一次；403/无删除权限记 PENDING 不重试（结果见结算消息）。未合入的 `fix/double-heartbeat-20261216` 不尝试删除，保留远端待后续 rebase。

## 新问题

1. **双心跳支与 beta envsep lanequeue 冲突未合入（需后续处理）**：
   `fix/double-heartbeat-20261216@227ee6a` 与 beta 在 `internal/lanequeue/store.go` 4 处 content 冲突
   （常量、`Ticket` 字段、schema 版本、`ticketCols/scanTicket`）。影响：bridgedb schema v2 双心跳分离
   （lease/progress heartbeat）与 lanequeue schema2 未进入 beta；`internal/lanequeue` 仍为 envsep 版 Ticket。
   建议 executor：后续 lane 在最新 beta（含本批 mailbox 后 bridgedb v2）上 rebase 该支，人工 union
   `Ticket` 两组字段、`ticketCols`/`scanTicket`、常量块；lanequeue schema 版本取 >当前 beta 值（冲突现场 beta 为 v3 口径，须核实现值后递增）；bridgedb 双心跳迁移改版本 3（名不变）、`CurrentSchemaVersion` 改 3，并同步更新 mailbox 侧硬编码断言（`internal/bridgedb/mailbox_migration_test.go` 中 `SchemaVersion != 2` / `migrations != 2` 等）。
2. **源分支删除权限（预期内）**：capability 可能无删 ref 权限（往批均为 HTTP 403）。已合入支 push 后只试删一次，403 记 `BRANCH-DELETE-PENDING` 移交控制面清理，不阻塞本 lane、不强删、不重试。
3. 除上述外，无其他新问题：mailbox 合入无冲突、build 与相关包测试全过。
