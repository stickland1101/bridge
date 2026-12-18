# laneq inflight 生命周期 + dispatch ledger owner/幂等（20261219）

分支：`fix/laneq-inflight-ledger-20261219`
基线：`origin/main = 9e5fba8`（开工时 `git ls-remote` 复核；任务期间 main 前进到 `3300bdce`，本路不 rebase、不 merge beta）
任务 marker：`LANEQ-INFLIGHT-LEDGER-DONE`
上游核查：6240 报告 `fix/lane-queue-verify-20261219@d314e62` 的 §5.2/§7.1/§7.2（只读单文件，未整树 checkout）
本路范围：inflight 预留生命周期 + dispatch ledger owner/幂等 + fail-closed 预检前置（低）。
不做：接收端（路 1）、自动结算检测（路 3）、deploy。

## 0. 基线与环境

```
$ git ls-remote origin main beta          # 开工时
9e5fba8638b73503afca37e5c48ae944168c5c5c  refs/heads/main
35d965a9c3f073bddbf36d887fa252b395a3c645  refs/heads/beta
```

- 从 `origin/main` 切分支，未基 `beta`、未 merge `beta`。
- 隔离 clone：`/tmp/lane-laneqinfl/work`；`GOCACHE=/tmp/lane-laneqinfl/gocache`；`go1.27.5 linux/amd64`。
- clone 经 broker `insteadOf` 改写（`code.stickland.top`），未改全局 git 配置。
- 未连接任何生产 codeg / 生产执行端点；未部署。

## 1. 代码定位（rg，不是整读）

改动前（基线 9e5fba8）：

| 位置 | 符号 |
| --- | --- |
| `internal/lanequeue/dispatcher.go:337-339` | `DefaultInflightTTL = 60s` |
| `internal/lanequeue/dispatcher.go:346-355` | `InflightState` / `InflightReserver` 接口 |
| `internal/lanequeue/dispatcher.go:445` | `RouterCapacity` free = `FreeSessions(h) - InflightCounts` |
| `internal/lanequeue/dispatcher.go:455-470` | `ReserveInflight` / `ReleaseInflight` |
| `internal/lanequeue/dispatcher.go:542` | `Engine.reserver()` |
| `internal/lanequeue/dispatcher.go:801` | tick 里 `ReserveInflight`（成功派发后不释放） |
| `internal/lanequeue/dispatcher.go:833` | 只有确定失败才 `ReleaseInflight` |
| `internal/lanequeue/dispatcher.go:~780` | `ClaimRequest{PID: os.Getpid()}` |
| `internal/dispatch/ledger.go:534` | `ClaimRequest`（PID 注释 HIB-WAKE-FIX） |
| `internal/dispatch/ledger.go:703` | `Claim`（内部调用 reap） |
| `internal/dispatch/ledger.go:730-733` | `Claim` → `reapStaleLocked` |
| `internal/dispatch/ledger.go:803-826` | `terminal()`（只认 receipt/abandoned） |
| `internal/dispatch/ledger.go:869-883` | `startedLiveAt`（PID 判活） |
| `internal/dispatch/ledger.go:883-919` | `reapStaleLocked`（补 `abandoned stale-owner pid=...`） |
| `internal/lanequeue/store.go:1763/1773` | `Complete` / `CompleteFenced`（不写 ledger 终结） |
| `internal/lanequeue/store.go:1936/2023` | `RecoverStale` / `RecoverStaleDispatched` |
| `internal/lanequeue/store.go:2097-2143` | `ledgerHasStarted` / `abandonLedger` / `noteDispatchUnknown` / `AbandonDispatch` |
| `internal/sched/colab_pool.go:38-80` | `InflightTTL=60s`、`inflightReservation{Expires,EstMB}`、v2 文件 |
| `internal/sched/colab_pool.go` | `InflightCounts`（只按 expires 过滤） |
| `cmd/bridge/laneq.go:426-480` | `laneqServe`：Open SQLite → 单实例锁 → `disp.Check()` fail-closed |
| `cmd/bridge/tasks.go:203-235` | `dispatchState`（receipt/abandoned/turn_end） |
| `internal/dispatch/receipt.go:253` | `TryWriteReceipt`（两阶段：收据文件 + ledger receipt 行） |

