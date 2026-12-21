# ROOTFIX L5 两缺陷修复 · 独立复验报告（测试 lane）

- 复验时间（UTC）：2026-12-02 12:00Z – 12:50Z
- 复验车道：bridge 独立测试 lane（**只测不修**，分支-only 落报告，**未推 main、未部署**）
- 执行环境：Colab 租约容器 `850a27fb9200`，`pwd=/work/bridge`（`/home/collin/bridge` 为符号链接 → 同一远端租约，非 local 回退）
- Go：`go1.27.4 linux/amd64`（租约内 `/opt/toolchain/go/bin`，未用仓库外网下载）
- 被测分支：`fix/rootfix-l5-defer-migrate-20261202` @ `f409d792cecae5205a4a37d643b165a635517eac`
- 基线：`main` @ `2c837bf311dca0ce472aab9a8bdace03122f63cb`
- 独立克隆：`/work/bridge/lane-l5fixverify-20261202`（`--filter=tree:0 --sparse --no-checkout --depth=1`，`gc.auto=0`；仅按需 `--depth` 加深 2 个 ref 求 merge-base，未做全量 fetch/blob:none）
- 复验分支（本报告所在）：`rootfix-l5fix-verify-20261202`

## 0. 开工双自证（ls-remote）

```
$ git ls-remote origin refs/heads/main refs/heads/fix/rootfix-l5-defer-migrate-20261202
f409d792cecae5205a4a37d643b165a635517eac	refs/heads/fix/rootfix-l5-defer-migrate-20261202
2c837bf311dca0ce472aab9a8bdace03122f63cb	refs/heads/main
```

- 本地克隆 HEAD：`2c837bf…`；`origin/main` 解析同为 `2c837bf…`。
- 被测分支 tip：`f409d79…`（= 2105 报告声明值）。
- 复验期间 main 未前进，未推送 main，未执行任何部署动作。

## 1. 门禁总表

| 门 | 结论 | 摘要 |
|---|---|---|
| V1 改动面 | **PASS** | diff 仅 `cmd/acp-remote/{main.go,migrate.go}` + 3 个测试文件（+633/−27）；merge-tree exit 0、预测树 `8d988df…` 复算一致；与 HIB-SCHED-ACCT 文件交集空 |
| V2 套件双侧 | **PASS**（附 OBS-1） | main `EXIT=0`（46 包 ok/0 FAIL）；被测 `EXIT=0`（46 包 ok/0 FAIL，独立跑 2 次）；FAIL 集 diff = ∅；新增 11 用例逐名全绿 |
| V3 消融独立复跑 | **PASS** | 回退 F1 → 2 个「全 draining」用例红；回退 F2（整段回旧实现）→ 4 个 F2 用例红；还原 → 11/11 全绿 |
| V4 替身注入复跑 | **PASS**（附 OBS-3） | 全 draining：initialize **0ms** 应答 + `DISPATCH-QUEUE-START` 带剔除原因 + 绑定活租约 + 无 `QUEUE-EXHAUSTED`；kill 目标：`MIGRATE phase=start from=v4-killed to=v4-live2`、exhausted 带 `no_alternative_lease`；未 drain/kill 任何真实生产后端 |
| V5 合入就绪 | **PASS** | 见 §6 合入任务书（FF 合入、发布顺序、L5R5 清单引用 2105 §6） |

**总判定：PASS → 可进入「合 main / 推远端 / 与 TTL 同车部署 → L5R5」。** 三条观察（OBS-1/2/3）均**不阻塞**，见 §7。

## 2. V1 改动面

```
$ git diff --numstat main origin/fix/rootfix-l5-defer-migrate-20261202
8	1	cmd/acp-remote/deferred_test.go
165	0	cmd/acp-remote/dispatch_admit_test.go
104	3	cmd/acp-remote/main.go
154	23	cmd/acp-remote/migrate.go
202	0	cmd/acp-remote/migrate_switch_test.go
# 5 files changed, 633 insertions(+), 27 deletions(-)
```

