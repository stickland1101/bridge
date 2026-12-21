# bridge 迁移故障注入修复（3602 FI）合入报告 — 只合入不部署

Status: **DONE**（`main` 已 FF 合入；仅合入，未部署、未重建/分发 `acp-remote`）
Lane: merge lane（串行 main 写者，本仓唯一写者；只合入、不部署）
远端（任务显式给定，**未从租约文件推断**）: `https://github.com/stickland1101/bridge.git`
报告路径: `reports/migration-fi-merge-20261206.md`
合入对象: 实施分支 `feat/migration-takeover-retry-20261206` @ `97f30b3a2806682b5ee406d9623c24adf1d1cf9f`（FI-FIX-DONE，conv 3602）
解锁依据: 第6步独立复验 `MIGRATION-FI-STEP6-DONE`，`verify/migration-takeover-retry-20261206` @ `62a0bf72`（双侧对称差 0、真实长跑/stdin offset/ledger 探针 PASS，报告 `reports/migration-fi-step6-relay-20261206.md`）

## seg0 · Gate0 与合入面事实（实测 2026-12-06T01:45Z 起）

| 项 | 结果 |
|---|---|
| 凭据 | `mkdir -p ~/.config/git`；从 `/work/credstage/.git-credentials` 复制到 `~/.config/git/credentials`；`chmod 0600`（397 bytes，`stat` 600）；`git config --global credential.helper store`。凭据值永不打印、永不写入文件或本报告 |
| 连通性 | `git ls-remote https://github.com/stickland1101/bridge.git HEAD refs/heads/main refs/heads/feat/migration-takeover-retry-20261206 refs/heads/verify/migration-takeover-retry-20261206` **rc=0** |
| main（合入前回读） | `7b4adb2c96f30f56a307c8b1153a6b79f3e8e33b`（7b4adb2）— 与任务书预期一致，**未漂移** |
| feat（合入源） | `97f30b3a2806682b5ee406d9623c24adf1d1cf9f`（97f30b3）— 与任务书一致 |
| verify（复验分支现头） | `c3e2495f44a364b53e0a61fd41cb46105dca24d4`（c3e2495）— 比 step6 终稿 `62a0bf72` 多 1 个 docs-only 提交 `docs(migrate-fi-reverify2): Gate0+objects, independent V2/V3/V4 rerun plan`（仅新增复验2计划文档 33 行）；`62a0bf72` 为其父提交、是现头祖先，step6 证据对象未被改写。不构成合入阻塞，本节明记 |
| 取仓 | 独占目录 `/tmp/bridge-migration-fi-merge-20261206-20261206014552`（含 slug+时间戳）；`git clone --filter=tree:0 --no-checkout <显式 URL>`；仅按显式 refspec `fetch` main/feat/verify/gate 分支；未用 raw 全量 clone、未用 `--filter=blob:none`、未用 `fetch --all`；未使用、也禁止 force-push |
| 落点 | hostname（executor）`47c331fcc1c7`；控制面 `hcss-ecs-47d5`（workspace `/home/collin/bridge` ↔ executor `/work/bridge`）；backend 为 pi harness（Tinsel Alpha 部署呈现），HOME=/tmp，2 vCPU |
| 工具链（后续测试用） | 租约内 `/tmp/goroot/bin/go` = `go1.27.4 linux/amd64`，mod cache 预置于 `/tmp/go/pkg/mod`；构建只走本租约，未本地打包 Docker 镜像 |

### 合入面与 rebase（seg0 已执行）

