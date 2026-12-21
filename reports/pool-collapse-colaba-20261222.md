# POOL-COLLAPSE-COLABA-20261222

- Marker: `POOL-COLLAPSE-COLABA-DONE`
- repo: `bridge`
- 分支: `fix/pool-collapse-colaba-20261222`（只推本分支；未合并 beta/main；未部署）
- 基线: `main` = `6e16c99`
- 实现提交: `3757857`（本报告提交随后推送到同一分支）
- 事故: 2026-12-22 ~00:55 colab-a 死亡后 4 路会话同分钟 `migration_exhausted`
  （tasks 7648 validate-cl / 7658 validate-cm / 7660 audit / 7668 oa-verify；
  traces 4a6ae555 / 35298f09 / 27757bbd / 589684f0；task 7625 terminal4 已结算但未合并未部署）

## 1. Gate0（positive）

- 主机名 `19202af7a685` ≠ 控制面 `hcss-ecs-47d5`；`/work` 存在；`/work/bridge` 是 git 仓。
- `origin` = broker 路由 `code.stickland.top/v1/cred/.../stickland1101/bridge.git`；
  `insteadOf` 已覆盖 github/cnb 的 https/ssh 形式；未匿名直连 github 私仓。
- `/work` 磁盘 108G size / 107G avail。
- 凭据只由 capability broker 提供，本报告/日志/提交不含凭据值。

## 2. 事故取证边界（诚实结论：线上证据 UNKNOWN）

在本执行主机上只读检索结果：

- `/work` 全树未命中 incident traces `4a6ae555/35298f09/27757bbd/589684f0`，
  也未命中 tasks `7648/7658/7660/7668/7625`；audit 分支 `git grep` 同样无命中。
- `~/.local/state/bridge` 不存在；`~/.local` 为空；`/work/bridge/reports` 与
  `/tmp/bridge-serve.log` 无 colab-a 事故 traces。

因此：**colab-a 本次线上事故究竟命中哪条代码路径无法在本机直接归因（UNKNOWN）**。
可证明的是代码层失败类型与 terminal4 覆盖边界（见下）；不得把代码路径推断写成
已证实的线上事实。建议入账时分开记录：

- lane 账本/事故账：保留 traces/tasks 原 ID，证据列标 `UNKNOWN (host lacks
  incident traces/state dir)`，不要把 terminal4 标成已上线/已修复该事故；
- 代码账：以本报告红/绿夹具 + 模块冒烟记录残余塌缩口修复。

## 3. terminal4 载荷是否覆盖该失败类型

结论：**部分覆盖，存在残余塌缩口；本分支已补掉。**

- terminal4 分支 `fix/migration-exhausted-terminal4-20261221`（head `d81c654`）
  未合并、未部署，因此事故窗口不能假定已带 terminal4 修复。
- terminal4 已覆盖：`POOL-COLLAPSE-COLABH` H4 根因——旧 `MIGRATE_BUDGET=10m`
  被映射成 `suspendCap`，使 `suspendDeadline == attemptDeadline`，挂起放宽恒假；
  同时带有可等待冷却、墙钟预算不重置、池选路 `LastSelected` 轮转、红绿验收夹具。
- 残余缺口：`BRIDGE_DISPATCH_WAIT`（连接期队列等待预算，默认语义 10m）当时仍被
  `noAltSuspendTTL()` 当成挂起上限；当它与 `BRIDGE_SESSION_MIGRATE_BUDGET`
  相等或更小时，`suspendCap == total`，挂起窗口再次塌成 0。显式短
  `BRIDGE_SESSION_SUSPEND_TTL`（≤ 尝试预算）也被 `migrationConfigFromEnv`
  钳到 `total`，同样塌缩。4 路并发会话读取同一环境配置时会同时进入该形态。
- 本分支导入 terminal4 的迁移塌缩修复链（保留原提交语义）：
  `e8e749d`（terminal3 红夹具）→ `e7cca15`（terminal4 主修复）→ `f27998c`
  （旧契约测试 + lifecycle registry；解决 registry 冲突时只保留
  `colab-pool-last-selected-rotation` 行，未带入另一 lane 的
  `acp-checkpoint-autopush-shadow` 行）→ 验收夹具 `61faa81`/`f40f523`。
