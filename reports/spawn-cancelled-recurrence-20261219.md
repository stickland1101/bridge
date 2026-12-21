# Spawn→cancelled recurrence 20261219：核因、验收与部署前置清单

- 结论标记：`SPAWN-CANCELLED-RECURRENCE-DONE`
- 隔离工作区：`/work/bridge-fix-spawn-cancelled-20261219-041701-6a23`
- 交付分支：`fix/spawn-cancelled-recurrence-20261219`（基于 `origin/beta`）
- 基线：`main=9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06`，初次验收时 `beta=a0b3d4c0e29ee9743375ac705f71052037fa6f1f`；推送前 rebase 到当前 `origin/beta=348f7e557f2931a72166959622d8254ad35eb319`（两者在本修复涉及的 `cmd/acp-remote`/`internal/sessionclient` 运行时 diff 为空），rebase 后已重跑验收。
- 本次未部署、未直推 `main`、未匿名克隆；共享 `/work/bridge` 未被修改。
- 分支相对 `beta` 只新增验收脚本、overlay fixture 与本报告，无运行时行为改动（运行时修复已在 `beta` 的 `99614b0`）。

## 1. 结论（假定与证据）

**最可能的复发原因是部署滞后：** 针对“瞬态 repo probe 失败换 lease 有界重试”的修复 `99614b0` 已进入 `beta`，但不在 `main`/生产发布分支。旧 `main` 在 probe 503/502 时直接终止 spawn，不换 lease 重试，因而会把一次瞬态凭据/上游错误放大为无 session 的空壳 spawn。验收 fixture 在 `main` 上 FAIL（旧行为）、在 `beta`/本分支上 PASS（新行为），与任务描述的 6464/6465/6468/6472 四连发、同分支重派成功形态一致。

但这是**仓库可证范围内的归因**，不是生产现网二进制绑定证明：沙箱无生产 `tasks.jsonl`/trace 文件，无法核对 6464/6465/6468/6472 的真实 fault marker 或实际运行的 image tag/digest；生产部署绑定仍为 **UNKNOWN**，不能写成 PASS。

| 假设 | 证据 | 判定 |
|---|---|---|
| H1：6409 瞬态 probe 重试修复未部署（main 缺 `99614b0`） | `git merge-base --is-ancestor 99614b0 origin/beta`=YES，`origin/main`=NO；`99614b0` 为 `fix(dispatch): retry transient repo probe failures on another lease (DISPATCH-PROBE-FAILED-RETRY-DONE)`；`main..beta` 的 `cmd/acp-remote/cred_repo_probe.go` 增加 transient 分类/换 lease/有界尝试；`99614b0..beta` 在 `cmd/acp-remote`、`internal/sessionclient` 无后续运行时改动；release 脚本/文档规定镜像仅由 `main` push/tag 触发，`beta` 本身不发布。验收在 `main` FAIL、分支 PASS。 | **高置信支持；现网实际部署状态 UNKNOWN** |
| H2：6409 之外存在未被覆盖的新机制 | fixture 覆盖瞬态 503/502 有界重试、耗尽后结构化失败、确定性的缺失/拒绝 fail-closed；分支上全部通过。仓库内没有 6409 之后针对该路径的额外运行时修复缺失；但缺少生产 trace，不能对线上做绝对排除。 | **仓库证据不支持；线上残余未知** |
| H3：本次主因是部署窗口凭据面 hold 代码缺失 | `git diff --quiet origin/main origin/beta -- cmd/acp-remote/cred_deploy_hold.go` rc=0，`main` 与 `beta` 该文件一致，旧 `main` 已含 deploy-window hold；旧 `main` 的验收失败是 probe 503 未重试，不是 hold 缺失。 | **不是本次主因** |
| H4：部署产物/版本绑定异常（如已发布但节点仍跑旧镜像） | 需要生产 manifest、`acp-remote` 二进制版本/镜像 digest、发布记录才能判定；沙箱不可观测。 | **UNKNOWN（需部署负责人核对）** |

关键命令与结果：

```text
git merge-base --is-ancestor 99614b0 origin/beta   -> rc=0 (YES)
git merge-base --is-ancestor 99614b0 origin/main   -> rc=1 (NO)
git log 99614b0..origin/beta -- cmd/acp-remote internal/sessionclient -> 空
git diff --quiet origin/main origin/beta -- cmd/acp-remote/cred_deploy_hold.go -> rc=0
```

## 2. FAIL-first 验收与复现

验收脚本已冻结在首次基线 FAIL 之后，未再修改判定条件：