- 生产代码仅 `cmd/acp-remote/main.go`（F1）与 `cmd/acp-remote/migrate.go`（F2）；其余为测试；未触碰 `internal/**`、部署脚本、配置、密钥。
- **注**：被测分支本身**不含报告文件**；2105 修复报告在独立分支 `rootfix-l5r4-report-20261202 @ 4fc3003`（`reports/rootfix-l5-defer-migrate-fix-20261202.md`）。合入时只合代码分支不携带报告，报告分支已存在、无需重复提交（详见 §6.4）。

### 2.1 合入预测（rebase / merge-tree）

- `git merge-base main origin/fix/… = 2c837bf…`（= main tip，**天然 fast-forward，无需 rebase**）。
- `git merge-tree --write-tree main origin/fix/…` → **EXIT=0**，预测树 `8d988df01517e57dc5eb0637ee11ef8f141c3a6d`。
- `git rev-parse origin/fix/…^{tree}` = `8d988df01517e57dc5eb0637ee11ef8f141c3a6d` → **复算一致**（FF 语义下预测树=被测树，与 2105 声明一致）。

### 2.2 与 HIB-SCHED-ACCT（4ddd2253）文件交集复核

- `4ddd2253` 在浅克隆边界上的父对象不可达（`git cat-file -t ef98aa93` → 不存在），其 commit diff 呈现为「整仓导入」，不能直接当变更面用。
- 因此按 HIB-SCHED-ACCT 分支相对 main 的真实增量复核（25 文件，`cmd/bridge/*`、`internal/{sched,server,dash,client}/*`、`deploy/*`、`docs/*`、`reports/*`），与本分支 5 文件求交集：

```
交集 = ∅
```

结论：与 HIB-SCHED-ACCT 无文件冲突，可独立发布；2105 报告的交集结论复核成立。

## 3. V2 套件双侧

| 侧 | 命令 | 结果 | 日志 |
|---|---|---|---|
| main 基线 | `go test ./... -count=1` | **EXIT=0**，`ok` 46 包，`FAIL` 0 | `/tmp/test-main.log` |
| 被测（第一次） | `go test ./... -count=1` | **EXIT=0**，`ok` 46 包，`FAIL` 0 | `/tmp/test-fix.log` |
| 被测（第二次，稳定性） | `go test ./... -count=1` | **EXIT=0**，`ok` 46 包，`FAIL` 0 | `/tmp/test-fix2.log` |

- 包数双侧均为 **46**；FAIL 集：main `∅`，被测 `∅` → **diff 为空**。
- `go build ./...` EXIT=0；`go list ./... | wc -l` = 46。

### 3.1 新增 11 用例逐名登记（`-run` 精确点名，全绿）

| # | 用例 | 结果 | 耗时 |
|---|---|---|---|
| 1 | `TestDispatchAdmissibleFiltersUndispatchableLeases` | PASS | 0.00s |
| 2 | `TestDispatchPlanDefersWhenAllTargetsDraining` | PASS | 0.00s |
| 3 | `TestDispatchPlanEmptyTargetsDefers` | PASS | 0.00s |
| 4 | `TestDispatchPlanAdmissibleGoesDirect` | PASS | 0.00s |
| 5 | `TestDispatchPlanDeferDisabledKeepsOldSemantics` | PASS | 0.00s |
| 6 | `TestDeferredQueueWhenPreflightTargetsAllDraining` | PASS | 0.25s |
| 7 | `TestMigrationTargetSkipsDeadLease` | PASS | 0.00s |
| 8 | `TestMigrationTargetAllDeadReportsReason` | PASS | 0.00s |
| 9 | `TestMigrationTargetDedupesLeaseAliases` | PASS | 0.00s |
| 10 | `TestMigrateSessionStartsOnSecondTargetWhenFirstDead` | PASS | 0.00s |
| 11 | `TestMigrateSessionAllDeadExhaustedWithReason` | PASS | 0.00s |

> 第 10 项在「F2 被回退」时才会耗满 5.00s，修复态为 0.00s——与「提前给原因、不空转」的设计一致。

## 4. V3 消融独立复跑

消融在独立 worktree `/work/bridge/lane-l5fixverify-20261202-fix` 上做，逐次 `git checkout --` 还原；未提交任何改动。

### 4.1 F1 消融：`dispatchPlan` 回退为 `len(targets)==0` 且不过滤

