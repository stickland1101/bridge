# ROOTFIX-L5 工程修复 · 派发降级判据 + 迁移换租约（L5R4 项2/项4）

- 修复时间（UTC）：2026-12-02T11:40Z – 11:57Z
- 执行方：bridge 实现车道（branch-only，不 push main、不 deploy、不改 sched 阈值）
- 基线：`bridge main @ 2c837bf`（HIB-SUSPEND-TTL 合并后，L5R4 门未开、部署 DEPLOY-PENDING）
- 修复分支：`fix/rootfix-l5-defer-migrate-20261202` @ `f409d792cecae5205a4a37d643b165a635517eac`
- 报告分支：`rootfix-l5r4-report-20261202`（本文件追加于 L5R4 判定报告旁，不改写原报告）
- 判定：**ROOTFIX-L5FIX-DONE**（F1/F2 代码修复 + G1–G5 全部门禁通过；真实集群注入留给 L5R5 复验）

## 0. 环境与可复现性

| 项 | 值 | 取证 |
|---|---|---|
| 执行环境 | 远端 Colab 租约容器 `850a27fb9200`，`pwd=/work/bridge`（`/home/collin/bridge` 为符号链接） | `hostname` / `pwd` |
| 独立克隆 | `/work/bridge/lane-l5fix-20261202-1850` | `--filter=tree:0 --no-checkout --sparse`，`git -c gc.auto=0` |
| sparse 目录 | `cmd internal pkg reports docs deploy` | 首轮缺 `deploy` 导致 `cmd/bridge` 测试失败，补入后基线 EXIT=0 |
| Go | go1.27.4 linux/amd64，sha256=`7226736c2339719cda28fbf3a54d71aa63bcefe376e98cef00034268dab24840`（SHA_OK） | go.dev 官方包，解压至 `/opt/toolchain` |
| 基线 | `2c837bf`，`go test ./... -count=1` **EXIT=0**（46 包 ok，FAIL=0） | `/tmp/baseline2.log` |
| 分支检查 | `git ls-remote --heads`：修复分支不存在；报告分支在本次执行期间由验收车道创建为 `9b90218` | `ls-remote` / `fetch` |

> 说明：本轮开始时 `rootfix-l5r4-report-20261202` 尚不存在（ls-remote 无 `l5/r4` 分支）；开工后验收车道先推了判定报告。本车道按“分支已存在则追加、不覆盖”处理，未改写原 236 行判定报告。

## 1. 缺陷与根因

### F1（L5R4 项4 FAIL）无租约/无容量派发仍沉默 60s

`cmd/acp-remote/main.go` 原判据：

```go
if len(targets) == 0 && dispatchDeferEnabled() && r.waitBudget(f) > 0 {
    r.enableDeferredHandshake()
}
```

`targets` 是预检 `Ordered`，非空不等于“此刻能接客”。当全部后端进入 draining/满载/cooldown/不可达时，预检可能仍留下目标（池路径窗口期），于是 `len(targets)!=0` → 不进延迟绑定 → 走老 `waitForTargets`+`runTargets`，codeg 侧 60s Initialize 超时，得到 `external_id=NULL` 的空壳 cancelled。L5R4 项4（drain 全部后端后 conv 2091/2092 空壳）即此失败面。

### F2（L5R4 项2 FAIL）迁移未真正换租约即 budget_exhausted

`cmd/acp-remote/migrate.go` 原 `migrationTarget` 只用 `tried[leaseKey(t)]` 去重：

- `leaseKey` 只认一个键（`lease:` 或 `backend:`），同一台物理租约以不同后端行名/ID 回来时会重新入选；
- 不检查租约是否已死/已过期/已排空，也不看 relay 的 `ExecutorDead`，可能把 `to=` 选成刚被 kill 的死租约；
- 预检返回的候选全部不可用时，循环会一直空转到总预算，最后写 `phase=exhausted result=budget_exhausted`，日志里可能一次 `phase=start` 都没有（L5R4 conv 2068/2069/2072 的形态）。

## 2. 修复内容（仅两项缺陷）

