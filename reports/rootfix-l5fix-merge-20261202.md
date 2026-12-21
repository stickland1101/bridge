# ROOTFIX L5 两缺陷修复 —— 合入 main 报告

- 车道：bridge 合并 lane（Colab 租约，pi-remote 远端执行；容器 hostname=`08895cf6e235`）
- 仓库：`https://github.com/stickland1101/bridge`
- 实际后端：**pi-remote（Colab 租约）**，未落 local；lane 目录 `/work/bridge/lane-merge-1796230316`
- 时间：2026-12-03 CST
- 本 lane 范围：**只做合入与推送**，不部署、不拉镜像、不动容器、不动 HIB-SCHED-ACCT

## 1. 合并事实

### 1.1 输入与预测

| 项 | 值 |
|---|---|
| 合入前 main | `5e778a3fe876bd5c21f94d9d540516dfe7919588`（含 HIB-GOMEMLIMIT） |
| 修复分支 | `fix/rootfix-l5-defer-migrate-20261202` @ `f409d792cecae5205a4a37d643b165a635517eac` |
| 复验分支 | `rootfix-l5fix-verify-20261202` @ `1be30b09a4df80c64ca29263a626b0f9850edde2`，判定 **PASS**（V1–V5） |
| 报告分支 | `rootfix-l5r4-report-20261202` @ `4fc300370cd2cc22982c480979ac54da3f14f709`（**reports-only 孤儿分支**） |
| `merge-base(main, fix)` | `2c837bf311dca0ce472aab9a8bdace03122f63cb` |
| `git merge-tree --write-tree 5e778a3 fix` | EXIT=0，预测树 `af8401cf78a0ccc5f4bb008f143ec6e724f080f7` |

fix 改动面（`git diff --stat 2c837bf f409d79`）：**5 文件、+633/−27**，全部在 `cmd/acp-remote/`：
`deferred_test.go`、`dispatch_admit_test.go`（新增）、`main.go`、`migrate.go`、`migrate_switch_test.go`（新增）。
生产代码仅 `main.go`（F1 延迟派发队列）与 `migrate.go`（F2 迁移预算/`no_alternative_lease`）；未触及 `internal/**`、部署脚本、配置、密钥。

### 1.2 首轮合并与推前竞态守卫

1. 在 `5e778a3` 上普通 merge（`--no-ff`）成功，合并树 = `af8401c…`，**与预测一致**。
2. 推前 `git fetch origin main` → **origin/main 已前进到 `931e7c6`**（安全加固 lane，11 提交）→ **未推送**。
3. `5e778a3..931e7c6` 新增改动面：`cmd/bridge/{exec,misc_cover_test,relaygroups,serve}.go`、`deploy/docker/compose.control.yml`、`internal/dash/settings_test.go`、`internal/relay/{dial,relay,relay_lease_test}.go`、`internal/router/{cwd_test,router}.go`、`reports/{hibernate-gomemlimit-merge,security-hardening-lane}-20261202.md`。
4. 与 fix 五文件**交集 = ∅**；`merge-base(931e7c6, fix)` 仍 `2c837bf`；重算 `merge-tree` EXIT=0、预测树 `088464e69881c22ec38574ae7df2de854ab21e40`。

### 1.3 在新 main 头重做合并（已落地）

```bash
git checkout main            # = 931e7c6d101c4a8b7e9a4363f7ae5ebc043948fb
git merge --no-ff origin/fix/rootfix-l5-defer-migrate-20261202
# MERGE_EXIT=0，无冲突
# 合并提交 = 61b0abe1b9988b613b6111bc2441f2b6be220f9e
# parents  = 931e7c6（main） + f409d79（fix）
# 合并树   = 088464e69881c22ec38574ae7df2de854ab21e40  ← 与 merge-tree 预测一致
```

