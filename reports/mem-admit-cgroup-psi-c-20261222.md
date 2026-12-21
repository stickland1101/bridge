# MEM-ADMIT-CGROUP-PSI-C-20261222（续 7708）

- 分支：`fix/mem-admit-cgroup-psi-c-20261222`
- marker：`MEM-ADMIT-CGROUP-PSI-C-DONE`（尚未声明）
- 续跑基线：`449736a8cd2aeabe0eeb88a5629d6b57d283c679`
  （`origin/fix/mem-admit-cgroup-psi-b-20261222`，基于 beta `176a35c2`）
- 约束：从 `449736a8` 续，只补剩余项；不整读大文件、不重做已在 checkpoint 的改动；
  只推本分支，不合 beta/main、不部署。

## Gate0（实核）

| 检查 | 结果 |
|---|---|
| hostname 不是 `hcss-ecs-47d5` | `cf3a990c1785`，通过 |
| `/work` 存在 | 通过（`/work/bridge` 等） |
| 目标仓是 git 仓 | `/work/bridge`，通过 |
| remote 经 insteadOf 指向 `code.stickland.top` broker | github https/ssh、cnb https/ssh 四条 rewrite，通过 |
| df 充足 | `/work` overlay 可用 100G（8% used），通过 |

结论：继续，非 BLOCKED。

## 初始 checkpoint

已从 `449736a8` 建分支并推送。`branch OK`（初推）。
后续按 30 分钟节奏补 checkpoint，完成后再声明 marker。

## 续补四项（从 449736a8 的既有 checkpoint 继续）

### 1) 加权 MB 预算 + CPU 核预算（已完成，已推 0c3aba0b）
- `internal/sched/budget.go`：`WeightedDemand{MemMB,CPUCores}`、`WeightedBudgetResult`、
  `BudgetRejectMem/BudgetRejectCPU`，基于 MEM-1 画像 `ProfileEstMB`/`CPUCores`。
- `LocalPolicy.CPUBudgetCores`（`cpu_budget_cores`），**0 = 不限**；未配置时不触发 CPU 门。
- `AdmissionLedger.Admit`：缺省成本取画像 p90；**显式成本（平台期窗口/声明值）优先保留**，
  不与平台期窗口口径混算；仅补齐 `CPUCost`。
- 账本 `reservation.cpu_cost` 汇总在途 CPU 预留；`ReadState` 不可用 fail-open 记
  `state_unavailable`。`mem_unknown`/`cpu_unknown`/`state_unavailable` 均记
  `event=sched_admission_fail_open` 审计日志（fail-open 记账）。
- 测试：`TestWeightedBudgetUsesProfileMBAndCPUCores`（claude/build-go=450MB/1.5核，
  CPU 门拒 claude 放 pi）、`TestWeightedBudgetFailOpenRecordsReason`
  （`mem_unknown,cpu_unknown`）。

### 2) waiting_token 僵尸豁免 + wait/exec 分段（已完成）
- `internal/taskqueue/taskqueue.go`：`Ticket.Phase`（`waiting_token` → `exec`，旧票据空值按
  waiting_token）；`Store.SetPhase`；`Store.WaitingTokenSet()` 只返回仍存活且未过期的
  waiting_token 票据（死/僵尸/超时票据不豁免）。
- `internal/sched/reap.go`：`ReapConfig.WaitingTokens func() map[string]bool`；
  `reclaimQueueTimeouts` 对命中 waiting_token 的连接跳过 queued 僵尸回收（还没有 agent
  进程是预期状态），不影响远端 `RemoteQueuedTimeout` 的 `/proc` io 静默规则。
- `cmd/bridge/sched_reap.go` 注入 `taskqueue.Open("").WaitingTokenSet`；
  `cmd/bridge/exec.go` 入队标 `waiting_token`，拿到队首尝试分配时切 `exec`，分配失败回落
  `waiting_token`，成功取到 target 置 `exec` 后 Leave（wait/exec 分段）。
- 测试：`TestWaitingTokenPhaseAndZombieExemption`（默认分段、豁免集合、切 exec 不再豁免、
  死票据不豁免）。