改动后新增/修改的关键位置：

| 位置 | 符号 |
| --- | --- |
| `internal/lanequeue/dispatcher.go:355-380` | `InflightBinder` / `InflightBinderReserver` / `InflightReconciler`（可选扩展接口） |
| `internal/lanequeue/dispatcher.go:451` | `FreeSlots` 用 `InflightCountsAt(..., h.Sessions)` |
| `internal/lanequeue/dispatcher.go:507-546` | `ReserveInflightFor` / `ReleaseInflightFor` / `InflightIDs` |
| `internal/lanequeue/dispatcher.go:856-900` | Claim 失败 fail-closed（requeue + break），按 id 预留 |
| `internal/lanequeue/dispatcher.go:1003-1040` | `releaseTerminalInflight`（终结释放单一入口）+ `terminalTicketState` |
| `internal/dispatch/ledger.go:65` | `KindSettled = "settled"` |
| `internal/dispatch/ledger.go:607-670` | `SettleRequest` + `Settle`（幂等终结记录） |
| `internal/dispatch/ledger.go:888-910` | `terminal()` 认 settled |
| `internal/dispatch/ledger.go:968-1010` | `acceptedOwner` + reap 跳过 accepted |
| `internal/lanequeue/store.go:1835-1846` | `CompleteFenced` 结算 + `recordEvent` |
| `internal/sched/colab_pool.go:43-60/178/299-420` | 预留 `id`/`base_sessions` + `effectiveInflightRes`、`ReserveInflightFor`、`ReleaseInflightFor`、`InflightIDs`、`InflightCountsAt` |
| `cmd/bridge/laneq.go:426-440` | `disp.Check()` 提到 `lanequeue.Open` 之前 |
| `cmd/bridge/tasks.go:206` | `dispatchState` 认 settled |

## 2. 验收先行：改前失败原文

新测试先在未修改的生产代码上跑（worktree `498d129` + 最终测试文件），原文：

```
--- FAIL: TestInflightReleasedOnCompleteStaticHealth (0.07s)
    inflight_ledger_repro_test.go:196: complete A 后应立即补位 C：dispatched=[d-b d-a] free_slots=0 attempted=0 errors=[]
--- FAIL: TestInflightNoDoubleDeductionWhenHealthReflects (0.06s)
    inflight_ledger_repro_test.go:232: health 已反映且 complete A 后应补位 C：dispatched=[d-b d-a] free_slots=0 attempted=0 errors=[]
--- FAIL: TestCompleteWritesLedgerSettlement (0.04s)
    store_settle_test.go:57: Complete 应写 ledger 终结记录，实际 events=[... Kind:started ... Kind:accepted ...]
--- FAIL: TestCompleteSettlementFailureIsReported (0.04s)
    store_settle_test.go:85: 终结记录写失败时 Complete 必须返回错误，不能假成功
FAIL
FAIL	github.com/stickland1101/bridge/internal/lanequeue	0.234s
--- FAIL: TestClaimDoesNotReapAcceptedOwner (0.00s)
    accepted_owner_test.go:43: accepted 行被下一进程误判 abandoned：{... Kind:abandoned ... Detail:stale-owner pid=1073741824 seq=1（持有进程已不在，自动过期） ...}
--- FAIL: TestSettledTerminatesStarted (0.00s)
    accepted_owner_test.go:90: settled 后不应再有未终结 started：ev=&{... Kind:started ...}
FAIL
FAIL	github.com/stickland1101/bridge/internal/dispatch	0.011s
```

同样形状在真二进制冒烟上复现（checkpoint 二进制）：

```
$ BRIDGE_BIN=<checkpoint bridge> scripts/laneq-inflight-ledger-smoke.sh
tick: dispatched=2 requeued=0 failed=0 expired=0 reclaimed=0 recovered=0 free_slots=2
completed: lq-... state=completed dispatch_id=smoke-a01
tick: dispatched=0 requeued=0 failed=0 expired=0 reclaimed=0 recovered=0 free_slots=0
SMOKE FAIL: A: complete 后应立即补位 smoke-c01（不被 60s TTL 卡住）
rc=1
```

