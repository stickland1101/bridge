# dispatch_client renewLease retry_after + 双 watcher 去重（2026-12-15）

分支：`fix/dispatch-renew-retry-after-20261215`（基于 beta `26d2a95`，任务指定基线；注：执行期间 beta 已前进至 `aae3f2b`，新增仅 gitrelay ancestry-ff，与本路径无关，本分支仍以 `26d2a95` 为基）
marker：`DISPATCH-RENEW-RETRY-AFTER-2248-DONE`

## 背景

5273（cred-lease-renew，`5e0e892` 已入 beta）修了 lease watcher 侧：broker
too-soon 回 `Retry-After`/`retry_after_s`，`LeaseSession.KeepAlive` 自适应
退避不撤销、真失败仍撤销。其结算留下两个非阻塞新问题，本 lane 处理：

1. **调度侧未解析 retry_after**：`internal/credbroker/dispatch_client.go` 的
   `AdminClient.post` 把非 200 压成 `cred-dispatch: admin status %d: %s`
   纯字符串，丢弃 denial code 与 `Retry-After`/`retry_after_s`。
   `AdminClient.renewLease`（lease 派发经 `DeriveFromLease` 的续期路径）
   因此无法退避；当前 `renewDispatchCred` 未接 heartbeat 且不撤销，未放大
   成事故，但将来接 heartbeat 会重演 5273。
2. **双 watcher 耗 MaxRenews**：重复启动/滚动重叠出现双 watcher 时，双方
   各自 bootstrap、轮流删/写同一 env/token 文件、各自续期；成功续期消耗
   `MaxRenews`，且后退出者对 ctx 的 `lease-end` 会撤销先行者仍在用的租约。

## 核查结论（双 watcher 来源）

- Broker 侧计费已核实（`leasebootstrap.go` `Store.RenewLease`/`Renew`）：
  too-soon 在 `RenewCount++` 之前返回，**不消耗** MaxRenews；只有成功续期
  计数，且被 `RenewIntervalS` 节流（跨进程双 watcher 对同一 token 的成功
  续期合并速率 ≤ 1/interval）。所以真正浪费预算的是**每 watcher 独立
  bootstrap 出 rival capability 后各自成功续期** + env/token 文件互删，
  以及同进程双 `KeepAlive` 无任何门禁。
- 时钟偏移仅能解释边界 too-soon（5273 已无害化），不能解释双续期；
  部署侧仍须排查：cred-lease 是否双实例（compose replicas / systemd +
  手工启动并存）、宿主机 NTP。代码侧防线见下。

## 修复

- **共享 denial 解析**：抽出 `parseLeaseDenial(status, header, body)`
  （`retry_after_s` → `retry_after` 别名 → `Retry-After` 头），
  `LeaseClient.post` 与 `AdminClient.post` 共用；非 200 且带 code 时
  AdminClient 返回类型化 `*LeaseClientError`（code/hint/RetryAfter），
  无 code 时保留原 `admin status` 字符串路径。新增导出
  `RenewTooSoonRetryAfter(err)`。
- **renewLease 限次退避重试**：命中 `IsRenewTooSoon` 时按 hint 等待
  （+10ms 边距、10ms 地板，无 hint 回退 `DefaultLeaseRenewInterval`，
  ctx 可中断）后重试，上限 `maxLeaseRenewTooSoonRetries=3`；耗尽时把带
  hint 的类型化错误向上返回。真失败（过期/撤销/不匹配/上限/传输）不重试、
  原样返回，撤销与否仍由调用方决定（renewLease 自身从不 revoke）。
- **调用方不撤销**：`cmd/acp-remote` `renewDispatchCred` 命中 too-soon 时
  打 `CRED-DISPATCH-RENEW-TOO-SOON ... retry_after=... (lease kept, not
  revoked)` 并返回类型化错误，绝不 settle/revoke。
- **双 watcher 去重（三层）**：
  1. 进程内：`LeaseSession.KeepAlive` 以 tokenSHA256+lease+lane+capID 建
     进程内注册表，第二 watcher 立即以 `duplicate lease watcher` 拒绝，
     打日志、不续期、不 `End`（不误杀 owner 的租约）。
  2. 跨进程同主机：`credtools` watch 模式在**删文件/bootstrap 之前**先
     取独占非阻塞 flock（`<envOut|tokenOut|spec>.watch.lock`，unix；
     windows 用 LockFileEx），第二个 watch 在碰任何凭据文件前即失败退出，
     日志明示「another cred-lease watcher already owns this lease …
     refusing duplicate watcher so successful renewals do not burn
     MaxRenews」。锁路径只依赖输出路径，故在读 spec 前即可申领，保留
     「失败启动也要清 stale 文件」既有语义（持锁的才是 owner）。
  3. 并发续期串行化：`LeaseSession.Renew` 与 `DispatchHandle.Renew`
     各加 mutex，同一 session/handle 的 heartbeat 与 one-shot 并发续期
     不再双打 broker。
  跨主机/跨容器双实例无法由本地 flock/注册表看见，仍依赖 broker
  interval 节流（合计成功速率有上限）+ 部署侧排查双实例/NTP（见新问题）。

## 改动文件