| 项 | 值 |
|---|---|
| merge-base(main, feat) | `f0f697a16d4da83d03f7e14d63e65c1c700774bb`（f0f697a）= feat 基线；main 在其后推进 9 提交（pi-acp settled：`deploy/docker/pi-acp-mcp-patched-dist.js` + 3 份 piacp 报告），feat 在其后推进 10 提交（迁移 FI 修复） |
| 文件面交集 | main 后增量仅 `deploy/docker/pi-acp-mcp-patched-dist.js` + `reports/piacp-settled-*.md` 3 份；feat 增量仅 `cmd/acp-remote/{migrate.go,fatal.go}` + 两份 FI 测试 + `reports/migration-fault-injection-20261206.md` — **文件面不交叠** |
| merge-tree 预演 | `git merge-tree --write-tree origin/main origin/feat/...` → `7ee26d962a09fbda51a5934274fd870e50b29044`，**rc=0、0 冲突** |
| rebase | 新分支 `merge/migration-fi-merge-20261206` 自 feat 头 rebase 到现 main `7b4adb2`：10/10 提交干净重放，rc=0，无冲突、无手工改写；原 feat 分支未改写（不 force-push） |
| 候选头 / 候选树 | `53e2b8636b91475d113d6898b085bbc3582ccd86`（53e2b86）/ 树 `7ee26d962a09fbda51a5934274fd870e50b29044` — 与 merge-tree 预演树**逐字节一致**（main 的 dist.js 新版完整保留并入候选树；候选对 main 的 diff 恢复为 feat 原五文件面 +780/−17） |
| 合入纪律（本 lane 执行口径） | 候选树（rebased，含本报告 seg0 起的 docs 提交）与 main `7b4adb2` **同步双侧全量对账**：同工具链、同命令 `go test ./... -count=1 -json`，逐名失败集对称差 = 0 且双侧计数可对账才允许推 main；若推 main 时非 FF 被拒，停止、以届时远端 main 为新基 **rebase 重跑**双侧对账，不 force-push。长测试分段增量落盘：每段结论追加本报告并逐段 push 到 `merge/migration-fi-merge-20261206` 检查点后再继续 |
| 本 seg0 检查点 | 本提交（骨架）推 `refs/heads/merge/migration-fi-merge-20261206`，push 后 ls-remote 回读（SHA 见最终 §12，本文件内不自引用） |

## seg1 · 候选定向测试（rebased 候选 53e2b86 树 + seg0 报告，租约内 go1.27.4，`GOTOOLCHAIN=local`，`-count=1`）

| 命令 | 结果 |
|---|---|
| `go test ./cmd/acp-remote/ -run 'TestFI' -count=1 -v` | **PASS 7/7**，3.428s（Ledger/CooldownWaited/CooldownSkips/Teardown/RedriveOnce/SurfaceFatalRecoverable/LoadTimeoutRetriesOnSameLease rc=0，2026-12-06T01:52Z） |
| `go test ./cmd/acp-remote/ -run 'Migrat\|Takeover\|Load\|Exhaust' -count=1` | **PASS** ok 25.795s rc=0 |
| `go test ./internal/sessionclient/ -run 'TestPumpTakeoverStdinAckAndOffsetGap\|TestPumpLeaseDeath\|TestPumpTakeover\|TestPumpExecutorDeath\|TestPumpRetryBudget\|TestPumpResume' -count=1 -v` | **PASS** 9 项（含 stdin offset resume+reload 两子测），1.338s rc=0 |
| `go test ./cmd/acp-remote/ -run 'TestMigrationGetsFreshBudgetAfterSecondLeaseDies\|TestMigrationIntegrationDualLeases\|TestMigrationResumesAbortedTailWithTurnEnd\|TestMigrationDoesNotReplayCompletedTurn' -count=1 -v` | **PASS 4/4**（缩放版 budget/uptime），7.657s rc=0 |

**seg1 结论：PASS。** 本段结论随本提交逐段 push 到 merge 分支检查点（长全量测试前落盘）。

## seg2 · 双侧全量对账（候选树 vs main `7b4adb2`）

