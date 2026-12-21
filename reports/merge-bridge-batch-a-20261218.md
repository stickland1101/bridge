# Bridge beta 合批 A

- Lane：`fix/merge-bridge-batch-a-20261218`
- Marker：`MERGE-BRIDGE-BATCH-A-DONE`
- Trace：`merge-bridge-batch-a-20261218`
- 目标：先将 `beta` 快进到 `main` 头，再无冲突合入 5 支 `fix/*` 到 `beta`；不强解、不 force、不直推 `main`，`beta` 只 push 一次。

## Gate0、隔离克隆与迁移说明

- 最终执行端 `hostname=f5d503d1d7cd`（不等于控制面 `hcss-ecs-47d5`）；`/work` 存在，`df -Pk /work` 可用 `107918372 KB`（约 103 GiB，≥20 GiB）。
- 全局 Git 配置：`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` 同时覆盖 `https://github.com/` 与 `git@github.com:`；`credential.helper` 存在（只报存在，未打印凭据值）。
- 通过 rewrite 执行隔离克隆：`git clone https://github.com/stickland1101/bridge.git /work/bridge-merge-bridge-batch-a-20261218`，未走匿名直连、未打印带凭据 URL。会话 `TMPDIR=/tmp/lane-merge-bridge-batch-a-20261218`。
- **会话迁移丢失说明（透明记录）**：执行期间发生两次网关/会话迁移。旧执行端上 `/tmp/lane-merge-bridge-batch-a-20261218` 与 `/work/bridge-merge-bridge-batch-a-20261218` 在迁移后均不可访问（磁盘确认不存在），此前未推送的本地合并与测试日志无法确认保留。每次迁移后均重新 `ls-remote` 核实远端未被改动（`beta=b08e759`、`main=4c29f40`、5 支源支 SHA 与任务一致、无 `beta` 新提交），随后在当前执行端从远端重新克隆并重建，未把旧本地结果当作已保留。最终合入与验证均以当前执行端磁盘和远端证据为准。

## 基线复核与 beta FF

`git ls-remote` 推送前实测：

| Ref | SHA |
|---|---|
| `refs/heads/main` | `4c29f4071923f937ac4be9c7ca7b4feb0636055c` |
| `refs/heads/beta` | `b08e75954056f0d5abab6d0f83a8d301ac17295e` |
| `fix/audit-true-verify-20261217` | `1d3493cc11dbdb2d03472cab42354fbd53c3abc1` |
| `fix/mcp-relay-conn-limit-20261218` | `c7bf465b67ce63558dd111c8ba8b374679865bbb` |
| `fix/stale-investigate-cleanup-20261218` | `87086c568b682552ac209014bff50f0093425396` |
| `fix/dash-sched-admission-20261218` | `0485a873bc9c6bd1fd3fc107f352ce8927bf4d95` |
| `fix/capability-grant-self-20261218` | `7336e3cf62cf82fd7ff6cccf0328008f5ca268f4` |

- `git merge-base --is-ancestor origin/beta origin/main`：YES（可 FF）。
- `beta..main=45`、`main..beta=0`（`beta-only=0`）。
- 本地 `git merge --ff-only origin/main`：`beta` 从 `b08e759` 快进到 `4c29f4071923f937ac4be9c7ca7b4feb0636055c`。未 force；未在此阶段单独推过渡 beta。

## 逐支合入结果

全部按任务顺序使用 `git merge --no-ff` 合入，无冲突、无跳过、无强解。

| 源支 | 源 SHA | 合入结果（merge commit） | 相关测试 |
|---|---|---|---|
| `fix/audit-true-verify-20261217` | `1d3493cc11dbdb2d03472cab42354fbd53c3abc1` | 合入成功 `22ddee1f821d7abeb18bffe06e66ad7afef5758d` | 定向 3/3 PASS；`./internal/credtools ./internal/credgate ./internal/server ./internal/sched` PASS；`./cmd/acp-remote` 首跑 1 个负载时序失败，单测复跑 PASS（见“新问题”） |
| `fix/mcp-relay-conn-limit-20261218` | `c7bf465b67ce63558dd111c8ba8b374679865bbb` | 合入成功 `f16ed277a547587a61312a53e9feac6ab39ddcb7` | 8 个 Python relay/override 检查全 PASS；`./internal/mcpbridge` PASS；`./internal/relay` 首跑 1 个负载时序失败，单测复跑 PASS |
| `fix/stale-investigate-cleanup-20261218` | `87086c568b682552ac209014bff50f0093425396` | 合入成功 `21a6c5a83ce1b96c6206037271d4ccb17b3a9ba2` | `./internal/credbroker ./cmd/cred-broker ./internal/dash` PASS |
| `fix/dash-sched-admission-20261218` | `0485a873bc9c6bd1fd3fc107f352ce8927bf4d95` | 合入成功 `5e4e250f190dfe5f8779f663684d617154d6dbb4` | 定向 sched/dash PASS；`./internal/sched ./internal/dash` PASS |
| `fix/capability-grant-self-20261218` | `7336e3cf62cf82fd7ff6cccf0328008f5ca268f4` | 合入成功 `881d6e628a5fe909c3a85ed51dc25f5303fed927` | `TestCapabilitySelf*` PASS；`./internal/credtools` PASS；`./internal/credbroker` 在合入后的整套测试中 PASS |

