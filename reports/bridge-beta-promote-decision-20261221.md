# Bridge beta 分叉治理定版报告（BRIDGE-BETA-PROMOTE-DECISION-DONE）

- Repo：`bridge`；任务分支：`fix/bridge-beta-promote-decision-20261221`
- 性质：**纯调查报告支**；未改生产代码、未部署、未重启、未改控制面；无模块冒烟（报告支无代码改动）。
- 写作时间（UTC）：`2026-12-20T20:50:00Z`；最终核验以远端 `ls-remote` 与本地对象为准。
- 目标：逐项分类 `main..beta` 的 beta 独有提交，给出整提 / cherry-pick / 作废三选一建议、风险、部署窗序，并纳入 7264 `okx-spawn-rootfix2@6f41c89` 的 P0 单独 PR 路线。

## 1. 结论（先看）

| 项 | 实测/结论 |
|---|---|
| Gate0 | **PASS**：控制面 `workspace_info.control_host=hcss-ecs-47d5`；正面核对 `/work` 存在且 `/work/bridge` checkout 存在（未只凭 12 位 hex 容器名）；`df -h /work` >100G 可用（4% used，>20G；Gate0 时 105G、终稿复核时 104G）；未修改共享 `/work/bridge` |
| 隔离 clone | `/tmp/lane-bridge-beta-promote-decision-done/repo`；broker `insteadOf` rewrite 存在，经 broker 克隆 `--filter=blob:none --single-branch --branch beta`，禁 `--no-filter`/`--unshallow`/批量 blob 比对；未匿名直连私仓 |
| 分支头（本次最终 pinned） | `main=d7847e40723a06cfa32e2fc6a07ec839c2d4918e`；`beta=8bccf9fa61bace8b6ee047e215a3e7cb86de4977`；`fix/okx-spawn-rootfix2-20261221=6f41c89fe9d879bd960b201215c84947d28a3f8f` |
| 拓扑（移动目标已复核） | `main` 是 `beta` 祖先（rc=0）；`main..beta` **86** 提交（52 非 merge + 34 merge）；`beta..main` **0** 提交；`main..okx-spawn-rootfix2@6f41c89` 73 提交、`6f41c89..beta` 15 提交、`beta..6f41c89` 2 提交 |
| 7273 已知核漂移 | 初始 `ls-remote` 见 `beta=554b1f5`（旧核 75 独有）；随后 clone/核验期间 beta 已前进到 `8bccf9fa61bace8b6ee047e215a3e7cb86de4977`（86 独有，+11）；`main` 始终 `d7847e4`。**本报告全部按 `8bccf9fa61bace8b6ee047e215a3e7cb86de4977` 重新分类**，勿再引用 554b1f5 的 75 计数 |
| 分类计数（86 提交） | **P0/阻塞代码 17、已回测 18、未回测 0、报告 50、被取代 1**；独立“未回测”纯代码提交 0，但生产级 E2E/发布 UNKNOWN 项见 §5 |
| beta→main 三选一 | **整提 GO（代码范围）**：`origin/beta@8bccf9f` 以 `--no-ff` 整支合入 `main`，保留 `main@d7847e4`（PR#48）父链；**不逐条 cherry-pick、不作废 beta 历史、不双推/强推 main**。无冲突/合入由 merge lane 执行；本报告 lane 只推本分支 |
| 7264 `okx-spawn-rootfix2@6f41c89` | **P0 优先单独供 PR 合 main，不等 beta 整提**：`main` 是 `6f41c89` 祖先（可干净 PR）；但注意 `6f41c89` 基于 `edb5ab2`（beta 祖先），相对 main 含 73 提交（其中 71 个 beta 提交 + 目标 P0 代码 `c5b626d` 与结算报告 `6f41c89`），并非单提交内容隔离支；若变更控制要求最小化，可从 main 新支仅 cherry-pick `c5b626d` + 本 P0 报告，否则直接以 `6f41c89` 开独立 PR |
| 部署结论 | **代码整提 GO ≠ 部署 GO / HOLD**：本报告不执行部署五件套核验；部署前必须闭合 §5 的 N1（okx `/work/okx` provisioning 403）、pi-acp bundle 发布 403/五 consumer pin 未同步、mcp-relay 容器重建、schema v9→v10 迁移窗与僵尸 P0 修复排期 |

一句话：`main=d7847e4` 是 `beta=8bccf9f` 严格祖先，beta 86 个独有提交是纯前向增量，建议整提一次合入 main；7264 的 `6f41c89` 作为 P0 独立 PR 先走，不被整提队列拖住；所有部署动作按 §7 窗口顺序执行，代码 GO 不等于部署 GO。

## 2. Gate0、隔离与纪律

- **Gate0 正面证据**：`workspace_info` 报 `control_host=hcss-ecs-47d5`、`remote_root=/work/bridge`；本机 `pwd=/work/bridge`；`ls -la /work` 见 `bridge`、`newapi`、`one-agent` 等目录；`ls -la /work/bridge` 见 `.git`、`cmd/`、`internal/`、`reports/` 等目标仓 checkout。未用“12 位 hex 主机名”单独证明沙箱。
- **磁盘门**：`df -h /work /tmp` 均 108G 总量、4.2G used、104G avail（4%；Gate0 时 105G avail），超过 20G 下限，允许克隆与检索，未做重活。
- **隔离目录**：会话专属 `/tmp/lane-bridge-beta-promote-decision-done/`；仓库 clone 在其下 `repo/`，未复用/改动共享 `/work/bridge` 主 checkout（该目录仅含 main、remote origin/main，未被本 lane 写入）。
- **git 通道**：全局 `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf=https://github.com/` rewrite 已存在；克隆与 `ls-remote` 均经该 broker 通路，未匿名克隆私仓；仅本地对象/`ls-remote` 做祖先与分支核查；未使用 `--no-filter`/`--unshallow`/批量 blob 比对；未输出凭据。
- **写入范围**：仅隔离 clone 中新建本报告与分支；只推自己的 `fix/bridge-beta-promote-decision-20261221`；不直推 `main`/`beta`，不 force，不删分支。

