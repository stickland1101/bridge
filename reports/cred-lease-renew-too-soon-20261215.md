# cred-lease renew-too-soon 被拒撤销修复（2026-12-15）

分支：`fix/cred-lease-renew-too-soon-20261215`（基于 beta `3d062ff`）
marker：`CRED-LEASE-RENEW-TOOSOON-2100-DONE`

## 背景与证据

bridge cred-broker capability 模式下，`bridge-cred-lease` 容器负责 lease 续期
（`renew_interval_s=600`）。2026-12-15 21:00 日志审查（脱敏）证据：

```
cred-lease renewed ...
cred-lease: renewal refused (status=429 code=renew-too-soon
  hint=renewal arrived before the lease renew interval elapsed)
cred-lease: revoked after renewal failure, revoked=1
```

其后靠新建 lease 恢复。问题：可重试的 429 被当作致命失败而撤销租约，
窗口内 lane 凭据通路有中断风险。

## Gate0

- 执行器 hostname：`83475bf6442b`（非 `hcss-ecs-47d5`），租约 `/work` 存在，`df` 预检可用约 108G。
- 隔离 worktree：`/work/bridge-credlease-b1062cee`；会话专属 `/tmp/lane-credlease-b1062cee`（含自备 Go 1.27.5 工具链——执行器镜像无 `go`）。
- 凭据走 capability/broker（`cred-git-helper`），未匿名 clone、未读取任何真实密钥值。
- 只推 fix 分支到 origin，未直推 main/beta；分支在 beta 头上预先推送防丢失，修复提交后再次推送。

## 根因

续期两侧的计时基准不一致，且客户端把瞬态拒绝当致命错误：

1. **Broker 侧（`internal/credbroker/leasebootstrap.go` `Store.RenewLease`）**：
   最小续期间隔从 broker 自己的时间戳计量——首次续期从 `IssuedAt`、之后从
   `LastRenewAt`；`now-last < RenewIntervalS` 即返回
   `Denial{Code: renew-too-soon, Scope: interval}`，HTTP 映射为 429
   （`statusFor`）。拒绝里只有整个间隔时长，没有「还剩多久」，客户端无从精确退避。
2. **Watcher 侧（`internal/credtools/lease.go` 以 `sess.Cap.RenewIntervalS`
   为周期调用 `LeaseSession.KeepAlive`；`leasebootstrap_client.go`
   旧 `KeepAlive`）**：ticker 从**进程启动时刻**起算，与 broker 的
   `IssuedAt/LastRenewAt` 基准脱钩；且旧逻辑对 `Renew` 的**任何**错误一视同仁：
   打 `renewal refused` → `End("lease-renew-failed")` 撤销整租约 → 返回错误退出
   （`cmd/cred-lease` 随即删除 env/token 文件）。于是本应是「等等再试」的一次
   429，必然升级为撤销 + 凭据断档。
3. **触发竞态（日志顺序 `renewed → refused → revoked` 与之吻合）**，
   三种路径均可造成 too-soon，仅凭脱敏日志无法唯一区分，但修复对三者 uniformly 成立：
   - 间隔边界精确 tick + 两机时钟差数秒（broker 认为未满 600s）；
   - 宿主侧另行跑一次性 `cred-lease renew`（代码注释即预设「env 文件宿主自理、
     watcher 独立运行」）：其成功续期刷新 broker 的 `LastRenewAt`，但不搬动
     watcher 的 ticker；
   - cred-lease 容器重启/滚动更新重叠出现双 watcher：先到者续期成功，
     后到者 tick 落入窗口被拒。

结论：根因不是 broker 限频本身，而是**客户端 ticker 基准与 broker 基准脱钩，
且把可重试的 429 当致命失败撤销**。

## 修复

- **Broker 返回 retry_after**：`RenewLease` 的 renew-too-soon `Denial` 新增
  `RetryAfter` = 剩余间隔（`interval - (now-last)`）；
  `writeDenial` 输出标准 `Retry-After` 头（秒，向上取整）与 body 字段
  `retry_after_s`（毫秒精度）。新增字段对旧客户端只多两个可选字段，向后兼容。
- **Watcher 按间隔退避重试、不撤销**：`KeepAlive` 改为自适应 timer 循环；
  命中 `renew-too-soon`（新增导出判定 `IsRenewTooSoon`）时，
  等 broker 广告的 `retry_after`（旧 broker 无此字段时回退
  `Cap.RenewIntervalS`，再回退 watcher tick 间隔；带小额边界裕量与防自旋下限）
  后重试，期间**不 End、不退出**，仅打
  `renewal too soon, backing off retry_after=... (lease kept)` 日志。
  等待若跨过租约过期，下一次续期将以 `token-expired` 等真失败走撤销路径。