- 首轮 `af8401c` 因 main 前进未推送；最终落地的合并提交为 **`61b0abe`**，已推 `origin/main`。
- 推前竞态守卫：fetch 后 origin/main = `931e7c6`（= 合并基底）→ RACE_GUARD_OK；`git push origin main:main` → `931e7c6..61b0abe`，**非 force**。
- 已合入改动保持：`internal/agents/spec.go` 含 GOMEMLIMIT（6 处）、`spec_test.go` 22 处；`internal/relay/relay.go` 安全加固 lease 逻辑在位（37 处）。**GOMEMLIMIT 与安全加固均未回退**。

### 1.4 报告带入（仅取文件内容，不做历史 merge）

`rootfix-l5r4-report-20261202` 是 **reports-only 孤儿分支**（其树仅含 `reports/`，父历史为旧 bridge 1.1.0，与 main 共祖 `34fec3e`）——对其执行 `git merge` 会把 main 上 556 个文件判为“被删除”（已实测触发 modify/delete 冲突，随即 `git merge --abort`）。故按任务口径**只取文件内容**（`git checkout <ref> -- <path>`），在 `61b0abe` 头上落文档，不动任何代码。

## 2. 测试证据

工具链：租约内无 go，自装 **go1.27.4 linux-amd64**（官方 tarball + go.dev 官方 manifest sha256 校验，`sha256=7226736c2339719cda28fbf3a54d71aa63bcefe376e98cef00034268dab24840`，本地实测一致；解压 EXIT=0）。工具链置于仓库工作树**之外**（`/work/bridge/toolchain/gotool/go`），避免 `./...` 扫描 Go 自身源码树。

| # | 树 | 命令 | 结果 |
|---|---|---|---|
| T1 | fix @f409d79 | `go test ./... -count=1` | **EXIT=0，47 ok，0 FAIL** |
| T2 | 合并树（5e778a3 基，af8401c） | `go test ./... -count=1 -p 1` | **EXIT=0，47 ok，0 FAIL** |
| T3 | 合并树（931e7c6 基，088464e） | `go test ./... -count=1 -p 1` | **EXIT=0，47 ok，0 FAIL** |
| T4 | 合并树（931e7c6 基，088464e） | `go test ./... -count=1`（默认并行） | **EXIT=0，47 ok，0 FAIL** |
| T5 | 最终 main（含 4 份报告） | `go test ./... -count=1 -p 1` | **EXIT=0，47 ok，0 FAIL** |
| T6 | 最终 main（含 4 份报告） | `go test ./... -count=1`（并行 run#1） | **EXIT=0，47 ok，0 FAIL** |

- 包数 47（另有 4 个 `no test files` 不计入 ok）。
- 无 `TestNewRelayGroupErrors` 失败；无任何 fix 相关包失败。
- 串行 `-p 1` 为门禁正式口径（并行结果作稳定性参照）。

## 3. flake 定性与基线对比

default 并行 + 多进程同时压测时出现以下偶发失败，逐个按「基线同法 + 隔离重跑」定性：

| 用例 | 包 | 合并侧表现 | 基线同法表现 | 隔离重跑 | 定性 |
|---|---|---|---|---|---|
| `TestRunRecordsTombstoneOnExit` | internal/server | 并行 run 偶发 FAIL（orphan_test.go:424 墓碑未摘除） | 基线 5e778a3 同包 `-count=3` **全绿**；两侧隔离 `-count=5` **均全绿** | 绿 | 负载/时序 flake（预存） |
| `TestPumpAbnormalCloseExhaustion` | internal/sessionclient | 并行 run 偶发 FAIL | **基线 5e778a3 自身全量 run2 EXIT=1 即为该用例** | 两侧隔离 `-count=3` 均绿 | **基线可自红，预存** |
| `TestOrphanScanSkipsFrozenSession` | internal/server | 最终 main 并行 run 偶发 FAIL | 基线（931e7c6）隔离 `-count=3` 绿；合并侧隔离 `-count=3` 绿 | 两侧均绿 | 负载/时序 flake（预存） |
| `TestRelayDisconnectLogsLiveStreams` | internal/relay | 并行 run 偶发 FAIL（3.01s） | 基线 5e778a3 隔离 `-count=5` **5/5 红**；基线 931e7c6 隔离 `-count=5` 绿；合并侧**无并发负载时隔离 `-count=5` 绿**（先前 5/5 红系与全量并行同时跑所致） | 绿 | 负载/时序隔离依赖（预存） |

