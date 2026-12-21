# SPAWN-PROBE-TRANSIENT-20261221

- Marker: `SPAWN-PROBE-TRANSIENT-DONE`
- repo: `bridge`
- 分支: `fix/spawn-probe-transient-20261221`（仅推本分支，合并 beta，不推 main）
- 基线: `main` = `f71f9ec29a75352caf2c5e05992c94081064cec1`（7264 breaker 已部署 canary 双 PASS）
- 隔离 clone: `/work/bridge-probe-transient-20261221b`
- 会话专属 tmp: `/tmp/lane-probe-transient-20261221/`
- 未直推 `main` / `beta`，未部署。

## Gate0

- 初始控制面主机 `30e3c7086b9f`，pwd `/work/bridge`，`/`、`/tmp` 可用约 `103G`（`>=20G`）；
  执行中会话租约迁移到新宿主 `c8339934f08d`，`/work` 存在、`/` 可用 `107G`，继续完成。
- 迁移后 `/work/bridge-probe-transient-20261221a` 与旧 `/tmp` 日志丢失；已从 `/work/bridge` 重新建隔离 clone
  `/work/bridge-probe-transient-20261221b`（`main` `f71f9ec`），并在新 clone 重放全部修改、重新生成
  FAIL/PASS/冒烟证据。旧 clone a 的最终内容与此处一致。
- clone 由本地 `/work/bridge` 复制后 remote 指向 broker 路径，未匿名直连 GitHub；`/tmp/.gitconfig` 的
  `cred-git-helper` 与 `insteadOf` rewrite 存在；推送仅到 `fix/spawn-probe-transient-20261221`。

## 机制选择与理由

选择 **(a) 分钟级 wall-clock 重试预算 + 候选复用**，仅作用于 `class=transient`：

- 根因不是候选不够，而是固定 4 候选 × 每候选一次 ~18s 超时后立即终局；trace `b0e6fb14` 四次超时共 72.6s，
  `f37cb6a0` 80.5s，同一慢窗内所有候选都会超时一次，单纯 failover 到下一候选不能解决问题。
- 新预算从该 dispatch 第一次 transient probe 失败起算，默认 `3m`（`BRIDGE_REPO_PROBE_RETRY_BUDGET`，显式
  `0/off/false/no/disable/disabled` 可关闭），另设硬上限 `32` 次（`BRIDGE_REPO_PROBE_RETRY_ATTEMPTS`）防失控；
  退避沿用 `repoProbeRetryDelay`（`takeoverDelay` 起、指数、上限 30s），等待超过剩余预算即按预算耗尽收场。
- 候选复用复用既有 runTargets 回绕逻辑（`next := (i+1)%len` 后 `i = next - 1`），同一 lease/candidate 在下一轮
  可再次尝试；`CRED-DISPATCH-PROBE-RETRY` / `CRED-DISPATCH-PROBE-EXHAUSTED` 日志带 `budget`/`remaining`。
- 失败尝试在退避期间调用 `coldStart.disarmForRetry()`，避免把已中止 attempt 的 45s `ready_budget` 时钟烧掉；
  已 `expired` 的 watchdog 不重置，仍优先收场。
- 不选 (b) 同 repo probe 成功短 TTL 缓存：本次窗口内没有任何 probe 成功，缓存无命中；且缓存会绕过每次新
  capability 绑定的真实探测。
- 不选 (c) capability ok 后 transient 降级放行：会削弱显式 repo 绑定校验，可能把跨仓 401/403 误放行成会话内
  `auth_required`；transient 重试在窗口恢复后仍能得到真实 `ok=true status=200` 证据。
- deterministic（401/403 denial/revoked/404/missing/invalid）完全不进入重试：仍由 `pf.transient()` 单点判定，
  首探即 `repoProbeBlockedResult` → `stop_reason=dispatch_repo_probe_failed_blocked`，不 RETRY/SWITCH/EXHAUSTED。

## 修改文件

