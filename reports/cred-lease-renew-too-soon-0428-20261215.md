# cred-lease renew-too-soon 续期退避修复与回测（2026-12-15）

分支：`fix/cred-lease-renew-too-soon-20261215`
marker：`CRED-LEASE-RENEW-0428-DONE`

## Gate0 与隔离

- 执行器 hostname：`c9eac8140162`（非控制面 `hcss-ecs-47d5`），`/work` 存在且可写，`df` 可用约 108G（≥20G）。
- 隔离目录：`/work/lane0428-04`；会话专属临时目录：`/tmp/lane0428-04/`（Go 工具链、模块缓存、构建缓存、测试日志均在其中，不直写共享 `/tmp`）。
- 凭据走 capability broker / `cred-git-helper`，未匿名 clone 私仓、未读取或回显真实密钥值。
- 控制面 git 约束：仅 `ls-remote` 与单分支显式 refspec fetch（未使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对）；只推目标 fix 分支，未触碰 main/beta。

## 背景与核查结论

现象：lease 续期在 broker 返回 `429 renew-too-soon` 后被当作致命失败，
触发 `revoked=1`，只能靠新建 lease 恢复。

当前 beta 基线 `0037a68` 已包含两侧修复（此前 2100/2248 已合入）：

1. **Broker + watcher 侧**：`Store.RenewLease` 在 renew interval 未满时返回
   `renew-too-soon` 并携带剩余 `RetryAfter`；`writeDenial` 同时输出
   `Retry-After` 头与 `retry_after_s` body；`LeaseSession.KeepAlive` 命中
   `IsRenewTooSoon` 时等待 hint 后重试，不撤销、不退出；过期/撤销/不匹配/
   续期上限等真失败仍按原路径撤销。
2. **dispatch_client 调度侧**：`AdminClient.post` 复用 `parseLeaseDenial`
   保留类型化 denial 与 retry hint；`AdminClient.renewLease` 命中
   `renew-too-soon` 时等待 broker 广告的 `retry_after`（无 hint 回退默认
   续期间隔，ctx 可中断）并限次重试，自身从不 revoke；耗尽后返回带
   `RetryAfter` 的类型化错误。`cmd/acp-remote` 的 `renewDispatchCred`
   对 too-soon 分支仅记录日志并保持 lease，不 settle/revoke。

本 lane 在隔离副本上复核上述逻辑并完成验收回测；未重复改写已修复代码，
避免与 beta 现有实现产生冲突。

## 改动文件

| 文件 | 说明 |
|---|---|
| `reports/cred-lease-renew-too-soon-0428-20261215.md` | 本结算报告与 marker |

## 回测结果

工具链：自备 Go 1.27.5（`/tmp/lane0428-04/goroot`），执行器镜像无 `go`。

1. 定向验收（429 等待重试不撤销）：

```
$ go test ./internal/credbroker/ -run 'TestAdminClientRenewLease|TestParseLeaseDenial|TestKeepAlive|TestLeaseRenewTooSoon' -count=1 -v
=== RUN   TestAdminClientRenewLeaseTooSoonBacksOffAndRetries
--- PASS: TestAdminClientRenewLeaseTooSoonBacksOffAndRetries (0.07s)
=== RUN   TestAdminClientRenewLeaseTooSoonExhaustedReturnsTypedHint
--- PASS: TestAdminClientRenewLeaseTooSoonExhaustedReturnsTypedHint (0.07s)
=== RUN   TestAdminClientRenewLeaseFatalSurfacesImmediately
--- PASS: TestAdminClientRenewLeaseFatalSurfacesImmediately (0.00s)
=== RUN   TestParseLeaseDenialRetryAfterSources
--- PASS: TestParseLeaseDenialRetryAfterSources (0.00s)
=== RUN   TestKeepAliveRevokesWhenRenewalStops
--- PASS: TestKeepAliveRevokesWhenRenewalStops (0.01s)
=== RUN   TestKeepAliveRenewTooSoonBacksOffWithoutRevoking
--- PASS: TestKeepAliveRenewTooSoonBacksOffWithoutRevoking (0.07s)
=== RUN   TestKeepAliveRevokesOnFatalRenewalRefusal
--- PASS: TestKeepAliveRevokesOnFatalRenewalRefusal (0.01s)
=== RUN   TestKeepAliveDuplicateWatcherRefusedWithoutRenewingOrRevoking
--- PASS: TestKeepAliveDuplicateWatcherRefusedWithoutRenewingOrRevoking (0.03s)
=== RUN   TestLeaseRenewTooSoonRetryAfter
--- PASS: TestLeaseRenewTooSoonRetryAfter (0.05s)
PASS
ok  	github.com/stickland1101/bridge/internal/credbroker	0.375s
```

2. 相关包全量回测：

```
$ go test -p 2 ./internal/credbroker/ ./internal/credtools/ ./cmd/cred-lease/ -count=1
ok  	github.com/stickland1101/bridge/internal/credbroker	150.732s
ok  	github.com/stickland1101/bridge/internal/credtools	0.266s
ok  	github.com/stickland1101/bridge/cmd/cred-lease	0.225s
```

3. acp-remote 调度/凭据相关测试：

```
$ go test -p 2 ./cmd/acp-remote/ -run 'TestCredDispatch|TestCredLease|TestCredEnv|TestCredLane|TestCredSpawn' -count=1
ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.180s
```

验收结论：429 `renew-too-soon` 按 `retry_after` 等待重试，重试成功且
revoke 计数为 0；耗尽后返回带 hint 的类型化错误且不撤销；真失败仍按原
语义处理。全部相关测试 PASS。

## 交付

- 仅推送 `fix/cred-lease-renew-too-soon-20261215` 到 origin；push 后以
  `git ls-remote origin refs/heads/fix/cred-lease-renew-too-soon-20261215`
  核对远端 head 与本地提交一致。
- 未直推 main/beta，未尝试合 beta。

## 新问题

无。