```
--- FAIL: TestDispatchPlanDefersWhenAllTargetsDraining
--- FAIL: TestDeferredQueueWhenPreflightTargetsAllDraining   # 前置断言：全 draining 未排队
# 其余 4 个 F1/F2 用例 PASS
```

→ **全 draining 两个用例红**，复现 60s 空壳的入口条件；符合预期。

### 4.2 F2 消融：`migrate.go` 整段回旧实现（+ 仅保留测试编译薄壳）

```
--- FAIL: TestMigrationTargetSkipsDeadLease
--- FAIL: TestMigrationTargetAllDeadReportsReason
--- FAIL: TestMigrateSessionStartsOnSecondTargetWhenFirstDead   # 空转满 5.00s 才 exhausted
--- FAIL: TestMigrateSessionAllDeadExhaustedWithReason          # 空转满 5.00s 才 exhausted
--- PASS: TestMigrationTargetDedupesLeaseAliases
```

→ **4 个 F2 用例红**，与 2105 G3 的「4 个 F2 用例 FAIL / 两会话级用例各空转 5.00s」一致。

补充：若只回退「死租约剔除 + 提前返回原因」而保留别名去重，则只有 3 个红（`TestMigrateSessionStartsOnSecondTargetWhenFirstDead` 会多试一次死租约后仍成功）。两种消融粒度都指向同一结论：F2 的行为由「判死 + 提前给原因」提供，别名去重是防御性增强。

### 4.3 还原

`git checkout -- cmd/acp-remote/{main.go,migrate.go}` → 11/11 全绿，worktree `git status` 干净。

## 5. V4 替身注入复跑（独立替身，不碰生产后端）

方法：复验者自写 `/tmp/v4/zz_v4_verify_test.go`，用 `go test -overlay=/tmp/v4/overlay.json` **注入**被测包（不改仓库、不产生仓库 diff）。替身包含：自写 ACP shell adapter、`internal/server` 起的两个假租约（`v4-live` / `v4-live2`）、以及一个快速 503 的假 HTTP 端点；**未 drain / 未 kill 任何真实生产后端**。

### 5.1 全 draining 派发（V4-A）

```go
adm, deferQ, detail := dispatchPlan([]preflight.Target{draining}, true, 20*time.Second, time.Now())
// deferQ=true, len(adm)=0, detail 含 "colab-e: lease draining"
// admitFn 前 3 次返回 nil（排空期无容量），之后返回健康租约
```

观测结果（`-v`）：

```
V4-A: initialize 应答 0ms, 绑定=true
DISPATCH-QUEUE-START trace=v4a budget=10m0s recheck=50ms rejected=无任何可准入租约（colab-e: lease draining）
DISPATCH-DEFER-INIT trace=v4a cached=false（暂无租约，本地应答 initialize）
DISPATCH-DEFER-SESSION-NEW trace=v4a sid=acp-…
DISPATCH-DEFER-BIND trace=v4a to=v4-live sid=acp-…
MIGRATE-STDIN-BASE trace=v4a base=222
```

断言：initialize 本地应答 **0ms**（<2s 硬门限），排队日志可观测且带剔除原因，最终绑定到活租约 `v4-live`，**无 `DISPATCH-QUEUE-EXHAUSTED`、无 60s 空壳**。5/5 连续复跑 PASS。

### 5.2 kill 目标场景（V4-B）

```
MIGRATE phase=start from=v4-killed to=v4-live2 dur=1ms result=1006
MIGRATE phase=prepare from=v4-killed to=v4-live2 dur=1ms result=mkdir remote cwd: 503 …
MIGRATE phase=exhausted from=v4-killed to=v4-live2 dur=1ms result=no_alternative_lease: 全部候选不可用: v4-killed: lease lost; v4-live2: 已试过
```

断言：`phase=start` 实际换到活租约 `v4-live2`（`from` 为死租约），**没有任何 `to=v4-killed`**；无法再换时 `exhausted` 明确带 `no_alternative_lease:` 与逐条原因、耗时 1ms（不空转预算）。连续复跑 PASS。

## 6. V5 合入任务书

### 6.1 合入方式（预测树已复算）