- terminal4 链中的 `de4783b` 周期 checkpoint autopush 是独立功能（501 行新文件
  及其测试），不属于本次挂起塌缩根因；本分支未导入，记为债务（见第 8 节）。

## 4. 本分支最小修复

文件与契约：

- `cmd/acp-remote/noalt_suspend.go:47-75`：
  `noAltSuspendTTL()` 只映射显式 `BRIDGE_SESSION_SUSPEND_TTL`（默认 2h，0/off=不限）；
  `BRIDGE_SESSION_MIGRATE_BUDGET` 与 `BRIDGE_DISPATCH_WAIT` 均不再映射为挂起上限。
- `cmd/acp-remote/migrate.go:190-199`：
  `migrationConfigFromEnv()` 仍保留显式 kill switch
  `BRIDGE_SESSION_NOALT_SUSPEND=0/off`（退回旧总预算语义）；
  对正值 `suspendCap`，若 `suspendCap <= total`，按“尝试预算之后的附加挂起窗口”
  处理为 `total + suspendCap`，保证挂起窗口严格大于尝试预算，不再出现
  `suspendDeadline == attemptDeadline`；`0` 继续保持不限。
- `cmd/acp-remote/migrate_exhausted_colaba_test.go`：4 路并发红夹具覆盖
  legacy BUDGET、`DISPATCH_WAIT==BUDGET`、显式短 SUSPEND_TTL 三种形态。
- `cmd/acp-remote/migrate_noalt_suspend_test.go`：更新旧 `DISPATCH_WAIT=45m`
  映射断言为“不得影响挂起上限”，与修复契约一致。
- `docs/lifecycle-registry.md`：更新 `acp-no-alt-suspend-ttl-2h` 行说明；
  `python3 scripts/validate-lifecycle-registry.py` 通过（rc=0，rows=88）。

## 5. 红/绿验收证据（附原始 rc）

统一环境前缀：

```sh
cd /work/bridge && export GOCACHE=/tmp/.cache/go-build GOPATH=/tmp/go GOMODCACHE=/tmp/go/pkg/mod TMPDIR=/tmp BRIDGE_SESSION_TMP=
```

### 5.1 修复前红夹具（提交 `6c21045`）

命令：

```sh
go test ./cmd/acp-remote -run '^TestColabaFourWayExhaustionDoesNotCollapseSuspendCap$' -count=1 -v -timeout 60s
```

原始结果：`RC=1`（0.020s），两个子测试均失败：

```text
session 0: suspendCap=10m0s collapsed to attempt budget total=10m0s; want default 2h0m0s suspend window
--- FAIL: TestColabaFourWayExhaustionDoesNotCollapseSuspendCap/legacy_budget_only
--- FAIL: TestColabaFourWayExhaustionDoesNotCollapseSuspendCap/legacy_budget_and_dispatch_wait_equal
FAIL
```

导入 terminal4 主修复后重新复核：`legacy_budget_only` 已 PASS，但
`legacy_budget_and_dispatch_wait_equal` 仍 FAIL（rc=1，同上错误信息），
证明 `DISPATCH_WAIT` 残余塌缩口确实未被 terminal4 覆盖。

### 5.2 最终修复后绿夹具（提交 `3757857`）

命令：

```sh
go test ./cmd/acp-remote -run '^(TestColabaFourWayExhaustionDoesNotCollapseSuspendCap|TestNoAltSuspendEnvMappingAndCapRegistry|TestMigrationExhaustedSuspendsAndResumesInsteadOfTerminalCancelled)$' -count=1 -v -timeout 120s
```

原始结果：`RC=0`

```text
--- PASS: TestColabaFourWayExhaustionDoesNotCollapseSuspendCap (0.00s)
    --- PASS: .../legacy_budget_only (0.00s)
    --- PASS: .../legacy_budget_and_dispatch_wait_equal (0.00s)
    --- PASS: .../explicit_short_suspend_ttl (0.00s)
--- PASS: TestMigrationExhaustedSuspendsAndResumesInsteadOfTerminalCancelled (1.43s)
--- PASS: TestNoAltSuspendEnvMappingAndCapRegistry (0.00s)
PASS
ok  	github.com/stickland1101/bridge/cmd/acp-remote	1.459s
```