- 口径：失败集逐名对称差 = 0 才可推 main；包集合、pass/skip 用例名集合同时对账；任一侧计数异常（包数 <40）判 RED。
- 执行端：**GitHub Actions** `migration-fi-gate`，分支 `gate/migration-fi-gate-20261206`（event=push）。理由：本租约 2 vCPU 在 seg1 后 loadavg ~12（1min），与 step6 R1 高负载 flake 窗口同类；全量判据走干净的 Actions `ubuntu-latest` 双 job（base/head 独立 job），本机仅 seg1 定向留证。构建未走本地 Docker。工具链（Actions 实测）：`go1.27.4 linux/amd64`（与 seg1 同版本）、`node v24.22.3`。
- 冻结对象：base = main `7b4adb2c96f30f56a307c8b1153a6b79f3e8e33b`（树 `83da79a64808d56afe6c53de4dd9f02741673580`）；head = rebased 候选代码头 `53e2b8636b91475d113d6898b085bbc3582ccd86`（树 `7ee26d962a09fbda51a5934274fd870e50b29044` = merge-tree 预演树；本报告 docs 提交只叠在其上、不改代码树）。
- 每侧：`go list ./...` 包表 + `node --check deploy/docker/pi-acp-mcp-patched-dist.js` + `go test -count=1 -timeout 1800s -json ./...`，逐名计数由两侧 `gotest.json` artifact 独立计算（不只信 workflow summary）。
- **R1（INVALID，不计对账）**：run 47595642661（gate @ `8f87f74`）双 job full step 速败，经 artifact 取证为 workflow 脚本 bug（计数脚本误用 `python3 - <<PY > /tmp/count.py` 执行而非 `cat >` 写入，`sys.argv[1]` 索引错误后 `-e` 中止，全量测试未运行；head 侧 TestFI 定向步在 Actions 亦 PASS 7/7，artifact 15965061172）。已修正 workflow（`cat > /tmp/count.py`，gate @ `204d48c`）重推。
- **R2（终判轮，通过）**：run **47595801515**，base job 145912380109、head job 145912380285 均 `completed success`（2026-12-06T01:58:42Z–02:01:16Z）。`node --check` 双侧 rc=0、`PACKAGE_COUNT=51` 双侧。逐名对账（两侧 `gotest.json` artifact 15964748105/15965031835 下载后本 lane 复算）：

| 侧 | ref | 包表 | 包 PASS/FAIL | 用例 pass | 用例 fail | skip | 用例总名数 |
|---|---|---|---|---|---|---|---|
| base（main） | `7b4adb2` | 51 | 47 / 0 | 1827 | **0** | 4 | 1831 |
| head（候选） | `53e2b86` | 51 | 47 / 0 | 1834 | **0** | 4 | 1838 |

  - 包集合对称差 **0**（`packages.txt` 逐行一致，51 包）；包 PASS 集合对称差 0；skip 集合对称差 0。
  - **失败集（用例级 ∪ 包级）base=∅、head=∅，逐名对称差 = 0** — 满足推 main 纪律。
  - pass 用例名集合差恰为 head-only 的新增 7 项 TestFI（`cmd/acp-remote`：LedgerSeparatesAttemptsFromWall / CooldownCandidateWaitedNotBurned / CooldownSkipsToHealthyCandidate / ExhaustionTeardownKillsSession / ExhaustionRedrivesOncePendingPrompt / SurfaceFatalRecoverableDistinguishesCode / LoadTimeoutRetriesOnSameLease），base-only = ∅；1834−1827=7 与该名单逐名一致。head 侧 TestFI 定向步（Actions 内）亦 PASS 7/7（2.757s）。

**seg2 结论：PASS（R2 对称差 0）。** 本段随本提交 push 到 merge 分支检查点后，再执行 seg3 的 FF 合入（合入前回读 main 防漂移）。

## 9. 合入后冒烟任务书（本 lane 不执行，随终稿交付）

> 本节是给后续冒烟 lane 的任务书：全部动作在部署/执行面完成，**不在本合入 lane 执行**；执行前须重新回读当时的 main 头、spec 与 pin，不得照抄本报告中的旧 SHA 当现值。

### 9.1 前置回读

1. `git ls-remote <显式远端> refs/heads/main` == 本报告 §12 回读的新 main 头；候选代码树含本报告，五文件面（`migrate.go`/`fatal.go`/两份 FI 测试/实施报告）与 §seg0 的 rebased 候选一致，`deploy/docker/pi-acp-mcp-patched-dist.js` 与合入前 main 版一致（合入零覆盖 dist）。
2. 定向复跑（新 main 树，租约或 Actions，`go1.27.4`）：`go test ./cmd/acp-remote/ -run 'TestFI' -count=1` 期望 7/7；`go test ./internal/sessionclient/ -run 'TestPumpTakeoverStdinAckAndOffsetGap' -count=1 -v` 期望 resume+reload 两子测 PASS。

### 9.2 迁移后 >10 分钟运行 + 租约 kill 故障注入复证（核心项）