## 3. Inflight 释放契约

**预留覆盖的窗口**：只覆盖「已占用槽位、但 health 快照还没反映这笔会话」的窗口。

- `Tick` 在 Claim 前 `ReserveInflightFor(backend, dispatch_id, estMB)`；同时记录当时 health 的 `sessions` 作为该笔预留的基线 `base_sessions`（`internal/sched/colab_pool.go`）。
- 计数：`effective = n - min(max(0, health.sessions - minBase), n)`。health 已反映的会话从预留里折掉（**不双扣**）；health 没反映时预留照常占位（**不超派**）。没有基线的旧条目无法判断，保守全计。
- **终结即释放**：每个 tick 开头 `releaseTerminalInflight` 扫一遍 id 绑定的预留，票据状态属于 `completed/failed/cancelled/expired` 就按 dispatch_id 释放；票据已不存在（孤儿）也释放。这是所有终结路径（`Complete`、`Expire`、`Cancel`、永久失败 requeue、别的进程完成的票）的唯一汇合点。
- `unknown` **不是**终态：派发结果不明时可能仍在运行，预留保留到 TTL 兜底（60s），票据也不自动重发。宁可少派 60s，也不盲目释放造成超派。
- 确定失败（4xx/配置/背压等）：立即按同一个 dispatch_id 释放，不等 TTL。
- 幂等：按 id 释放，找不到返回 `false, nil`；重复释放不会多减。TTL 仍是兜底（`id` 缺失的旧条目、进程崩溃），不是主路径。
- 兼容：`colab-inflight.json` 仍是 v2，新增可选字段 `id`、`base_sessions`；旧文件（v1 只有 `expires` 数组、v2 只有 `expires/est_mb`）照常双读，按 TTL 过期，不崩。`InflightState` 旧接口保留，`RouterCapacity` 运行时探测新接口，不支持则退回旧计数（其他 Capacity 实现零改动）。
- 并发：`serve -once` 多进程共享同一 DB 与 inflight 文件；文件更新在 flock 内读改写，单实例锁仍防同队列并行 tick。

## 4. Ledger owner / 幂等语义

- `started` 行由 `Claim` 写入，带当时进程 PID。PID 只用于「**started 之后没有 accepted**」的真崩溃回收（HIB-WAKE-FIX 保留）。
- **accepted 之后 owner 转移**：所有权归 ledger（accepted/receipt/settled/abandoned）与显式终结，不再由写 started 的短命进程 PID 判死。`reapStaleLocked` 跳过 accepted 行，因此 `serve -once` 退出后下一进程不会再给已 accepted/已完成的派发补 `abandoned stale-owner`。
- `terminal(dispatch)`：有 receipt 行，或最后一条 started 之后有 `abandoned`/`settled`。终结后同一 dispatch_id 的新 claim 不算 duplicate。
- **终结记录**：`dispatch.Settle(SettleRequest)` 在 started 之后写 `settled`（幂等：已有 receipt/abandoned/settled 或无 started 时 `false, nil`，不重开）。`Store.CompleteFenced` 在 DB commit 之后调用它；写失败不假成功：返回错误，并在队列表写 `settle_failed` 事件，票据本身保持 completed（可人工/TTL 重试，不会丢）。
- 后向兼容：`Complete/CompleteFenced` 签名与 DB 语义不变；没有 ledger started 行时 Settle 是 no-op。旧读者忽略未知 kind；`terminal()` 把 settled 当终结。
- `dispatch show`：settled 显示为 `settled`（`cmd/bridge/tasks.go`）。
- **fail-open → fail-closed**：`dispatch.Claim` 写 ledger 失败时不再「warning 后继续派」。现在 requeue 该票、记录错误并结束本 tick（ledger 写失败是端点级磁盘/权限问题，不是单票问题），避免派发无法审计/跨进程去重。取舍：可能牺牲一次派发机会，但不会产生「执行了却查不到」的派发。

## 5. 路 3 接缝与冲突面

**接缝（路 3 自动结算检测可用）**：