### 2.1 7273 核与移动目标复核

```text
# 初次 ls-remote（本 lane 启动时）
554b1f5d1347518a547a88dc6674b6a2831f76dc  refs/heads/beta
d7847e40723a06cfa32e2fc6a07ec839c2d4918e  refs/heads/main

# clone/核验期间 beta 漂移后再次 ls-remote（2026-12-20T20:42:59Z）
8bccf9fa61bace8b6ee047e215a3e7cb86de4977  refs/heads/beta
6f41c89fe9d879bd960b201215c84947d28a3f8f  refs/heads/fix/okx-spawn-rootfix2-20261221
d7847e40723a06cfa32e2fc6a07ec839c2d4918e  refs/heads/main

# 本地对象拓扑
GIT_NO_LAZY_FETCH=1 git merge-base --is-ancestor origin/main origin/beta  # rc=0
git rev-list --count origin/main..origin/beta  # 86
git rev-list --count origin/beta..origin/main  # 0
git rev-list --count --no-merges origin/main..origin/beta  # 52
git rev-list --count --merges origin/main..origin/beta  # 34
```

结论：7273 已知核（main=d7847e4, beta=554b1f5, 领先 75, main 独有 0）在初始时刻拓扑关系成立，但 beta 是移动目标；本报告已重核到最终 pinned `8bccf9fa61bace8b6ee047e215a3e7cb86de4977`（领先 86，main 独有 0，仍为严格祖先）。若合并执行时 beta 再前进，必须重新 merge-tree/构建/测试并重审本表，不得沿用旧头。

## 3. beta 独有提交逐项分类（52 个非 merge 提交）

分类口径：`P0/阻塞代码` = P0/阻塞路径的生产或配套代码改动（含已做模块冒烟者，证据列注明）；`已回测` = 非 P0 的代码/测试/脚本提交，源报告含真实回测、验收或真实二进制/接口冒烟证据；`未回测` = 无任何回测证据的代码提交（本批为 0）；`报告` = 纯报告/文档/结算/审计/escalation；`被取代` = 内容已被后续提交取代的中间桩。**每项“建议”均按整提 / cherry-pick / 作废三选一明确给出。**

