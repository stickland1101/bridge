# MIGRATION-EXHAUSTED-TERMINAL4-20261221

- Marker: `MIGRATION-EXHAUSTED-TERMINAL4-DONE`
- repo: `bridge`
- 分支: `fix/migration-exhausted-terminal4-20261221`（仅推本分支；未合 `beta`/`main`，未部署）
- 基线: `a03f6ba2`（`reports/pool-collapse-colabh-20261221.md` 调查结论与先失败验收夹具）
- 提交链: `a03f6ba2` → `de4783ba`（复用 predecessor checkpoint-autopush）→ `1c296558`（红夹具）→ `b00a2620`（P0 修复）→ `7ef31905`（旧契约测试更新 + lifecycle registry 登记）→ 本报告提交
- 性质: **修复 + 整树门 + 本地真二进制三态冒烟**。canary / 部署 / 背压观察均为 `UNKNOWN`（本 lane 不做）。

## 0. Gate0 与边界核验

- executor 容器 hostname `cf79546b83c6` / 后续容器 `30c7d39f4e5e`，均 **不是** 控制面 `hcss-ecs-47d5`。
- `/work` 存在、`/work/bridge` 是 git 仓；remote 经 `insteadOf` 指向 `code.stickland.top` broker；未匿名直连 github 私仓。
- `df -h /work` 初始 106G/105G 可用，后续容器 118G/105G 可用，磁盘充足。
- clone 为 shallow（`.git/shallow`），remote fetch 仅 `main`，拉其它分支用显式 refspec；未使用 `--force` / `--unshallow` / `--filter` / 批量 blob 比对。
- 工作树在 `/work/term4-wt`；未改控制面、未部署、未抄凭据；验收脚本与夹具 `scripts/acceptance/pool-collapse-colabh-20261221/` 全程未改。

## 1. 验收：先红后绿

- 验收脚本：`./scripts/acceptance/pool-collapse-colabh-20261221/acceptance.sh --expect-pass`
- 修复前基线 **rc=1**，失败原文：
  - F2P-1：`suspendCap=10m0s collapsed to attempt budget total=10m0s; want default 2h0m0s suspend window`
  - F2P-2：`fresh idle colab5 (free=10) score 7.2727 <= older busy colab-h (free=9) score 9.8795`
  - F2P-3：`sequential Choose with released inflight collapsed onto "colab-h" twice (picks=[colab-h colab-h])`
- 修复后最终运行 **rc=0**，原始输出：

```
OK   [F2P-1] TestAcceptanceLegacyBudgetDoesNotCollapseSuspendCap -> pass (期望 pass)
OK   [F2P-2] TestAcceptanceFreshIdleLeaseNotStarvedByStableBusyPreference -> pass (期望 pass)
OK   [F2P-3] TestAcceptanceSequentialChooseCollapsesOntoColabH -> pass (期望 pass)
OK   [PROBE-1] TestAcceptanceKaggleTakeoverWhenColabSaturated -> pass (期望 pass)
OK   [PROBE-2] TestAcceptanceSharedPortHidesFreshLeaseFromPool -> pass (期望 pass)
acceptance: 全部符合期望（mode=expect-pass）
```

## 2. 修复内容（机制与被拒方案）

### 2.1 挂起窗口与 0=不限 / 显式关闭

- 根因 H4：`noAltSuspendTTL()` 把 legacy `BRIDGE_SESSION_MIGRATE_BUDGET=10m` 映射成挂起上限，导致 `suspendCap=total`，`suspendDeadline==attemptDeadline`，挂起放宽条件恒假。
- 修法（`cmd/acp-remote/noalt_suspend.go:43-84`）：
  - 优先级改为 `BRIDGE_SESSION_SUSPEND_TTL > BRIDGE_DISPATCH_WAIT(仅正值) > 默认 2h`；
  - `BRIDGE_SESSION_MIGRATE_BUDGET` 不再影响挂起窗口，只约束单次迁移尝试预算；
  - `BRIDGE_SESSION_SUSPEND_TTL=0/off` = **不限**（0=不限）；
  - 真正关闭挂起只走 `BRIDGE_SESSION_NOALT_SUSPEND=0/off` kill-switch。
- `migrate.go:190` 的 `suspendCap` 不再被 `total` 压塌；`migrate.go:928-938` 对 `suspendCap=0` 使用 `unlimitedSuspendWindow`（100 年）作为唯一绝对上限，墙钟锚点始终是 `start`。
- `defaultSuspendMaxSession` / `suspendMaxSessions()` 注释同步为“默认 0=不限”（不再写默认 16）。

