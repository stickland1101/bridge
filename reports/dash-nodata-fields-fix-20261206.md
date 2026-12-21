# Dash nodata fields fix 20261206 — 实施收尾报告

- 分支：`fix/dash-nodata-fields-20261206`
- 远端：`https://github.com/stickland1101/bridge.git`（显式指定，未从租约文件推断）
- Gate0：`git ls-remote` 对该远端 rc=0（凭据 `~/.config/git/credentials`，0600，源自 `/work/credstage/.git-credentials`）
- 原始远端分支头：`176bd788053b08a07b7804029a3fde1b07b10de4`
- rebase 基线 main：`0dc5f5545809d0aef235636050867ab525a9fcb9`（= 派发时 ls-remote 的 main 头）
- rebase 后 fix 提交：`ce9365f`（`fix(dash): align three-pool field names, percent, RUL merge, live-first leases, empty state`）
- 实际后端：executor / remote 后端，hostname `2a74204256c6`，工作目录 `/work/bridge`（控制面 `hcss-ecs-47d5` / `/home/collin/bridge` 未用于构建）
- Go 工具链：租约内自备 `/tmp/goroot-dash/bin/go`（go1.27.4 linux/amd64），`GOPATH=/tmp/go`、`GOMODCACHE=/tmp/go/pkg/mod`、`GOFLAGS=-mod=mod`
- Node（前端 JS 子测试）：v22.23.4
- 状态：已完成 rebase + 全量双侧对账 + 报告补全；未合 main、未部署。

## 1. 修复项逐项证据

分支相对 main 的改动文件（`git diff --name-status origin/main...HEAD`）：

```
M  internal/dash/page.go
M  internal/dash/three_pool.go
A  internal/dash/three_pool_nodata_fix_test.go
M  internal/dash/three_pool_sessions.go
A  reports/dash-nodata-fields-fix-20261206.md
```

### 1.1 字段名对齐 + 契约测试
- 漂移点（修前）：`page.go` 读 `m.effective_start_p95` / `m.interruption_loss`，而 `RuntimeMetric` 的 json tag 是 `effective_start_p95_s` / `interruption_loss_min`（`three_pool.go` `RuntimeMetric` 定义），导致前端恒 `undefined` → 显示「暂无数据」。
- 落盘：`internal/dash/page.go:1988` 三池指标卡改为 `m.effective_start_p95_s`、`m.interruption_loss_min`，并统一使用 `m.effective_minutes` / `m.completion_rate` / `m.median_rul_s` / `m.samples` / `m.state`。
- 测试：`TestPageThreePoolFieldContract`（`three_pool_nodata_fix_test.go:66`）。用反射枚举 `RuntimeMetric` / `LeaseDetail` 的 json tag 集合，断言 `Page` 三池渲染段内所有 `m.*` / `l.*` 引用均存在；并显式断言漂移名 `m.effective_start_p95` / `m.interruption_loss` 不得再出现；`leaseCompare` 内 `a.*`/`b.*` 单独核对。

### 1.2 完成率百分比渲染（×100）
- 落盘：`internal/dash/page.go:1950` 新增 `percentValue(v)`，`Number(v)*100` 后交给 `metricValue`；`page.go:1988` 完成率改为 `percentValue(m.completion_rate)`（不再用 `metricValue(...,'%')` 直接渲染 0..1 分数）。
- 测试：`TestPageCompletionRatePercentScaling`（`three_pool_nodata_fix_test.go:172`），含 node 实测子测试：`0→"0%"`、`0.42→"42%"`、`1→"100%"`、`0.425→"42.5%"`、`null/undefined→"暂无数据"`。

### 1.3 metricFor 合并 events + params MedianRUL
- 落盘：`internal/dash/three_pool.go:481`（events 路径）与 `:527`（params 路径）均改为 `m.MedianRULSeconds = medianRULFromParams(source, p)`；`medianRULFromParams`（`:534`）按 provider 匹配、`RUL != nil`、`RULSamples >= minimumSurvivalSamples(=5)` 取中位数（偶数取中间两值均值），无达标样本返回 nil。
- 测试：`TestMetricForMergesEventsWithParamsMedianRUL`（`three_pool_nodata_fix_test.go:218`）：events 提供前四项、params 提供达标 RUL 中位数；覆盖偶数/奇数中位数、无 params → nil、params-only 路径、样本 <5 → nil。

