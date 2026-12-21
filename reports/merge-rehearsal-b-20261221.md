# Merge Rehearsal B — 下一班发车预演（只演不合 beta/main）— 2026-12-21

Status: **DONE (marker: `MERGE-REHEARSAL-B-DONE`)**
Branch: `fix/merge-rehearsal-b-20261221`
Marker: `MERGE-REHEARSAL-B-DONE`（已声明 DONE；仅本报告/本支）
性质：**只读预演 + 纯报告支**；不合 beta、不合 main、不推共享分支、不部署、不删源支；除本支 checkpoint 外零写远端。
隔离目录：`/tmp/lane-rehearsal-1933/`（原 `repo`+`comb` 在 12:20 session migration 被清；恢复 clone 位于 `/tmp/lane-rehearsal-1933/work`）

## 0. 置顶 pin 与漂移声明

- **本班 pin 时刻（UTC）**：`2026-12-21T11:53:43Z`；`fetch_rc=0`；pin 落盘 `/tmp/lane-rehearsal-1933/pin-heads.txt`。
- `origin/beta` = `402346e627d1f36a06bb71e3b1a52b61c66a3d58`
  - 头提交：`Merge fix/schema-v12-rollback-verify-20261221 into beta ...`（FO/schema v12 rebase，见 `reports/merge-bridge-batch-fo-20261221.md`）
- `origin/main` = `53f7c50853d79db53b334b8c034315c16dfea26e`
  - 头提交：`Merge pull request #51 from stickland1101/beta`
- **基线等价事实**：`git diff --stat origin/beta origin/main` 为空；`tree(beta) == tree(main) == 59992ecc6fac11aa1c937c969c9fcf86bb1ac57d`；`git rev-list --left-right --count origin/main...origin/beta` = `1 0`（beta 已被 main 包含，beta 仅多一个内容等价合并提交）。
- **预演对象**：`main/beta`（等价树）之上的新增待合支 → 下一班发车；不是旧的 beta promotion 分支。
- **漂移处理**：远端在演练期间有其他 lane 活跃，pin 后仍会漂移（本班 fetch 时已出现 `fix/audit-machine-gate2-20261221`、`fix/merge-queue-bridgedb2-20261221`、`fix/migration-exhausted-terminal-20261221` 等新支）。下表与组合树结果全部基于上述 pin 的 commit/tree；**下一班真正发车前必须重新 `ls-remote` pin、核对头是否变化，并重跑受影响 merge-tree + 整树门**；不得直接复用陈旧 pin 当 PASS。
- 恢复后复核（`2026-12-21T12:21Z`）：`ls-remote` 仍返回 `origin/beta=402346e627d1f36a06bb71e3b1a52b61c66a3d58`、`origin/main=53f7c50853d79db53b334b8c034315c16dfea26e`，与本班 pin 一致；本支远端头 `8e7b9826c8cde0b519c206853a0e3a12eebedefd`。
- 并行任务映射证据（非权威登记表）：
  - `7540` ↔ `fix/reconciler-owner-wiring2-20261221`：`lane-inbox/canary-owner-acc-1803/3-done-20261221T103231Z.json` 明确写「7540 owner-wiring2」；本支报告路径 `reports/reconciler-owner-wiring2-20261221.md`。**强间接映射，仍非 lane-id 权威表**。
  - `7555` ↔ 本预演支 `fix/merge-rehearsal-b-20261221`（本任务首条 prompt 自带编号）。
  - `7544`、`7554`：**UNKNOWN**。在 session/lane-inbox/reports 均无可归属分支或头；不得推断为任何支、不得判 PASS，列入红笔清单并排除本次发车。
  - `7552`（race-b）：`owner-entrypoint-verify` start 记录称远端无该 ref（in-flight），本班亦未见对应分支 → 排除/UNKNOWN。

## 1. Gate0（正面核落点）

