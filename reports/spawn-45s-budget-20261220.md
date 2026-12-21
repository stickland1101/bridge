# Spawn 45s total budget / backend-switch starvation（20261220）

- 结论标记：`SPAWN-45S-BUDGET-DONE`
- 状态：`settled-pending-merge`（仅推送分支；未合入 `main`/`beta`，未部署，未改线上配置）
- 交付分支：`fix/spawn-45s-budget-20261220`
- 基线：`main=426434bc2fdb547e970fec41e57c817d85afdb2d`（PR #47 已合入）
- 隔离工作区：`/tmp/lane-spawn45s-20261220-02/repo`（克隆自远端分支，未修改共享 `/work/bridge`）
- 分支头：以推送后的 `origin/fix/spawn-45s-budget-20261220` 为准（fail-first=`48b78be`，修复+报告提交紧随其后；settlement 记录最终 SHA）

## 1. 定位结论（45s 到底在哪里、为何被后端切换吃掉）

**45s 是 cold-start ready budget，不是 session load push timeout：**

- `cmd/acp-remote/coldstart.go:52`（基线 `426434b`）：`coldStartReadyBudgetDefault = 45 * time.Second`；可由 `BRIDGE_COLDSTART_READY_BUDGET` 覆盖（默认未覆盖时就是 45s）。
- `cmd/acp-remote/coldstart.go:133-143`：`newColdStart` 在构造时立刻写 `start=now`、`deadline=now.Add(cfg.readyBudget)`。
- `cmd/acp-remote/main.go:2869`：`r.enableColdStart()` 在 `runTargets` 之前调用（`main.go:2882` 才进 `runTargets`），因此 **45s 计时器在首个候选的预派发准备（artifacts/config/probe/MCP tunnel/workspace push/checkout/cred sync/refresh/argv/env upload）之前就开始了**。
- `cmd/acp-remote/main.go:2202`：root context 是 `coldStartContext()` (`coldstart.go:533` 的 `context.WithCancel`)，传给 `runTargets` 及所有候选准备/会话步骤。
- `cmd/acp-remote/coldstart.go:227`：`watch/tick` 到 `deadline` 判过期；`coldstart.go:326-361` teardown 发显式 JSON-RPC 错误后，`coldstart.go:357-358` 调 `c.r.cancelRun()`，直接取消上面的 root context。
- 结果：第 1 候选的慢步骤（例：MCP 503 约 12s、checkout/sync/refresh 等）与后续候选共享同一个 45s 计时器；到点后 root ctx 被 cancel，循环里后续候选的 HTTP/exec 立刻返回 `context canceled`/`context deadline exceeded`，却被旧逻辑按 `artifact_failed` / `cred_refresh_failed` / `mcp_tunnel_failed` 记录甚至 `outcome=fatal`。这解释了 7 条无 `external cancelled` 的任务 `dur_ms=45006–45032`（45s + 收场/落盘开销），也解释了三条候选都出现过但仍全部 fatal。
- 独立值核对：`session_load.go:152` 的 `sessionLoadPushTimeout=45s` 是另一个用途（session push），不是本次 spawn 总预算；本次未改。
- 调用方（codeg）侧精确 wait/cancel 代码不在本仓库，也未找到 `/work/codegacp` 源码；只能从生产 traces 观察到 created→cancelled 约 50s 且本地 45s deadline 先触发。**调用方精确实现/为何观测 ~50s：UNKNOWN**；本地证据足以确认 45006–45032ms 来自本进程 45s budget，而非 codeg 的 50s 截止。

## 2. 基线（修复前）原始失败证据（fail-first）

`cmd/acp-remote/spawn_45s_budget_acceptance_test.go` 在基线 `426434b` 上先跑 `TestSpawnBudgetF[123]`，原始失败（未改测试、未修代码）：

```text
F1 FAIL: want failover to healthy lease-b and exit 0, got code=1
  fatal="远端工件准备失败: 探测远端 adapter /bin/true: stat /bin/true: Get \"http://127.0.0.1:41745/v1/fs/stat?path=%2Fbin%2Ftrue\": context canceled (backend=lease-b trace=t-45s-f1)"
  decisions: outcome=next error_code=artifact_failed ... then outcome=fatal error_code=artifact_failed
F2 FAIL: canceled/budget-exhausted context must terminate, not select another candidate: {action:0 code:0 fatal:}
F3 FAIL: dead-adapter budget exhaustion decision must be queue/spawn_budget_exhausted:
  recorded outcome=fail error_code=coldstart_timeout
```

fail-first 测试先单独提交并推送到 `origin fix/spawn-45s-budget-20261220`：`48b78be test(acp-remote): fail-first 45s spawn budget acceptance (F1/F2/F3)`。

## 3. 修复机制（只改 spawn 时间预算/超时语义）

