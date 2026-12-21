# 放置前 checkout 就绪门（v2）

- 任务：`fix/checkout-readiness-gate-v2-20261216`
- 结算 marker：`CHECKOUT-GATE-V2-1745-DONE`
- lane：`lane-checkoutgate1745`
- 基线：`beta`（克隆时 `19771539d91ed0f0230130392190224c29e10d71`）
- 代码提交：`3f7e92ccf2ec228668d6f1463ed0e8791d56ce76`

## 背景与根因

5573 的 lane-checkoutgate1633 已结算但未推分支，只留下 PENDING_EDITS。根因是
`workspace_sync` 只推会话 `HOME=/tmp`，`/work` 下的仓库从未被推送；放置时也不
校验目标目录是不是可用 checkout，空仓/缺 origin/HEAD 无效的租约照样被绑定，
导致 11 个 lane 共 23 次 blocked。

`fix/checkout-readiness-gate-20261216` 与 v2 分支在远端都不存在（`ls-remote`
两次核查），因此从 `beta` 起 v2 分支续做。

## 改动

- `internal/sched/checkout.go`（新增）
  - `CheckoutProbe{Exists,GitDir,HeadOK,Origin,OriginReachable,Detail}`：
    `Ready()` 要求目录存在、`.git` 存在、HEAD 有效、origin 非空且可达。
  - `DecideCheckoutRepair(probe, repairTried)`：就绪放行；首次未就绪修复；
    修复后仍坏隔离。
  - `ColabHealth` 隔离字段的落盘：`QuarantineCheckout`（无到期时间）、
    `ClearCheckoutQuarantine`（只由就绪探测调用）。
- `internal/sched/colab.go`
  - `ColabHealth` 增加 `checkout_quarantined/checkout_path/checkout_reason/
    checkout_since`。
  - 准入时把真实租约名下的隔离字段合并到候选名；隔离命中返回
    `checkout_not_ready`（普通 reject，不驱逐在跑会话）。
  - `NoteSuccess` 不再顺带清掉隔离：隔离只能由就绪探测清除。
- `internal/sched/decide.go`
  - 新增 `WaitReasonCheckoutNotReady = "checkout_not_ready"`、中文说明与优先级
    （位于 `lease_degraded` 之后、`cooldown` 之前）。
- `cmd/acp-remote/main.go`
  - 把 `maybePushWorkspace` 的推送段拆成 `pushWorkspaceNow`，供门的一次修复复用。
  - 绑定前执行 `ensureCheckoutReady`：探测 `.git`/HEAD/origin 可达性；未就绪先
    无条件重推一次，仍坏则写隔离并换下一条租约，不绑定。修复重推失败按普通
    推送失败处理，继续阻断绑定。
- 测试：新增 `internal/sched/checkout_test.go`、`cmd/acp-remote/checkout_gate_test.go`；
  迁移/冷启动/延迟绑定的集成测试远端目录改为真实 checkout（带 origin）。

## 验证（命令与结果）

```
$ go test ./internal/sched ./cmd/acp-remote -count=1 -timeout 20m
ok  github.com/stickland1101/bridge/internal/sched  2.143s
ok  github.com/stickland1101/bridge/cmd/acp-remote  80.559s

$ go test ./internal/... -count=1 -timeout 20m
ok  github.com/stickland1101/bridge/internal/preflight  18.525s
ok  github.com/stickland1101/bridge/internal/sched      2.221s
ok  github.com/stickland1101/bridge/internal/server     27.134s
...（全部 internal 包 ok）

$ go build ./...
$ go vet ./internal/sched ./cmd/acp-remote
（均通过）
```

验收用例：

- 空仓租约被隔离：`TestCheckoutQuarantineBlocksAdmissionUntilCleared`、
  `TestCheckoutGateQuarantinesEmptyLease`、`TestCheckoutGateQuarantinesUnreachableOrigin`。
- 就绪租约正常放置：`TestCheckoutGateAllowsReadyLease`、`TestCheckoutProbeReady/ready`。
- 隔离不随冷却到期、也不被 `NoteSuccess` 清掉：
  `TestCheckoutQuarantineSurvivesNoteSuccess`。

## 分支

- 分支：`fix/checkout-readiness-gate-v2-20261216`
- 已推送远端；核头命令：
  `git ls-remote --heads origin refs/heads/fix/checkout-readiness-gate-v2-20261216`
- 代码提交 `3f7e92c`；本结算报告单独成提交，最终 head 以 `ls-remote` 输出为准。
- 未合入 `beta`/`main`（按任务只推自己的 fix 分支）。

## 新问题

无。
