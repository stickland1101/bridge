# bridge dash 指标生产者修复 合入报告（merge only，不部署）

- 任务：将 `fix/dash-metrics-producers-20261206` rebase 到当前 main 后以 merge commit 合入 main；只合入不部署。
- 远端：显式 `https://github.com/stickland1101/bridge`（未从租约文件推断）。
- Gate0 凭据自查：`mkdir -p ~/.config/git && cp /work/credstage/.git-credentials ~/.config/git/credentials && chmod 0600`；`git ls-remote origin main fix/dash-metrics-producers-20261206` rc=0。
- 骨架检查点：已先推 `merge/dash-producers-20261206`（初始指向 fix 头 `870c096`），`git ls-remote` 核对 rc=0。
- 实际后端/hostname：pi-remote 优先（qoder 已移除/禁用）；实际后端 `pi`（`AI_AGENT=pi`，`PI_PROVIDER=gptload`，`PI_MODEL=baidu/ernie-5.5-flash-preview:free`），hostname `544bb8063315`。
- 执行环境：租约内自备 Go `go1.27.4 linux/amd64`（`/work/goroot/bin/go`），全程未在控制面构建。
- 被合入对象：`fix/dash-metrics-producers-20261206` 头 `870c096adfc6773d4d45398129c74420bb172975`（终稿 DASH-PRODUCERS-FIX-DONE，conv 3875）。
- 复验依据：第6步独立复验 DASH-PRODUCERS-STEP6-PASS（conv 3977，报告 `reports/dash-producers-step6-20261206.md`，verify 分支头 `a6416ed`）；其候选 `77a0d61` 仅存复验租约工作树、未推任何分支，本轮未引用，全部 fresh rebase 重做。

## 1. Rebase 与冲突解决

- 基线 main 实头（派发后 `git ls-remote` 实测）：`c063c1146364ed04a368efcddcfcaa2f25e9ed0a`（与派发时一致，main 未前进）。
- 在独立工作树 `/work/bridge-work/cand` 对 fix 分支执行 `git rebase origin/main`。
- 冲突面仅 `internal/dash/page.go`（1 处，函数定义行）：
  - main 侧（显示修复先合入）：新增 `percentValue(v)`，并保留旧 `survivalValue(v,n)`。
  - fix 侧（生产者版小改动）：`survivalValue(v,n,suffix)` 增加 `suffix` 形参并透传 `metricValue(v,suffix)`。
  - 解决：保留 main 的 `percentValue`，同时采用 fix 的带 `suffix` 的 `survivalValue` 定义；下方 `leaseRow` 的三处调用（`s_h_30m` / `s_h_2h` / `rul_s` 带 samples 与 `'s'` 后缀）逐行保留 fix 语义。合并后 `git diff origin/main -- internal/dash/page.go` 仅剩 fix 的 6 行增量（survivalValue 签名 + 三处调用），main 的 percentValue / leaseTier / leaseCompare / threePoolMetrics / leaseRows 排序全部保留。
- `cmd/bridge/dash.go`：main 侧无改动，直接采用 fix 的 3 行接线（`col.StartLeaseParamsWriter(ctx)`），与 main 现状对齐，无冲突。
- Rebase 后候选头：`67aa29d1e0f617d41a8e8271de042c20dc2abb96`（含 fix 提交 `870c096` 与骨架检查点提交 `eaab576` 的重放）。
- 候选 vs main 变更面：12 文件，+1145 / -10，与 fix 原始变更面一致（无夹带）。

## 2. 定向自证（候选 67aa29d）

- dash 定向：`go test ./internal/dash/ -run 'LeaseParams|Page|Dash' -v -count=1` rc=0（含 `TestLeaseParamsProducerFeedsCollectThreePool`、`TestPageCompletionRatePercentScaling`、`TestPageLeaseSortLiveFirst`、`TestPageThreePoolFieldContract` 等全 PASS）。
- lease-params 生产者：`go test ./internal/dash/ -run 'TestLeaseParamsProducer' -v -count=1` rc=0（1/1 PASS）。
- sched lease-params：`go test ./internal/sched/ -run 'LeaseParams' -v -count=1` rc=0（4/4 PASS：`TestComputeLeaseParamsPiecewiseSurvival` / `...RemainingTruncation` / `...LiveFilterAndSamples` / `TestWriteLeaseParamsAtomicAndWriter`）。
- acp-remote END 定向：`go test ./cmd/acp-remote/ -run 'TestEndEvent' -v -count=1` rc=0（6/6 PASS：NormalExitZeroExactlyOnce / AbnormalExit / TransportDeath / NotOnNextOrMigrate / LocalFallback / ColdStartExpiredExactlyOnce）。

## 3. 双侧对账（候选 vs main 基线）

- 候选：`/work/bridge-work/cand`，`go test ./... -count=1`，日志 `/work/bridge-work/logs/cand-full.log`，`CAND_RC=0`。
- 基线：`/work/bridge-work/main-base`（origin/main `c063c11`），`go test ./... -count=1`，日志 `/work/bridge-work/logs/main-full.log`，`MAIN_RC=0`。
- 失败集：候选 FAIL 包数 0；main 基线 FAIL 包数 0；对称差 0（`comm -3` 输出为空，计数 0）。
- 双侧 rc 原文：`CAND_RC=0`、`MAIN_RC=0`。
- 绝对路径日志：`/work/bridge-work/logs/cand-full.log`、`/work/bridge-work/logs/main-full.log`。

## 4. 生效路径（分开写明）

1. **acp-remote END 改动**：位于 `cmd/acp-remote`（END exactly-once / 终局去重 / coldstart 与 queue 耗尽路径）。该改动随**下一次 acp-remote 发布车（0.1.26 之后）**生效；本次仅合入 bridge 仓 main，不触发 acp-remote 发布，线上 acp-remote 行为不变。
2. **dash 侧 lease-params 生产者**：位于 `internal/sched/leaseparams.go`、`internal/dash/leaseparams_writer.go` 与 `cmd/bridge/dash.go` 接线。该改动随 **bridge-control 镜像部署即生效**（dash 进程启动时 `StartLeaseParamsWriter` 周期写出 `lease-params.json`）；本次只合入不部署，镜像重建/部署归看守。

## 5. 合入与远端核对

- 合入方式：在 main 基线上以 `git merge --no-ff` 生成 merge commit（本报告随合并提交进入 main）。
- 推送后以 `git ls-remote origin main` 实测新 main 头，登记于任务终稿 `DASH-PRODUCERS-MERGE-DONE`。
- 只合入不部署：未执行任何镜像构建/部署；GitHub Actions 镜像构建状态仅核对不干预（部署归看守）。

DASH-PRODUCERS-MERGE-DONE