| # | 提交 | 日期 | 内容摘要（subject） | 分类 | 回测/证据状态 | 建议（三选一） | 风险/部署注意 |
|---|---|---|---|---|---|---|---|
| 1 | `76abd30` | 2026-12-17 | checkpoint: deploy order state machine red tests + stub | 被取代 | deploy order 红测+stub；最终实现见 `55637e9`；无独立冒烟 | 作废（不单独应用/不 cherry-pick；仅随整提保留历史父） | 低：严禁单独重放 stub，否则覆盖/缺实现 |
| 2 | `55637e9` | 2026-12-17 | feat(deploy): ordered deploy state machine with full rollback and UNKNOWN stop (MANIFEST-ORDER-DONE) | 已回测 | MANIFEST-ORDER-DONE；EC 报告真二进制 dry-run + mock PASS（PASS/FAIL/UNKNOWN 状态机）；无真实部署替换/回滚演练 | 整提 | 中：真实容器替换/回滚未回测；部署窗按 UNKNOWN stop/rollback 流程 |
| 3 | `9074cb0` | 2026-12-20 | fix: sample relay supply watermark and derive low-supply alerts | P0/阻塞代码 | 7073 供给水位采样/告警；报告 §5 replay 6 场景 PASS + §6 真二进制 smoke；relay 用 fixture import（非生产 relay 直连） | 整提 | 中：schema v9 迁移顺序；先备份/停旧 collector；fixture 非生产 |
| 4 | `c4e8ec1` | 2026-12-20 | docs: supply watermark report, smoke and wiring gaps | 报告 | 7073 水位报告（披露 wiring gaps/UNKNOWN） | 整提 | 低：纯报告；wiring gap 后续由 b75415c 核验 |
| 5 | `7aeeff8` | 2026-12-20 | test: keep unix socket paths short under long TMPDIR | P0/阻塞代码 | 7100 长 TMPDIR 短 unix socket 测试夹具；报告先红后绿 + 长 TMPDIR 全量 go test rc=0 | 整提 | 低：测试/夹具；依赖 ae0c854 私有目录修复 |
| 6 | `6e6c478` | 2026-12-20 | fix(dash): reconcile overview supply watermark per pool and expose in keeper snapshot | P0/阻塞代码 | 7099 dash overview/keeper 读 supply 水位；failure-first + 真启动 dash HTTP/snapshot CLI smoke PASS | 整提 | 中：读取失败标 error 不阻塞；需与 v9 schema/keeper 同步部署 |
| 7 | `f004c2c` | 2026-12-20 | docs(report): settle DASH-DB-READ3-DONE | 报告 | 7099 DASH-DB-READ3 结算（报告 +2 行） | 整提 | 低 |
| 8 | `ae0c854` | 2026-12-20 | test: make testsock dirs private on every T.TempDir call | P0/阻塞代码 | 7100 testsock 私有目录 0700；随 long-tmpdir 报告全量测试/真实 socket smoke 覆盖 | 整提 | 低 |
| 9 | `6e31132` | 2026-12-20 | fix(mcp): bound tools/list child wait below client timeout | P0/阻塞代码 | 7111 MCP tools/list 子进程等待上限；真实聚合器脚本+真实 lane_notify MCP 调用 PASS；live control 容器握手未测 UNKNOWN | 整提 | 中：上线需重建 mcp-relay/容器并真实会话复测；本沙箱无 Docker/活跃 lease |
| 10 | `5f83cd3` | 2026-12-20 | docs: settle long TMPDIR unix socket fix | 报告 | 7100 长 TMPDIR socket 结算报告 | 整提 | 低 |
| 11 | `9c1db8d` | 2026-12-20 | fix(collect-cron): add dry-run and temp crontab smoke | P0/阻塞代码 | 7131 collect-cron dry-run/临时 crontab；真实 bridge 二进制 dry-run/install/idempotent/uninstall + collect smoke PASS | 整提 | 低-中：实际 crontab 安装窗先 dry-run；保留日志 |
| 12 | `b75415c` | 2026-12-20 | fix: wire supply watermark into periodic collect and keeper snapshot | P0/阻塞代码 | 7137 水位接线（提交含 schema_v9_test+报告；先失败复现 + 真二进制直连/owner socket 双路径 smoke PASS；迁移/回滚顺序已列） | 整提 | 中：v9 部署顺序与回滚严格；fixture relay 非生产 |
| 13 | `ce8b122` | 2026-12-20 | docs(report): settle MERGE-BRIDGE-DZ-DONE (7131 collect-cron -> beta; beta pushed once) | 报告 | DZ 结算（7131 collect-cron） | 整提 | 低 |
| 14 | `c3a3ff8` | 2026-12-20 | docs(report): settle MERGE-BRIDGE-EA-DONE (7137 watermark-wiring + 7141 DZ report -> beta; beta pushed once) | 报告 | EA 结算（7137 watermark wiring + 7141 DZ report） | 整提 | 低 |
| 15 | `40d6610` | 2026-12-20 | docs(report): settle MERGE-BRIDGE-EB-DONE (7147 EA report -> beta; beta pushed once) | 报告 | EB 结算（7147 EA report） | 整提 | 低 |
| 16 | `a7826e3` | 2026-12-20 | docs(report): settle CLEANUP-BRIDGE36-DONE | 报告 | CLEANUP-BRIDGE36 分支清理报告；如实记 bridge CLI 冒烟失败不影响结论 | 整提 | 低：历史报告保留 |
| 17 | `784f763` | 2026-12-20 | docs(report): settle MERGE-BRIDGE-EC-DONE (7156/7162 reports + deploy-manifest-order -> beta; beta pushed once) | 报告 | EC 结算（7156/7162 + deploy-manifest-order） | 整提 | 低-中：报告文件计数偏差已由 verify2303 指出，审计以实测为准 |
| 18 | `5eea4c4` | 2026-12-20 | feat(sched): phase-0 telemetry ledger and policy skeleton | 已回测 | 7161 sched phase-0 telemetry/policy skeleton；真二进制 collect+sched-telemetry CLI smoke PASS + placement_regress 回测 12/0；broker push probe 兼容问题已披露 | 整提 | 中：schema v10 迁移在 v9 后；broker push 空命令探针兼容性影响其他 lane push |
| 19 | `e4465bc` | 2026-12-20 | docs(sched): mark SCHED-TELEMETRY-POLICY-DONE for beta handoff | 报告 | SCHED-TELEMETRY 报告标记 DONE 交接 | 整提 | 低 |
| 20 | `3ba94d5` | 2026-12-20 | docs(sched): disclose broker push probe compatibility issue | 报告 | 报告披露 broker push probe 兼容问题 | 整提 | 低（信息项） |
| 21 | `d4373dd` | 2026-12-20 | docs(report): verify beta promotion 2303 (BETA-PROMOTE-VERIFY2303-DONE) | 报告 | BETA-PROMOTE-VERIFY2303 核验报告（442b715 时点） | 整提 | 低：快照头已过期，以本报告 8bccf9f 为准 |
| 22 | `a054ec9` | 2026-12-20 | docs(report): recheck merge-source precheck payload landed | 报告 | merge-source precheck2 复核报告；7081 载荷已落地，无代码修改，含真实 CLI 回测 | 整提 | 低 |
| 23 | `4ad6d28` | 2026-12-20 | reports: bridge37 branch cleanup audit (0 merged-not-deleted) | 报告 | cleanup37 审计报告+TSV（0 merged-not-deleted） | 整提 | 低 |
| 24 | `97c9941` | 2026-12-20 | docs(report): settle MERGE-BRIDGE-ED-DONE (7161 sched-telemetry + 7167/7168 reports -> beta; beta pushed once) | 报告 | ED 结算（7161 sched telemetry + 7167/7168 reports） | 整提 | 低 |
| 25 | `23d3e2c` | 2026-12-20 | docs(report): settle MERGE-BRIDGE-EE-DONE (7183 ED / 7176 cleanup37 / 7177 precheck2 -> beta; 7131 already in beta; beta pushed once) | 报告 | EE 结算（7183 ED / 7176 cleanup37 / 7177 precheck2） | 整提 | 低 |
| 26 | `3b0ed23` | 2026-12-20 | report(contains): verify 5800/6162 UNKNOWN evidence 20261221 | 报告 | contains-unknown 5800/6162 核实：UNKNOWN（7072 无 slug；colab-lab ls-remote 403） | 整提 | 低：UNKNOWN 不阻塞代码整提，colab-lab 恢复后再核 |
| 27 | `4dfc490` | 2026-12-20 | docs(report): settle MERGE-BRIDGE-EF-DONE (7191 merge-EE + 7198 contains-unknown -> beta; 7131 collect-cron already in beta; beta pushed once) | 报告 | EF 结算（7191 merge-EE + 7198 contains-unknown） | 整提 | 低 |
| 28 | `7b77464` | 2026-12-20 | docs(report): bridge38 branch cleanup audit (122 heads; 0 merged-not-deleted) | 报告 | cleanup38 审计报告+TSV（122 heads） | 整提 | 低 |
| 29 | `5ef69af` | 2026-12-20 | merge-source precheck: determine unpushed branch on remote miss | 已回测 | 7223 merge-source precheck 未推支判定；真实 bare-git fixture + bridge 二进制 CLI smoke PASS | 整提 | 低：在 7081 已有能力上补增量，不重写 |
| 30 | `74d1263` | 2026-12-20 | test(collect-cron): assert bridge.db row counts across collect passes | 已回测 | collect-cron acceptance 增加 DB 行数断言；recheck 报告真跑 DB row-count smoke | 整提 | 低 |
| 31 | `b184e79` | 2026-12-20 | docs(report): settle COLLECT-CRON-SOLIDIFY-DONE recheck with DB row-count smoke | 报告 | COLLECT-CRON-SOLIDIFY recheck 结算（DB 行数冒烟） | 整提 | 低 |
| 32 | `db11988` | 2026-12-20 | docs(report): settle MERGE-BRIDGE-EH-DONE (7205 EG takeover; sources no-op) | 报告 | EH 结算（7205 EG takeover; sources no-op） | 整提 | 低 |
| 33 | `ac2beed` | 2026-12-20 | report(merge-source-precheck): unpushed determination, fixture/CLI smoke MERGE-SOURCE-PRECHECK-DONE | 报告 | MERGE-SOURCE-PRECHECK 结算（fixture/CLI smoke 记录） | 整提 | 低 |
| 34 | `21bdbdb` | 2026-12-20 | docs(report): zombie freeze root-cause audit + fail-first acceptance drafts (ZOMBIE-FREEZE-AUDIT) | 报告 | ZOMBIE-FREEZE-AUDIT 报告+3 个先失败验收草稿（A/B/C FAIL 符合预期）；未改生产代码，F1/F2 仍为 P0 未修复，草稿未接 CI | 整提（仅报告/草稿；不得视作 P0 修复） | 高：僵尸冻结 P0 仍开放；需另起修复 lane 并接入 CI，不能由本次整提关闭 |
| 35 | `e75ad4a` | 2026-12-20 | docs(report): settle MERGE-BRIDGE-EI-DONE (7224 collect-cron + 7221 merge-EH + 7217 bridge38 cleanup -> beta) | 报告 | EI 结算（7224 collect-cron + 7221 merge-EH + 7217 cleanup38） | 整提 | 低 |
| 36 | `17b0ebd` | 2026-12-20 | fix(cred-lease): claim broker watcher before writing env/token | P0/阻塞代码 | 7219 okx spawn probe watcher claim-before-write；真实 cred-broker+cred-lease 验收 baseline d7847e4 FAIL/fixed PASS；生产 E2E UNKNOWN（未部署）+ N1 /work/okx provisioning 403 未关闭 | 整提 | 高：部署后需补 okx E2E；N1 未修时 okx 仍可能 blocked |
| 37 | `defff9c` | 2026-12-20 | test(cred-lease): make okx spawn smoke fail-first on watcher pre-claim writes | 已回测 | okx spawn probe smoke 脚本先失败加固；baseline FAIL/fixed PASS 验证 | 整提 | 低-中：测试脚本，不替代部署后 E2E |
| 38 | `0123241` | 2026-12-20 | docs: settle OKX-SPAWN-PROBE root cause and fix | 报告 | OKX-SPAWN-PROBE 根因/修复报告（含 N1/N2、E2E UNKNOWN） | 整提 | 低：报告如实披露高风险未闭合 |
| 39 | `6d2c586` | 2026-12-20 | docs: record successful lane_notify for OKX-SPAWN-PROBE | 报告 | 报告记录 lane_notify 成功 | 整提 | 低 |
| 40 | `35f54f9` | 2026-12-20 | docs(report): settle MERGE-BRIDGE-EJ-DONE (7222 zombie audit + 7223 merge-source precheck -> beta; 7224/7231 remote-missing skip) | 报告 | EJ 结算（7222 zombie audit + 7223 merge-source precheck） | 整提 | 低 |
| 41 | `41cda96` | 2026-12-20 | fix(relay): bound REGISTER reject log spam and expose counters | 已回测 | relay REGISTER 拒绝刷屏/lease 标识误拒；真实 relay HTTP/WS 握手 smoke PASS + 回归测试 | 整提 | 低-中：上线后观察注册拒绝计数；未部署现网 |
| 42 | `fce6610` | 2026-12-20 | fix(dash): provider_status aggregate honors per-pool freshness | 已回测 | dash provider_status per-pool freshness；修复后真跑+真 bridge dash HTTP 三场景 smoke PASS | 整提 | 低-中：本地常驻执行端边界未变更 |
| 43 | `223f047` | 2026-12-20 | docs(report): settle MERGE-BRIDGE-EK-DONE (7219 okx spawn probe -> beta; 7228 DS smoke unqualified skip; 7235 EJ report already in beta) | 报告 | EK 结算（7219 okx probe；7228 跳过；7235 no-op） | 整提 | 低：继承 okx N1/E2E UNKNOWN |
| 44 | `527c565` | 2026-12-20 | docs(report): settle RELAY-REGISTER-REJECT-DONE | 报告 | RELAY-REGISTER-REJECT 结算报告 | 整提 | 低 |
| 45 | `c4f502e` | 2026-12-20 | docs(report): settle cred delete backtest - 6205 live, stale CLI deployment (CRED-DELETE-BACKTEST-DONE) | 报告 | CRED-DELETE-BACKTEST 报告：6205 live 删除回测；CLI 部署 stale；纯报告 | 整提 | 低：不阻塞；CLI 版本差异另行处理 |
| 46 | `7e6f110` | 2026-12-20 | fix(deploymanifest): align Go dir hash with Python reference | 已回测 | deploymanifest hashDir 对齐 Python 参考；Go/Python 参考向量 + 跨语言真 CLI smoke PASS + ACP initialize smoke；线上 bundle 仍旧 sha、bridge-artifacts push 403 UNKNOWN、五 consumer pin 未同步 | 整提 | 中-高：发布/五件套未闭合，部署前必须解决 artifacts 发布与 consumer pin 同步 |
| 47 | `978d55b` | 2026-12-20 | docs(report): settle MERGE-BRIDGE-EL-DONE (dash+relay -> beta; ek/cred-delete no-op) | 报告 | EL 结算（dash+relay -> beta；ek/cred-delete no-op） | 整提 | 低 |
| 48 | `11c7a2e` | 2026-12-20 | fix(dash): retry writer contention and take over stale owner socket | P0/阻塞代码 | dash collect owner stale socket 接管 + SQLite writer 退避；真 bridge 二进制 db serve/db collect-dash 冒烟与并发/过期锁回归 PASS | 整提 | 中：live owner 仍设计失败（有界退避）；部署需传 owner socket 给 collect-dash |
| 49 | `3a1d5f2` | 2026-12-20 | docs(relay): recheck DROP/h accounting and close_fin residue (RELAY-DROP-RECHECK-DONE) | 报告 | RELAY-DROP-RECHECK 纯调查+文档；DROP/h 口径 PASS、close_fin 无残留；未改生产代码 | 整提 | 低 |
| 50 | `1b7630e` | 2026-12-20 | docs(report): settle dash collect owner lock residual (DASH-COLLECT-OWNER-LOCK-DONE) | 报告 | DASH-COLLECT-OWNER-LOCK 结算报告（含既有无关全量测试失败披露） | 整提 | 低 |
| 51 | `1edbef8` | 2026-12-20 | fix(sched): unify adapter total and stabilize admission calibration log identity | 已回测 | dash sched admission adapter 总数/校准日志身份；真启动 dash + 真 HTTP 接口 smoke PASS；现网部署/日志收敛 UNKNOWN | 整提 | 低-中：部署后观察校准日志收敛；跨实例去重不做 |
| 52 | `f197c7c` | 2026-12-20 | docs(report): settle MERGE-BRIDGE-EM-DONE (pi-acp-dist-pin2 + dash-provider-envelope -> beta; ek no-op) | 报告 | EM 结算（pi-acp-dist-pin2 + dash-provider-envelope） | 整提 | 低：继承 pi-acp 发布 UNKNOWN/consumer pin 未同步 |