- `cmd/acp-remote/cred_repo_probe.go`：预算/次数环境变量、`credRepoProbeDeadline` 首次失败起算、EXHAUSTED/RETRY 日志。
- `cmd/acp-remote/main.go`：runner 增加 `credRepoProbeDeadline`；两处 transient switch 前 `cold.disarmForRetry()`。
- `cmd/acp-remote/migrate.go`：迁移路径 transient probe retry 前同样 disarm。
- `cmd/acp-remote/coldstart.go`：新增 `disarmForRetry()`。
- `cmd/acp-remote/cred_repo_probe_retry_test.go`：更新既有断言并新增 timeout 候选复用、预算耗尽单测。
- `cmd/acp-remote/cred_repo_probe_smoke_test.go`：新增真实 cred-broker 二进制的 transient retry 冒烟。
- `scripts/acceptance-spawn-probe-transient-20261221.sh` +
  `scripts/acceptance/spawn-probe-transient-20261221/probe_transient_fixture_test.go.fixture`：验收夹具与脚本。
- `scripts/acceptance/spawn-cancelled-recurrence-20261219/cred_repo_probe_retry_fixture_test.go.fixture`：适配新
  attempts 旋钮（默认 32，旧有界用例显式设 `BRIDGE_REPO_PROBE_RETRY_ATTEMPTS=2`），保持旧验收全绿。

## 失败优先验收（原始证据）

验收脚本：`scripts/acceptance-spawn-probe-transient-20261221.sh <repo-dir>`。

### 修复前（main `f71f9ec`）FAIL

确切命令：

```bash
cd /work/bridge-probe-transient-20261221pre
bash /work/bridge-probe-transient-20261221b/scripts/acceptance-spawn-probe-transient-20261221.sh "$PWD"
# rc=1
```

关键原文：

```text
repo=/work/bridge-probe-transient-20261221pre head=f71f9ec29a75352caf2c5e05992c94081064cec1 branch=main
=== CASE f2p_transient_timeout_candidate_reuse rc=1 ===
    zz_acceptance_spawn_probe_transient_test.go:323: transient probe failure terminated the spawn instead of retrying to a session: out={"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}}
        {"error":{"code":-32000,"data":{"error_code":"dispatch_repo_probe_failed","recoverable":false,"stop_reason":"dispatch_repo_probe_failed_blocked"},"message":"会话中断 (error_code=dispatch_repo_probe_failed backend=lease-acc-d trace=trace-acc-probe): 派发 capability 仓库探测失败（repo probe failed；dispatch blocked）: class=transient attempts=4 repo=stickland1101/colab-lab.git backend=lease-acc-d lease=lease-acc status=0 denial= hint=\"\" detail=probe transport error: Get \"http://127.0.0.1:46525/v1/git/git/github/stickland1101/colab-lab.git/info/refs?service=git-upload-pack\": context deadline exceeded"},"id":2,"jsonrpc":"2.0"}
--- FAIL: TestAcceptanceProbeTransientTimeoutReusesCandidatesWithinBudget (0.73s)
=== RESULT f2p_transient_timeout_candidate_reuse FAIL rc=1 ===
=== CASE f2p_transient_budget_bounded rc=1 ===
    zz_acceptance_spawn_probe_transient_test.go:381: missing bounded exhaustion log with budget=220ms: DISPATCH-COLDSTART-ON trace=trace-acc-probe agent=pi init_budget=20s ready_budget=45s progress=10s：adapter 冷启动慢时先本地应答 initialize，超预算主动收场（不产生 60s 空壳）
--- FAIL: TestAcceptanceProbeTransientBudgetBounded (0.75s)
=== RESULT f2p_transient_budget_bounded FAIL rc=1 ===
=== CASE p2p_deterministic_401_no_retry rc=0 ===
=== RESULT p2p_deterministic_401_no_retry PASS ===
=== CASE p2p_deterministic_403_blocked rc=0 ===
=== RESULT p2p_deterministic_403_blocked PASS ===
=== CASE p2p_normal_200_no_regression rc=0 ===
=== RESULT p2p_normal_200_no_regression PASS ===
=== CASE p2p_7264_breaker_unit rc=0 ===
=== RESULT p2p_7264_breaker_unit PASS ===
=== RESULT p2p_7264_rootfix2_acceptance PASS ===
=== SUMMARY pass=5 fail=2 ===
```

### 修复后（本分支 `ef6fd31`）PASS

确切命令：

```bash
cd /work/bridge-probe-transient-20261221b
bash scripts/acceptance-spawn-probe-transient-20261221.sh "$PWD"
# rc=0
```