背景语义（step6 V4 已在 feat 树上证，本项要在**合入后 main 树/部署面**复证一次，不是重复跑缩放版冒充）：默认迁移总墙钟 10m 只约束单个迁移回合；会话在替代租约上成功运行逾 10m 后再被 kill，下一回合应新建账本（attempts/retries 归零、deadline 重置）、不因前回合墙钟累计误判 `budget_exhausted`。

1. **真实长跑用例（优先，harness 内）**：在新 main 树上以真实时长跑 `TestMigrationGetsFreshBudgetAfterSecondLeaseDies`：`BRIDGE_TEST_MIGRATION_UPTIME=11m go test ./cmd/acp-remote/ -run 'TestMigrationGetsFreshBudgetAfterSecondLeaseDies' -count=1 -v -timeout 1400s`。期望：`session end backend=lease-b ... age=11m0s`（替代租约真实运行 >10m）→ kill lease-b → `MIGRATE phase=start from=lease-b to=lease-c` → `phase=done ... result=resumed`（step6 实测 385ms 量级）→ 新 prompt 由 lease-c 执行、正常 `turn_end`，全程无 `budget_exhausted`、无 `auth_required` 误标。仅跑缩放版（uptime≈4s）不算通过本项。
2. **部署面注入（仅在已授权的测试租约/环境，禁止对生产会话做未授权 kill）**：起真会话 → 完成一次迁移到替代租约 → 在替代租约上放真实负载运行 >10m（须留可核时间戳/age 日志）→ 对该替代租约做故障注入 kill（按当时的授权注入流程，如租约 kill 通道/`kill -9` 目标进程组，记录时刻与目标 runtime 确认无误伤）→ 观察：同一 session 自动再迁移、`result=resumed`、迁移后可继续 prompt 并得到正常输出；再 kill 一次应可再次按新回合恢复（账本跨回合不累积）。
3. **耗尽与 stdin 边界的伴随断言**（同轮顺带取证）：真正耗尽时错误面须带 `recoverable=true` 与 `migration_exhausted_recoverable` 码（区别于 `auth_required`），连接被拆除/在途 prompt 恰重驱一次，之后 resume 能重新发起迁移、无需人工 cancel/disconnect 救僵尸连接；stdin offset 越界须走 `stdin_offset_gap` full-load 迁移（migratable=true、无静默丢输入、无已完成 turn 重放）。
4. **通过判据**：9.2.1 真实 11m 用例 rc=0 且关键行齐全（age=11m0s、from=lease-b 的新回合 start/done、lease-c 后继 prompt 正常结束）；9.2.2 每次 kill 后均自动恢复且后继输出正常，至少含 1 次「>10m 后 kill」样本；任一 kill 后出现误判耗尽、僵尸静默（无新迁移日志）、`auth_required` 误标或需人工救连接，即判不通过并停步上报（另开 fix lane，不在本冒烟里改码）。

### 9.3 B 案：acp-remote 重建与分发（串行提示）

本 lane 只合入不部署：未重建 `acp-remote` 二进制、未更新任何 spec/pin、未分发到任何执行端缓存。合入后若走 B 案（二进制分发面），按既有流程串行执行，提示如下：

1. **构建面**：从新 main 头构建 `cmd/acp-remote`（仓库现成通道为 `.github/workflows/acp-remote-build.yml` 的 manual dispatch，产物 `acp-remote.tar.gz`+`.sha256` artifact；或在租约内构建留证）。记录构建所用 base SHA（须 == §12 新 main 头的代码头）与产物 sha256，不得沿用旧 sha。
2. **串行纪律（关键）**：构建 → 校验 sha → 更新 spec/pin 的 sha 记录 → 逐台刷新执行端二进制缓存 → 每台回读盘上 sha 与 pin 一致并做握手/起会话验证 → 再下一台。**同一时刻只允许一个 lane 写 spec/pin 并分发**，禁止多 lane 并行改 pin 或并发分发，避免半新半旧混跑、sha 记录与盘上文件不一致。台数、spec 名单与刷新命令以执行时回读的现行台账为准（本 lane 未核现场，不在此写死）。
3. **收尾对账**：全部目标台回读 sha == 新构建 sha、pin 记录 == 文件实际 sha、`acp_connect` 握手成功；任一台不一致即停在该台排查，不继续扩散。
4. **回滚**：分发不通过时，把 spec/pin 回滚到旧二进制 sha 并逐台刷回旧缓存、回读确认（旧二进制与旧 pin 在切换前须保留、不得覆盖删除）；main 代码不受影响（回滚的是分发面，不是合入）。
5. 注：推 main 会连带触发仓库既有的 `docker.yml`（build+push GHCR 镜像）——那是构建不是部署，与 B 案二进制分发是两条面，勿混为已部署的证据。