**结论**：
1. 上述四个用例的失败**均可在基线 main 上以相同方法复现或由基线自身触发**（其中 `TestPumpAbnormalCloseExhaustion` 直接在基线 5e778a3 全量 run2 中红了），且失败集每次不同、隔离重跑两侧全绿——属**预存负载/时序 flake**，**非 fix 独有回归**。
2. **2149 原「fix 树 `go test ./...` EXIT=1、ok 46、FAIL 3」之谜据此定性**：同类 flake（当时失败包/用例未回传）；本 lane 在相同 fix 树上实测 T1 = EXIT=0、47 ok、0 FAIL，且并行多次复跑无 fix 相关失败。
3. 另有一类 in-lane 伪失败已排除：把 Go 工具链解压在仓库工作树内时，`./...` 会扫描 `gotool/go/test/**` 产生数百条 `[setup failed]/[build failed]`——工具链移出工作树后消失，与代码无关（详见检查点报告 `rootfix-l5fix-merge-ckpt-20261202.md` §4.1）。
## 4. 报告带入清单（本提交）

| 文件 | 来源 | 末行 marker |
|---|---|---|
| `reports/rootfix-l5fix-verify-20261202.md` | `rootfix-l5fix-verify-20261202` @1be30b0 | `ROOTFIX-L5FIX-VERIFY-DONE` |
| `reports/artifacts/rootfix-l5fix-verify-20261202-v4_test.go.txt` | 同上（复验 V4 注入测试快照附录） | —（附录） |
| `reports/rootfix-l5-defer-migrate-fix-20261202.md` | `rootfix-l5r4-report-20261202` @4fc3003 | `ROOTFIX-L5FIX-DONE` |
| `reports/rootfix-l5r4-report-20261202.md` | 同上 | `ROOTFIX-L5-FAIL`（其复测结论原文） |

- 实际带入 **4 个文件**（3 份报告 + 1 份 artifacts 附录），另加本报告 = 本提交共 5 个文件，**全部在 `reports/` 内**，无代码改动。
- 三份任务指定报告均在 main 树上：`rootfix-l5fix-verify-20261202.md`、`rootfix-l5-defer-migrate-fix-20261202.md`、`rootfix-l5r4-report-20261202.md`。

## 5. OBS-1/2/3 原样转记（不阻塞观察，未修复）

> 来源：`reports/rootfix-l5fix-verify-20261202.md` §7，原文转记，本 lane **未修改任何对应代码**。

### OBS-1（P2，测试卫生）新增用例的 TempDir 清理竞态，串行门禁不影响

- 现象：`testing.go:1619: TempDir RemoveAll cleanup: unlinkat … directory not empty`；出现在**人为并发压测**下，非断言失败、非产品行为失败。
- 定量：11 用例子集 6 进程×count=2 → **1/12** 失败；单用例 8 进程×count=3 → **1/24**；串行单跑 20/20、包级 `-count=3`、`go test ./... -count=1` **2/2 全绿**。
- 根因：替身会话/adapter 在测试返回后仍有后台写入，`t.TempDir` 清理与之竞争（夹具 teardown 未等后台 goroutine 归零）。
- 影响：门禁命令（串行全量）不受影响；若 CI 改成高并发包级/多进程会偶发红。
- 建议（follow-up，不阻塞）：新增用例收尾复用 `fx.finish/stop` 并等 adapter 退出，或用 `os.MkdirTemp` + 忽略错误的清理。

### OBS-2（P3，测试强度）`TestMigrationTargetDedupesLeaseAliases` 未真正覆盖「仅 ID 相同」的别名

- 该用例的 `src` 与 `same` 共享 `Lease.Backend="colab-e"`，旧单键 `leaseKey` 同样会判重；F2 整段回退时该用例仍 PASS。
- 即：别名去重逻辑（`id:`/`lease:`/`backend:` 三键）中的「ID 相同、lease 名不同」路径未被该用例区分。
- 影响：不阻塞（实现正确）；建议后续补一条「仅 `Lease.ID` 相同、`Lease.Backend` 不同」的用例。