## 4. beta 独有 merge 提交逐项分类（34 个 merge）

说明：merge 提交全部是 beta 历史组成；即使标注为“报告”或“已回测”，其合入本身均建议**整提保留**，不单独 cherry-pick、不作废、不改写历史。分类按其合入的第二父/内容归属。

| # | 提交 | 日期 | 合并内容 | 分类 | 建议（三选一） | 风险/备注 |
|---|---|---|---|---|---|---|
| 1 | `25b119a` | 2026-12-20 | DX 7099 dash-db-read3（f004c2c） | P0/阻塞代码 | 整提 | 低 |
| 2 | `c8c9d74` | 2026-12-20 | DY 7111 bridge-lane-notify-mcp（6e31132） | P0/阻塞代码 | 整提 | 低 |
| 3 | `b96ce1f` | 2026-12-20 | DY 7100 long-tmpdir-socket（5f83cd3） | P0/阻塞代码 | 整提 | 低 |
| 4 | `30d3a13` | 2026-12-20 | watermark 支同步 beta（c4e8ec1+b96ce1f）；7073/7137 祖先链必需 | P0/阻塞代码 | 整提 | 低-中：勿拆链单独 cherry-pick |
| 5 | `9b3bc61` | 2026-12-20 | DZ 7131 collect-cron-solidify（9c1db8d） | P0/阻塞代码 | 整提 | 低 |
| 6 | `133895c` | 2026-12-20 | EA 7137 lease-supply-watermark-wiring（b75415c） | P0/阻塞代码 | 整提 | 低-中：保持 7073→7137 链完整 |
| 7 | `8a948fa` | 2026-12-20 | EA 7141 merge-DZ report（ce8b122） | 报告 | 整提 | 低 |
| 8 | `4ac4ec7` | 2026-12-20 | EB 7147 merge-EA report（c3a3ff8） | 报告 | 整提 | 低 |
| 9 | `dacc101` | 2026-12-20 | EC 7156 merge-EB report（40d6610） | 报告 | 整提 | 低 |
| 10 | `1a50c30` | 2026-12-20 | EC 7162 cleanup36 report（a7826e3） | 报告 | 整提 | 低 |
| 11 | `442b715` | 2026-12-20 | EC deploy-manifest-order（55637e9，含 76abd30）；EC 报告真二进制 smoke | 已回测 | 整提 | 中：实际部署替换/回滚未演练；stub 已被实现覆盖 |
| 12 | `c3d1ef2` | 2026-12-20 | ED 7161 sched-telemetry-policy（3ba94d5 链，含 5eea4c4） | 已回测 | 整提 | 中：schema v10 迁移与 broker push 兼容性 |
| 13 | `50347ab` | 2026-12-20 | ED 7167 beta-promote-verify2303 report（d4373dd） | 报告 | 整提 | 低 |
| 14 | `0c87e81` | 2026-12-20 | ED 7168 merge-bridge-batch-ec report（784f763） | 报告 | 整提 | 低 |
| 15 | `5ee86dc` | 2026-12-20 | EE 7183 merge-bridge-batch-ed report（97c9941） | 报告 | 整提 | 低 |
| 16 | `44f0598` | 2026-12-20 | EE 7176 cleanup-bridge37 report（4ad6d28） | 报告 | 整提 | 低 |
| 17 | `fef7a97` | 2026-12-20 | EE 7177 merge-source-precheck2 report（a054ec9） | 报告 | 整提 | 低 |
| 18 | `11e7dd6` | 2026-12-20 | EF 支内合并 contains-unknown report（3b0ed23） | 报告 | 整提 | 低 |
| 19 | `1a1b2dc` | 2026-12-20 | EI 支内合并 collect-cron 复核测试+报告（74d1263→b184e79） | 已回测 | 整提 | 低 |
| 20 | `daa2d16` | 2026-12-20 | EI 支内合并 merge-bridge-batch-eh report（db11988） | 报告 | 整提 | 低 |
| 21 | `328c97d` | 2026-12-20 | EI 支内合并 cleanup-bridge38 report（7b77464） | 报告 | 整提 | 低 |
| 22 | `9e77828` | 2026-12-20 | EJ 7222 zombie-freeze-audit（21bdbdb） | 报告 | 整提 | 高：报告揭示 F1/F2 P0 未修，勿把合入当修复 |
| 23 | `9f1644e` | 2026-12-20 | EJ 7223 merge-source-precheck（ac2beed） | 报告 | 整提 | 低 |
| 24 | `d65ad67` | 2026-12-20 | EK/EM 支内合并 okx-spawn-probe（17b0ebd 代码+defff9c+报告） | P0/阻塞代码 | 整提 | 高：生产 E2E UNKNOWN、N1 未关闭 |
| 25 | `ef9fb10` | 2026-12-20 | EM 支内合并 pi-acp-dist-pin2（7e6f110） | 已回测 | 整提 | 中-高：bundle 403 UNKNOWN/五 pin 未同步 |
| 26 | `3d60cae` | 2026-12-20 | EM 支内合并 dash-provider-envelope（fce6610） | 已回测 | 整提 | 低-中 |
| 27 | `eab4980` | 2026-12-20 | 合并 dash-provider-envelope 到 beta（fce6610） | 已回测 | 整提 | 低-中：与 3d60cae 双路径合并，历史保留 |
| 28 | `edb5ab2` | 2026-12-20 | 合并 relay-register-reject 到 beta（527c565，含 41cda96） | 已回测 | 整提 | 低-中 |
| 29 | `554b1f5` | 2026-12-20 | EM 支同步 beta（3d60cae+edb5ab2）；带入既有 beta 修复链 | 已回测 | 整提 | 中：导致 6f41c89 分支含 71 个 beta 提交的血缘；整提保留 |
| 30 | `4125876` | 2026-12-20 | 合并 dash-sched-admission 到 beta（1edbef8） | 已回测 | 整提 | 低-中：现网日志收敛 UNKNOWN |
| 31 | `0923871` | 2026-12-20 | 合并 dash-collect-owner-lock 到 beta（1b7630e 链含 11c7a2e） | P0/阻塞代码 | 整提 | 中：部署需传 owner socket |
| 32 | `d942496` | 2026-12-20 | 合并 relay-drop-recheck 到 beta（3a1d5f2，纯报告/文档） | 报告 | 整提 | 低 |
| 33 | `1935234` | 2026-12-20 | 合并 merge-bridge-batch-el 报告支（978d55b） | 报告 | 整提 | 低 |
| 34 | `8bccf9f` | 2026-12-20 | 合并 merge-bridge-batch-em 报告支（f197c7c）；当前 beta 头 | 报告 | 整提 | 低：报告支合入即当前头，无新代码；整提保留 |