### F1：按“真实可准入性”决定是否排队

`cmd/acp-remote/main.go`

- 新增 `dispatchTargetUndispatchable`：识别 `lease status` 非 active/starting、`degraded`、`draining`、`ExpiresAt` 已过，以及 Reason 中明确的 saturated/cooldown/unhealthy/no-lease 类信号；
- 新增 `dispatchAdmissible`：过滤并返回逐条剔除原因（按名字排序，日志可复现）；
- 新增 `dispatchPlan`：**没有任何可准入租约**（不再要求 `targets` 严格为空）且开关打开、预算 >0 时返回 `deferQueue=true`；
- `runAcp` 改用 `dispatchPlan`；被剔除原因以 `无任何可准入租约（...）` **追加**到既有 `rejected` 之后，原 `adapter_budget`/`min_serving_unmet` 文案逐字保留；
- `BRIDGE_DISPATCH_DEFER=0` 或 `-wait 0` 时完全保持老语义（不过滤、不排队、原样交给 `runTargets`）；
- 把 `waitBudget` 抽成 `dispatchWaitBudget(f)`，供构造 runner 之前判定预算。

### F2：先换租约、再允许 exhausted

`cmd/acp-remote/migrate.go`

- `leaseAliases`/`markLeaseTried`/`leaseTried`：同一租约的 `id:`、`lease:`、`backend:` 三个别名一起判重，换名回来也跳不过去；
- `migrationLeaseDead`：排除非 active/starting、degraded、draining、已过期、以及 `mgr.ExecutorDead` 已判死的执行端；
- `migrationTargetWithReason`：先判死因、再判 tried；预检给了候选但全部不可用时**立即带原因返回**，不再空转到预算；预检完全无候选时仍按 `recheck` 等待新租约（保留原有弹性）；
- `migrateSession`：
  - `tried` 用 `markLeaseTried` 初始化源租约的所有别名；
  - 只在真正选中目标后写 `phase=start`（至少一次真实换租约尝试）；
  - `phase=exhausted` 的 `to=` 只写实际尝试过的最后目标，没试成写 `-`，**绝不写死掉的源租约**；
  - 无目标时 `result=no_alternative_lease: <逐条原因>`，不再静默 `budget_exhausted`；有尝试后仍耗尽才保留 `budget_exhausted`。

## 3. 门禁结果

### G1 新增单测（全部通过）

`cmd/acp-remote/dispatch_admit_test.go`

1. `TestDispatchAdmissibleFiltersUndispatchableLeases` — draining/过期/degraded/lost 被剔除且原因逐条可读；
2. `TestDispatchPlanDefersWhenAllTargetsDraining` — **核心回归**：targets 非空但全 draining → `deferQueue=true`，旧 `rejected` 文案原样保留；
3. `TestDispatchPlanEmptyTargetsDefers` — 空目标仍排队（L3FIX5 不回退）；
4. `TestDispatchPlanAdmissibleGoesDirect` — 有可准入目标直达、不产生新文案；
5. `TestDispatchPlanDeferDisabledKeepsOldSemantics` — 开关关闭完全退回老语义；
6. `TestDeferredQueueWhenPreflightTargetsAllDraining` — 全 draining 经 `dispatchPlan` 进入排队，initialize **<3s 应答**（实测 0.27s 整测），`DISPATCH-QUEUE-START` 可观测、带 `colab-e: lease draining`，租约恢复后 `DISPATCH-DEFER-BIND` 并重放 prompt。

`cmd/acp-remote/migrate_switch_test.go`

1. `TestMigrationTargetSkipsDeadLease` — 首候选 lost → 选第二候选；
2. `TestMigrationTargetAllDeadReportsReason` — 全死/排空立即返回逐条原因，不空转；
3. `TestMigrationTargetDedupesLeaseAliases` — 同 ID/lease 名换 backend 行名仍判重；
4. `TestMigrateSessionStartsOnSecondTargetWhenFirstDead` — 首目标死 → 实际 `phase=start from=colab-a to=colab-b`，`to=` 从不等于死租约；
5. `TestMigrateSessionAllDeadExhaustedWithReason` — 全死 → `phase=exhausted to=- result=no_alternative_lease: colab-a: lease lost`。