关键原文：

```text
repo=/work/bridge-probe-transient-20261221b head=ef6fd31da476aa20b2e0102f15c4c725032ac74b branch=fix/spawn-probe-transient-20261221
=== CASE f2p_transient_timeout_candidate_reuse rc=0 ===
--- PASS: TestAcceptanceProbeTransientTimeoutReusesCandidatesWithinBudget (0.91s)
=== RESULT f2p_transient_timeout_candidate_reuse PASS ===
=== CASE f2p_transient_budget_bounded rc=0 ===
--- PASS: TestAcceptanceProbeTransientBudgetBounded (0.56s)
=== RESULT f2p_transient_budget_bounded PASS ===
=== CASE p2p_deterministic_401_no_retry rc=0 ===
--- PASS: TestAcceptanceProbeDeterministic401FastNoRetry (0.19s)
=== RESULT p2p_deterministic_401_no_retry PASS ===
=== CASE p2p_deterministic_403_blocked rc=0 ===
--- PASS: TestDispatchRepoProbeFailureMarksBlocked (0.25s)
=== RESULT p2p_deterministic_403_blocked PASS ===
=== CASE p2p_normal_200_no_regression rc=0 ===
--- PASS: TestAcceptanceProbeNormal200NoRegression (0.22s)
=== RESULT p2p_normal_200_no_regression PASS ===
=== CASE p2p_7264_breaker_unit rc=0 ===
--- PASS: TestArtifactBreakerShortTTLSkipAndExpiry (0.01s)
--- PASS: TestRemoteTargetsSkipsOpenArtifactBreaker (0.01s)
--- PASS: TestSpawnBudgetF2CanceledContextNeverNextOrBreaker (0.00s)
=== RESULT p2p_7264_breaker_unit PASS ===
=== CASE p2p_7264_rootfix2_acceptance rc=0 ===
=== SUMMARY pass=6 fail=0 ===
=== RESULT p2p_7264_rootfix2_acceptance PASS ===
=== SUMMARY pass=7 fail=0 ===
```

旧 recurrence 验收回归（适配 attempts 旋钮后）：

```bash
cd /work/bridge-probe-transient-20261221b
bash scripts/acceptance-spawn-cancelled-recurrence-20261219.sh "$PWD"
# rc=0，SUMMARY pass=5 fail=0（含 lane_notify inbox 与 clone-shape）
```

## 必附冒烟（真实二进制 / 真实服务 key 路径）

修改模块：`cmd/acp-remote`（repo probe 重试路径）。真实运行 `cmd/cred-broker` 二进制，通过 admin unix socket
真实 `Issue` dispatch capability，真实启动 broker data plane 并通过 git relay 发真实 `info/refs` 请求；上游前两次
挂起触发真实 transport context deadline，第三次返回 `200`。同时跑既有正常 200 与跨仓 403 冒烟。

确切命令：

```bash
cd /work/bridge-probe-transient-20261221b
mkdir -p /tmp/lane-probe-transient-20261221
go build -o /tmp/lane-probe-transient-20261221/cred-broker ./cmd/cred-broker
BRIDGE_SMOKE_BROKER_BIN=/tmp/lane-probe-transient-20261221/cred-broker \
  go test ./cmd/acp-remote \
  -run '^TestSmokeRealBrokerRepoProbe(TransientRetry)?$' -count=1 -v
# rc=0
```

结果原文（摘录）：