## 5. 未回测 / 生产级 UNKNOWN 与新风险（逐项）

> 上述 86 个 beta 独有提交中，没有“纯代码提交且完全无模块级回测/冒烟证据”的项（`未回测` 主分类=0）；但“模块冒烟 PASS”不等于生产/部署级回测通过。以下为必须带入定版/部署决策的未闭合项：

1. **高 — okx spawn 生产 E2E 未回测（UNKNOWN）且 N1 未关闭（`17b0ebd`/`defff9c`/`0123241`/`d65ad67`）**：模块验收真实 `cred-broker`+`cred-lease` smoke 在 main 基线 FAIL、修复支 PASS；但生产 E2E 因未部署 = `UNKNOWN`。独立阻塞 N1：`/work/okx` checkout provisioning 失败 `auth_or_403`，okx 被四仓 bootstrap 排除且派发未统一指向 `okx_hygiene.clone_lane()`。即便合入/部署 7219，N1 未修仍可能 Gate0 blocked/`ALLOW-EMPTY` 放大；部署后需连续 20 路 okx 零无 external 才能解除。
2. **高 — 僵尸冻结 F1/F2 仍为 P0 未修复（`21bdbdb`，经 `9e77828` 入 beta）**：该提交仅审计报告+3 个先失败验收草稿（A/B/C 期望 FAIL，未接 CI），**未改生产代码**。整提不会修复僵尸冻结；需另起修复 lane 落实 §5 的 P0-1/P0-2 并接入 CI，不能以本报告整提 GO 宣称该 P0 关闭。
3. **中高 — pi-acp dist 发布/五件套未闭合（`7e6f110`，经 `ef9fb10`/`554b1f5`/`f197c7c`）**：hashDir Go/Python 对齐与 ACP initialize 真调用 smoke PASS；但线上 bundle 仍是旧 sha `1477fc85...3f549`，`bridge-artifacts` push 实测 403 `UNKNOWN`，五件套运行时 pin 多不可观测（仅显式 `/usr/local/bin/bridge` 可核），五个 consumer pin 未同步。部署前必须由 artifacts/部署 owner 解决发布权限并同步 consumer pin，否则代码整提 GO 不代表 pi-acp 可部署。
4. **中 — MCP 超时修复 live 容器未验证（`6e31132`，经 `c8c9d74`/`d65ad67`）**：真实聚合器脚本+真实 `lane_notify` MCP 调用 PASS；但本沙箱无 Docker daemon/活跃 lease，未覆盖 control 面容器重建后的 live MCP 握手。上线后必须重建 mcp-relay/相关容器并做真实会话复测。
5. **中 — deploy order 状态机只做 dry-run/mock 冒烟（`55637e9`/`442b715`，含被取代 `76abd30`）**：真实二进制 dry-run 与 mock PASS/FAIL/UNKNOWN 流程 PASS；未做真实容器替换与真实回滚演练。部署窗需按 UNKNOWN→stop、FAIL→rollback_all 执行并保留 state journal，禁止把 mock PASS 当真实回滚验证。
6. **中 — 数据库 schema 迁移窗风险（v9 `9074cb0`/`b75415c`/`6e6c478`；v10 `5eea4c4`）**：v9 供给水位表与 v10 sched telemetry 表有先后迁移顺序；必须先备份、停旧 writer、换新二进制、核 schema/表、再启周期 collect/keeper；回滚严格反向（先停新 writer，按 SQL/备份回到确切 v8/v9，再启旧二进制）。另外 `3ba94d5` 披露 broker 对 git push 空 receive-pack 探针返回 400 的兼容问题，可能影响其他 lane 标准 `git push`，需复验或走已披露的认证 POST 路径。
7. **低 — 审计 UNKNOWN（`3b0ed23`/`4ad6d28`/`7b77464` 等）**：5800/6162 支因 7072 报告无 slug 且 colab-lab `ls-remote` 403 仍为 UNKNOWN；不阻塞代码整提，待 colab-lab 远端恢复后另核。`cred-delete-backtest` 报告记录 CLI 部署 stale（6205 live 回测），亦属部署侧观察项。
8. **无其他新增阻塞**：本报告未发现 beta@8bccf9f 之外的新代码冲突；除 7264 外不把其他未合支夹带进本次整提。