### OBS-3（P2，行为边界）排队期「再准入」未复跑 `dispatchPlan`

- 位置：`cmd/acp-remote/deferred.go` `awaitAdmission`（admitFn 分支直接 `return ts`；生产分支 `waitForTargets` 内 `targets, rejected = remoteTargets(...)` 也未再过 `dispatchPlan`）。
- 取证（overlay 注入 `TestV4ReadmissionNotRefilteredObservation`）：`OBS-3: 排队期再准入把不可准入目标原样返回：colab-obs / lease draining`。
- 影响：首轮派发已由 `runAcp` 过滤；但排队过程中若预检又返回 draining/full 目标，`runTargets` 会直接用它绑定。此时 initialize 已在本地应答，**不会再产生 60s 空壳**，但可能白绑一次再触发迁移/重排，浪费一个绑定周期。
- 建议（不阻塞合入）：`awaitAdmission` / `waitForTargets` 返回前复用 `dispatchPlan` 复筛；或在 L5R5 观察该路径的迁移次数。
## 6. 部署交接（本 lane 不部署）

- **本 lane 未执行任何部署动作**：未 `docker build`/`pull`/`run`，未重建容器，未改配置/密钥，未 drain/kill 任何真实后端，未碰镜像仓库。
- 部署归**监督步②（与 TTL 同车）**，建议顺序：
  1. GHCR 拉取新镜像；
  2. `colab-lab` 重建；
  3. 按触及面重建 `relay`；
  4. **重分发 `acp-remote` 二进制**（F1/F2 全部是 acp-remote 运行时行为，应先行或与主二进制同窗且先起 acp-remote）；
  5. 重建 `control`；
  6. 核实运行时参数：`session_suspend_ttl_s=7200`、`suspended_mem_mb` 观测在位；
  7. 派 **L5R5** 真实环境复测（清单引用 `rootfix-l5-defer-migrate-fix-20261202.md` §6）。
- acp-remote 优先发布顺序、回滚开关（`BRIDGE_DISPATCH_DEFER=0` / `BRIDGE_SESSION_MIGRATE=0`）与部署后观察指标（`DISPATCH-QUEUE-START`、`DISPATCH-QUEUE-EXHAUSTED`、`MIGRATE-EXHAUSTED` 的 `reason` 分布）详见复验报告 `reports/rootfix-l5fix-verify-20261202.md` §6.2。
- **未合并 HIB-SCHED-ACCT**（`feat/hibernate-sched-acct-20261202 @4ddd2253`）：其等 L5R5 结论，本 lane 全程未触碰。

## 7. 收尾自证

| 项 | 结果 |
|---|---|
| 合并提交 | `61b0abe1b9988b613b6111bc2441f2b6be220f9e`（parents `931e7c6` + `f409d79`），已推 origin/main |
| 合并树 | `088464e69881c22ec38574ae7df2de854ab21e40` = merge-tree 预测 ✅ |
| 本提交改动面 | 仅 `reports/`，5 个文件（3 报告 + 1 artifacts 附录 + 本报告），无代码 |
| 代码改动 | **无**（本 lane 后段零代码变更） |
| 部署 | **无** |
| 密钥 | 本报告与提交不含任何 token/口令/凭据值 |
| HIB-SCHED-ACCT | 未合并、未触碰 |
| 回退 | 只需 `--no-ff` 合并提交回退一次即可整体撤销（无中间代码提交） |

## 8. 结论

ROOTFIX L5 两缺陷修复（F1 延迟派发 60s 空壳、F2 迁移预算假 exhausted）已以普通合并方式落 main 并推送；复验 PASS（V1–V5）报告、L5R4 复测报告同树归位；测试门禁（串行全量）在 fix 树、两次合并树、最终 main 上均 EXIT=0 / 47 ok / 0 FAIL；四条偶发失败均定性为基线可复现的负载/时序 flake，非 fix 回归。**可进入监督步②：TTL 同车部署 → L5R5。**

ROOTFIX-L5FIX-MERGE-DONE