- 合入后代码头（本报告提交前）：`881d6e628a5fe909c3a85ed51dc25f5303fed927`。
- 祖先核对：`git merge-base --is-ancestor origin/<source> 881d6e6` 对 5 支全部为 YES。
- 本报告提交只新增 Markdown，不改变已验证代码。最终推送后的 `beta` 头由推送后 `ls-remote` 回执确认。

## 修前失败（FAIL_TO_PASS）与修后回归（PASS_TO_PASS）

以下均为当前执行端在 `beta=4c29f40` 上仅应用源支测试改动、合入前实跑得到的脱敏失败原文；未包含 token 或凭据值。全部为源支自带测试，本 lane 未新写测试（如按自写自测口径，最高仅 C，不作为替代源支验收）。

- `fix/audit-true-verify-20261217`：
  - `stale shim falsely reported OK: check={Name:helpers OK:true ... Detail:helper+lease present} ready=true`
  - `unreadable helper falsely reported OK: check={Name:helpers OK:true ...} ready=true`
  - `SelfInstall kept stale generated shim: logs=[CRED-SELF-INSTALL already-ok helper=%s lease=%s]`
  - `stale shim reported refreshed OK: audit={... ShimsOK:true ... Result:ok ...}`
  - `stale shims advertised ready: helper=true lease=true`
  - 合入后对应定向测试 3 套全部 PASS。
- `fix/mcp-relay-conn-limit-20261218`：
  - `FAIL: test_pump_thread_start_failure_releases_slot`
  - `AssertionError: Lists differ: [RuntimeError('cannot join thread before it is started')] != []`
  - 合入后 `deploy/test_codeg_mcp_relay_conn_limit.py` 等 8 项全 PASS（含 lifecycle/memtune/filter/sandbox/workspace_socket/override_persist/check）。
- `fix/stale-investigate-cleanup-20261218`：
  - 无失败测试：diff 仅 6 文件 7 行文案/注释策略名清理（`cmd/cred-broker/main.go`、`internal/credbroker/{bundle,capability,cnb_config_test,gitrelay}.go`、`internal/dash/page.go`），无行为/测试新增；合入后相关包测试 PASS。
- `fix/dash-sched-admission-20261218`：
  - `packaged pi cjs: isAdapterArgv(["node" "/work/pi-acp-pkg.cjs"]) = false, want true`
  - `missing adapter detail must be no_data, got status="ok" err="" (...)`
  - `缺逐进程明细应显式 no_data ... AdaptersStatus:ok ...`（dash）
  - 合入后 sched/dash 定向与整包测试 PASS。
- `fix/capability-grant-self-20261218`：
  - `capability_self_test.go:404: 405 Cache-Control = "", want no-store`
  - 合入后 `TestCapabilitySelf*`（含 contract repo ref/allow delete/no secrets）PASS。

## 推送、删源分支与保护范围

- 测试前已将合入后状态作为 checkpoint 推到自己分支：`fix/merge-bridge-batch-a-20261218=881d6e628a5fe909c3a85ed51dc25f5303fed927`（未推 beta）。
- 最终本报告提交后，只对 `beta` 执行一次普通快进 push，并同步更新自己的 lane 分支；不 force、不推 `main`。
- 推送后按远端 live `beta` 复核 5 个源支 tip 均为其祖先，再逐个删除 5 个已合源支 ref；保护 `main`、`beta`、`backup`、`live`。无跳过源支需保留。删除结果（成功/删失败）在最终结算回执中逐支列明，不在推送前预称已删。
- 不部署、不重启、不改控制面文件/配置。

## 新问题

1. **会话迁移导致隔离目录丢失两次**：现象为网关错误/租约迁移后旧主机 `/work/bridge-merge-bridge-batch-a-20261218` 与 `/tmp/lane-merge-bridge-batch-a-20261218` 不存在；证据为迁移后远端 `ls-remote` 始终仍是 `main=4c29f40`、`beta=b08e759`、5 支源支原 SHA，且无 `beta` 新头；影响为本地未推送合并/日志丢失、需在新执行端重新克隆与重跑测试；处置为以远端为准重建，并先推自己的 checkpoint 分支降低再次迁移丢失风险。
2. **共享执行端负载下两个既有时间敏感测试各抖动失败一次**：`cmd/acp-remote` 的 `TestDeferredSessionNewFrameIsSingleLineNDJSON` 与 `internal/relay` 的 `TestStreamDropTunnelClosedPerStream` 在整包并发测试时失败，单独复跑均 PASS（0.656s / 1.659s）；失败包并非本次 5 支所改核心包（audit 定向包与 relay Python 相关测试均 PASS）；影响为高负载时整包回归可能假红，需单测复跑判定。另有一次 capability 整包复跑因同机其他 lane 并发负载触发 400s 命令超时，但无测试失败记录，且 `internal/credbroker` 已在合入后完整跑通（188.035s）。