## 6. 7264 `okx-spawn-rootfix2@6f41c89` P0 单独 PR 方案

### 6.1 事实核验（本地对象 + ls-remote）

- 远端支：`refs/heads/fix/okx-spawn-rootfix2-20261221 = 6f41c89fe9d879bd960b201215c84947d28a3f8f`；报告文件 `reports/okx-spawn-rootfix2-20261221.md` 在支内，Markers：`OKX-SPAWN-ROOTFIX2-DONE`。
- 提交链：`6f41c89`（docs 结算）→ `c5b626d`（`fix(okx-spawn): fail over and short-circuit deterministic checkout/probe failures`）→ `edb5ab2`（beta 历史合并）；`main` 是 `6f41c89` 祖先（`merge-base --is-ancestor origin/main 6f41c89` rc=0）；`6f41c89` 不在 beta 祖先链（`git merge-base --is-ancestor 6f41c89 beta` rc=1；`beta..6f41c89` 2 提交）。
- 代码修复内容：`checkout_not_ready`/`agent_probe_failed` 确定性失败记录短 TTL spawn breaker 并立即换端，显式后端/延迟绑定避免终局；UNKNOWN origin/probe 仍放行由真实 clone 兜底；`CheckoutProbe.ProbeIndeterminate` 避免探测 Exec 失败误判确认损坏；另含验收/冒烟脚本。报告记录基线 beta 验收 `pass=3 fail=3`、修复后 `pass=6 fail=0`，真实二进制 smoke `checkout_not_ready switched=unicom->colab ... cancelled=0 exit=0`。
- **血缘风险（必须如实披露）**：该支基线是 `origin/beta@edb5ab2`，不是 main；`main..6f41c89` 共 **73** 提交（71 个 beta 提交 + `c5b626d` + `6f41c89`），`6f41c89..beta` 有 15 提交、`beta..6f41c89` 有 2 提交。也就是说：**以 `6f41c89` 直接开 PR 合 main 不是“只含 1 个 P0 代码文件”的最小内容 PR，而是把 beta@edb5ab2 之后的大部分 beta 历史一起带进 main**；但它确实是 main 的干净前向增量，可先合，不必等 beta@8bccf9f 的完整整提。