### 9.4 冒烟不做的事

- 不在本任务书内扩大 kill 范围到未授权租约/生产会话；不顺手改 pin/改码；发现缺陷另开 fix lane。

## seg3 · 合入动作与回读（FF，无 merge commit）

- 合入前回读：`git ls-remote <显式 URL> refs/heads/main` = `7b4adb2c96f30f56a307c8b1153a6b79f3e8e33b`（与 seg0 一致，无漂移）；`git merge-base --is-ancestor 7b4adb2 <candidate>` = YES（FF 可行）。
- 候选（含 seg0–seg2 docs 检查点）头 `fdd9d2ee49f8abe4a21d771122bede3498543dae`，树 `b4a7bec17678e28992f35f0fca2dffdc77f893e4`；与门禁 head 树 `7ee26d96…` 的差仅本报告文件（docs 检查点提交），代码树一致。
- 推送：`git push origin HEAD:refs/heads/main` → `7b4adb2..fdd9d2e HEAD -> main`，**rc=0，纯快进，未产生 merge commit**；未 force-push（原 feat 分支 `97f30b3` 未改写，rebase 只发生在新 merge 分支）。
- 推后回读：`ls-remote refs/heads/main` = `fdd9d2e…`（rc=0）；`merge/migration-fi-merge-20261206` 同为 `fdd9d2e`；源分支 `feat/...` 仍 `97f30b3`、复验分支仍 `c3e2495`（含 step6 头 `62a0bf72` 为祖先）。
- 推 main 连带触发既有 `docker.yml`（main push 即 build+push GHCR 镜像）——属构建、非部署；本 lane 未使用其产物、未打包任何本地 Docker 镜像。

## 10. Validation 声明（本 lane）

**已执行并留证（本 lane 亲自跑）**

1. Gate0：凭据复制+0600+`credential.helper=store`、显式远端 `ls-remote` rc=0；取仓 `--filter=tree:0 --no-checkout` 独占目录（slug+时间戳），无 raw clone、无 `blob:none`、无 `fetch --all`。凭据值未打印、未写入仓库/报告。
2. 对象 rebase：feat 10 提交干净 rebase 到现 main `7b4adb2`，候选代码树 `7ee26d96…` 与 `merge-tree --write-tree` 预演树逐字节一致（0 冲突、0 手工改写）；main 的 `pi-acp-mcp-patched-dist.js` 新版完整保留（与 main 的该文件 diff 为空）。
3. seg1 定向（租约内 go1.27.4）：TestFI 7/7、迁移回归面、sessionclient pump 面、缩放版 FreshBudget 4/4 全 PASS（本机留证日志在 evid 目录，不入仓）。
4. seg2 全量双侧：Actions R2 双 job success，base 47包/1827pass/0fail/4skip（总1831）、head 47包/1834pass/0fail/4skip（总1838），失败集逐名对称差 **0**，pass 差恰为新增 7 项 TestFI，`node --check` 双侧 rc=0；R1 的 INVALID（workflow 脚本 bug）已明记、不计对账。
5. FF 推 main 成功（`7b4adb2..fdd9d2e`）并 `ls-remote` 回读新头一致；源 feat 分支未改写。

**未执行（明确不在本 lane 范围）**

- 未部署：未重启任何执行端、未重建/分发 `acp-remote` 二进制、未改任何 spec/pin/缓存（B 案串行分发见 §9.3，归后续 lane）。
- 未在部署面做 >10m 真实运行 + 租约 kill 复证（§9.2 任务书交付后续 lane；feat 树上的真实 11m 证据为 step6 V4，本 lane seg1 只跑了缩放版）。
- 未本地打包 Docker 镜像（构建面只有租约测试与 GitHub Actions；main push 连带 `docker.yml` 为既有构建流水线）。

