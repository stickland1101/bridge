# cred 续期接 heartbeat + rival watcher 区分（2026-12-16）

- 分支：`fix/cred-renew-heartbeat-20261216`
- 基线：`fix/cred-lease-renew-retry-after-20261216` @ `2a23300`
- 最终 head：`00680bd866eab11bd08437066a854c7354e9e281`（`git ls-remote` 已核对）
- marker：`CRED-RENEW-HEARTBEAT-1833-DONE`

## 背景（基分支报告的新问题）

`reports/cred-lease-renew-retry-after-20261216.md` 的“新问题”留下三件事：

1. `renewDispatchCred` 未接 heartbeat：长会话里派发能力票不会滑动续期。
2. `cmd/cred-lease` 的清理不区分重复 watcher：`KeepAlive` 返回后无条件删除
   env/token 文件，可能删掉 owner 的。
3. 跨进程/跨主机 rival watcher 本地不可见：handle 级单飞键只在同一进程，
   broker 侧 lease+lane 槽位只是建议。

前两件本分支已修；第三件按任务约定写了设计（见下），未落地。

## 改动

### 1. `renewDispatchCred` 接 heartbeat

- `internal/sessionclient/pump.go`：`Config.OnHeartbeat func()`，在保活
  ticker 里与 WS ping / 应用层心跳同一节拍、且在心跳帧之后调用（链路不通
  就不做无谓的 broker 调用）。回调同步执行，实现必须立即返回。
- `cmd/acp-remote/cred_dispatch.go`：新增 `credHeartbeat`：
  - 只在距到期 `TTL/2` 内续期（下限 `MinLeaseRenewInterval`），25s 心跳不会
    每 tick 都打 broker；`MaxRenews` 不被无谓消耗。
  - 单飞：上一次 broker 调用未完成时，tick 直接丢弃，不会起第二个 goroutine。
  - renew-too-soon：按 broker 的 `retry_after` 排下一次，不撤销 lease；
    其它错误按 `DefaultLeaseRenewInterval` 退避，不空转。
  - handle 换代（首次签发或迁移重签）时重置到期/窗口，旧续期结果不会覆盖
    新 handle 的状态。
- `cmd/acp-remote/main.go` / `migrate.go`：两处 `sessionclient.Config`
  （`runSession` 与迁移后的 `runMigratedSession`）都接 `OnHeartbeat:
  r.onCredHeartbeat`；issuer 创建时同时创建 `credRenew`（默认关闭时 nil，
  tick 无操作）。
- `renewDispatchCredHandle` 返回新的 `ExpiresAt` 给 heartbeat 排程。

### 2. `cmd/cred-lease` 区分重复 watcher

- `internal/credtools/watchlock.go`：watch 锁覆盖它拥有的**全部**路径
  （env / token / spec），去重并排序后依次加锁。原先只锁第一个非空路径，
  重复者若共享 token 文件但 env 文件不同就会绕过锁，先删掉 owner 的 token。
  排序保证重叠集合不会死锁；失败时已拿到的锁全部释放。
- `internal/credbroker`：新增只读的 `LeaseWatcherRunning(sess)`，暴露进程内
  watcher 槽位状态。
- `internal/credtools/lease.go`：bootstrap 之后、写 env/token 之前检查槽位；
  重复者记原因并退出，不写也不删 owner 的文件。
- `KeepAlive` 返回 `ErrDuplicateLeaseWatcher`（仍有竞态窗口）时同样跳过清理
  并记原因。
- 重复者只通过 `RevokeToken` 撤销自己刚 mint 的 rival 能力票：
  `/v1/lease/end` 是 lease 级的，会把 owner 一起杀掉；`/v1/capability/revoke`
  的 token 形式只动这一张。owner 的租约保持 active。

### 3. broker 侧 lease+lane 槽位

见下面“设计”一节：改动面大、且本地无法验证多主机场景，本分支只交付本地
可见部分并在此记录设计。

## 测试

