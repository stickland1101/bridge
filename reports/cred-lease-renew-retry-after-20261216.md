# cred-lease renew retry_after + 双 watcher 单飞（2026-12-16）

分支：`fix/cred-lease-renew-retry-after-20261216`（基于 beta `5e7daa3`）
marker：`CRED-RENEW-RETRY-AFTER-1745-DONE`

## 背景与现状核查

任务要求：`dispatch_client` 的 `renewLease` 解析 broker 返回的 `retry_after`
并按其退避；双 watcher 去重/单飞，防止耗 `MaxRenews`；补测试。

核查 beta `5e7daa3`：2026-12-15 的同类修复已合入（`a087a1e`，报告
`reports/dispatch-renew-retry-after-20261215.md`），具体为：

- `AdminClient.post` 复用 `parseLeaseDenial`（`retry_after_s` → `retry_after`
  别名 → `Retry-After` 头），`renewLease` 命中 `renew-too-soon` 时按 hint
  有界退避重试（`maxLeaseRenewTooSoonRetries=3`），真失败原样返回；
  `cmd/acp-remote` 的 `renewDispatchCred` 对 too-soon 不撤销。
- `LeaseSession.KeepAlive` 进程内注册表 + `credtools` watch flock
  （跨进程同输出路径）+ `Renew` 串行化。
- 对应测试已存在：`TestAdminClientRenewLeaseTooSoonBacksOffAndRetries`、
  `TestAdminClientRenewLeaseTooSoonExhaustedReturnsTypedHint`、
  `TestKeepAliveRenewTooSoonBacksOffWithoutRevoking`、
  `TestKeepAliveDuplicateWatcherRefusedWithoutRenewingOrRevoking`。

即任务描述的主路径在 beta 上已修复且测试通过。本 lane 不重复实现，只补
仍存在的真实缺口。

## 本 lane 修复的缺口

进程内单飞键是**句柄级**的：`tokenSHA256|lease|lane|capID`。但
`MaxRenews` 属于 lease 能力本身（broker `Store.RenewLease` 对 token 对应的
cap 计费，同 lease/lane 的 rival 句柄消耗同一续期预算）。两个 watcher 各自
独立 bootstrap 出不同 token/id、却指向同一 lease/lane 时，旧键判为不同，
双方继续续期，`MaxRenews` 仍被双倍消耗；这正是任务里「双 watcher 耗
MaxRenews」的剩余形态。

修复：`leaseWatcherKey` 改为按**资源**去重 `lease|lane`（lane 不同则是不同
能力/预算，保持独立）；lease 未知时回退到句柄身份。新增
`ErrDuplicateLeaseWatcher` 哨兵错误，使调用方能区分「重复 watcher（lease
仍活着，勿清理 owner 文件）」与真正的租约失效。

## 改动文件

| 文件 | 改动 |
|---|---|
| `internal/credbroker/leasebootstrap_client.go` | `leaseWatcherKey` 资源级单飞；`ErrDuplicateLeaseWatcher` 哨兵 |
| `internal/credbroker/leasebootstrap_client_test.go` | `TestLeaseWatcherKeyIsPerLeaseLane`；`TestKeepAliveRivalWatcherOnSameLeaseRefused`（rival 0 续期 0 End） |

## 测试（Go 1.27.5）

- 定向：
  `go test ./internal/credbroker/ -run 'TestKeepAlive|TestLeaseWatcherKey' -count=1 -v`
  → PASS（含新用例）。新用例在旧键下先失败：
  `rival watcher err = <nil>, want ErrDuplicateLeaseWatcher`，改为资源键后 PASS。
- 相关包全量：
  `go test ./internal/credbroker/ ./internal/credtools/ ./cmd/cred-lease/ ./cmd/acp-remote/ -count=1`
  → 四包全 PASS（credbroker 135.955s、acp-remote 88.782s）。
- race：
  `go test -race ./internal/credbroker/ -run 'TestKeepAlive|TestLeaseWatcherKey|TestAdminClientRenewLease' -count=1`
  → PASS。

## 新问题

- **跨进程 rival watcher 仍不可见**：`credtools` flock 以输出路径（env/token/
  spec）为键，同一 lease 若用不同输出路径各起 watcher，本地仍无法去重；
  跨主机/容器更不可见。broker 的 `RenewIntervalS` 只节流合计成功续期速率，
  不阻止 rival bootstrap 与文件互写。建议后续在 broker 侧按 lease+lane 做
  watcher 槽位/epoch 登记（本次未扩 scope 到 broker 存储）。
- **cmd/cred-lease 的清理未区分重复 watcher**：`KeepAlive` 返回后它无条件
  删除 env/token 文件；跨进程重复已在 flock 处提前退出，但同进程重复
  （库方式两次调用 `cmdBootstrap`）会删掉 owner 的文件。现已提供
  `ErrDuplicateLeaseWatcher` 供其按需跳过清理，本次未改 cmd 行为。
- **`renewDispatchCred` 仍未接 heartbeat**：接 heartbeat 时须用
  `IsRenewTooSoon`/`RenewTooSoonRetryAfter` 安排下一 tick，只有真失败才允许撤销。