- `dispatch.Settle(SettleRequest)`：幂等终结记录入口。路 3 判定某 dispatch 已结束时直接调它，不需要改队列状态机；已有 receipt 时它自动 no-op。
- `KindSettled`：新 ledger kind，与 `abandoned` 同为终结，语义是「正常终结」。
- `Complete/CompleteFenced`：接口不变，路 3 仍可调用；新增的 ledger 结算对没有 started 行的 dispatch 无副作用。
- receipt 路径未改：`TryWriteReceipt` 仍写 receipt 行，`terminal()` 仍把 receipt 当终态。路 3 用 receipt 做 transcript 校验、用 Settle 做非 receipt 终结，两条路都通。

**冲突面（点名）**：

- `internal/dispatch/ledger.go`：`terminal`、`reapStaleLocked`、`Kind*`、`Claim`。路 3 若改 ledger 写入口，必须保留 accepted 不 reap、settled 终结语义。
- `internal/lanequeue/store.go`：`CompleteFenced` 的结算副作用；路 3 若也调 `Settle`，幂等保证不会重复写。
- `cmd/bridge/tasks.go`：`dispatchState` 的 settled 分支。
- `internal/sched/colab_pool.go`：inflight 文件由 laneq 与 acp-remote（`ReserveInflightMB`/`RenewInflight`/`ReleaseInflight`）共享。混合条目时无基线条目全计 → 最多少派，不会超派。
- `cmd/acp-remote`：HIB-WAKE 继续用 `Claim`/`UnfinishedStarted`/`TurnRetryCount`/`LatestUnknown`/`ExpireStale`；本路没有改这些语义，只去掉了 accepted 行的误 reap。

## 6. 测试

### 6.1 FAIL_TO_PASS（先失败后通过）

- `internal/lanequeue/inflight_ledger_repro_test.go`
  - `TestInflightReleasedOnCompleteStaticHealth`（时序 1：health 静态）
  - `TestInflightNoDoubleDeductionWhenHealthReflects`（时序 2：health 已反映）
  - `TestInflightKeptForUnknownUntilTTL`（unknown 不释放、不重发；回归）
- `internal/lanequeue/store_settle_test.go`
  - `TestCompleteWritesLedgerSettlement`
  - `TestCompleteSettlementFailureIsReported`
- `internal/dispatch/accepted_owner_test.go`
  - `TestClaimDoesNotReapAcceptedOwner`
  - `TestSettledTerminatesStarted`
  - `TestClaimStillReapsStartedWithoutAccepted`（真崩溃仍可回收；回归）
- `internal/sched/inflight_for_test.go`（新 API 回归）
  - `TestInflightForIDReleaseAndNoDoubleDeduction`
  - `TestInflightForBaseSessions`
  - `TestInflightForOldV2FileCompat`
  - `TestInflightForV1FileCompat`
- `cmd/bridge/tasks_test.go::TestDispatchState` 增加 settled 用例。

```
$ CGO_ENABLED=0 go test -count=1 ./internal/dispatch ./internal/lanequeue ./internal/sched ./cmd/bridge
ok  	github.com/stickland1101/bridge/internal/dispatch
ok  	github.com/stickland1101/bridge/internal/lanequeue
ok  	github.com/stickland1101/bridge/internal/sched
ok  	github.com/stickland1101/bridge/cmd/bridge
```

### 6.2 PASS_TO_PASS

```
$ CGO_ENABLED=0 go build ./...
$ CGO_ENABLED=0 go test -count=1 ./...
# 无 FAIL（grep -E '^(FAIL|--- FAIL)' 无输出）
```

6240 列的相邻包（`internal/lanequeue ./cmd/bridge ./internal/dash ./internal/laneinbox ./internal/keepersnap ./internal/dispatch ./internal/sessionclient`）全绿。6240 报告里的 `cmd/bridge` relay-permission artifact（`TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable`）在本容器没有复现，全量测试直接通过。

## 7. 冒烟（真跑 bridge 二进制）