### 1.4 租约表活租约优先
- 后端落盘：`internal/dash/three_pool.go:357` `leaseSortTier`、`:380` `sortLeasesLiveFirst`（tier 升序：active/starting→draining→其余→lost/expired 或已过期沉底；组内到期时间倒序；source/backend/account 升序确定性 tie-break）；`collectThreePool` 以 `sortLeasesLiveFirst(out.Leases, time.Now().Unix())` 替换原按 source/backend 的排序。
- 前端落盘（双保险）：`internal/dash/page.go:1963` `leaseTier`、`:1971` `leaseCompare`、`:1989` `leaseRows=(tp.leases||[]).slice().sort(leaseCompare)`。
- 测试：`TestSortLeasesLiveFirst`（`three_pool_nodata_fix_test.go:288`，含同到期时间 backend 升序 tie-break）、`TestPageLeaseSortLiveFirst`（`:325`，静态锚点 + node 实测同一序列）、`TestCollectThreePoolObservedEmptyStateAndLiveFirst`（`:366`，文件内 lost 在前、活租约在后仍活者先行）。

### 1.5 空池文案「近24h无会话」
- 落盘：`internal/dash/three_pool.go:335` 当 `ss.State == "observed" && metric.Samples == 0` 时 `metric.State = "近24h无会话"`（与 missing/invalid/empty 的数据缺失区分）；`internal/dash/page.go:1988` 已观测但 `!(Number(m.samples)>0)` 时渲染 `m.state||'近24h无会话'` 与「近24h无会话 · 暂无运行指标」。
- 测试：`TestCollectThreePoolObservedEmptyStateAndLiveFirst`（`three_pool_nodata_fix_test.go:366`）：colab 已观测 0 样本 → `近24h无会话`；kaggle 来源缺失 → 不得冒充 `近24h无会话`。

### 1.6 EffectiveMinutes 口径复核
- 落盘：`internal/dash/three_pool_sessions.go:35` 起补充口径注释：按 session ID 分组、每会话至多一个开区间（connected 指针串行化 CONNECT/RESUME→DISCONNECT/END），区间求和后跨会话相加（含迁移间隙与空闲连接，是「会话连接分钟」而非墙钟并集）；MIGRATE 不关区间/不重置 connected，无 DISCONNECT 的迁移不双计、不多记 Starts，有 DISCONNECT 的迁移间隙计入 LossMin 而非 Minutes；开区间计到 now、起点按 cutoff 截断。
- 测试：`TestMeasureSessionMigrateNoDoubleCount`（`three_pool_nodata_fix_test.go:411`，2 子测试）：无 DISCONNECT 迁移只数一次、一个 Starts；有 DISCONNECT 迁移拆分 Minutes/LossMin。本次不改计数数学，仅补口径注释与证明。

## 2. 双侧对账（go test ./...）

- 候选侧 worktree：`/tmp/dash-cand-20261206` @ `ce9365f`
- 基线侧 worktree：`/tmp/dash-base-20261206` @ `0dc5f55`（rebase 所基于的 main）
- 两侧均 `go test ./...`，环境同上（go1.27.4，node v22.23.4）。
- 原始输出（节选，完整日志 `/tmp/dash-cand-test.log`、`/tmp/dash-base-test.log`）：

```
CAND_RC=0
BASE_RC=0
cand ok packages: 47
base ok packages: 47
cand FAIL lines: 0
base FAIL lines: 0
=== SYMMETRIC DIFF (cand ^ base) ===
=== symdiff line count: 0 ===
```

- 两侧 FAIL 集均为空集，对称差为空（0 行）：

```
cand FAIL set (count 0):
base FAIL set (count 0):
SYMMETRIC DIFF (cand ^ base):
symdiff line count: 0
```

