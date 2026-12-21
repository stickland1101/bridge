# PI110-MIGRATION-REGRESSION-DONE — pi 1.10 pin 核查 / 迁移 attempts=0 冷却回归

- Lane: `lane-pi110-migration-regression-20261218`
- Branch: `fix/pi110-migration-regression-20261218`
- Base: `origin/main` @ `4c29f40`
- Fix commit: `00dd457`
- Marker: `PI110-MIGRATION-REGRESSION-DONE`

## 1. pi 1.10.0 pin 实际状态与验收可验证性

**实际 pin / 运行版本仍是 `1.8.0`，本分支没有修改任何 pin。**

证据（均为本租约只读检查，未打印凭据）：

- `which pi` → `/usr/local/bin/pi`；`pi --version` → `1.8.0`。
- `/work/.executor/state.json`：`"default_model": "pi/1.8.0"`；unit `pi` 为
  `"status":"ok"`、`"detail":"installed:1.8.0"`、`"version":"1.8.0"`、
  `"required":true`、`"installer":"npm"`；`"fatal": []`，`evidence_ok: true`。
- `internal/artifact/agents.json` 只列 ACP 工件（`claude-agent-acp`、`pi-acpinator`、
  `pi-acp-pkg`、`opencode`、`qoderclicn`），**没有 pi CLI 版本 pin**。
- `git log --all -S '1.10.0'` 为空；`internal/`、`deploy/`、`scripts/`、`.github/`
  中 `1.8.0|1.10.0|pi_version` 仅见 fixture/文档，无新租约版本 pin。

**新租约 `pi --version == 1.10.0` 验收：`UNKNOWN`。**
原因：当前租约实测仍为 1.8.0，仓库内无 1.10.0 pin，且本任务禁止 deploy/restart，
无法创建或换到 1.10.0 新租约。本报告不伪造 PASS；需在真实执行器升级到 1.10.0
并新建租约后另行验收。

### 1.1 旧分支状态（避免重复修改 pin / 重复修复）

- `origin/fix/pi-110-migration-regression-20261216` tip `7dd2d99`
  (`PI-110-MIGRATION-1933-DONE`)，修复提交 `45f731b` 已通过 merge `3426131`
  **合入 main**；其 `cmd/acp-remote/migrate_pi110_regression_test.go` 与报告仍在
  main，且本分支上测试仍为 PASS。故本轮不重复实现该修复、不改 pin。
- 相关：`fix/migration-cooldown-attempts0-20261216` (`9fc7bd6`) 已合入；
  `fix/migration-exhausted-cooldown-20261216` (`cdb6e6a`)、
  `fix/settled-migration-gate-20261217` (`a50439c`) 未合入 main。

## 2. FAIL_TO_PASS：attempts=0 仍吃满冷却预算

### 2.1 修复前原始失败输出（当前 main 基线，sanitized）

新增回归 `cmd/acp-remote/migrate_pi110_20261218_test.go` 在未修复代码上运行：

```
=== RUN   TestMigCoolCombinedGateCooldownFailsFastWithGrace
    migrate_pi110_20261218_test.go:38: attempts=0 cooldown wait ate the budget: waited=10m0s ledger=attempts=0(round=0/3) retries=0 cooldown_waits=0 cooldown=0s wall=1s/10m0s why="colab: colab pool: all 1 leases rejected: colab-a: colab cooldown: 14s left"
--- FAIL: TestMigCoolCombinedGateCooldownFailsFastWithGrace (0.09s)
```

现象：虚拟时钟 10m 预算全部睡完（`waited=10m0s`），`attempts=0`、
`cooldown_waits=0`，终止原因仍写着 `colab-a: colab cooldown: 14s left`，
但没有触发既有「冷却等不起」grace 判断。

### 2.2 根因

`internal/sched/colab.go` 的 `reject()` 在候选同时命中冷却与其它准入闸门
（此处为冷却 599s + session slots 满）时，按既有优先级把 code/reason 改为
`cooldown`，但**只在其它闸门都通过时才发布 `CooldownUntil`**（旧注释明确如此）。
因此：

1. `ColabAdmission.CooldownUntil == 0`，`Plan.Cooldowns` 为空；
2. `migrationTargetLedger` 只信结构化 `plan.Cooldowns`（`b545fe0` 起不再解析
   reason 文本），看不到冷却，落回每 15s 的普通 recheck；
3. 候选在整个预算内仍被该门拒绝，账本以 `attempts=0` 睡满 10m，既没有
   `冷却等不起` fail-fast，也失去滚动冷却检测。

### 2.3 修复

`internal/sched/colab.go`：`reject()` 在 `cooldownReason != ""` 时，保留 cooldown
的 code/reason 优先级，同时发布 `adm.CooldownUntil = adm.Health.CooldownUntil`。
这样预检把解冻点写入 `Plan.Cooldowns`，迁移账本恢复既有 grace / 滚动冷却判断，
不会在 `attempts=0` 时把预算睡在冷却上。源码 diff 共 5 行新增、2 行删除。

### 2.4 回归结果（修复后）

同一测试（真实预检池路径 + 虚拟时钟 + 满槽 + 冷却 599s）：

- 目标未选中，`waited=0s`（≤10s 门限）；
- `ledger = attempts=0(round=0/3) retries=0 cooldown_waits=0 cooldown=0s`；
- `why` 包含 `colab-a`、`cooldown`、`冷却等不起`、`5s`，不再睡满 10m。

**自评：本任务新增的自写自测最多只能评为 C；它只覆盖该组合闸门回归，不能替代
隐藏/独立评测与真实 1.10.0 租约验收。**

## 3. PASS_TO_PASS 验证

- `go test ./cmd/acp-remote -run 'TestMigCoolCombinedGateCooldownFailsFastWithGrace|TestMigCool' -count=1 -v`
  → PASS（2.101s；含 0018/0019/PI-110 全族及新增回归）
- `go test ./internal/sched/ ./internal/preflight/ -count=1`
  → `ok internal/sched 3.863s` / `ok internal/preflight 18.759s`
- `go test ./cmd/acp-remote/ -count=1` → `ok 92.009s`

## 4. 新问题

1. 执行端 pi 实测仍为 `1.8.0`，仓库无 1.10.0 pin，因此「新租约
   `pi --version=1.10.0`」验收无法在本沙箱验证，标记 **UNKNOWN**；需执行器完成
   1.10.0 升级并新建租约后复验。
2. 无其他新问题。