- 脚本：`scripts/acceptance-spawn-cancelled-recurrence-20261219.sh`
- Fixture：`scripts/acceptance/spawn-cancelled-recurrence-20261219/cred_repo_probe_retry_fixture_test.go.fixture`
- 注入方式：`go test -overlay` 把 fixture 映射进测试包 `cmd/acp-remote`，同一套 fixture 同时跑旧 `main` worktree 与修复分支。
- 生产形态 fixture：lease 模式凭据调度、fake lease/broker 网关、probe endpoint 按序返回 503→200 / 持续 502，断言日志、probe 次数、lease 切换和 `session/new` 次数。
- 覆盖：F2P 两项（瞬态失败重试成功、重试有界耗尽）；P2P 三项（正常 spawn、`deploy/test_lane_notify_inbox.py`、clone-shape）。

### 2.1 基线 `main`：FAIL-first（rc=1，passed=3 / failed=2）

命令：

```text
GOCACHE=$ST/gocache scripts/acceptance-spawn-cancelled-recurrence-20261219.sh $ST/main-baseline
```

结果（去敏后的关键原文）：

```text
repo=/tmp/spawn-cancelled-20261219-041701-6a23/main-baseline head=9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06 branch=detached
=== CASE f2p_transient_retry rc=1 ===
CRED-DISPATCH-PROBE ... ok=false status=503 code=upstream-error hint="temporary upstream 503"
CRED-DISPATCH-PROBE-BLOCKED ... status=503 code=upstream-error hint="temporary upstream 503"
CRED-DISPATCH-TERMINAL ... code=dispatch_repo_probe_failed stop_reason=dispatch_repo_probe_failed_blocked status=503 denial=upstream-error
--- FAIL: TestAcceptanceSpawnCancelledRecurrenceTransientProbeRetries
=== RESULT f2p_transient_retry FAIL rc=1 ===
=== CASE f2p_retry_bounded rc=1 ===
--- FAIL: TestAcceptanceSpawnCancelledRecurrenceRetryBounded ... leaseRetries=1 must bound total probes to 2, got 1
=== RESULT f2p_retry_bounded FAIL rc=1 ===
=== CASE p2p_normal_spawn rc=0 ===
=== PASS: TestAcceptanceSpawnCancelledRecurrenceNormalSpawn
=== CASE p2p_lane_notify rc=0 === ... Ran 14 tests ... OK
=== CASE p2p_clone_shape rc=0 ===
=== SUMMARY pass=3 fail=2 ===
BASELINE_RC=1
```

说明：旧 `main` 的行为不是换 lease 重试，而是在第一次 503/502 后直接发出 blocked/terminal；P2P 三项（正常 spawn、lane_notify、clone 形状）均通过，证明失败来自目标缺陷而非 fixture 环境。

### 2.2 修复分支 `beta`+验收：全部通过（rc=0，passed=5 / failed=0）

命令：

```text
GOCACHE=$ST/gocache scripts/acceptance-spawn-cancelled-recurrence-20261219.sh $ISO
```

结果（关键原文）：

```text
repo=/work/bridge-fix-spawn-cancelled-20261219-041701-6a23 head=959007458c975455ebb3f19903fb7b83212863b2 branch=fix/spawn-cancelled-recurrence-20261219
=== CASE f2p_transient_retry rc=0 ===
--- PASS: TestAcceptanceSpawnCancelledRecurrenceTransientProbeRetries (0.27s)
=== RESULT f2p_transient_retry PASS ===
=== CASE f2p_retry_bounded rc=0 ===
--- PASS: TestAcceptanceSpawnCancelledRecurrenceRetryBounded (0.28s)
=== RESULT f2p_retry_bounded PASS ===
=== CASE p2p_normal_spawn rc=0 ===
--- PASS: TestAcceptanceSpawnCancelledRecurrenceNormalSpawn (0.44s)
=== CASE p2p_lane_notify rc=0 === ... Ran 14 tests ... OK
=== CASE p2p_clone_shape rc=0 ===
=== SUMMARY pass=5 fail=0 ===
BRANCH_RC=0
```

关键断言通过：瞬态用例总 probe 次数=2（lease-a 失败后切换到 lease-b），lease-a `session/new=0`、lease-b `session/new=1`；耗尽用例总 probe 次数=2、输出 `dispatch_repo_probe_failed`、无任一 lease 建立 session；正常 spawn 与 lane_notify/clone 形状无回归。

## 3. 模块冒烟（真实二进制 + 接口调用）

不只是编译/单测：构建了真实服务二进制，并运行真实 `cred-broker` 数据面/管理面 + `cmd/acp-remote` 的生产 probe 路径，真实 admin socket 能力调用并断言 200 成功与 403 绑定不匹配 fail-closed。