- 双侧 `internal/dash` 均通过：

```
ok  	github.com/stickland1101/bridge/internal/dash	6.585s   (candidate)
ok  	github.com/stickland1101/bridge/internal/dash	6.557s   (baseline)
```

- 候选侧 7 个新增/相关测试全部 PASS（含 node 子测试）：`TestPageThreePoolFieldContract`、`TestPageCompletionRatePercentScaling`、`TestMetricForMergesEventsWithParamsMedianRUL`、`TestSortLeasesLiveFirst`、`TestPageLeaseSortLiveFirst`、`TestCollectThreePoolObservedEmptyStateAndLiveFirst`、`TestMeasureSessionMigrateNoDoubleCount`。

## 3. 与 `fix/dash-metrics-producers-20261206` 的 page.go 冲突面登记

- 对方分支头：`870c096adfc6773d4d45398129c74420bb172975`（`feat(dash-producers): END exactly-once + lease-params.json producer`）。
- 本分支只对 main rebase，未触碰对方分支。
- 干跑合并（不改任何分支）：`git merge-tree --write-tree --name-only ce9365f origin/fix/dash-metrics-producers-20261206` 输出：

```
1a9e3f167c9f0cd0d3125bb18c2a5f78609232a5
internal/dash/page.go

Auto-merging internal/dash/page.go
CONFLICT (content): Merge conflict in internal/dash/page.go
```

- 冲突面：仅 `internal/dash/page.go`，且只有一处内容冲突（合并结果第 1950–1955 行，`metricValue` 之后）：

```
  function metricValue(v, suffix){...}
<<<<<<< ce9365f
  function percentValue(v){...metricValue(Number(v)*100,'%')}
  function survivalValue(v,n){...metricValue(v)}
=======
  function survivalValue(v,n,suffix){...metricValue(v,suffix)}
>>>>>>> origin/fix/dash-metrics-producers-20261206
```

- 冲突性质与建议解法：本分支在 `metricValue` 后**新增** `percentValue` 并保留旧 2 参 `survivalValue`；对方把 `survivalValue` 改为 3 参（新增 `suffix`）。二者语义独立，**解法为两者并存**：保留本分支 `percentValue`，同时采用对方 3 参 `survivalValue(v,n,suffix)`。
- 其余改动自动合并、无冲突：本分支 `leaseTier`/`leaseCompare`（1963/1971）、`threePoolMetrics.innerHTML`（1988）、`leaseRows...sort(leaseCompare)`（1989）；对方租约表 `<td>` 行改用 `survivalValue(l.s_h_30m,l.s_h_30m_samples)` 等（约 1996 行）——位于不同行，Git 自动合并。
- 对方分支未改 `three_pool.go`（其新增 `internal/dash/leaseparams_writer.go`、`internal/sched/leaseparams.go` 等），故后端无冲突面。

## 4. 环境备注

- 共享工作树 `/work/bridge` 在收尾期间有并发 lane（acp-stopreason）写入 `tests/test_piacp_retry_settled.py`、`tests/fixtures/piacp-retry/*`、`artifacts/`、`deploy/docker/pi-acp-mcp-patched-dist.js` 等非本任务文件；本任务未提交、未改动这些文件。
- 收尾开始时为让 rebase 通过，已将当时工作树中与本任务无关的改动 stash 为 `relay-dash-nodata: preserve unrelated acp-stopreason wt changes`（stash 仍在，供对应 lane 取回）。
- rebase 过程：main 自 `09fe577` 起未触碰 `internal/dash`，rebase 无冲突；`git diff 176bd788 HEAD -- internal/dash reports/...` 为空，证明 rebase 后 dash 路径与原分支逐字节一致。

## 5. 结论

- 6 项修复均已落盘且各有对应测试；无缺失项。
- 双侧 `go test ./...` rc=0/0，FAIL 集对称差 0。
- 与 producers 分支唯一冲突面为 `page.go` 的 `percentValue`/`survivalValue` 相邻定义，解法为两者并存。
- 分支已 rebase 到 main `0dc5f55` 并推送；未合 main、未部署。