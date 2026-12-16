# lane-inboxwake1503: 内建 lane-inbox done/blocked 唤醒信号

- Marker: `KEEPER-INBOX-WAKE-V2-DONE`
- Lane: `lane-inboxwake1503`
- Branch: `fix/keeper-inbox-wake-integration-v2-20261216`
- Base: `origin/beta` 现场 `6e16ead`（派发书写 a7e1e60；以现场为准，分支基于 6e16ead）
- Scope: 只改 bridge 仓；不部署、不重启、不改配置；未触碰 colab-lab。

## 背景与续跑

前序 lane 因上游 429/模型下线中断，分支已推 WIP stage 1–2
（`3c896c9` laneinbox 轮询+水位+防抖，`5b9b572` lanequeue refill 触发）。
本次续跑在隔离 checkout `/tmp/lane-lane-inboxwake1503/repo` 的同一分支上
补齐 stage 3（CLI/keeper 端点）并完成验收，不重做已完成部分。

## 审计：beta 现有 lanequeue/inbox 代码

- `deploy/lane_inbox.py` 是外部读者脚本；`keepersnap` 只聚合 inbox 计数/新鲜度；
  `internal/sched/plateau.go` 的 wake token bucket 是资源准入，不是通知队列。
- 已在线的 `lanequeue` refill 机制（`Complete` → `markRefillPendingTx` →
  `ClaimRefillTrigger`）正好是可复用的缺口接缝，无需另造队列。
- 结论：已有实现只读/外挂，没有内建水位、防抖、可查状态。本 lane 只补这块：
  `internal/laneinbox` 新包 + `lanequeue` 接缝 + CLI/dash 查询，不重复实现。

## 实现

1. `internal/laneinbox/laneinbox.go`
   - 扫描 `<root>/<lane>/<seq>-<kind>-<ts>.json`，kind 以文件名为准。
   - 只对 `done`/`blocked` 发唤醒；`start`/`milestone` 静默推进水位。
   - 首次无可用水位文件时 baseline 到当前 max seq，不重放历史。
   - 每 lane 水位 + pending 事件/防抖时间戳原子落盘（tmp+rename, 0600）。
   - 防抖默认 60s quiet window，`MaxWait` 封顶；多次 one-shot 调用/重启
     沿用同一防抖时钟。
   - fail-open：目录缺失、水位损坏、落盘失败只进 `Status.Errors`，`Poll`
     不返回错误、不阻塞派发。
   - `Peek` 只读：不写文件、不推进水位，供 keeper 高频查询。
2. `internal/lanequeue`
   - `Engine.InboxWake` 每 tick Poll 一次；唤醒 batch 通过
     `Store.RequestRefill` 标记 pending refill（仍受 `ClaimRefillTrigger`
     速率保护），并写审计事件 `inbox_wake_refill_requested`。
   - 错误按“变化才报”进 `TickResult.Errors`；inbox 缺失/损坏绝不中止 tick。
3. `cmd/bridge`
   - `laneq serve` 新增 `-inbox-root`（空=关闭）、`-inbox-watermark`、
     `-inbox-debounce`。
   - `bridge laneq inbox-wake [-poll] [-json]`：默认只读 Peek；`-poll`
     执行一次 Poll 并落盘水位。
4. `internal/dash`
   - `GET /api/keeper/inbox-wake` 返回 `laneinbox.Status`（水位、每 lane
     max/pending、最近事件、pending、last poll/wake、errors）。只接受 GET，
     目录缺失仍 200（fail-open）。路径优先级：显式 `InboxWake` >
     `KeeperSnapshot.InboxPath` > 默认状态目录。

## 验收覆盖

| 验收项 | 测试 |
|---|---|
| 新 seq 触发（防抖到期才唤醒） | `TestPollNewSeqTriggersAfterDebounce` |
| 防抖合并 burst（多 lane/多事件一次 batch） | `TestPollDebounceCoalescesBurst` |
| 重启水位不重放 | `TestRestartWatermarkNoReplay`、`TestPendingDebounceSurvivesProcessRestart` |
| 目录缺失 fail-open | `TestPollMissingDirectoryFailOpen`、`TestEngineInboxWakeMissingDirStillDispatches` |
| 唤醒触发 refill 派发 | `TestEngineInboxWakeRefillDispatches`、`TestStoreRequestRefill` |
| Peek 不消费唤醒 | `TestPeekDoesNotConsume` |
| keeper 端点（鉴权/字段/不写盘/缺目录降级） | `TestKeeperInboxWakeEndpoint` |

## 测试结果

在 `/tmp/lane-lane-inboxwake1503/repo`（go1.27.5）:

```
go build ./...                                             # pass
go test ./internal/laneinbox ./internal/lanequeue ./internal/dash ./cmd/bridge
# ok laneinbox 0.037s / lanequeue 1.435s / dash 9.002s / cmd/bridge 31.218s
go vet ./internal/laneinbox ./internal/dash ./cmd/bridge    # pass
gofmt -l <changed files>                                    # clean
```

## 新问题

无。

## 结算

- 分支已推 `origin`，head 见 `lane_notify done` 与 `ls-remote` 复核。
- 合入 beta/部署后回测归 keeper/supervisor；本 lane 不部署、不重启、不改配置。