### G2 全量回归 + 静态检查

| 命令 | 结果 |
|---|---|
| `go test ./... -count=1`（基线 2c837bf） | **EXIT=0**，46 包 ok，FAIL=0 |
| `go test ./... -count=1`（修复后 f409d79） | **EXIT=0**，46 包 ok，新增 FAIL=0 |
| `go test ./cmd/acp-remote/ -count=1` | ok 64.017s |
| `go vet ./cmd/acp-remote ./internal/preflight ./internal/sched` | **EXIT=0** |
| `go build ./cmd/acp-remote/` | **EXIT=0** |

既有迁移/排队测试（`TestMigrationTargetReleasesUnusedInflight`、`TestMigrationTargetSkipsTriedLeases`、`TestMigrationTargetWaitsForRecheckThenGivesUp`、`TestMigrateSessionBudgetExhaustedIsFatal`、`TestDeferredHandshakeBindsWhenLeaseAppears` 等）全部保持通过；`TestMigrateSessionBudgetExhaustedIsFatal` 的 `fatal` 文案仍含“迁移预算耗尽”，只在尾部追加 `reason=`。

### G3 消融（ablation）

在独立 worktree `/tmp/ablate-l5`（同 f409d79）逐项回退：

| 消融 | 回退内容 | 结果 |
|---|---|---|
| F1 | `dispatchPlan` 改回 `len(targets)==0` 且不过滤 | `TestDispatchPlanDefersWhenAllTargetsDraining` **FAIL**（defer=false） |
| F1 行为 | 同上 | `TestDeferredQueueWhenPreflightTargetsAllDraining` **FAIL**（前置断言：全 draining 未排队） |
| F2 | `migrationTargetWithReason` 改回“只看 tried 一个键、不判死、不返回原因” | 4 个 F2 用例 **FAIL**；两个会话级用例各空转满 **5.00s** 才 exhausted（复现旧失败面） |
| 恢复 | `git checkout --` 两文件 | 上述用例 **EXIT=0** 全绿 |

### G4 迷你故障注入（替代件，未触碰生产后端）

按约束**未 drain 任何真实生产后端**，用单测/集成替身完成：

1. **全 draining 派发**：draining 租约替身（单测另覆盖 draining/过期/degraded/lost 四类不可用）→ `dispatchPlan` 过滤为空 → 延迟绑定排队；`initialize` 0.27s 内应答，`DISPATCH-QUEUE-START`/剔除原因可观测，随后租约恢复、`session/load` 绑定成功。断言：**无 60s 空壳、无 `DISPATCH-QUEUE-EXHAUSTED`**。
2. **kill 目标迁移**：首租约 `status=lost`（等价 kill 后终态），第二租约为健康替身（HTTP 503 快速失败，验证真实 `prepare` 路径）→ 断言产出 `MIGRATE phase=start from=colab-a to=colab-b`，且没有任何 `to=colab-a` 的迁移记录；随后 `phase=exhausted to=colab-b result=no_alternative_lease: ...`。

复现命令：

```bash
go test ./cmd/acp-remote/ -run \
  'TestDeferredQueueWhenPreflightTargetsAllDraining|TestMigrateSessionStartsOnSecondTargetWhenFirstDead' \
  -count=1 -v
# --- PASS: ... (0.27s) / (0.00s), package ok 0.293s
```

未做（属 L5R5 真实环境复验，见 §6）：真实 drain 全部后端、真实 kill relay 进程、跨机 codeg 端到端计时。

### G5 合并/部署预测