### 3) fail-open 准入记账（已完成）
- `internal/sched/colab.go`：内存口径 `mem_source=unknown/stale` 且存在 est/预留时，放行前
  记录 `mem_admit fail-open` / `event=sched_admission_fail_open` / `reason=mem_unknown`
  （backend、kind、mem_source、est_mb、reserved_mb；不含凭据）。
- 平台期账本侧 `mem_unknown`/`cpu_unknown`/`state_unavailable` 同事件同字段；
  正常放行仍 `mem_admit` INFO 一行（放行/拒绝/来源/投影值/上限）。
- 权限类错误仍显式失败，不归入 fail-open。

### 4) 嵌套环境继承（已完成）
- `internal/client/client.go`：`SessionWithEnvTraced` / `SessionResumableWithEnvTraced`，
  白名单环境键以 `env` query 传给执行端（值不进日志）。
- `internal/server/session.go`：`sessionEnvFromQuery` 白名单校验：仅 cfg.EnvPassthrough、
  `BRIDGE_*`（不含 SECRET/TOKEN/PASSWORD/CREDENTIAL/_KEY）与 NODE_OPTIONS/
  UV_THREADPOOL_SIZE/LANG/LC_ALL/TZ；均合并进 `startSession` extraEnv，会话专属 TMPDIR
  优先；通过 `serveResumable`/`serveLegacy` 传递，兼容旧客户端。
- `cmd/bridge/shim.go`：`nestedSessionEnv()` 读取 `BRIDGE_ENV_PASSTHROUGH` + 默认运行键
  （跳过密钥类键），经 env-aware session 方法发送；复用既有 `remoteEnvArgvWithEnv`/`-env-passthrough`。
- 测试：`TestSessionEnvFromQueryAllowlistAndSecretReject`（白名单放行、密钥/未知键拒绝）。

## 验证（真实命令 + 原始 rc）
- `go build ./...` → `BUILD_RC=0`
- `go vet ./...` → `VET_RC=0`
- `go test ./internal/sched ./internal/taskqueue ./internal/server ./internal/client ./cmd/bridge -run 'TestWeightedBudget|TestMemProfile|TestWaitingToken|TestSessionEnvFromQuery|TestNoSelf|TestMemAdmission|TestDedupe|TestPoolAdmission' -count=1` → `TEST_RC=0`
- `bash scripts/acceptance/mem-admit-cgroup-psi-20261221/smoke.sh` → `SMOKE_RC=0` / `SMOKE_WRAPPER_RC=0`（含 `mem_admit fail-open` 真实日志行）

## 全流程（资源与缺失处置）
- 触碰资源：`internal/sched/{budget.go,budget_test.go,memprofile.go,policy.go,plateau.go,plateau_bucket.go,decide.go,reap.go,colab.go}`（内存/CPU 预算 + 平台期账本 + 回收豁免）、
  `internal/taskqueue/taskqueue.go`（队列分段/豁免集合）、`cmd/bridge/{exec.go,sched_reap.go,shim.go}`、
  `internal/client/client.go`、`internal/server/session.go`、报告与本分支 git 历史。
- 文件缺失：按磁盘现状重建 worktree（`git worktree add -B fix/mem-admit-cgroup-psi-c-20261222 origin/fix/mem-admit-cgroup-psi-c-20261222`），
  源码/提交以远端分支为单一事实源；运行环境缺失（`/work` 不存在或 hostname 命中 `hcss-ecs-47d5`）→ BLOCKED，不写盘。
- 凭据：仅经 capability broker（repo remote 经 insteadOf → `code.stickland.top`），不落日志/报告/提交。
- 欠账进 PLAN：Windows 仅交叉编译未真跑；PSI 仍仅观测非硬门；健康/冷却仍按 backend 名；
  waiting_token 豁免当前按 ticket ID 精确匹配连接 id（若后续 trace 与 codeg thread id 不同需映射表）；
  嵌套 env query 走 URL（长值受代理 URL 长度限制，后续可改 Hello 字段）。

MEM-ADMIT-CGROUP-PSI-C-DONE