### 5.3 既有 pool-collapse-colabh 验收夹具（未修改语义，仅导入）

命令：

```sh
./scripts/acceptance/pool-collapse-colabh-20261221/acceptance.sh --expect-pass
```

原始结果：`RC=0`

```text
OK   [F2P-1] TestAcceptanceLegacyBudgetDoesNotCollapseSuspendCap -> pass (期望 pass)
OK   [F2P-2] TestAcceptanceFreshIdleLeaseNotStarvedByStableBusyPreference -> pass (期望 pass)
OK   [F2P-3] TestAcceptanceSequentialChooseCollapsesOntoColabH -> pass (期望 pass)
OK   [PROBE-1] TestAcceptanceKaggleTakeoverWhenColabSaturated -> pass (期望 pass)
OK   [PROBE-2] TestAcceptanceSharedPortHidesFreshLeaseFromPool -> pass (期望 pass)
acceptance: 全部符合期望（mode=expect-pass）
```

### 5.4 全量包测试与构建

| 命令 | 原始 rc | 原始结果摘要 |
|---|---|---|
| `go build ./...` | `0` | 无输出 |
| `go vet ./...` | `0` | 无输出 |
| `go test ./internal/sched ./internal/preflight -count=1 -timeout 240s` | `0` | `ok internal/sched 4.736s`; `ok internal/preflight 23.436s` |
| `go test ./cmd/acp-remote -count=1 -timeout 360s` | `0` | `ok github.com/stickland1101/bridge/cmd/acp-remote 96.565s` |
| `python3 scripts/validate-lifecycle-registry.py` | `0` | `GREEN registry=docs/lifecycle-registry.md rows=88 ...` |

## 6. 模块冒烟（真实启动 / 关键路径 / 真实接口调用）

模块：`cmd/acp-remote` 迁移/挂起关键路径。

确切命令：

```sh
cd /work/bridge && export GOCACHE=/tmp/.cache/go-build GOPATH=/tmp/go GOMODCACHE=/tmp/go/pkg/mod TMPDIR=/tmp BRIDGE_SESSION_TMP= && \
go test ./cmd/acp-remote -run '^TestMigrationExhaustedSuspendsAndResumesInsteadOfTerminalCancelled$' -count=1 -v -timeout 120s
```

原始 rc=`0`；关键原始输出：

```text
[acp-remote] trace=t-exhaust3 MIGRATE phase=noalt-wait from=lease-a to=- dur=163ms result=elapsed=0s reason=全部候选不可用: colab-e: 已试过 suspend=true
[acp-remote] trace=t-exhaust3 MIGRATE phase=noalt-wait from=lease-a to=- dur=785ms result=elapsed=1s reason=全部候选不可用: colab-e: 已试过 suspend=true
[acp-remote] trace=t-exhaust3 MIGRATE phase=resume from=- to=lease-b dur=0s result=continue prompt injected: in_flight_user
[acp-remote] trace=t-exhaust3 MIGRATE phase=done from=colab-e to=lease-b dur=294ms result=resumed
--- PASS: TestMigrationExhaustedSuspendsAndResumesInsteadOfTerminalCancelled (1.43s)
PASS
ok  	github.com/stickland1101/bridge/cmd/acp-remote	1.459s
```

该路径不是纯单测：测试在真实 `acpRunner.runTargets` 中起两个真实
`server.Server` 执行端（lease-a/lease-b）和真实 adapter 子进程，通过真实
WebSocket 会话 kill lease-a（1006 abnormal closure），驱动迁移选择/挂起
等待/替换租约 `session/load` 恢复并继续后续 prompt；输出确认挂起等待后成功
`resumed`，未出现终端 `cancelled`。`go build ./...` 另验证整仓可编译。

## 7. 新问题（必须单列）

1. **事故线上证据缺失**：本机无 traces/tasks 命中且无
   `~/.local/state/bridge`，线上归因只能 UNKNOWN；未伪造证据，已给入账建议（第 2 节）。
2. **terminal4 残余塌缩口**：`BRIDGE_DISPATCH_WAIT` 正值 ≤ 尝试预算、或显式短
   `SUSPEND_TTL` ≤ 尝试预算时 `suspendCap == total`；已用红夹具先复现并修复。