```bash
# main 2c837bf，fix 分支为其直接后继 → 天然 FF，无需 rebase
git checkout main && git merge --ff-only fix/rootfix-l5-defer-migrate-20261202
# 结果 HEAD = f409d792cecae5205a4a37d643b165a635517eac
# 预测树   = 8d988df01517e57dc5eb0637ee11ef8f141c3a6d（已复算 = fix 树）
git push origin main   # 仅在 V5 门开、TTL 同车窗口内执行
```

- 合入前建议再跑一次 `go test ./... -count=1`（本报告已 2 次 EXIT=0）。
- 合入仅涉及 5 文件（2 生产 + 3 测试），与 HIB-SCHED-ACCT / TTL 无文件交集，冲突风险为空。

### 6.2 发布顺序建议

1. **acp-remote 二进制先行（或与 bridge 主二进制同窗、先起 acp-remote）**：F1/F2 全部是 acp-remote 运行时行为，先落地可在 TTL 轮转/排空窗口立即消除 60s 空壳与假 `budget_exhausted`。
2. **bridge 主二进制随后/同窗**：本轮未改 `internal/sched` 阈值与主二进制逻辑，二者无强依赖；若 TTL 车已带主二进制变更，按 TTL 车既定顺序即可。
3. **回滚开关**：紧急回退只需 `BRIDGE_DISPATCH_DEFER=0`（F1 完全退回旧语义）或对迁移关闭 `BRIDGE_SESSION_MIGRATE=0`（F2 无独立开关，迁移整体关闭即回旧语义）；无需回滚二进制。
4. **部署后观察**：`DISPATCH-QUEUE-START` 出现率、`DISPATCH-QUEUE-EXHAUSTED` 是否归零、`MIGRATE-EXHAUSTED` 中 `reason=budget_exhausted` 与 `no_alternative_lease` 的分布。

### 6.3 L5R5 复测清单（引用 2105 报告 §6，逐条不改写）

> 来源：`rootfix-l5r4-report-20261202:reports/rootfix-l5-defer-migrate-fix-20261202.md` §6「L5R5 真实环境复验清单（未在本轮执行）」。

1. **项4 复现**：隔离测试池 drain 全部后端（禁动生产 colab-e/f/g/h），发起新会话；断言 codeg 无 60s Initialize 超时、无 `external_id=NULL` cancelled，日志出现 `DISPATCH-QUEUE-START … 无任何可准入租约`；恢复一台后 `DISPATCH-DEFER-BIND` 且 prompt 正常。
2. **项2 复现**：kill 会话所在租约 relay，死亡事件落盘后触发迁移；断言至少一条 `MIGRATE phase=start to=<活租约>`、`to=`≠被 kill 租约、`from=` 为死租约；无第二租约时断言 `phase=exhausted to=- result=no_alternative_lease: …` 且耗时远小于总预算。
3. **项3 批量分流**：同窗口并发多会话，确认不再整批 cancelled；统计迁移成功/明确失败比例。
4. **回归**：drain 单台（非全部）热轮转不受影响；`BRIDGE_DISPATCH_DEFER=0` 对照组与旧版一致。
5. **部署**：按 §6.2 顺序发布，观察 `MIGRATE-EXHAUSTED` 的 `reason=` 分布。

本复验可补充的 L5R5 观测点（建议追加，不改原清单）：
- 排队期若发生「再准入拿到 draining 目标」，确认不会重新出现空壳（对应 OBS-3）；
- 记录 `MIGRATE phase=start` 的 `dur=` 是否稳定为毫秒级（本次替身 1ms）。

### 6.4 报告归属提醒

被测分支不含报告；2105 报告在 `rootfix-l5r4-report-20261202 @ 4fc3003`（含 `rootfix-l5-defer-migrate-fix-20261202.md` 与 `rootfix-l5r4-report-20261202.md`）。合 main 时若要求「代码 + 报告同树」，需同时合入该报告分支（或把报告 cherry-pick 到 main），否则 main 上只有代码无报告。

## 7. 观察（均不阻塞合入）

### OBS-1（P2，测试卫生）新增用例的 TempDir 清理竞态，串行门禁不影响