**零 delta 声明**：合入为 FF，main 代码树由 `83da79a6…` 变为门禁过的 `7ee26d96…`（仅叠本报告 docs 后为 `b4a7bec1…`）；合入动作本身未再改任何代码文件，未在 FF 后对同一代码树重复跑全量（重复的即门禁 head 树）。

## 11. 遗留与风险

1. **部署面未验**：合入完成 ≠ 行为验收完成。`migrate.go` 账本/冷却/同租约重试/耗尽拆除重驱 与 `fatal.go` 可恢复码面须按 §9.2 在部署面（或真实长跑 harness）复证，尤其 >10m 后 kill 的新回合语义。
2. **B 案分发串行**：`acp-remote` 重建与 spec/pin/缓存分发是单写者串行链（§9.3），并行操作会造成 sha 与盘上不一致；合并后须由唯一 lane 串行执行并逐台回读。
3. **临时 CI 资产（分支-only，未进 main）**：`gate/migration-fi-gate-20261206`（@ `204d48c`，workflow `migration-fi-gate`；向该分支再推提交即可复跑同一双侧门禁，计数脚本已修正版）；`merge/migration-fi-merge-20261206`（与 main 同头至 FF 点，其后随报告提交保持同步）。两分支确认无用后可删，不影响 main。
4. **verify 分支现头** `c3e2495` 比 step6 终稿 `62a0bf72` 多一 docs 提交（复验2计划），不影响本合入对象 `97f30b3`，已在 seg0 明记。
5. **负载 flake 史**：step6 R1/R2 与实施 seg3 均记录过高负载下时序/端口型 flake（两侧隔离复跑通过）。本 lane R2 在 Actions 干净环境一次双绿；后续本地复跑若遇同类不对称失败，应按同一口径双侧隔离判定，不得直接宣告候选缺陷或直接放行。

## 12. 交付回读

| 项 | 值 |
|---|---|
| 合入方式 | FF `7b4adb2..fdd9d2e`（rebased 候选 + 本报告 seg0–seg2 检查点），无 merge commit、未 force-push |
| 新 main 头（FF 后回读） | `fdd9d2ee49f8abe4a21d771122bede3498543dae`，`ls-remote` rc=0 |
| FF 点代码树 | `7ee26d962a09fbda51a5934274fd870e50b29044`（门禁 head 树 = merge-tree 预演树）；FF 点含报告树 `b4a7bec17678e28992f35f0fca2dffdc77f893e4` |
| 双侧对账结论 | Actions R2（run 47595801515）：失败集 base ∅ / head ∅、对称差 **0**；pass 差 = 新增 7 TestFI（base-only ∅）；包表 51 与 skip 4 双侧逐名一致 |
| 源分支 | `feat/migration-takeover-retry-20261206` = `97f30b3`（未改写） |
| 本报告提交链 | seg0 `8f5be87` → seg1 `8faed85` → seg2 发起 `fa52866` → seg2 R1 记录 `5398640` → seg2 PASS+§9 `fdd9d2e`（FF 点）→ seg3 正文 `4b9d46788bd06f4a6f8b73f802db5f475302538b`（4b9d467，docs-only，推 main 后回读一致）→ 本收尾节紧随其后的 docs-only 提交（其 SHA 由推送后 `ls-remote` 回读，文件内不自引用；届时 main 头以该回读为准） |
| 连带构建（Actions，非部署） | main 推送触发既有 `docker.yml`：FF 点 `fdd9d2e` run 47596250207、正文点 `4b9d467` run 47596319423，书写本收尾节时为 in_progress/pending（仓库 concurrency 下前序运行可能被后序取消，属既有行为）；本 lane 未用其产物 |
| 落点 | executor hostname `47c331fcc1c7`，控制面 `hcss-ecs-47d5`；backend 为 pi harness（Tinsel Alpha 部署呈现） |
| 部署状态 | **未部署**（只合入）；`acp-remote` 重建/分发与 >10m kill 复证见 §9 任务书 |

MIGRATION-FI-MERGE-DONE