### 2.2 耗尽路径统一挂起、可恢复

- `migrate.go:1026-1057` 新增幂等 `enterSuspend(why)`：可恢复耗尽进入挂起、`ledger.rearm(deadline)`、必要时 `resetRound()`、登记 `~/.local/state/bridge/suspend`、写 `MIGRATE-EXHAUSTED-SUSPEND` 与周期心跳。
- 主循环只有 `noAltSuspendDisabled()`、挂起窗口耗尽或 context 取消才终局；deterministic 失败仍直接终局，不再把 transient 耗尽记成 `cancelled` / `auth_required`。
- `!ok` 分支（`migrate.go:1160-1200`）：`noAltCooldownUnwaitable` 命中后先 `tryTerminalResume` 等待解冻；否则进入 `enterSuspend`，不再直接 `break` 终局。
- `repo_probe_transient` 分支统一收口到 `enterSuspend`。
- `tryTerminalResume`（`migrate.go:1059-1095`）：
  - 锚定固定的 `suspendDeadline`，**不重开总预算墙钟**（不按 `now+total` 重算）；
  - 只重置 round/tried/thaw，受 `maxMigrationTerminalBackoffs` 上限约束；
  - 等待 `ledger.thaw - now` 并额外加 100ms（健康账本整秒截断余量）；
  - 日志 `MIGRATE-TERMINAL-BACKOFF trace=... wait=... thaw=... n=... reason=...`；
  - 解冻后仅用 `allowExpiredOnce` 放行一次选路，并仅给 `minLoadTimeout` 宽限，`ledger.deadline` 仍保持 `start` 锚点。

### 2.3 池选路分散（F2P-2/F2P-3）

- `internal/sched/colab_pool.go`：
  - `colab-inflight.json` 新增 `last_selected`（`LastSelected`、`recordPoolPick`），与预留在同一份文件、同一 flock 事务中更新读写；非原子路径也记录选路。
  - 新增 300s 轮转窗口惩罚 `leaseRecentPickWindowS=300`、`leaseRecentPickPenalty=0.9`、`applyRecentPickPenalty`，排序时对窗口内刚选中的租约打折。
  - `leasePreference` 删除租约年龄 ≥900s ×1.15 与 fresh idle ×0.8，只保留已有会话 ×1.05（`Sessions > 0`），消除老租约相对 fresh idle 约 1.51× 的塌缩优势。
- 契约测试 `TestPoolScorePrefersStableAndBusyLeases` 已按新分散契约更新。

### 2.4 已成功迁移后的残余 1006 收口

- `cmd/acp-remote/main.go:4754-4760,4835-4853` 抽出 `finishSettledMigrationSkip`：`migrated>0` 时只 `stopSessionSync` + `maybeWriteReceipt`，不再把已成功迁移会话的残余 1006 写成终局错误；新增 `MIGRATE-POST-RESUME-IDLE` 日志分支。

### 2.5 旧夹具与已拒方案

- 新挂起语义会使只验证“耗尽终局”的旧夹具无限挂起，故 6 个旧夹具显式补 `BRIDGE_SESSION_NOALT_SUSPEND=off`（`cooldown_terminal_resume_test.go`、`migrate_fi_20261206_retry_test.go`、`migrate_switch_test.go`、`migrate_pool_test.go`、`migrate_noalt_recovery_test.go`、`session_sync_test.go`）；未动验收脚本夹具。
- 旧 env 契约断言更新：`TestNoAltSuspendEnvMappingAndCapRegistry` 改为断言 `MIGRATE_BUDGET=10m` 不得压塌挂起（保持 45m DISPATCH_WAIT），并补 `SUSPEND_TTL=0 -> 0`（不限）。
- 被拒方案：不把 `SUSPEND_TTL=0` 当成关闭（会混淆 0=不限）；不以重置 `start/now` 解决 terminal-backoff（会无限滚动墙钟）；不靠复制粘贴 terminal3 实现（用 cherry-pick 复用）。

## 3. 登记（shadow / 逃生 / lifecycle registry）

`docs/lifecycle-registry.md` 已更新并过校验：