| 项 | 结果 |
|---|---|
| main tip | `2c837bf`（执行期间未前进） |
| rebase 预测 | 基线即 main tip，无需变基；`git merge-tree --write-tree origin/main HEAD` **EXIT=0**，预测树 `8d988df01517e57dc5eb0637ee11ef8f141c3a6d` |
| 变更面 | 仅 `cmd/acp-remote/{main.go,migrate.go,deferred_test.go,dispatch_admit_test.go,migrate_switch_test.go}`，+633/−27 |
| 与 HIB-SCHED-ACCT（`4ddd2253`，2067 PASS）文件交集 | **空**（该分支改动 `cmd/bridge/{sched,serve,shim}.go`、`internal/sched/{decide,plateau,plateau_bucket,policy,probe}.go` 与报告；本分支只动 `cmd/acp-remote`） |
| 部署顺序建议 | 与 2089 TTL / HIB-SCHED-ACCT **无文件冲突，可独立发布**。若同窗发布，建议 **acp-remote 先于/同时于 bridge 主二进制**：F1/F2 是 acp-remote 运行时行为，先落地可在 TTL 轮转/排空窗口直接消除 60s 空壳与假 exhausted；主二进制侧 sched 阈值本轮未改。最终顺序由 main agent 结合 DEPLOY-PENDING 决定，本车道不部署。 |

## 4. 兼容性与风险

- **开关回退**：`BRIDGE_DISPATCH_DEFER=0` 或 `-wait 0` 时 F1 不生效，行为与 2c837bf 一致；F2 无独立开关，仅在 `BRIDGE_SESSION_MIGRATE=0` 时整体关闭迁移（原语义）。
- **文案兼容**：既有 `rejected`（含 `adapter_budget`、`min_serving_unmet`）逐字保留，只在尾部追加 `; 无任何可准入租约（...）`；`exhausted` 仅在“确实无可换目标”时改用 `no_alternative_lease: ...`，有尝试后耗尽仍为 `budget_exhausted`。
- **行为变化（有意的）**：预检返回的候选全不可用时，迁移会**提前**给出明确失败，而不是把总预算耗满；这缩短了故障会话的收尾时间，但依赖“新租约可能在预算内出现”的场景仍保留（预检无候选时继续等）。
- **未改**：`internal/sched` 任何阈值/策略、`preflight` 选路、部署脚本、密钥。

## 5. 交付物

| 类型 | 位置 |
|---|---|
| 修复分支 | `fix/rootfix-l5-defer-migrate-20261202` @ `f409d792cecae5205a4a37d643b165a635517eac` |
| 代码 | `cmd/acp-remote/main.go`、`cmd/acp-remote/migrate.go` |
| 测试 | `cmd/acp-remote/dispatch_admit_test.go`（新增）、`cmd/acp-remote/migrate_switch_test.go`（新增）、`cmd/acp-remote/deferred_test.go`（helper 扩展） |
| 本报告 | `rootfix-l5r4-report-20261202:reports/rootfix-l5-defer-migrate-fix-20261202.md` |

## 6. L5R5 真实环境复验清单（未在本轮执行）

1. **项4 复现**：在隔离测试池 drain 全部后端（禁止动生产 colab-e/f/g/h），发起新会话；断言 codeg 侧无 60s Initialize 超时、无 `external_id=NULL` cancelled，acp-remote 日志出现 `DISPATCH-QUEUE-START ... rejected=... 无任何可准入租约`，恢复一台后 `DISPATCH-DEFER-BIND` 且 prompt 正常。
2. **项2 复现**：kill 会话所在租约 relay 进程，确认死亡事件落盘后触发迁移；断言日志至少一条 `MIGRATE phase=start to=<活租约>`，`to=` 不等于被 kill 租约，`from=` 为死租约；若池内无第二租约，断言 `phase=exhausted to=- result=no_alternative_lease: ...` 且耗时远小于总预算。
3. **项3 批量分流**：同一注入窗口并发多会话，确认不再整批 cancelled；统计迁移成功/明确失败比例。
4. **回归**：drain 单台（非全部）时正常热轮转不受影响；`BRIDGE_DISPATCH_DEFER=0` 对照组行为与旧版一致。
5. **部署**：按 §3 G5 顺序发布 acp-remote 与 bridge，观察 `MIGRATE-EXHAUSTED` 中 `reason=budget_exhausted` 与 `no_alternative_lease` 的分布。

ROOTFIX-L5FIX-DONE