- `coldstart.go`：
  - 新增 `armed`，`newColdStart` 不再启动计时；新增 `arm()` 在每次候选真正进入 `runSession` 前调用（`main.go`），每个候选获得独立 ready budget。重臂只清本次候选的握手观测 `initSeen`/过期状态；**保留客户端连接级状态**（`pending/order`、`localInit/localInitIDs`、`closedIDs`、prompts/progress），确保换端时仍未被应答的 `session/new` 等请求不会丢失终局错误帧。
  - `tick()` 未 `armed` 不判过期；adapter 自己回了 initialize 只结束本轮窗口不再永久 stop watcher（后续候选可重新 arm）；`stopColdStart` 仍最终关闭。
  - 保留原有阶段 A 本地 initialize 应答/迟到应答按 id 丢弃、阶段 B `-32001` 显式错误与 session error notice、10s `$/progress` 行为。
- `spawn_breaker.go`：
  - 新增 `spawnBudgetCause()` / `spawnBudgetExhausted()`：同时识别 root ctx 取消和 coldstart 超时；**步骤内局部超时不命中**（仍走正常瞬态换端）。
  - 新增 `spawnBudgetExhaustedResult(...)`：写 `outcome=queue error_code=spawn_budget_exhausted reason=spawn_budget_exhausted`（coldstart 真超时保留 `coldstart_timeout` 任务码以兼容既有契约），撤销 dispatch credential（cancelled=true）、释放 inflight；除已由 coldstart teardown 发过显式错误帧的情形外走可恢复 fatal surface；不再选下一候选、不烧 spawn breaker。
  - `handleTransientSpawnFailure` / `waitSpawnBackoff` 失败路径在上下文已耗尽时提前走上述分类，不再继续 `/fatal artifact/cred/MCP` 或误退避。
- `main.go`：
  - 新增仅时间预算常量：`spawnPrepStepTimeout=30s`、`spawnProbeStepTimeout=12s`、`spawnMCPTunnelTimeout=15s`（不是容量/槽位上限）。
  - 给 artifacts、agent config、probe、MCP tunnel、workspace push、checkout readiness、pi cred sync、dispatch cred refresh、capability issue、argv/env build 加 `context.WithTimeout` 局部边界；`runTargets` 循环顶、`handleStepError`、`handleSessionResult`（clean exit 0 除外）、cold-timeout 分支统一检查预算耗尽并终止。
  - `runTargets` 进入 session 前调用 `r.cold.arm()`，让 slow first-candidate prep 不再消耗 ready budget；artifact breaker 仅对非瞬态错误标记；checkout quarantine 在预算耗尽时不抢占分类。
  - 保留 6900 既有瞬态失败换端、短 breaker、503 退避、确定性配置/凭据 fatal 语义。
- `cred_refresh.go`：
  - `runLaneRefresh` 的远端 exec `TimeoutS` 从 150 收紧到 30，与外层 30s prep 时间预算一致，防止单个 refresh 占用整个 spawn 预算。

### 步骤超时前后对照表

| 步骤 | 修复前 | 修复后（仅时间预算） |
|---|---|---|
| cold-start ready 45s 起算点 | `enableColdStart` 在 `runTargets`/准备之前起算，所有候选共享同一 45s；到点 cancel root ctx | 每个候选在进入 `runSession` 前 `arm()` 独立起算；预派发准备不消耗；到点仍终止不换端 |
| artifacts ensure | 无外层步骤超时，跟随 root ctx（45s 共享） | `spawnPrepStepTimeout=30s`；瞬态 503/超时走换端，不标 artifact breaker |
| agent config | 无外层步骤超时 | 30s |
| agent probe | 无外层步骤超时 | `spawnProbeStepTimeout=12s` |
| MCP tunnel/wrapper | 无外层步骤超时（内部单操作 10/30/12s，累计可超 45s） | `spawnMCPTunnelTimeout=15s` |
| workspace push/sync | 无外层步骤超时（内部 session sync/load 等另有更长值） | 30s |
| checkout readiness/quarantine probe | 无外层步骤超时 | 30s；预算已耗尽时不再误标 quarantine next |
| pi credential refs sync | 无外层步骤超时 | 30s |
| dispatch credential refresh | 无外层；`runLaneRefresh` TimeoutS=150 | 外层 30s；`cred_refresh.go:233` TimeoutS=30 |
| capability/dispatch credential issue | 无外层步骤超时 | 30s |
| argv/env upload（`buildArgvForTarget`） | 无外层步骤超时 | 30s |
| 预算耗尽时的错误分类 | 继续换端，随后 `artifact_failed`/`cred_refresh_failed`/`mcp_tunnel_failed` fatal，可能烧 breaker | `outcome=queue reason=spawn_budget_exhausted`；不换端、不烧 spawn breaker；coldstart 真超时任务码保持 `coldstart_timeout` |

## 4. 修复后验收与回归结果

