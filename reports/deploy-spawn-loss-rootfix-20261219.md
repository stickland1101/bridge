# 6246 根治：部署窗 credential-plane hold

- 日期：2026-12-19
- 分支：`fix/deploy-spawn-loss-20261219`
- 目标：`beta`（不部署）
- Marker：`DEPLOY-SPAWN-LOSS-DONE`

## 根因

生产任务记录（`tasks.jsonl`，trace `1a68d571`）在部署重建容器窗内连续 5 次
`capability_unavailable`，最后一次是：

```
no capability could be issued: capability-only: capability issuance failed:
cred-dispatch: resolve parent lease binding: cred-dispatch: admin socket:
Get "http://unix/v1/capability/self": dial unix
/home/collin/.local/state/bridge/cred-broker/admin.sock: connect: no such file
or directory (backend=colab-c trace=1a68d571); refusing static-PAT fallback
```

同 trace 的 5 条 end 记录耗时约 5.1s/8.9s/13.0s/18.4s/22.6s，说明它在每条候选
租约上都尝试签发，全部因 broker 不在而失败，随后 fail-closed。codeg 侧最终只看到
spawn 被取消，任务丢失。根因不是某条租约坏，而是部署窗内 credential plane 整体
不可达，派发路径没有把这种“短暂全局不可用”当成可等待状态。

## 修复（单机制）

新增 `cmd/acp-remote/cred_deploy_hold.go`，把部署窗当作排队/暂停条件：

1. `credPlaneUnavailableReason()` 探测 broker admin unix socket；lease 模式下
   同时看 parent token 文件。只把 `ENOENT`/`ECONNREFUSED`/`EAGAIN`/超时视为部署
   窗；权限、路径长度等永久配置错误保持原来的立即失败。
2. `runAcp` 在已有候选租约、但 credential plane 不可达且还有 wait budget 时，
   强制进入既有 deferred-handshake 排队（本地应答 initialize/session-new），
   不再先去每条租约上烧 capability 失败。
3. `awaitAdmission` 在交出租约前执行 `holdForCredPlane`：按既有
   `BRIDGE_DISPATCH_RECHECK` 退避重探，直到 broker 回来或排队 deadline。
4. deadline 耗尽走既有 `queueExhausted`：显式 `dispatch_queue_exhausted` 错误，
   不无限重试，也不再静默 cancelled。

该机制同时覆盖“部署 drain/暂停门”“短暂不可用退避重试”“失败回队/重派”，且只在
credential dispatch 已配置、deferred 排队路径生效；普通 spawn 不受影响。

## 验收

### FAIL_TO_PASS（修复前原文）

命令：

```
go test ./cmd/acp-remote -run 'TestAwaitAdmission(HoldsDuringCredBrokerDeployWindow|FailsAfterCredBrokerOutageBudget)' -count=1 -v
```

修复前 `rc=1`：

```
--- FAIL: TestAwaitAdmissionHoldsDuringCredBrokerDeployWindow (0.24s)
    cred_deploy_hold_test.go:50: spawn was admitted before the broker returned: elapsed=30.575µs < downtime=240ms
--- FAIL: TestAwaitAdmissionFailsAfterCredBrokerOutageBudget (0.00s)
    cred_deploy_hold_test.go:69: expected no targets after the outage budget, got 1
FAIL
FAIL	github.com/stickland1101/bridge/cmd/acp-remote	0.262s
```

### 同一脚本修复后

`rc=0`：

```
--- PASS: TestAwaitAdmissionHoldsDuringCredBrokerDeployWindow (0.24s)
--- PASS: TestAwaitAdmissionFailsAfterCredBrokerOutageBudget (0.18s)
PASS
ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.436s
```

### PASS_TO_PASS

- `go test ./cmd/acp-remote -count=1`：全包运行，仅
  `TestDeferredSessionNewFrameIsSingleLineNDJSON` 因 TempDir 清理竞态失败
  （`directory not empty`），单独重跑该测试 `PASS`；与本次改动无关。