| 文件 | 改动 |
|---|---|
| `internal/credbroker/leasebootstrap_client.go` | `parseLeaseDenial` 共享解析、`RenewTooSoonRetryAfter`、`KeepAlive` 进程内去重注册表、`LeaseSession.Renew` 串行化 |
| `internal/credbroker/dispatch_client.go` | `AdminClient.post` 类型化 denial、`renewLease` 限次按 hint 退避重试、`newAdminClientForURL` 测试缝、revoke 404 类型化判定 |
| `internal/credbroker/dispatch.go` | `DispatchHandle.Renew` 串行化（`renewMu`） |
| `cmd/acp-remote/cred_dispatch.go` | `renewDispatchCred` too-soon 分支：按 hint 打日志、不撤销 |
| `internal/credtools/lease.go` | watch 单例 flock 接入（删文件/bootstrap 前申领）+ `watchLockPath` |
| `internal/credtools/watchlock_unix.go` / `watchlock_windows.go` | flock / LockFileEx 实现 |
| `internal/credbroker/dispatch_client_test.go`（新） | too-soon 退避重试成功、耗尽带 hint 返回、真失败不重试、header/别名解析 |
| `internal/credbroker/leasebootstrap_client_test.go` | 双 watcher 进程内去重测试 |
| `internal/credtools/watchlock_test.go`（新） | 第二 watcher 拿不到锁、释放后可再拿、锁路径推导 |
| `reports/dispatch-renew-retry-after-20261215.md` | 本报告 |

## 测试

自备 Go 1.27.5（会话 `/tmp/lane-renew2248/go/`，执行器镜像无 `go`），在
本次修复树上运行（完整输出见结算报告）：

- 定向：`go test ./internal/credbroker/ -run 'TestAdminClientRenewLease|TestParseLeaseDenial|TestKeepAlive|TestLeaseRenew' -count=1 -v`
  —— 全 PASS，含新增
  `TestAdminClientRenewLeaseTooSoonBacksOffAndRetries`（429 带
  `retry_after_s=0.05`→退避重试成功、revoke=0）、
  `TestAdminClientRenewLeaseTooSoonExhaustedReturnsTypedHint`（耗尽后类型化
  返回、body 优先于头）、`TestAdminClientRenewLeaseFatalSurfacesImmediately`
  （token-expired 单次返回、不重试）、
  `TestKeepAliveDuplicateWatcherRefusedWithoutRenewingOrRevoking`
  （第二 watcher 0 续期 0 End）。
- 相关包全量：`go test ./internal/credbroker/ ./internal/credtools/ ./cmd/cred-lease/ -count=1`
  —— 三包全 PASS（credbroker 21.4s）。
- `go test -race ./internal/credbroker/ -run 'TestKeepAlive|TestAdminClientRenewLease|TestLeaseRenewTooSoon' -count=2` —— PASS。
- `go vet` 三包无输出；`GOOS=windows go build ./internal/credtools/` —— PASS。
- `go test ./cmd/acp-remote/ -run TestCredDispatch -count=1` —— PASS（覆盖改过的 `cred_dispatch.go` 编译面）。

## 部署后回测路径（归 keeper）

1. 合入 beta 并部署 broker + cred-lease/acp-remote 同版本（单二进制）。
2. cred-lease（watch）日志 12h：无 `revoked after renewal failure`；出现
   too-soon 时只应见 `renewal too soon, backing off retry_after=... (lease kept)`，
   且其后 `cred-lease: renewed ... renew_count=` 连续递增。
3. 重复启动第二个 `cred-lease watch`（同一 env/token 输出）应立即失败：
   `another cred-lease watcher already owns this lease ...`，且第一 watcher
   的 env/token 文件不被删、`renew_count` 不跳变。
4. acp-remote 目录若接 heartbeat：日志无 `CRED-DISPATCH-RENEW-TOO-SOON`
   之后的 revoke，续期在 hint 窗口后恢复成功。
5. 部署侧顺带核对：`ps`/容器列表无双 cred-lease 实例、NTP 同步（跨主机双
   实例代码无法本地去重，靠 broker interval 节流兜底）。

## 新问题

- **跨主机双实例代码不可见**：flock/注册表只覆盖同主机双进程与同进程双
  watcher；两台主机/两个不共享 FS 的容器跑同一 lease 时本地防线失效，
  仅剩 broker interval 节流使合计成功续期 ≤1/interval（不加速耗尽单个
  cap，但双文件、双 bootstrap 仍在）。建议 executor/keeper 在部署清单中
  固定「cred-lease 单实例 + env/token 输出路径唯一」并核对 NTP；如需硬防，
  下一步可考虑 broker 侧按 lease+lane 做 watcher 槽位/epoch 登记（本次
  未扩 scope 到 broker 存储）。
- **beta 已前进**：基线 `26d2a95` 之后 beta 有 `aae3f2b`（broker
  ancestry-ff，gitrelay 大改），合并本分支时需正常冲突处理（预计无交集：
  本分支不触 gitrelay）。
- **`renewDispatchCred` 仍未接 heartbeat**：本次只把 too-soon 分支的日志与
  「不撤销」语义落实到类型化错误；真接 heartbeat 时调用方必须复用
  `IsRenewTooSoon`/`RenewTooSoonRetryAfter` 安排下一次 tick，且真失败才
  允许走撤销路径。
- **旧 broker 无 hint 时退避粗粒度**：AdminClient 回退整 `DefaultLeaseRenewInterval`
  （5m）等待、最多 3 次后向上返回；与 lease RenewIntervalS 不一致时可能
  等过一轮仍 too-soon，属有界等待（ctx 可中断），broker 同步升级后精确。