```text
=== RUN   TestSmokeRealBrokerRepoProbe
    cred_repo_probe_smoke_test.go:130: SMOKE-SUCCESS CRED-DISPATCH-PROBE trace=smoke-trace backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git id=5eef36129fd2 class= ok=true status=200 code= hint="" dur=6ms
    cred_repo_probe_smoke_test.go:159: SMOKE-MISMATCH CRED-DISPATCH-PROBE trace=smoke-mismatch backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git id=9c5228b4c8ef class=denied ok=false status=403 code=repo-not-allowed hint="capability is bound to a different repository" dur=6ms
--- PASS: TestSmokeRealBrokerRepoProbe (0.15s)
=== RUN   TestSmokeRealBrokerRepoProbeTransientRetry
    cred_repo_probe_smoke_test.go:287: SMOKE-RETRY attempt=2/32 wait=5ms detail=probe transport error: Get "http://127.0.0.1:34427/v1/git/git/github/stickland1101/colab-lab.git/info/refs?service=git-upload-pack": context deadline exceeded
    cred_repo_probe_smoke_test.go:287: SMOKE-RETRY attempt=3/32 wait=10ms detail=probe transport error: Get "http://127.0.0.1:34427/v1/git/git/github/stickland1101/colab-lab.git/info/refs?service=git-upload-pack": context deadline exceeded
    cred_repo_probe_smoke_test.go:314: SMOKE-TRANSIENT-RETRY-SUCCESS CRED-DISPATCH-PROBE trace=smoke-transient-trace backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git id=55dbc249a6ec class=transient ok=false status=0 code=probe transport error: Get "http://127.0.0.1:34427/v1/git/git/github/stickland1101/colab-lab.git/info/refs?service=git-upload-pack": context deadline exceeded hint="" dur=81ms
--- PASS: TestSmokeRealBrokerRepoProbeTransientRetry (0.26s)
PASS
ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.430s
```

## Go 测试

单测（重试/分类相关）：

```bash
cd /work/bridge-probe-transient-20261221b
go test ./cmd/acp-remote -run 'TestDispatchRepoProbe|TestProbeDispatchRepo|TestRepoProbeRetryBudget' -count=1 -timeout=120s
# ok github.com/stickland1101/bridge/cmd/acp-remote 1.574s
```

全包（清理 lane 环境注入的 `BRIDGE_SESSION_TMP`/`TMPDIR`）：

```bash
cd /work/bridge-probe-transient-20261221b
env -u BRIDGE_SESSION_TMP -u TMPDIR go test ./cmd/acp-remote -count=1 -timeout=300s
# ok  github.com/stickland1101/bridge/cmd/acp-remote  104.555s（重跑 rc=0；首跑一次既有测试偶发超时见“新问题”）
```

`internal/sched`（同次运行）：`ok github.com/stickland1101/bridge/internal/sched 5.337s`。

## lease-cred-newapi-20261216 核查

- `lease-cred-newapi-20261216` 是 newapi lane 的 lane lease 标识（此前 newapi gap 报告中对应 newapi 任务；
  `deploy/lease-token-map.example.json` 也把 `stickland1101/newapi.git` 映射到 newapi lease token）。
- 两条 trace 的 lease 同值符合“同一 lane lease + 同一 newapi 目标仓”的预期；capability 是每次 dispatch 经 broker
  重新签发/refresh 的短票，probe 报的是 transport `context deadline exceeded`（status=0），不是 401/403 或 token
  校验失败，因此现有证据不支持“lease 值 stale”；本次修复按 transport 慢窗处理，不依赖该 lease 值变化。
- 当时 runner 环境变量里的 `BRIDGE_CRED_LEASE=lease-cred-prod-20261214` 是当前会话自身 lease，与 newapi lane lease
  不是同一作用域；`/home/collin/.local/state/bridge` 下未发现可核验的 live lease token 文件，broker 后端租约
  状态无法从本机直接读取；如需 broker 侧刷新/吊销记录应另查控制面 cred state（本次未改 broker 租约寿命）。

## 新问题 / 观察

- 既有环境敏感测试：lane 环境自带 `BRIDGE_SESSION_TMP=/tmp/.pi/agent/sessions/tmp` 时，
  `cmd/acp-remote/sessiontmp_test.go` 的 `TestEnvPairsForSessionTmpFallback` 会失败（测试未清理该环境变量）；
  `env -u BRIDGE_SESSION_TMP` 即过，本分支未改该测试。
- 本次执行中会话发生一次租约迁移（新宿主 `c8339934f08d`），旧隔离 clone a 与旧 `/tmp` 日志不在新挂载；
  已用新 clone b 重放并重新生成全部 FAIL/PASS/冒烟证据，最终分支提交一致。
- 一次并行全包运行中既有 `TestDispatchWaitsForSessionCwdBeforeRepoBinding` 出现 5s gate 等待超时，
  单独重跑该测试通过（`ok ... 0.575s`）；与本改动（仅 probe transient 分支）无直接调用路径。