| 模块 | 命令 | 结果原文 / rc |
|---|---|---|
| cred-broker 构建 | `go build -o $ST/bin/cred-broker ./cmd/cred-broker` | `BUILD_BROKER_RC=0` |
| acp-remote 构建 | `go build -o $ST/bin/acp-remote ./cmd/acp-remote` | `BUILD_ACP_RC=0` |
| 真实 broker + repo probe 冒烟 | `BRIDGE_SMOKE_BROKER_BIN=$ST/bin/cred-broker go test ./cmd/acp-remote -run '^TestSmokeRealBrokerRepoProbe$' -count=1 -v` | `SMOKE_BROKER_RC=0`；见下 |
| 既有 probe 重试/fail-closed 测试 | `go test ./cmd/acp-remote -run '^TestDispatchRepoProbe(TransientSwitchesLeaseAndRetries\|TransientRetryBounded\|MissingFailsClosedWithoutRetry)$' -count=1 -v` | `RETRY_TESTS_RC=0`；`ok github.com/stickland1101/bridge/cmd/acp-remote 0.689s` |
| sessionclient 回归 | `go test ./internal/sessionclient -count=1` | `SESSIONCLIENT_RC=0`；`ok github.com/stickland1101/bridge/internal/sessionclient 10.517s` |

真实冒烟输出（去敏后原文）：

```text
cred-broker: unified cred events sink map[db_available:true db_path:/tmp/.local/state/bridge/bridge.db ...]
cred-broker: data plane on 127.0.0.1:42873 (entries=1)
cred-broker: admin plane on unix:/tmp/.pi/agent/sessions/tmp/TestSmokeRealBrokerRepoProbe2790997223/001/admin.sock (0600)
SMOKE-SUCCESS CRED-DISPATCH-PROBE trace=smoke-trace backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git id=c5b3f4ab19d1 class= ok=true status=200 code= hint="" dur=6ms
SMOKE-MISMATCH CRED-DISPATCH-PROBE trace=smoke-mismatch backend=smoke-backend lease=smoke-lease repo=stickland1101/colab-lab.git id=6c5afacf63f5 class=denied ok=false status=403 code=repo-not-allowed hint="capability is bound to a different repository" dur=6ms
--- PASS: TestSmokeRealBrokerRepoProbe (0.10s)
PASS
ok  github.com/stickland1101/bridge/cmd/acp-remote 0.116s
```

## 4. 部署前置清单（本次不部署）

因为仓库侧修复已在 `beta`（`99614b0`）而 `main` 缺该提交，需按发布流程补齐，不在本分支直接推 `main`/部署：

1. **发布源对齐**：通过正式集成/PR 把包含 `99614b0` 的发布内容进入 `main`（不要直推 `main`；先确认是否需连同 `beta` 其他已验收提交一起 promote）。合并后记录最终 `main` SHA。
2. **镜像构建与发布**：按 `docs/bridge-release-ci.md` 由 `main` push/tag 触发镜像构建；确认 CI 产出的 `acp-remote`/`cred-broker` digest 与最终 `main` SHA 对应。`beta` 不触发发布，不能只停在 `beta`。
3. **部署前 manifest 清零**：部署负责人在目标环境完成 manifest/preflight，之前在相关报告中未闭合的组件 diff/版本字段必须全部从 UNKNOWN 变为已知；记录目标镜像 digest、目标节点列表、当前运行 digest。
4. **回滚点**：记录当前生产已知良好的镜像 tag/digest 与回滚步骤；不得用“仓库旧 main”替代生产镜像回滚记录。
5. **发布验收（canary）**：在发布候选源码/构建物上重跑本报告第 2 节脚本，必须 `passed=5 failed=0`；部署后先跑受控 canary spawn，确认正常 spawn 成功、无空壳 cancelled、日志/事件正常，再逐步放量。不要为了验收在生产注入故障；瞬态重试路径用测试/预发环境或既有故障注入手段验证。
6. **日志观测**：发布后观察 `CRED-DISPATCH-PROBE` 分类、重试/切换日志、`dispatch_repo_probe_failed_blocked` 与 `MIGRATE-INBOX-BLOCKED dispatch_repo_probe_failed` 比率；出现异常停止放量并按回滚点回滚。注意：以上为部署清单，本报告未执行部署，不将 UNKNOWN 状态写成 PASS。

## 5. 新问题（New problem）

- **无新增运行时问题**：本分支未改运行时逻辑，验收未发现新的代码缺陷。
- **已知限制（非新引入）**：沙箱没有生产任务/部署证据，无法证明 6464/6465/6468/6472 的线上实际镜像绑定及 trace；“生产已部署版本是否为旧 `main`”仍是 **UNKNOWN**，已在上文与部署前置清单中显式保留，未按 PASS 结算。共享 `/work/bridge` 保持未改动；隔离目录/临时目录与验收日志保留作为证据。