- 正常部署窗冒烟：broker 一开始就在线，`hold_lines=0`，直接走正常派发。
- `lane_notify`：真实调用返回 `{"ok": true, ..., "seq": 1}`。
- clone 通路：两次从 `/work/bridge` 的 broker origin URL 隔离 clone 成功。

## 冒烟

真实二进制：`go build -o /tmp/lane-deploy-spawn-loss/acp-remote ./cmd/acp-remote`。
真实服务：本地 unix admin socket（Python 监听器延迟 600ms 出现）+ 本地 HTTP
`/v1/health` 假后端；`backends.json` 含一条可准入后端。

关键命令（省略重复的假服务代码，环境变量完整）：

```
HOME=$S/home \
BRIDGE_CRED_DISPATCH=on \
BRIDGE_CRED_ADMIN_SOCKET=$S/admin.sock \
BRIDGE_CRED_URL=https://code.stickland.top/v1/cred \
BRIDGE_CRED_DECLARATION='{"repo":"stickland1101/bridge.git","grants":[{"entry":"git/github","ops":["fetch"]}]}' \
BRIDGE_DISPATCH_WAIT=3s BRIDGE_DISPATCH_RECHECK=200ms \
timeout 8 /tmp/lane-deploy-spawn-loss/acp-remote -log \
  -config $S/backends.json -cwd /tmp -trace smoke-targets-deploy \
  -tasks off -wait 3s -backend smoke -adapter /bin/true </dev/null
```

`rc=1`（假后端没有实现 artifact 接口，符合预期；部署窗关键路径已完成）：

```
[acp-remote] trace=smoke-targets-deploy DISPATCH-CRED-DEPLOY-HOLD admin socket /tmp/.../admin.sock: dial unix /tmp/.../admin.sock: connect: no such file or directory
[acp-remote] trace=smoke-targets-deploy DISPATCH-DEFER-ON trace=... budget=3s：暂无可用租约，先与 codeg 完成握手，租约到位后延迟绑定
[acp-remote] trace=smoke-targets-deploy DISPATCH-CRED-DEPLOY-HOLD trace=... reason=admin socket ... no such file or directory
[acp-remote] trace=smoke-targets-deploy DISPATCH-CRED-DEPLOY-RESUME trace=... held=803ms
[acp-remote] trace=smoke-targets-deploy DISPATCH-DEFER-OFF trace=...（握手尚未开始，租约到了就直接建会话）
[dispatch-decision] ... stage=spawn outcome=fatal error_code=artifact_failed ... err=探测远端 adapter /bin/true: 404 Not Found
[acp-remote] trace=smoke-targets-deploy SESSION-END error_code=artifact_failed exit=1 stderr=
```

真实不可用超时冒烟（broker 始终不出现，wait=1s）：

```
[acp-remote] trace=smoke-deploy-hold DISPATCH-CRED-DEPLOY-HOLD ... connect: no such file or directory
[acp-remote] trace=smoke-deploy-hold DISPATCH-CRED-DEPLOY-TIMEOUT ... held=1.001s ...
[acp-remote] trace=smoke-deploy-hold DISPATCH-QUEUE-EXHAUSTED ... 连接期排队预算耗尽（1s）...
```

`rc=1`，显式 `dispatch_queue_exhausted`，无无限重试。

## 新问题

- 会话网关错误在本次执行中两次把隔离 clone 变成“无 .git”的恢复快照目录，
  untracked 测试文件内容不在 recovery bundle 里。已通过已推送的 checkpoint
  分支和 `/tmp` 备份恢复，但这会让未推送的本地工作丢失。建议迁移时保留 `.git`
  与 untracked 内容，或在恢复清单里明确提示“必须从远端 checkpoint 重建”。
- `cmd/acp-remote` 全包测试存在既有的 TempDir 清理竞态
  （`TestDeferredSessionNewFrameIsSingleLineNDJSON`），建议另案加隔离/重试，
  与本修复无关。