- 验收测试（修复后，短 `TMPDIR=/tmp/ls45t`，隔离 `GOCACHE`/`GOTMPDIR`）：

  ```text
  go test -vet=off ./cmd/acp-remote -run 'TestSpawnBudgetF[123]' -count=1 -v
  --- PASS: TestSpawnBudgetF1PrepDelayDoesNotConsumeReadyBudget (0.68s)
  --- PASS: TestSpawnBudgetF2CanceledContextNeverNextOrBreaker (0.00s)
  --- PASS: TestSpawnBudgetF3DeadAdapterQueueClassified (0.17s)
  RC=0
  ```

  F1 真实决策链（慢首个候选只走瞬态换端，不成为 artifact fatal）：

  ```text
  [dispatch-decision] trace=t-45s-f1 stage=spawn outcome=next error_code=env_upload_failed backend=lease-a step=环境下发失败 reason=transient_failover failures=1 err=写入远端 env 文件: 503 Service Unavailable: service unavailable: busy
  ... 随后 select backend=lease-b / checkout / capability ok / session start backend=lease-b / exit 0
  ```

  F2 取消/耗尽 context 直接终止：`outcome=queue error_code=spawn_budget_exhausted backend=lease-a step=MCP 隧道准备失败 reason=spawn_budget_exhausted`，未选下一候选、未写 `spawn-breaker.json`。

  F3 死 adapter：`outcome=queue error_code=spawn_budget_exhausted backend=lease-dead step=coldstart reason=spawn_budget_exhausted`，未写 `spawn-breaker.json`；任务码兼容保留 `coldstart_timeout`。

- 真实二进制冒烟（F1+F3）：`BUILD_RC=0`（`go build -o .../acp-remote ./cmd/acp-remote`），再以 `SMOKE_ACP_BIN` 执行 `go test -vet=off ./cmd/acp-remote -run 'TestSmokeRealBinarySpawnBudgetF[13]' -count=1 -v`，`SMOKE_RC=0 / OUTER=0`：

  ```text
  SMOKE-BINARY-F1-OK backend=lease-a->lease-b sid=sid-smoke-f1 exit=0
    decisions: outcome=select backend=lease-a -> outcome=next error_code=env_upload_failed -> outcome=select backend=lease-b -> session start backend=lease-b
  SMOKE-BINARY-F3-OK exit_nonzero=1
    decisions: outcome=select backend=lease-dead -> outcome=queue error_code=spawn_budget_exhausted backend=lease-dead step=coldstart reason=spawn_budget_exhausted
  ```

- 全量回归（隔离 `GOCACHE`，短 `TMPDIR=/tmp/ls45t` / `GOTMPDIR=/tmp/ls45t/gotmp`）：

  ```text
  go build ./...                                      BUILD_RC=0
  go test -vet=off ./cmd/acp-remote -count=1          TEST_RC=0
  ok  github.com/stickland1101/bridge/cmd/acp-remote  99.555s
  ```

  包括原有 6900 瞬态 failover、短 breaker/退避、credential hold/deploy、repo probe 重试、coldstart、MCP fail-open、env fallback 等测试全部通过。说明：若把 `TMPDIR` 放在较长的会话目录（`/tmp/lane-.../gotmp`），`cred_deploy_hold_test.go` 的 `t.TempDir()/admin.sock` 会超过 Linux unix `sun_path` 108 字节导致测试环境自身的 dial 非瞬态误判；换用短 `/tmp/ls45t` 即全部通过，非本次代码回归。开发中曾发现 `arm()` 误清客户端 `pending` 导致 `TestDispatchRepoProbeTransientRetryBounded` 失败，已在提交前修正为保留连接级状态并由上述全量回归验证通过。

## 5. 新增问题（new-issues）与 UNKNOWN

- **new-issues**：无遗留新增问题。开发中由验收回归捕获的 `TestDispatchRepoProbeTransientRetryBounded` 回归（`arm()` 清空客户端 pending 队列）已在提交前修复；`TMPDIR` 过长导致的 `cred_deploy_hold_test.go` 假失败仅为测试环境 unix socket 路径限制，短 `TMPDIR` 下全量通过。
- **UNKNOWN**：
  1. codeg 调用方精确 wait/cancel 超时实现（仓库外，未找到 `/work/codegacp` 源码）；生产观测 created→cancelled ≈50s 与本地 45s budget 的精确差值归因未在调用方源码验证。
  2. 仅用合成后端/租约/HTTP proxy 复现，未连接真实 colab/unicom 生产租约（遵守不部署、不改线上配置）。

## 6. Pre-merge 检查

- 只推送 `fix/spawn-45s-budget-20261220`；未合入/推送 `main` 或 `beta`；未部署/未改线上配置。
- fail-first 测试先单独提交推送（`48b78be`）；修复与报告在其后。
- 机制变更限定在 spawn 时间预算/超时/coldstart 起算点与分类；未改 detach、telemetry、lease scheduling，未新增容量槽位/重试次数上限。
- 6900 行为保持：瞬态失败换端 + 短 breaker + 503 backoff 仍保留；确定性配置/凭据错误仍显式 fatal。
- 验收覆盖 F1（慢准备不耗尽 ready budget，换端成功）、F2（预算耗尽不 next/不烧 breaker，queue 分类）、F3（死 adapter 预算耗尽 queue 分类、不写 spawn breaker）；真实二进制冒烟覆盖 F1+F3。
- 报告包含：45s 代码 file:line、调用方限制证据/UNKNOWN、步骤超时前后表、原始失败、修复后结果与 smoke、pre-merge 检查。