| 检查 | 命令/证据 | 结果 |
|---|---|---|
| 主机不是控制面 | 原 `hostname` = `e1a1f574e39e`；session migration 后复核 `hostname` = `086afc93021c`；两者均 ≠ `hcss-ecs-47d5` | PASS；但 12 位 hex 主机名不单独证明沙箱，且原 host 与并行 `oa-beta-verify45` 相同 |
| `/work` 与 git 仓 | `/work` 存在；`/work/bridge` 为 git 仓（共享 checkout 未触碰） | PASS |
| remote broker / insteadOf | `git ls-remote --get-url origin` → `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`credential.helper=!cred-git-helper` | PASS；无匿名直连 github 私仓 |
| 磁盘 | `df` overlay 约 108G、可用约 107G | PASS |
| 隔离 clone | 原 `/tmp/lane-rehearsal-1933/repo`；migration 后从已推分支恢复 clone `/tmp/lane-rehearsal-1933/work`（`--filter=blob:none --no-tags`，经 broker，`--branch fix/merge-rehearsal-b-20261221`）；两次 `git rev-parse --is-shallow-repository` 均 = `false` | PASS；未用 `--no-filter/--unshallow/--find-object`/批量 blob 比对 |
| 凭据纪律 | 凭据经 capability broker helper；报告/日志/提交不含 token/secret/auth 值 | PASS |

## 2. 冲突预判（单支 vs beta pin）

- 方法：对 `2026-12-21` committerdate 的远端分支运行 `git merge-tree --write-tree --name-only origin/beta <branch>`，每支套 `timeout 15`，结果落盘 `/tmp/lane-rehearsal-1933/merge-tree-today.txt`。
- 范围：当日 **41 个分支 ref**（另 `origin` 行）：**38 支 `mt_rc=0`，3 支 `mt_rc=1`**。全局 180+ 远端 ref 的首次全量遍历超时、`merge-tree-all.txt` 不完整，**不把不完整遍历当全量证明**；更老支统一归入「需 rebase/另批」。
- 冲突 3 支（全部是老基线、behind 很大，均不进下一班直接发车）：

| 分支 | 头 | merge-base | ahead/behind | `merge-tree` 冲突文件 |
|---|---|---|---|---|
| `fix/lane-outcome-verify-gate-20261221` | `db7bb3a` | `f3d9634` | 1 / 227 | `cmd/bridge/lanelledger.go`, `internal/bridgedb/schema.go`, `internal/bridgedb/store.go` |
| `fix/tool-unclosed-watchdog-20261221` | `bd607bf` | `f3d9634` | 2 / 227 | `cmd/bridge/lanelledger.go`, `internal/bridgedb/schema.go`, `internal/bridgedb/store.go`, `internal/sessionlog/sessionlog.go` |
| `fix/schema-v12-rollback-verify-20261221` | `658c450` | `ed80073` | 3 / 21 | `internal/bridgedb/store.go`；且其语义已由 FO rebase 合入 beta `402346e6`（`MERGE-BRIDGE-FO`），源支因删除 403 仍留存 → 重复/冲突红项 |

- 当日 `behind=0` 的新鲜候选支 vs beta 全部 `mt_rc=0`（零文本冲突）；其中：
  - `fix/spawn-canary-20261221-f3d9634` @`23f0abf` 的合并树等于基线树 `59992ecc...`（无净改动，旧支 no-op）。
  - `fix/bridge-configload-coldstart-20261221` @`8b2458d` 与 `fix/bridge-configload-coldstart2-20261221` @`8fe367f` 合并树同为 `72f03a18...`（同补丁/重复对；需选一并 rebase，不进本班直接发车）。
  - `fix/bridge-deadman-wiring-prep-20261221` 与 `fix/check-tracking-db-20261221` 同为 `7cf2645`（重复头）。

## 3. 组合树整树门（whole-tree gate）预演

- 方式：隔离 worktree `/tmp/lane-rehearsal-1933/comb`，从 pin 的 `origin/main`（`53f7c50`，与 beta tree 等价）detached 开始；按序 `git merge --no-ff` 本地临时提交（只存在于临时 detached HEAD，**不推任何公共 ref**）。
- 纳入组合的 11 支（全部 `MERGE_RC=0`，无冲突）：
  1. `fix/reconciler-owner-wiring2-20261221` @`25067a6`
  2. `fix/dash-db-read-shadow-20261221` @`dafbc12`
  3. `fix/retention-enable-dryrun-20261221` @`eaa6eb2`
  4. `fix/unicom-canary-prep-20261221` @`53a740e`
  5. `fix/nightly-postsubmit-20261221` @`5bc940d`
  6. `fix/bridge-canary-owner-acceptance-20261221` @`1e37eca`
  7. `fix/canary53-scope-version-20261221` @`e9a7793`
  8. `fix/frozen11-head-audit-20261221` @`784ab46`
  9. `fix/canary-53f7c50-20261221` @`82bb56a`
  10. `fix/merge-bridge-batch-fo-20261221` @`0a0c16a`
  11. `fix/merge-bridge-batch-fn-20261221` @`0fc2b25`
- 组合结果：组合头 `87ee8df72497faf13ff01a3466efe3261e4fd199`；`git diff --stat 53f7c50..HEAD` = 40 files changed, 7187 insertions(+), 13 deletions(-)；无冲突、无未合并文件。
- 基线整树门（clean `53f7c50`，cache 预热后重跑）：
  - 命令：`MERGE_GATE_CACHE_DIR=/tmp/lane-rehearsal-1933/gate-cache MERGE_GATE_TMPDIR=/tmp/lane-rehearsal-1933/gate-tmp ./scripts/merge-gate.sh -C /tmp/lane-rehearsal-1933/comb`
  - `rc=0`；原文：`MERGE_GATE_BUILD_RC=0` / `MERGE_GATE_BUILD_CLASS=PASS` / `MERGE_GATE_VET_RC=0` / `MERGE_GATE_VET_CLASS=PASS` / `MERGE_GATE_RED_PACKETS:`(none) / `MERGE_GATE=PASS`。
- 组合树整树门（`87ee8df`）：
  - 命令同上（`-C /tmp/lane-rehearsal-1933/comb`，`2026-12-21T12:12:26Z`）；
  - **`rc=0`**；原文：`MERGE_GATE_BUILD_RC=0`、`MERGE_GATE_BUILD_CLASS=PASS`、`MERGE_GATE_VET_RC=0`、`MERGE_GATE_VET_CLASS=PASS`、`MERGE_GATE_RED_PACKETS:` 后 `(none)`、`MERGE_GATE=PASS`；`go build ./...` 0 lines，`go vet ./...` 0 lines。
  - 结果落盘：`/tmp/lane-rehearsal-1933/gate-baseline2.out`、`/tmp/lane-rehearsal-1933/gate-combined.out`、合并记录 `/tmp/lane-rehearsal-1933/combined-merges.txt`。
- 组合外补充：`fix/merge-queue-bridgedb2-20261221` @`2c836c3` 与 `fix/reconciler-owner-wiring2` 单对 `git merge-tree` rc=0，但其自身仍为 WIP/红验收未结算，未纳入正式组合。
- 组合树相关包定向测试（session migration 前在 `87ee8df` 上真跑；rc 原文）：
  - `env GOCACHE=/tmp/lane-rehearsal-1933/gate-cache GOTMPDIR=/tmp/lane-rehearsal-1933/gate-tmp go test ./cmd/bridge -run '^TestReconcilerOwnerColdStartTickWritesRealRows$' -count=1` → `rc=0`，原文 `ok github.com/stickland1101/bridge/cmd/bridge 3.863s`。
  - `env GOCACHE=/tmp/lane-rehearsal-1933/gate-cache GOTMPDIR=/tmp/lane-rehearsal-1933/gate-tmp go test ./internal/dash -run 'TestDBReadShadow|TestCollectorSnapshotExposesShadowAppliedFalse' -count=1` → `rc=0`，原文 `ok github.com/stickland1101/bridge/internal/dash 0.440s`。
  - `python3 deploy/test_disk_retention_cron_install.py` → `rc=0`，原文 `Ran 8 tests in 0.565s ... OK`。
  - `python3 deploy/test_disk_retention.py` → `rc=0`，原文 `Ran 10 tests in 6.573s ... OK`。
- 说明：`scripts/merge-gate.sh` 当前语义是 `go build ./...` + `go vet ./...`，不跑全量 `go test`/gofmt/coverage；本预演**不冒充**全量测试或部署验证；各源支自身模块冒烟证据引用其报告/inbox，本路未逐支复跑。
- 资源观察：首次冷 gocache 构建在现代c sqlite 等包耗时超过本路工具调用 5 分钟上限（后台构建完成并预热 cache；该次未取得 gate 结果）；预热后上方两次 gate 均为完整 rc=0。下一班请给 `merge-gate` 默认 30m 时间窗并复用 cache，勿用短工具超时硬切。

## 4. 红笔清单（本轮预演未闭合项 / 不得当 PASS）

1. **`7544` / `7554` 映射 UNKNOWN**：无权威 conversation/task-id → branch 映射；不得推断归属或 PASS，**本班不发车**。
2. **`7552` race-b 无远端 ref**（in-flight/UNKNOWN）：不得替它选支。
3. **4 支在飞 WIP 不进下一班**：
   - `fix/audit-machine-gate2-20261221` @`b29983b`（checkpoint，Gate0/WIP）
   - `fix/resource-profiles-record4-20261221` @`298aa35`（checkpoint 骨架）
   - `fix/migration-exhausted-terminal-20261221` @`d27117d`（WIP checkpoint）
   - `fix/merge-queue-bridgedb2-20261221` @`2c836c3`（红验收/未结算）
4. **3 支冲突支**：`lane-outcome-verify-gate`、`tool-unclosed-watchdog`、`schema-v12-rollback-verify`；后者语义已合入 beta，源支因删除 403 仍存在，属重复支，禁止再直接 merge。
5. **陈旧基线支（behind>0）**：不得直接搭下一班，需 rebase 到新 pin 后重新跑单支 merge-tree + 组合树整树门另批；包括但不限于 `bridge-configload-coldstart`(behind4)/`bridge-configload-coldstart2` 重复对、`bridge-deadman-wiring-prep`/`check-tracking-db` 同头重复、`bridge-dedup-registry-structure`、`bridge-defaults-no-cap-guard`、`bridge-fault-injection-3scenes`、`cred-promoter-shadow`、`jscpd-baseline-shadow`、`mem-admit-cgroup-psi`、`check-sh-entry`、`silent-autoretry-redaction`、`transcript-local-share-a0b`、`wip-early-push-broker-hint`、`merge-queue-serial`、`merge-bridge-batch-fa/fg/fi`、`bridge-beta-main-divergence`、`beta-promote-schema-rollback`、`bridge-beta-promote-precheck2`、`spawn-canary`(no-op) 等。
6. **`7540` 条件项**：代码+真实冷启动冒烟在其报告内为 rc=0，且组合树门绿；但独立入口/compose 验收 lane `owner-entrypoint-verify` 在 pin 时仍在飞（`7552 race-b not present`），且生产 canary / 五表接线仍 UNKNOWN（`bridge-canary-owner-acceptance` 现网 rc=2、五表 0 行 FAIL、fixture PASS）。合并前必须重核该独立验收结果；若其补丁触碰同文件，重跑 merge-tree/gate。**不得把合并当部署或 canary PASS**。
7. **生产/部署/二进制身份**：`/usr/local/bin/bridge` 为 `bridge 4c29f40`、落后 main `53f7c50` 多个提交；`version -full` 为 legacy `vcs_revision=none`；`canary53-scope-version` 判声明身份 FAIL、精确来源 UNKNOWN；生产 `bridge.db` 五表接线在 dispatcher 侧仍 UNKNOWN。下一班若只被授权合源支，不得触碰部署；部署另走带控制面证据的流程。
8. **分支清理 403**：source branch delete、`wip/*` push 被 broker 403（只允许 fix/feat/crawl 等）；`schema-v12-rollback-verify` 及更早源支清理欠账，不伪造删除成功。
9. **`nightly-postsubmit` 缺仓库内报告文件**：只有脚本与 lane-inbox 结算摘要；本班把它按 shadow/report_only 脚本挂车，但报告工件欠账入 PLAN，后续要求补报告或由结算引用固定证据。
10. **预演自身限制**：只覆盖当日 41 refs 的单支 merge-tree；全量 180+ ref 遍历超时未完成；组合树只做 build+vet gate，未做全量测试/容器/生产烟测。

## 5. 定版建议：发车 / 剔除

### 5.1 发车（下一班首批，建议 11 支；整树门已预演 PASS）

| 类别 | 分支 @头 | 映射/性质 | 自身证据 | 发车条件 |
|---|---|---|---|---|
| 核心代码 | `fix/reconciler-owner-wiring2-20261221` @`25067a6` | 7540；reconciler owner wiring | 报告载真实冷启动 fixture rc=0、shadow tick 写 5 表/真实启动 | **条件**：合并前重核在飞 `owner-entrypoint-verify`；若改同文件重跑 gate；不宣称 canary PASS |
| 核心代码 | `fix/dash-db-read-shadow-20261221` @`dafbc12` | dash DB read shadow（applied=false） | 报告载 fixture/unknown 测试 PASS；shadow 有出口 | 可发车；旁路默认不写入 |
| 脚本/部署 dry-run | `fix/retention-enable-dryrun-20261221` @`eaa6eb2` | retention dry-run/安装器/文档 | 报告载隔离 dry-run/stub 测试 rc=0；控制面 cron 状态 UNKNOWN | 可发车；生产启用另验证 |
| 脚本/文档 | `fix/unicom-canary-prep-20261221` @`53a740e` | unicom canary prep（脚本+文档） | 报告载 62/62 PASS，真实 host UNKNOWN 已标注 | 可发车；prep only 不部署 |
| 纯 shadow 脚本 | `fix/nightly-postsubmit-20261221` @`5bc940d` | shadow nightly postsubmit | lane-inbox 摘要 bash -n/dry-run rc=0；无仓库报告 | 可发车（report_only/shadow）；报告欠账 |
| 纯验收脚本/报告 | `fix/bridge-canary-owner-acceptance-20261221` @`1e37eca` | canary owner acceptance | 报告载 fixture PASS 14/14、现网 rc=2 UNKNOWN、空库 FAIL rc=1 | 可发车（纯验收物）；UNKNOWN 保留 |
| 纯报告 | `fix/canary53-scope-version-20261221` @`e9a7793` | scope/version 定性报告 | 报告只读实测；不改代码 | 可发车 |
| 纯报告 | `fix/frozen11-head-audit-20261221` @`784ab46` | frozen11 核头审计 | 报告只读核头；10 路 UNKNOWN | 可发车；UNKNOWN 保留 |
| 探查工件 | `fix/canary-53f7c50-20261221` @`82bb56a` | canary probe txt | 只读探针文本 | 可发车 |
| 纯报告 | `fix/merge-bridge-batch-fo-20261221` @`0a0c16a` | FO 合并记录 | 报告记录 402346e6 与整树门/13 项夹具 | 可发车 |
| 纯报告 | `fix/merge-bridge-batch-fn-20261221` @`0fc2b25` | FN 合并记录（旧基线但仅报告） | 报告文件；merge-tree rc=0 | 可发车；仅报告无代码 |

### 5.2 剔除 / 暂缓（不进下一班）

- **剔除（UNKNOWN/无法归属）**：`7544`、`7554`、`7552`。
- **暂缓（在飞 WIP，等 done）**：`fix/audit-machine-gate2-20261221`、`fix/resource-profiles-record4-20261221`、`fix/migration-exhausted-terminal-20261221`、`fix/merge-queue-bridgedb2-20261221`；以及疑似被取代的 `fix/merge-queue-serial-20261221`。
- **剔除（冲突/重复）**：`fix/lane-outcome-verify-gate-20261221`、`fix/tool-unclosed-watchdog-20261221`、`fix/schema-v12-rollback-verify-20261221`（重复且冲突）；`coldstart` vs `coldstart2` 重复对只能留一个并 rebase；`deadman-wiring-prep`/`check-tracking-db` 同头去重；`spawn-canary` no-op 清出。
- **另批（陈旧基线 behind>0）**：其余 27+ 支需 rebase 后重新预演，不在本班定版发车。
- **部署/清理不在本班**：不合 beta/main、不部署、不删源支；遵循收尾边界。

## 6. 新问题

1. **执行器与 MCP 控制面两套 fs 根**：executor 侧 `$HOME=/tmp`，bash 看不到 `/home/collin/.local/state/bridge`（该路径经 MCP 另一根可读，`bridge.db` 11:52 仍活跃）；`bridge laneq list` 指向 executor 侧 `/tmp/.local/state/bridge/lane-queue.db`，stats.total=0，无法据此核控制面队列/顺序。队列成员与 7544/7554 映射仍 UNKNOWN。
2. **缺 task/conversation-id → branch/head 权威映射**（承接 `frozen11-head-audit`）：本班只能从 lane-inbox 摘要间接映射 7540，7544/7554 无法落地；需权威登记表或 lane_inbox 写入 task_id→branch/head。
3. **二进制版本漂移/legacy**：运行中 `/usr/local/bin/bridge` 为 `bridge 4c29f40`，`version -full` 无 VCS revision（legacy degrade），与 `53f7c50` 不一致；canary 精确定源仍 UNKNOWN。
4. **broker 403 清理墙**：源支删除与 `wip/*` ref push 被拒（403）；schema-v12 等已合源支无法删，留下重复/冲突支干扰后续 merge-tree，需清理流程/授权。
5. **hostname 不能区分 lane/沙箱**：本机 `e1a1f574e39e` 与并行 `oa-beta-verify45` 相同；12 位 hex 主机名不构成隔离证明（Gate0 已按非控制面 host 正面落点处理，但不能作唯一依据）。
6. **`/tmp/lane-*` 残留跨 lane 可见**：评分路径/隔离残留可能泄漏；池塌时 `preserve-isolation-warn` 亦提示旧 lease 隔离目录可能丢；建议后续统一回收/权限隔离。
7. **全量 merge-tree 遍历耗时**：180+ refs 全量遍历超过工具 120–180s；本班改用当日 committerdate 过滤 + 每支 `timeout 15` 落盘，但历史老支覆盖不全；需批处理/并行/增量方案。
8. **冷 gocache 整树门单次极慢**：共享 CPU 下首次现代c sqlite 编译使工具 5 分钟等待超时；建议发车 lane 使用默认 30m gate timeout 并跨 lane 复用 cache。
9. **session migration 清空隔离工作区**：`2026-12-21T12:18:45Z` 控制面周期快照替代现捞，12:20 本地 `/tmp/lane-rehearsal-1933/{repo,comb}` 失去 `.git` 与全部文件，只留下 `.bridge-preserve/*/manifest.json` 与空 `work.patch`/`untracked.txt`；已按迁移提示从已推 checkpoint `8e7b982` 经 broker 重新 clone 到 `/tmp/lane-rehearsal-1933/work`（非 shallow）续作。原 gate/test 日志本地文件丢失，结果以已推 checkpoint 报告原文及本 session 实测输出为准，不伪造缺失文件。

## 7. 全流程节（资源 / 缺失处理 / 欠账入 PLAN）

### 7.1 碰过的资源
- 本地隔离：原 `/tmp/lane-rehearsal-1933/repo`（broker clone，非 shallow）、`/tmp/lane-rehearsal-1933/comb`（detached 临时组合 worktree）、`pin-heads.txt`、`merge-tree-today.txt`、`merge-tree-all.txt`（不完整，仅留证）、`combined-merges.txt`、`gate-baseline2.out`、`gate-combined.out`、`gate-cache/`、`gate-tmp/`（以上除已推 checkpoint 报告外，均在 12:20 migration 中丢失）；恢复 clone `/tmp/lane-rehearsal-1933/work`（由已推 `8e7b982` 重建，非 shallow）及旧目录 `.bridge-preserve/0f643372`（空 patch/untracked 证据，未 apply）。
- 远端：仅 `origin/fix/merge-rehearsal-b-20261221`（本支 checkpoint/final push）；**未碰** beta/main、未推其他源支、未删分支、未部署。
- 只读查询：broker `ls-remote`/fetch/ls-tree/show/diff/merge-tree；lane-inbox 摘要；工作区状态；凭据值未落盘、未抄录。

### 7.2 资源/输入不存在时怎么办
- `/work/bridge` 为共享浅 checkout → 不依赖其历史；隔离 clone 后核实 `is-shallow=false`；若 broker checkout 仍不通 → 按 Gate0/checkout 规则如实 BLOCKED + 零写停（本班已通，未触发）。
- `lane-queue.db` 在 executor 不可读/为空 → 不假装读到队列；保持 queue/任务映射 UNKNOWN，改以远端 ref+报告/lane-inbox 证据枚举并红笔标注。
- `7544/7554` 无映射、`7552` 无 ref → 不猜、不分配、不判 PASS；列入红笔并从发车集合排除。
- 生产 `bridge.db`/inbox/spawn/delete 探针在 executor 缺失 → canary 保持 UNKNOWN；不把 fixture PASS 当生产 PASS。
- `nightly-postsubmit` 仓库内报告缺失 → 不伪造报告；引用 lane-inbox 结算并把补报告列入 PLAN。
- 仓库内无独立 `PLAN` 文件（`find . -maxdepth 2 -iname 'PLAN*'` 为空）→ 本报告 PLAN 节承接欠账，待 keeper 同步到 Muse 侧 PLAN。
- migration 导致隔离 workspace `.git`/文件全失 → 不从头重做已完成的预演；先查 `insteadOf`/broker，再从已推 checkpoint `8e7b982` 重新 clone 到新隔离目录并核实非 shallow，报告/证据以已推提交为准；恢复失败才应如实 blocked 零写停。

### 7.3 PLAN 欠账
- [ ] 建立权威 task/conversation-id → branch/head 映射；先闭合 `7544`、`7554` 与 `7552` race-b ref。
- [ ] 下一班发车前重新 pin `beta/main`，对实际候选支重跑单支 merge-tree + 组合树 `scripts/merge-gate.sh`，核对与 pin 的差异。
- [ ] 合并 7540 前重核 `owner-entrypoint-verify` 独立验收；若其补丁改动同文件，重跑 merge-tree/整树门。
- [ ] 4 支 WIP 等各自 done 后重新预演；确认 `merge-queue-bridgedb2` 与 `merge-queue-serial` 是否取代关系。
- [ ] 对陈旧基线支逐支 rebase/去重（coldstart 对、deadman/check-tracking、schema-v12 冲突重复等），另批整树门。
- [ ] 处理 broker 403 的源支删除/`wip/*` push 清理流程欠账；不伪造删除成功。
- [ ] canary/部署侧补齐控制面 DB 五表、inbox、spawn、delete 探针证据；刷新 `4c29f40` → `53f7c50` 工件身份；在证据齐全前保持 UNKNOWN。
- [ ] `nightly-postsubmit` 补仓库报告工件/固定证据引用。
- [ ] 优化全量 merge-tree 批处理（过滤/超时/增量）与 merge-gate 冷 cache 复用策略。
- [ ] 后续 lane 结算包含本次新问题（两套 fs 根、laneq 空、hostname 共享、/tmp 残留、清理 403、session migration 清空隔离目录）。
- [ ] 复盘 `2026-12-21T12:20Z` session migration 清空 `/tmp/lane-rehearsal-1933/{repo,comb}` 事件：证据/日志尽量及时落盘到可恢复位置或推送 checkpoint，减少仅本地证据丢失。

## 8. 纯报告/冒烟声明

- 本支仅改/新增 `reports/merge-rehearsal-b-20261221.md`（纯报告/演练记录），**不修改任何生产模块/脚本/配置**，因此无“修改模块冒烟”（无真启动/接口真调用需要冒烟的生产改动）可做；不伪造模块冒烟 PASS。
- 本班实际执行的验证是组合树预演：`scripts/merge-gate.sh` 在基线 `53f7c50` 与 11 支组合树 `87ee8df` 两次完整返回 rc=0（build+vet PASS，RED_PACKETS none），命令与原文见 §3；这是整树门预演，不等同于全量测试/部署/canary 验收。

## 9. 收尾边界与自核

- 仅推本支 `fix/merge-rehearsal-b-20261221`；**不合 beta、不合 main、不推共享分支、不部署、不删源支**。
- 已执行/收尾自核：最终推送后 `ls-remote` 核对本支远端头 = 本支最终提交，≠ 基线 `53f7c50`，`git rev-list --count 53f7c50..HEAD` > 0；打 `MERGE-REHEARSAL-B-DONE` marker 后 `lane_notify done`。
- 本次恢复：`8e7b982` 为已推 checkpoint2；迁移后在其上追加本 DONE 报告提交并仅推本支。

## 10. Marker

MERGE-REHEARSAL-B-DONE