```
go build ./...                                                     # ok
go vet ./cmd/acp-remote/ ./cmd/cred-lease/ ./internal/credtools/ \
       ./internal/credbroker/ ./internal/sessionclient/             # ok
go test ./internal/credbroker/ ./internal/credtools/ ./cmd/cred-lease/ \
       ./cmd/acp-remote/ ./internal/sessionclient/ -count=1
# ok credbroker 35.3s, credtools 0.08s, cred-lease 0.09s,
# ok acp-remote 79.8s, sessionclient 9.5s
```

新增用例：

- `TestCredHeartbeatRenewsOnlyNearExpiry`：不到窗口不续期；到窗口续一次并
  滑动到期。
- `TestCredHeartbeatSingleFlight`：续期在飞时重复 tick 只产生一次调用。
- `TestCredHeartbeatTooSoonBacksOff`：429 + `retry_after` 内不重试，过后重试。
- `TestCredHeartbeatFatalBacksOff`：致命错误不在下一 tick 立刻重打。
- `TestCredHeartbeatHandleSwapResetsSchedule`：迁移换代重置窗口，旧结果不
  覆盖新 handle。
- `TestWatchLockPaths` / `TestAcquireWatchLocksRefusesSharedTokenPath`：
  全部路径加锁、共享 token 的重复者在删除前被拒、失败时释放已取得的锁。
- `TestRunWatchDuplicateLeavesOwnerFilesAlone`：真实 admin socket 下的
  进程内重复 watcher：退出码 1、stderr 带原因、不写 env/token、rival 票被
  撤销且 owner 仍 active。

## 设计：broker 侧 lease+lane watcher 槽位（未落地）

问题：本地只能看到同进程的 watcher。跨容器/跨主机的第二个 watcher 各续各
的，成功续期次数翻倍，`MaxRenews` 提前耗尽；本地日志也看不出来。

目标语义：同一 lease+lane 同时最多一个“续期 owner”；新 watcher 要么在旧
owner 过期后接管，要么被明确拒绝并带 `retry_after`。

最小设计：

- 状态（独立 map，不塞进 `Capability`，避免污染能力票语义与 8h 预算）：
  `Lease`、`Lane`、`Owner`（客户端随机 epoch）、`Epoch`（broker 单调递增）、
  `ClaimedAt`、`ExpiresAt`（短，如 2× renew interval）。
- 端点：`POST /v1/lease/watch`
  `{token, lease, lane, owner, action: "claim"|"refresh"|"release"}`。
  - `claim`：token 必须绑定该 lease/lane（同 renew 校验）。槽位未过期且
    owner 不同 → 429 `duplicate-watcher` + `retry_after_s`（hint 只含
    epoch，不含主机名）；否则写入/接管并返回 `epoch`。
  - `refresh`：owner+epoch 匹配才延长 `ExpiresAt`（心跳或成功续期时调用）。
  - `release`：owner+epoch 匹配才删除（watcher 正常退出）。
  - 过期槽位可被接管；旧 owner 下一次 renew 带旧 epoch，不匹配则
    429 `watcher-superseded`，客户端停止续期并退出，而不是继续烧预算。
- `RenewLease` 增加可选 `watch_epoch`：只有当前槽位 owner 能成功续期；
    不带 epoch 的一次性 host renew 保持现有路径。
- 客户端：`KeepAlive` claim → 失败即 `ErrDuplicateLeaseWatcher`（日志带
    retry_after）→ 成功后定期 refresh → `defer release`；被 superseded 时
    停止并记原因。`cmd/cred-lease` 沿用现有 duplicate 清理（不删 owner
    文件、只撤销自己的 token）。

为什么本分支不做：需要新端点 + 持久状态 + 客户端生命周期三处改动，还要处
理 stale 接管、epoch 竞态与老客户端兼容；本地无法验证多主机场景，风险高于
已交付的心跳/清理修复。先在本地把能看见的部分（进程内槽位、全路径 flock、
明确的 duplicate 日志与清理）做掉。

## 新问题

- 跨进程/跨主机 rival watcher 排他仍未解决：需要上面的 broker 槽位，本分
  支只有设计，未实现（承接自基分支报告的遗留项）。
- `lane_notify`：本 lane 环境没有该工具（只有 shell 工具），新问题无法即时
  上报，暂记在本报告。