### 6.2 三选一明确建议

- **主建议：单独 PR（合 main），不等 beta 整提**——PR head 用 `fix/okx-spawn-rootfix2-20261221@6f41c89`，目标 `main`。理由：P0 优先；`main` 为其祖先，可干净合并；合入后后续 beta 整提只需再带入剩余 15 个 beta 提交（含当前报告分支），不再阻塞 P0。风险：审查范围包含 71 个 beta 提交；PR 合前需按本报告 §3/§4 复核 beta@edb5ab2 部分，且合后 beta 侧需同步 main 或按原计划整提，避免双线分叉。
- **备选（若变更控制强制最小内容 PR）**：从隔离 main 新支仅 cherry-pick `c5b626d` + `6f41c89`（报告文件可一起），单独 PR 合 main；这样改变 6f41c89 的祖先链为新支头，需重新 `ls-remote` 标记与评审。**不要**把 `c5b626d` 再重复 cherry-pick 到已包含它的 beta/整提历史中。
- **不作废**：`c5b626d`/`6f41c89` 是有效 P0 修复与结算，严禁因整提队列等待而作废或丢弃。

## 7. 部署窗序（明确顺序，含 7264 P0 优先）

> 以下为建议部署窗序；本报告 lane 未执行任何部署/重启/配置修改。每窗开始前重新 `ls-remote` 核 main/beta/分支头并确认工作树为已审 pinned 提交；代码整提 GO 不等于部署 GO，§5 未闭合项为对应窗口前置门。

1. **W0 合入窗（代码定版，无生产变更）**
   - ① 先处理 7264：按 §6 主建议将 `6f41c89` 独立 PR 合 `main`（或批准的最小 cherry-pick 方案），记录合入后 main 头；完成 P0 优先，不被 beta 整提拖住。
   - ② 复核 beta 头未再漂移后，将 `beta@8bccf9f` 以 `--no-ff` 整提合 `main`（保留 `main@d7847e4` PR#48 父链；不得用 beta 树强推/覆盖 main 历史；不逐条 cherry-pick beta-only 提交）。若 beta 在等待期再前进，重新 merge-tree/构建/测试并更新本报告分类；冲突支不进整提。
2. **W1 P0/控制面修复窗（okx spawn + 凭据 watcher）**
   - 前置门：先解决/绕过 N1 okx checkout provisioning 403（凭据修复或派发固定指向 `okx_hygiene.clone_lane()`），否则代码上去仍 blocked。
   - 部署 `cmd/acp-remote` rootfix2（`c5b626d`）与 `cred-lease`/`cred-broker` 17b0ebd 修复；重启控制面相关进程（非生产路径先 dry-run/隔离验证）。
   - 验收：真实 `cred-broker`+`cred-lease` duplicate watcher smoke PASS；okx 连续 20 路 E2E 零无 external、无 capability_unavailable；回滚保留旧二进制与凭据备份。若无法满足 N1/E2E，保持 okx 暂停派发并记录 blocked，不伪造 PASS。
