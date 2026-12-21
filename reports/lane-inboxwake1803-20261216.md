# lane-inboxwake1803: keeper inbox wake v3 合入 beta 解冲突

- Marker: `KEEPER-INBOX-WAKE-V3-1803-DONE`
- Lane: `lane-inboxwake1803`
- Branch: `fix/keeper-inbox-wake-v3-20261216`
- Base: `beta` @ `5e7daa3`（任务指定基线）
- Source: `fix/keeper-inbox-wake-integration-v2-20261216` @ `ddb06e3`
- Integration head（本报告提交前）: `6e12dd1`
- Scope: 只改 bridge 仓；不部署、不重启、不改配置；未触碰 colab-lab。

## 背景

`fix/keeper-inbox-wake-integration-v2-20261216` @ `ddb06e3` 在 merge 批 32
因 `cmd/bridge/main.go` 与 beta 冲突被跳过。本 lane 以 beta 为基重新合入，
保留 beta 现有 `main.go` 结构与 inbox wake 功能两者。

## 隔离与前置检查

- Gate0：hostname 为 12 位 hex，但已正面核实 `/work` 存在且可写；
  `df -h /work` 显示可用约 107G（> 20G），未触发 BLOCKED。
- 隔离目录：`/tmp/lane-inboxwake1803/`，含 `repo/` 克隆与 `tmp/` TMPDIR。
- 未在共享 `/work/bridge` checkout 上直接修改；`/work/bridge` 无 `.git`，
  按已实证 fallback 在隔离目录经 `cred-git-helper` 克隆 bridge。
- 克隆时 `origin/beta` 为 `5e7daa3`；随后 `ls-remote` 显示 beta 已前进到
  `1977153`（含 gitrelay 等无关变更）。本 lane 按任务指定基线
  `5e7daa3` 集成，未 rebase 到新 beta，以避免引入无关变更。

## 合入方式

在 `fix/keeper-inbox-wake-v3-20261216` 上按序 cherry-pick：

1. `3c896c9` laneinbox：轮询、持久化水位、防抖唤醒（stage 1/3）
2. `5b9b572` lanequeue：inbox wake 标记 refill trigger、tick fail-open（stage 2/3）
3. `c5c08df` laneq/dash：CLI 与 keeper 端点（stage 3/3）
4. `ddb06e3` docs：lane-inboxwake1503 结算报告

除 `cmd/bridge/main.go` 外无冲突。

## 冲突解法

冲突仅在 `cmd/bridge/main.go` 的 usage 文本块：

- 保留 beta 的 `bridge db` 行（含 `cred-events|cred-denials|prune-cred-events`
  及“统一 DB”描述），不采用旧分支的 phase 1 旧文案。
- 保留 inbox wake 的 `bridge laneq ... serve|inbox-wake ...` 用法行。

证据：`git diff beta..HEAD -- cmd/bridge/main.go` 仅有一行变化
（laneq usage 增加 `inbox-wake`），beta 的 db 行原样保留。

## 功能保留证据（wake hook 触发路径）

1. `bridge laneq serve` 构造 `lanequeue.Engine` 时注入
   `InboxWake: laneqInboxWatcher(inboxRoot, inboxWatermark, inboxDebounce)`
   （`cmd/bridge/laneq.go:448`）。
2. `Engine.Tick` 在 `ClaimRefillTrigger` 之前调用
   `e.pollInboxWake(ctx, &res)`（`internal/lanequeue/dispatcher.go:622`）。
3. `pollInboxWake` 调用 `Watcher.Poll()`；`batch.Woken` 时记录
   `InboxWakeEvents/InboxWakeLanes` 并调用
   `Store.RequestRefill(ctx, detail)`（`dispatcher.go:893-917`）。
4. `Store.RequestRefill` 原子地标记 pending refill 并写审计事件
   `inbox_wake_refill_requested`（`internal/lanequeue/control.go:363-383`）。
5. 同一 tick 随后的 `ClaimRefillTrigger` 消费 pending trigger（受 refill
   速率保护），触发补位派发（`dispatcher.go:651`）。
6. 查询面：`GET /api/keeper/inbox-wake` ->
   `handleKeeperInboxWake` 返回只读 `laneinbox.Status`（`internal/dash/dash.go:1220`,
   `internal/dash/keeper.go:44`）；CLI `bridge laneq inbox-wake [-poll] [-json]`
   默认 Peek、不推进水位。

## 验收覆盖

| 验收项 | 测试 |
|---|---|
| 新 seq 防抖后触发唤醒 | `TestPollNewSeqTriggersAfterDebounce` |
| burst 合并 | `TestPollDebounceCoalescesBurst` |
| 重启不重放 / pending 防抖跨重启 | `TestRestartWatermarkNoReplay`、`TestPendingDebounceSurvivesProcessRestart` |
| 目录缺失 fail-open | `TestPollMissingDirectoryFailOpen`、`TestEngineInboxWakeMissingDirStillDispatches` |
| 唤醒触发 refill 派发 | `TestEngineInboxWakeRefillDispatches`、`TestStoreRequestRefill` |
| Peek 不消费 | `TestPeekDoesNotConsume` |
| keeper 端点 | `TestKeeperInboxWakeEndpoint` |

## 测试结果

在 `/tmp/lane-inboxwake1803/repo`（go1.27.5）：

```
go build ./...                                             # pass
go test ./internal/laneinbox ./internal/lanequeue ./internal/dash ./cmd/bridge
# ok laneinbox 0.016s / lanequeue 1.704s / dash 9.581s / cmd/bridge 31.094s
go vet ./internal/laneinbox ./internal/lanequeue ./internal/dash ./cmd/bridge  # pass
gofmt -l <changed go files>                                 # clean
```

定向复核：

```
go test ./internal/lanequeue -run 'InboxWake|RequestRefill' -v
# PASS TestEngineInboxWakeMissingDirStillDispatches
# PASS TestEngineInboxWakeRefillDispatches
# PASS TestStoreRequestRefill
go test ./internal/dash -run KeeperInboxWake -v
# PASS TestKeeperInboxWakeEndpoint
```

## 新问题

无。

## 结算

- 只推 `fix/keeper-inbox-wake-v3-20261216`，不推 beta、不直推 main。
- 分支已推后，最终 head 以 `lane_notify done` 与 `ls-remote` 复核为准。
- Marker：`KEEPER-INBOX-WAKE-V3-1803-DONE`。
- 合入 beta/部署后回测归 keeper/supervisor；本 lane 不部署、不重启、不改配置。