脚本：`scripts/laneq-inflight-ledger-smoke.sh`（本分支新增）。
做法：`go build ./cmd/bridge`；每个场景独立临时 DB/ledger/HOME；fake 执行端是 Python 标准库 HTTP 服务（`/v1/health` + `/dispatch` + `/test/end`）；每次 `serve -once` 都是新进程（多进程）。

```
$ GOCACHE=/tmp/lane-laneqinfl/gocache BRIDGE_BIN=$PWD/.smoke-bin ./scripts/laneq-inflight-ledger-smoke.sh
rc=0
== laneq inflight/ledger smoke ==
work=/tmp/.pi/agent/sessions/tmp/laneq-smoke.Yqfen0 bin=/tmp/lane-laneqinfl/work/.smoke-bin

== A: static health (free=2) ==
health: {"ok": true, "session": true, "sessions": 0, "max_sessions": 2, "free_sessions": 2, "active": 0, "queued": 0, "max_jobs": 2, "host": "fake-local-not-prod"}
tick: dispatched=2 requeued=0 failed=0 expired=0 reclaimed=0 recovered=0 free_slots=2
completed: lq-20261218-9b9c652ac373df82 state=completed dispatch_id=smoke-a01
tick: dispatched=1 requeued=0 failed=0 expired=0 reclaimed=0 recovered=0 free_slots=1

== B: health reflects sessions ==
health: {"ok": true, "session": true, "sessions": 0, "max_sessions": 2, "free_sessions": 2, "active": 0, "queued": 0, "max_jobs": 2, "host": "fake-local-not-prod"}
tick: dispatched=2 requeued=0 failed=0 expired=0 reclaimed=0 recovered=0 free_slots=2
completed: lq-20261218-e43a36a3784dc3a0 state=completed dispatch_id=smoke-a01
tick: dispatched=1 requeued=0 failed=0 expired=0 reclaimed=0 recovered=0 free_slots=1

== C: multi-process ledger owner/idempotency ==
health: {"ok": true, "session": true, "sessions": 0, "max_sessions": 2, "free_sessions": 2, "active": 0, "queued": 0, "max_jobs": 2, "host": "fake-local-not-prod"}
tick: dispatched=2 requeued=0 failed=0 expired=0 reclaimed=0 recovered=0 free_slots=2
tick: dispatched=1 requeued=0 failed=0 expired=0 reclaimed=0 recovered=0 free_slots=2
ledger ok: no abandoned; settled present for smoke-a01/smoke-b01
ticket: lq-20261218-a7c4540251dcec3b（已存在，返回原票）
dispatch_id: smoke-a01
state: completed
position: 0
depth: 0/2
deadline: 2026-12-18T19:20:09Z
db: /tmp/.pi/agent/sessions/tmp/laneq-smoke.Yqfen0/c/laneq.db
dispatch show smoke-a01 status=settled

SMOKE PASS
```

同一脚本对 checkpoint 二进制 `rc=1`（见 §2），即冒烟本身也是「改前失败、改后通过」。

冒烟还验证了：
- A/B/C/D 全链路真实 HTTP 派发（Bearer + Idempotency-Key 由 `HTTPDispatcher` 发出）；
- `complete A` 后**立即**（无 sleep）下一 tick 补位 C，不等 60s TTL；
- 只补 1 个，不超派 D（两种 health 时序都一样）；
- 多进程 `serve -once` 下没有 `abandoned` 行、A/B 有 settled 终结记录；
- 重复 enqueue A 返回原 ticket，fake 执行端只收到一次 A；
- `dispatch show` 显示 settled。

## 8. 新问题 / 已知限制

- 共享 `colab-inflight.json` 的混合条目（laneq 带基线 + acp-remote 不带基线）会让 laneq 保守全计 → 最多少派最多 60s，不会超派。
- `unknown` 票的预留保留到 TTL 是刻意的安全选择；要更早释放需要外部确认执行端状态（路 3 的结算检测）。
- 30s refill 节流未改：短会话完成在窗口内时补位可能被节流到触发到期；这是既有速率限制，不属于本路的释放契约。
- 任务期间 `origin/main` 前进（`9e5fba8` → `3300bdce`）；本分支按要求仍基于开工时的 main，未 rebase。