- 改写 cap 行 `acp-no-alt-suspend-ttl-2h`：default 2h / 0=unlimited / legacy `MIGRATE_BUDGET` no longer mapped。
- 新增 shadow 行 `colab-pool-last-selected-rotation`（7 天观察至 2026-12-28，含收敛/删除条件）。
- 新增 cap 行 `colab-pool-recent-pick-300s-0.9`（`source=estimate`）。
- 新增 kill-switch 行 `noalt-suspend-off`（`BRIDGE_SESSION_NOALT_SUSPEND=0/off` 恢复终局语义）。

校验命令与原始输出：

```
$ python3 scripts/validate-lifecycle-registry.py
GREEN registry=docs/lifecycle-registry.md rows=87 cap=39 dead-code=7 dual-write=10 kill-switch=12 shadow=11 workaround=8
RC=0
```

## 4. Full-process（碰的资源、缺失兜底、PLAN 债务）

- **触碰的资源**：
  - 只读核验 `/work/bridge`（git/remote/df）、`/work/.executor`、`reports/`、`scripts/acceptance/...`；未修改事故证据。
  - 写入 `/work/term4-wt` worktree（修复代码、测试、registry、本报告），分支只推 `fix/migration-exhausted-terminal4-20261221`。
  - 本地构建/测试/冒烟产物全在 `/tmp`：`/tmp/.cache/go-build`、`/tmp/go`、`/tmp/term4-*`、`/tmp/term4_smoke_test.go`（经 `go test -overlay` 注入，不落盘到包目录）。
  - 未触碰 beta/main、未部署、未改控制面、未写凭据。
- **资源不存在时的兜底（含本 lane 实际发生）**：
  - `/work` 或目标 git 仓不存在：先查 `insteadOf`/broker rewrite，补配置后用隔离 clone；仍失败则 `lane_notify(blocked)` 零写入停止。本 lane Gate0 已通过。
  - `~/.local/state/bridge` 不存在（实际发生）：无法核对历史 suspend/lane-inbox，相关线上事实标 `UNKNOWN`，错误分类靠真实代码与夹具验证；已登记为可观测性欠账。
  - 事故 traces / `colab-health.json` / `colab-lease.json` / executor 快照缺失（实际发生）：不编造现场，报告沿用调查基线假设级结论，线上主因标 `UNKNOWN`。
  - 默认 Go cache 导致全包测试超时（实际发生）：显式导出 `GOCACHE=/tmp/.cache/go-build GOPATH=/tmp/go GOMODCACHE=/tmp/go/pkg/mod BRIDGE_SESSION_TMP= TMPDIR=/tmp`。
  - 共享机器高负载（实际发生）：整树门用后台脚本逐步落 `.rc`/日志，避免前台超时；真二进制冒烟复用 `SMOKE_ACP_BIN` + overlay 模式。
- **PLAN 债务（后续 lane；本轮未做）**：
  1. **H2**：共享 listen 端口 / 缺同名 executor 策略时，池选路静默回退采样单租约（PROBE-2 仍 pass 即此缺陷证据）；需要显式 blocked 原因或安全纳入池，不能继续盲区。
  2. **H6**：并发 lane 共享 `colab-health.json` 造成失败计数/冷却叠加放大；需要按 lane/源隔离失败计数或风暴熔断设计。
  3. 把 `noAltCooldownUnwaitable`/`no_alt` 的中文子串匹配替换为结构化 reason code。
  4. 核对 `auth_required` 归并链路：线上二进制版本、`stop_reason` 传播、下游归类（当前 `UNKNOWN`）。
  5. 事故窗口状态归档：trace 日志 + suspend 登记 + lane inbox + `colab-health`/租约/executor 快照汇聚到可审计位置。
  6. `TestMigrationLoadPhaseStaysWithinBudget` 在本机高负载下观察到一次时间敏感 flake（targeted 3/3 pass、全包最终 pass）；建议后续减少对 40s 墙钟与进程调度的依赖。
  7. canary / backpressure / 部署验证（当前 `UNKNOWN`，本 lane 不部署）。

## 5. 新问题（本 lane 新发现/仍未解决）

1. **H2 未修**：共享端口 / 缺同名 executor 策略仍让新执行端对池选路不可见，`leasedPoolTarget` 回退单租约；PROBE-2 保持通过，说明缺陷仍在，仅登记债务。
2. **H6 未修**：多 lane 共享 `colab-health.json` 冷却叠加未改；挂起语义能避免直接终局，但不能阻止全池被并发失败风暴拖入长冷却。
3. **中文子串分类仍脆弱**：`noAltCooldownUnwaitable` 仍依赖两段中文原因文案；本轮把它从“直接终局”改为“先 terminal-backoff 再可挂起”，但结构化原因码尚未替换。
4. **`auth_required` 归并链未证实**：代码路径不会主动产出 `auth_required`，但线上二进制版本与下游归类无证据，保持 `UNKNOWN`。
5. **事故可观测性缺口仍在**：本机缺 trace/suspend/inbox/health/lease 快照；`~/.local/state/bridge` 缺失导致无法回读历史。
6. **已修的本 lane 新发现**：已成功迁移会话残余 1006 曾被写成终局错误；本轮通过 `finishSettledMigrationSkip` / `MIGRATE-POST-RESUME-IDLE` 修复。