3. **W2 数据/采集窗（schema v9 → v10 严格顺序）**
   - 2a（v9）：选低峰窗，备份 bridge.db、停旧 collector/keeper；换新 `bridge` 二进制（含 `9074cb0`/`b75415c`/`6e6c478`/`11c7a2e`）；由写者打开完成 v9，核 `schema_version=9`、供给水位两表与 `bridge db supply`；部署参数确保 `collect-dash` 拿到 owner socket；启周期 collect/keeper，核 `supply_status`、keeper 自动快照与告警去重。失败回滚：停新写者→按 SQL/备份回确切 v8→启旧二进制。
   - 2b（v10）：在 v9 稳定并再次备份后，再启 sched telemetry/policy（`5eea4c4`）写者完成 v10；真实 `bridge db collect-dash -once` + `bridge db sched-telemetry -json` smoke，核 schema=10 与表行数；回滚先停新写者回 v9 再回退二进制。v10 不得与 v9 未验证时同窗硬切。
4. **W3 调度/交互修复窗（依赖 W2 数据面稳定）**
   - 先对 collect cron 做 `--dry-run`/临时 `--cron-file` 安装复核幂等与卸载保留日志，再安装真实 crontab；验证 `collect-dash` 落库行数与 owner 锁无持续失败。
   - 部署 MCP timeout `6e31132` 配套：重建 mcp-relay/控制面容器（本仓库代码本身不能完成容器重建），做真实 `lane_notify` MCP 握手与会话复测。
   - 部署 dash/relay/sched 修正（provider envelope `fce6610`、relay REGISTER reject `41cda96`、sched admission `1edbef8`、merge-source precheck `5ef69af`）；重启后按各源报告做真 HTTP/WS/CLI 冒烟与计数观察，保留回滚镜像/二进制。
5. **W4 发布/部署清单窗（最晚或与 W1 并行准备，但发布门必须在部署前闭合）**
   - 解决 `bridge-artifacts` 403 与线上 pi-acp bundle 旧 sha：发布新 bundle、同步五个 consumer pin，重跑 `sync_pi_acp_dist.py check` 与真 ACP initialize smoke；只有实际发布并验证才把 UNKNOWN 改 PASS。
   - 用 `7e6f110` 对齐后的 deploymanifest 重新生成/校验 manifest（Go/Python 参考一致），执行五件套 manifest/precheck/preflight（本报告未做）；按 `55637e9` deploy-order 流程 dry-run 后真实替换，遇 UNKNOWN 停、FAIL 全量回滚并保留 journal。
   - 并行治理：为僵尸冻结 F1/F2（`21bdbdb`）单独排修复 lane 与 CI 接入；该 P0 未修前不得宣告会话冻结问题关闭。5800/6162 UNKNOWN 与 cred-delete stale CLI 作为低风险观察项跟踪。

## 8. 新问题（本 lane 发现/复核出的增量问题）

1. **beta 头在本 lane 核验期间再次漂移**：初始 `ls-remote` 为 `554b1f5`（旧核 75 独有），clone 时已变 `8bccf9f`（86 独有，+11）；main 未动。已发 lane_notify milestone（seq=1），并全部按 `8bccf9f` 重新分类。若后续 merge lane 执行时 beta 再前进，必须重跑核验。
2. **7264 支 `6f41c89` 非单提交隔离支**：基于 `edb5ab2`（beta 祖先），`main..6f41c89` 含 73 提交（含 71 个 beta 提交），而 `6f41c89..beta` 有 15 提交、`beta..6f41c89` 仅 2 提交。按“单独供 PR 合 main”执行时需知晓其内容会带 beta@edb5ab2 大部分历史；若要求最小内容需另建 main-based cherry-pick 支。已写入 §6 并在 milestone 同步。
3. **旧报告/旧核不可直接复用**：`verify2303` 快照为 `beta=442b715`（当时相对 main 领先 27，且 main 非 beta 祖先、main 有 1 个 unique merge 提交），与本报告 `beta=8bccf9f`（86 领先、main 已是 beta 祖先、main 独有 0）相差 59 个 beta 提交；其 P0 核对表与 merge 链未覆盖本批后续新增的 okx/relay/dash/pi-acp/owner-lock/sched-admission/zombie 等提交，审计引用必须用本报告或重新核头。
4. **P0 未闭合与发布 UNKNOWN 仍在**：okx N1 `/work/okx` provisioning 403、僵尸 F1/F2 无生产修复、pi-acp bundle 403/五 consumer pin 未同步、MCP live 容器未测；这些不是本次整提能自动解决的代码冲突，但会阻断对应部署窗验收（详见 §5/§7）。
5. 无其他本 lane 新发现的代码冲突或需作废的 beta-only 提交。

## 9. 冒烟说明

**无冒烟**：本 lane 为纯调查报告支，未修改任何生产模块/配置，未构建/启动服务、未执行新冒烟或新回测；§3/§4 的“已回测/冒烟 PASS”均引自各提交随附的既有报告（仅做文本/rg 局部核查，非本 lane 新跑），不得视为本 lane 重新验证。分类依据来自 `ls-remote`、本地 git 对象、git 祖先判定与既有报告原文摘录。

## 10. 供合并/PR 清单（最终 pinned）

| 类别 | 分支@头 | 与 main / beta 关系 | 建议 |
|---|---|---|---|
| 目标 | `origin/main@d7847e40723a06cfa32e2fc6a07ec839c2d4918e`；`origin/beta@8bccf9fa61bace8b6ee047e215a3e7cb86de4977` | main 是 beta 严格祖先；beta 领先 86、main 独有 0 | **beta→main 整提 `--no-ff`**；不 cherry-pick、不作废、不覆盖 main 维护历史 |
| 7264 P0 单列 PR | `fix/okx-spawn-rootfix2-20261221@6f41c89fe9d879bd960b201215c84947d28a3f8f`（代码 `c5b626d` + 结算报告 `6f41c89`） | main 祖先 rc=0；不在 beta；相对 main 73 提交（71 beta + 2 本支）；beta 另有 15 提交不在本支 | **单独 PR 合 main 优先**；不等整提；血缘/最小化方案见 §6；合后 beta 仍需整提/同步 |
| 本报告支 | `fix/bridge-beta-promote-decision-20261221`（本报告结算后头） | 基于 `origin/beta@8bccf9f`；仅新增本报告 | 只推本分支；由 merge lane 合入 beta；不直推 main/beta |

`BRIDGE-BETA-PROMOTE-DECISION-DONE`