- **真失败仍撤销**：过期/被撤销/未知 token/lease-lane 不匹配/续期次数或硬顶
  （及传输错误）维持原行为：立即 `End("lease-renew-failed")` 并返回错误。
- 附带同类竞态修正：ctx 在 Renew 在途时被取消不再误报 `lease-renew-failed`，
  改走正常 `lease-end` 路径。
- `LeaseClientError` 新增 `RetryAfter` 并拼入错误字符串
  （`retry_after=...`），一站式 renew（`cred-lease renew`）报错时同样可见。

## 改动文件

| 文件 | 改动 |
|---|---|
| `internal/credbroker/capability.go` | `Denial` 新增 `RetryAfter time.Duration` |
| `internal/credbroker/leasebootstrap.go` | `RenewLease` too-soon 拒绝填入剩余间隔 |
| `internal/credbroker/server.go` | `writeDenial` 输出 `Retry-After` 头与 `retry_after_s` body |
| `internal/credbroker/leasebootstrap_client.go` | `LeaseClientError.RetryAfter` 解析、`IsRenewTooSoon`、`KeepAlive` 退避重试不撤销、ctx 在途取消归正常 lease-end |
| `internal/credbroker/leasebootstrap_client_test.go` | 新增 too-soon 退避不撤销且重试成功、真过期仍撤销两测 |
| `internal/credbroker/leasebootstrap_test.go` | 新增 broker 侧 `retry_after`（store/HTTP/客户端三层）且到期后续期成功测 |
| `reports/cred-lease-renew-too-soon-20261215.md` | 本报告 |

## 测试结果

自备 Go 1.27.5（会话 /tmp 目录），以下均在当前修复树上运行：

- 定向：`go test ./internal/credbroker/ -run 'TestKeepAlive|TestLeaseRenewTooSoon|TestLeaseRenew' -count=1 -v` —— 全 PASS；
  含既有 `TestKeepAliveRevokesWhenRenewalStops`（续期上限真失败仍撤销）、
  `TestLeaseRenewAfterExpiryAndRevoke`（过期/撤销仍拒绝）。
- 新增：
  - `TestKeepAliveRenewTooSoonBacksOffWithoutRevoking`：首续 429
    （`retry_after_s=0.05`）→ 退避重试成功；断言 End 只以 `lease-end`
    出现一次、无 `revoked after renewal failure` 日志。
  - `TestKeepAliveRevokesOnFatalRenewalRefusal`：`token-expired` → 仍以
    `lease-renew-failed` 撤销并回错误，且不带 retry_after。
  - `TestLeaseRenewTooSoonRetryAfter`：fake clock 下 store Denial、
    HTTP 429（`Retry-After: 45` 头 + `retry_after_s=45` body）与客户端
    `LeaseClientError.RetryAfter` 三层一致；too-soon 后能力仍 active；
    间隔满后、过期前续期成功（`renew_count=1`，新过期 = now+ttl）。
- 竞态稳定性：`go test -race ./internal/credbroker/ -run 'TestKeepAlive|TestLeaseRenewTooSoon' -count=3` —— PASS。
- 全量相关包：`go test ./internal/credbroker/ ./internal/credtools/ ./cmd/cred-lease/ -count=1`
  —— 三包全 PASS（修复后含 ctx 修正的最终代码已复跑）。
- `go vet` 三包无输出；改动文件 `gofmt` 干净。

## 验收与后续

- 分支 head 以 `git ls-remote origin fix/cred-lease-renew-too-soon-20261215` 核对（见结算输出）。
- 合 beta / 部署后回测归 keeper：cred-lease 日志 12h 无
  `revoked after renewal failure`（too-soon 应只见 `renewal too soon, backing off ... (lease kept)`）。

## 新问题

- **调度侧续期未复用同一判定**：`internal/credbroker/dispatch_client.go` 的
  `AdminClient.renewLease`（acp-remote 调度侧，独立 post/错误类型）不解析
  `retry_after`；当前 `renewDispatchCred` 未接 heartbeat 且其调用方不撤销，
  故未放大成事故，但将来接 heartbeat 时应复用 `IsRenewTooSoon`/`RetryAfter`
  逻辑，避免重演。本 lane 未扩 scope 修复，仅记录。
- **部署侧双 watcher 仍建议排查**：本修复使双 watcher/滚动重启重叠的
  too-soon 无害化，但先到者的成功续期仍消耗 `MaxRenews` 计数；建议 keeper
  确认 cred-lease 无双实例并核对宿主机时钟同步（NTP）。
- **老 broker 兼容退避为粗粒度**：新 watcher 对老 broker 回退「等满整个
  续期间隔」再重试；`ttl >> interval`（如 deploy spec 900s/300s、prod 600s 间隔）
  时仍在过期前成功，仅续期时刻略晚；broker 与 watcher 同步升级后精确退避。