- 现象：`testing.go:1619: TempDir RemoveAll cleanup: unlinkat … directory not empty`；出现在**人为并发压测**下，非断言失败、非产品行为失败。
- 定量：11 用例子集 6 进程×count=2 → **1/12** 失败；单用例 8 进程×count=3 → **1/24**；串行单跑 20/20、包级 `-count=3`、`go test ./... -count=1` **2/2 全绿**。
- 根因：替身会话/adapter 在测试返回后仍有后台写入，`t.TempDir` 清理与之竞争（夹具 teardown 未等后台 goroutine 归零）。
- 影响：门禁命令（串行全量）不受影响；若 CI 改成高并发包级/多进程会偶发红。
- 建议（follow-up，不阻塞）：新增用例收尾复用 `fx.finish/stop` 并等 adapter 退出，或用 `os.MkdirTemp` + 忽略错误的清理。

### OBS-2（P3，测试强度）`TestMigrationTargetDedupesLeaseAliases` 未真正覆盖「仅 ID 相同」的别名

- 该用例的 `src` 与 `same` 共享 `Lease.Backend="colab-e"`，旧单键 `leaseKey` 同样会判重；F2 整段回退时该用例仍 PASS（见 §4.2）。
- 即：别名去重逻辑（`id:`/`lease:`/`backend:` 三键）中的「ID 相同、lease 名不同」路径未被该用例区分。
- 影响：不阻塞（实现正确）；建议后续补一条「仅 `Lease.ID` 相同、`Lease.Backend` 不同」的用例。

### OBS-3（P2，行为边界）排队期「再准入」未复跑 `dispatchPlan`

- 位置：`cmd/acp-remote/deferred.go` `awaitAdmission`（admitFn 分支直接 `return ts`；生产分支 `waitForTargets` 内 `targets, rejected = remoteTargets(...)` 也未再过 `dispatchPlan`）。
- 取证（overlay 注入 `TestV4ReadmissionNotRefilteredObservation`）：
  `OBS-3: 排队期再准入把不可准入目标原样返回：colab-obs / lease draining`。
- 影响：首轮派发已由 `runAcp` 过滤；但排队过程中若预检又返回 draining/full 目标，`runTargets` 会直接用它绑定。此时 initialize 已在本地应答，**不会再产生 60s 空壳**，但可能白绑一次再触发迁移/重排，浪费一个绑定周期。
- 建议（不阻塞合入）：`awaitAdmission` / `waitForTargets` 返回前复用 `dispatchPlan` 复筛；或在 L5R5 观察该路径的迁移次数。

## 8. 收尾自证

| 项 | 结果 |
|---|---|
| 复验车道 `git status` | 干净（`git status --porcelain` 空） |
| 本地 main | `2c837bf…`，未 checkout 到复验分支后未改；远端 `refs/heads/main` 仍 `2c837bf…` |
| 是否推 main | **否** |
| 是否部署 | **否**（未执行任何 deploy / drain / kill 真实后端） |
| 密钥 | 报告与提交均不含任何 token/密钥；测试用 `v4tok` 等均为本地假值 |
| 复验分支 | `rootfix-l5fix-verify-20261202`（仅报告与本报告附录，不含代码改动） |
| 被测 worktree | `/work/bridge/lane-l5fixverify-20261202-fix` 消融后已还原，`git status` 干净 |

### 附录：V4 替身注入复现方式

- 注入文件：`/tmp/v4/zz_v4_verify_test.go`（副本随报告提交于 `reports/artifacts/rootfix-l5fix-verify-20261202-v4_test.go.txt`）
- overlay：`{"Replace":{"<repo>/cmd/acp-remote/zz_v4_verify_test.go":"/tmp/v4/zz_v4_verify_test.go"}}`
- 命令：

```bash
export PATH=/opt/toolchain/go/bin:$PATH
cd /work/bridge/lane-l5fixverify-20261202-fix
go test -overlay=/tmp/v4/overlay.json ./cmd/acp-remote/ -count=1 -v -run 'TestV4'
# ok  … 0.2s（V4-A/V4-B/OBS-3 三条均 PASS，5/5 连续复跑稳定）
```

ROOTFIX-L5FIX-VERIFY-DONE
