# RELAY-LEASE-REGISTER-REJECT 复核（重复派发）

- Lane: `relay-lease-register-reject-20261218`
- Marker: `RELAY-LEASE-REGISTER-REJECT-DONE`
- 基线: `beta=b1a87c4`（任务指定；本次复核时 `origin/beta` 已前进到 `93c10c4`，不影响本结论）
- 结论: **基线已包含该修复，无需新增代码**。本次只做复核与证据固化。

## Gate0 / 落点证据（2026-12-18 新沙箱）

- `hostname` = `41c86643c6a5`（不是控制面 `hcss-ecs-47d5`）
- `pwd` = `/work/bridge`；`/work` 存在
- 隔离 clone：`git clone https://github.com/stickland1101/bridge.git /work/bridge-lane-relay-reject` 成功（走 broker rewrite）
- `git config --global` 含 `url.https://code.stickland.top/.../github/.insteadOf https://github.com/`
- `credential.helper` = `!cred-git-helper`
- `df -h /work`：108G，可用 107G（>20G）

## 定位结果

- 校验：`internal/relay/relay.go` `verifyLease` / `verifyLeaseInFiles`
- 降噪：`logLeaseReject` + `leaseRejectLog`（按 `name\x00lease`，默认 60s 窗口；窗口结束带出“此前 N 次未记录”）
- 自愈：`invalidateStaleLeaseRegistration`（旧 lease 已失活时摘除旧注册并关闭；新 lease 由 `admitRegister` 的 `leaseSwitch` 接管）
- 回归：`internal/relay/relay_lease_register_reject_test.go`

## 重复派发证据

- `git merge-base --is-ancestor 5f80401 b1a87c4`：成立
- `5f80401 fix(relay): suppress stale lease register rejects and invalidate on rotation`，commit message 含 `RELAY-LEASE-REGISTER-REJECT-DONE`
- `git ls-remote origin refs/heads/fix/relay-lease-register-reject-20261218` = `5f80401fdb4490ea86db07540eedaf7f23735dce`
- 控制面 lane inbox 已有同 lane 的 `start` / `milestone` / `done`（done 于 2026-12-17T16:31:24Z 记录同一 commit）

## 验收复核（改前 / 改后）

改前（隔离 worktree `5f80401^`，临时测试，未提交）：

```
$ go test ./internal/relay/ -run TestLaneBeforeLeaseRejectSpamAndNoInvalidate -count=1 -v
BEFORE reject-logs=20
BEFORE first-reject="REGISTER lease reject name=colab-a lease=\"OLD-LEASE\": lease 标识与活跃租约不符"
BEFORE agents-after-rotation=[{colab-a 127.0.0.1:36316 ...}]
```

改后（`b1a87c4`）：

```
$ go test ./internal/relay/ -run 'TestRegisterLeaseRejectRetrySuppressedWithExpectedActualSummary|TestLeaseRotationInvalidatesOldRegistrationAndAcceptsNewLease' -count=1 -v
--- PASS: TestRegisterLeaseRejectRetrySuppressedWithExpectedActualSummary
--- PASS: TestLeaseRotationInvalidatesOldRegistrationAndAcceptsNewLease/different runID
--- PASS: TestLeaseRotationInvalidatesOldRegistrationAndAcceptsNewLease/same runID
ok  github.com/stickland1101/bridge/internal/relay
```

该验收覆盖：20 次旧 lease 重试只留 1 条拒绝日志；窗口后日志带出 19 次抑制计数；不同旧标识独立计数；鉴权仍拒绝非法 lease；合法 lease 仍可注册；轮换后旧注册失效且新 lease 可接管。未放宽任何鉴权判定。

全包与竞态：

```
$ go test ./internal/relay/ -count=1
ok  github.com/stickland1101/bridge/internal/relay
$ go test -race ./internal/relay/ -count=1
ok  github.com/stickland1101/bridge/internal/relay
```

## 冒烟

无。本次未修改任何生产模块（纯复核/报告）；验收测试本身已通过真实 HTTP/WS 注册握手（httptest relay + WebSocket dial）完成。

## 新问题

- 重复派发：同一 lane 已在 `5f80401` 完成并合入 beta，本次又被派发；建议派发前按 marker/branch 去重。非阻塞，不影响代码。