3. **验收夹具缺失**：`main` 基线没有
   `scripts/acceptance/pool-collapse-colabh-20261221/`；本分支原样 cherry-pick
   `cdb7979` + `3bb0bba` 导入后运行通过，未改夹具语义。
4. **lifecycle registry 冲突**：cherry-pick `7ef3190` 时 `docs/lifecycle-registry.md`
   冲突；按本 lane 范围只保留 `colab-pool-last-selected-rotation` 影子行，
   未带入 `acp-checkpoint-autopush-shadow`；registry 校验通过。
5. **未合并/未部署状态仍在**：terminal4 与本分支修复均只在特性分支；
   canary/backpressure/deploy 状态保持 **UNKNOWN**，不得按已上线结算。

## 8. 完整流程（资源清单 / 缺失处理 / PLAN 债务）

### 8.1 触及资源与缺失处理

| 资源 | 本分支使用方式 | 若缺失/异常的处理 |
|---|---|---|
| `/work/bridge` 目标仓 | 读取、修改、提交、仅推本分支 | 缺失则先查 `insteadOf`，仍缺按规则要求手工重写后隔离 clone 验证；失败即 blocked 零写停止 |
| `origin` broker 路由 | `git ls-remote`/push 只走 broker | 路由缺失先查 `insteadOf` 并补 rewrite 后验证；未匿名访问私仓 |
| `/work/bridge/reports/pool-collapse-colabh-20261221.md` 等证据 | 从远端分支只读核对 | 本机无该文件/无事故 traces 时保持 UNKNOWN，不臆造 |
| `scripts/acceptance/pool-collapse-colabh-20261221/` | 原样导入后运行 `--expect-pass` | 若提交不可达则验收阻塞；已由 `cdb7979`/`3bb0bba` 恢复 |
| `~/.local/state/bridge` | 只读检查，确认不存在 | 不创建伪造事故证据；ledger/入账按 UNKNOWN 记录 |
| `.pi/mcp.json`（untracked） | 保持未跟踪、未提交 | 不清理、不纳入提交 |
| `/tmp` Go 缓存与测试日志 | 仅作为本机临时构建/取证输出 | 缺失只会变慢，可按统一环境前缀重跑 |

### 8.2 PLAN 债务（本仓无 `PLAN.md`，`BRIDGE_PLAN_PATH`/`PLAN_PATH` 未设置）

`lane-ledger reconcile` 在本机将得到 `plan_available=false`；以下债务记入本报告，
待有 PLAN 真相源时同步入账：

1. `de4783b`（周期 checkpoint autopush，含 `session_checkpoint.go` 等 501 行）
   未导入本分支：属独立功能，需由对应 lane 合并/部署；与本塌缩修复解耦。
2. terminal4 与本分支残余修复尚未合并、未部署、未 canary：需后续集成窗口按
   merge owner 流程验证 head 与线上版本后再关闭事故。
3. `POOL-COLLAPSE-COLABH` H2（同端口 exclusive 策略隐藏 fresh lease）在既有
   PROBE-2 中仍作为已知限制记录；本分支未改 `internal/preflight` 选择策略，
   需单独 lane 决策是否放宽/改造端口策略。
4. 事故 traces/tasks 未在本机落地：需要从持有原 tasks/DB/transcript 的节点补证，
   才能把 colab-a 线上归因从 UNKNOWN 升级为具体代码路径。

## 9. 结算声明

- 仅推送分支 `fix/pool-collapse-colaba-20261222`；未合并 beta/main；未部署。
- 红夹具先在 pre-fix 提交复现（rc=1），最终修复后转绿（rc=0）；既有
  pool-collapse-colabh 验收 `--expect-pass` rc=0；全量 `cmd/acp-remote`、
  `internal/sched`、`internal/preflight` 测试 rc=0；`go build/vet ./...` rc=0。
- 线上归因、canary、backpressure、deploy 状态：**UNKNOWN**（不冒充 PASS）。
- 最终 self-check 由 `git ls-remote origin refs/heads/fix/pool-collapse-colaba-20261222`
  确认 head ≠ 基线 `6e16c99` 且唯一提交数 > 0（结果随最终结算消息/lane inbox 上报）。

`POOL-COLLAPSE-COLABA-DONE`