## 6. 模块冒烟与整树门（确切命令 + 原始 rc）

环境统一：

```
cd /work/term4-wt
export GOCACHE=/tmp/.cache/go-build GOPATH=/tmp/go GOMODCACHE=/tmp/go/pkg/mod BRIDGE_SESSION_TMP= TMPDIR=/tmp
```

1. 验收（真实 `migrationConfigFromEnv` / `poolScoreAt` / `preflight.Choose` 与夹具）：
   - `./scripts/acceptance/pool-collapse-colabh-20261221/acceptance.sh --expect-pass` → **RC=0**（5/5 全部 pass，见 §1）。
2. 真二进制三态冒烟（真启动 `acp-remote`，三态：普通 / 耗尽挂起后换租约 / deterministic 终局；overlay 注入临时测试）：
   - 构建：`go build -o /tmp/term4-acp-remote ./cmd/acp-remote` → **RC=0**
   - 命令：`SMOKE_ACP_BIN=/tmp/term4-acp-remote go test -overlay /tmp/term4-overlay.json ./cmd/acp-remote -run '^TestSmokeRealBinaryTerminal4ThreeStates$' -count=1 -v -timeout 240s`
   - **RC=0**，`PASS` / `ok github.com/stickland1101/bridge/cmd/acp-remote 3.223s`
   - 原始关键样本：
     - `SMOKE-T4-STATE normal rc=0 output_lease_a=true out_len=498`
     - `SMOKE-T4-STATE suspend_resume rc=0 resumed_lease_b=true`
     - `SMOKE-T4-STATE terminal rc=1 exhausted=true suspend=false`
     - 子测试 `normal` / `suspend_resume` / `terminal_deterministic_disabled` 全 PASS。
3. 整树 build / vet：
   - `go build ./...` → **RC=0**
   - `go vet ./...` → **RC=0**
4. 包级测试与定契约测试：
   - `go test ./internal/sched -count=1 -timeout 120s` → **RC=0**（`ok ... 4.969s`）
   - `go test ./internal/preflight -count=1 -timeout 180s` → **RC=0**（`ok ... 23.673s`）
   - `go test ./cmd/acp-remote -count=1 -timeout 300s` → **RC=0**（最终重跑 `ok github.com/stickland1101/bridge/cmd/acp-remote 129.596s`）
   - `TestNoAltSuspendEnvMappingAndCapRegistry` 定向 → **RC=0**（`ok ... 0.107s`）
   - `go test ./cmd/acp-remote -run '^TestMigrationLoadPhaseStaysWithinBudget$' -count=1 -timeout 90s` 连跑 3 次 → **RC=0 / RC=0 / RC=0**。
5. lifecycle registry 校验：`python3 scripts/validate-lifecycle-registry.py` → **RC=0**（`GREEN ... rows=87 ...`，见 §3）。
6. 门执行说明：
   - 首次后台整树门 `acptest` 为 **RC=1**，原因是旧契约断言 `migrate_noalt_suspend_test.go:372: 旧 BUDGET=10m 应优先于 DISPATCH_WAIT，得到 45m0s`；按新契约更新该测试后最终全包 **RC=0**。
   - 期间一次全包运行出现环境负载下 `TestMigrationLoadPhaseStaysWithinBudget` 偶发失败（42.10s 等待 `MIGRATE-TAKEOVER-OK`，迁移最终被测试取消后进入无替代路径）；定向 3/3 与最终全包均通过，已作为时间敏感 flake 列入 PLAN 债务。

## 7. 部署 / canary / 背压

- 本 lane 仅推分支，不合并、不部署。
- 线上 canary、真实背压行为、7 天 shadow 观察：**`UNKNOWN`**（未执行，不计 PASS）。
- 验收脚本红灯→rc0、整树 build/vet、真二进制三态冒烟已实证；需后续部署 lane 再核对线上。

MIGRATION-EXHAUSTED-TERMINAL4-DONE
