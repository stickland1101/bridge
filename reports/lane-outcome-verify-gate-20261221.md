# lane outcome 核验门（fix/lane-outcome-verify-gate-20261221）

- 仓库：`bridge`
- 分支：`fix/lane-outcome-verify-gate-20261221`
- 隔离目录：`/work/bridge-outcome-gate-1526`
- 会话临时目录：`/tmp/lane-outcome-gate-1526/`
- 任务/追踪：`f6daa164`
- Marker：`LANE-OUTCOME-VERIFY-GATE-DONE`
- 日期：2026-12-21

## Gate0（先验证落点）

| 检查 | 结果 |
|---|---|
| hostname 不是控制面 `hcss-ecs-47d5` | `f691c7ae99b9`（12 位 hex 只作形状证据，不单独证明沙箱） |
| `/work` 存在 | 是 |
| 目标仓是 git 仓 | `/work/bridge`，隔离 clone `/work/bridge-outcome-gate-1526` |
| remote 经 insteadOf 指向 broker | `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/`（另有 `git@github.com:`） |
| 磁盘充足 | `overlay 108G，已用 1.6G，可用 107G` |

Gate0 通过，继续。没有匿名直连 `github.com`，没有把凭据写入日志/报告/提交。

## 结论

实现 outcome 核验门，复用既有 lane ledger / settle / transcript 分析：

1. **`lane_outcomes` 落表**（`internal/bridgedb/schema.go` schema V9）：终局分类、模型、任务支、远端头、远端状态、shadow/active、证据 JSON、`checked_at`、创建/更新时间。表是账本，不是 lane 状态，写入不改 `lanes`/`lane_queue`。
2. **settled 核验**（`internal/lanelledger/outcome.go`）：任务支 `ls-remote` 头存在、或已证明是祖先、或显式报告豁免，才 `settled_verified`；缺失记 `unpushed`。远端探测失败也绝不 PASS，记 `unpushed` + `remote_check_error` 证据。缓存按 `branch + checked_at + TTL(默认10m)`，每次只查一个显式 refspec，不做全量 ref 列表。
3. **silent degenerate**（`internal/lanelledger/analyze.go` + `outcome.go`）：`end_turn` 后最后工具之后文本 <100 字，或无 marker，即 `silent_degenerate`，与模型无关；另识别 `length` stop、可选重复工具循环。区分 `turn_start` 重置 tail 窗口。
4. **派发侧分支名校验**（`internal/credbroker/capability.go` `ValidateLaneBranchName`）：只允许当前 policy 的 `fix/*`、`feat/*`、`beta`、`crawl/*`；`report/*`、`investigate/*`、裸名拒派并提示 `fix/<topic>`。接线到 `laneq enqueue -merge-source`（队列打开前，rc=2）与 `lane-ledger register` 新 lane（legacy lane 富化不拦）。
5. **僵尸分级**：停长 + 尾工具态（或 stalled 状态 + 尾工具）只分类为 `zombie`，不杀会话、不改 DB 状态。

## 先失败夹具（real git remote / temp DB）

`internal/lanelledger/outcome_test.go`：

| 夹具 | 形状 | 期望 |
|---|---|---|
| `TestOutcomeReportBranchUnpushed` | 7469：`report/*` 推送 403 但仍 DONE | `unpushed` / `absent`，lane 仍 settled 不被改写 |
| `TestOutcomeUnpushedDone` | 7369：DONE 但分支只在本地 | `unpushed` / `absent` |
| `TestOutcomeSilentEmptyEndTurnModelIndependent` | 7462：工具后空 `end_turn`，deepseek/claude/gemini/gpt 四种模型 | 全部 `silent_degenerate` |
| `TestOutcomeToolHangZombie` | 7493：尾 `tool_call`、长时间无进展 | `zombie`，lane 仍是 running |
| `TestOutcomePushedVerified` | PASS_TO_PASS：真推送 + marker + 长收尾文本 | `settled_verified` / `exists` / 远端头一致 |
| `TestOutcomeRemoteCacheTTL` | 先验证，再删远端支；TTL 内命中缓存，TTL 后重查 | 缓存内 verified/cached；过期后 `unpushed` |

`internal/credbroker/capability_branch_test.go`：`fix/*`、`feat/*`、`beta`、`crawl/*` 通过；`report/*`、`investigate/*`、裸名、`main`、空名拒绝且错误含 `fix/<topic>`。

## 冒烟（真组件，非 unit/build）

二进制：`go build -o /tmp/lane-outcome-gate-1526/bridge ./cmd/bridge` → `BUILD_RC=0`。

脚本：`/tmp/lane-outcome-gate-1526/smoke.sh`（临时 bare remote + work 仓 + 临时 DB；日志 `/tmp/lane-outcome-gate-1526/smoke.log`）。

| 场景 | 确切命令（摘要） | rc 原文 |
|---|---|---|
| 注册已推 lane | `bridge lane-ledger -db $DB register -lane-id lane-smoke-fix -state settled -branch fix/smoke-pushed ...` | `=== register_fix rc=0 want=0 ===` |
| outcome 核验 | `bridge lane-ledger -db $DB outcome lane-smoke-fix -json` | `=== outcome_verified rc=0 want=0 ===`（结果 `settled_verified`、`remote_state=exists`、`remote_head=d7e68ce…`） |
| 未推 lane | `... outcome lane-smoke-unpushed -json` | `=== outcome_unpushed rc=0 want=0 ===`（结果 `unpushed`、`remote_state=absent`） |
| 空 end_turn | `... outcome lane-smoke-silent -skip-remote -json` | `=== outcome_silent rc=0 want=0 ===`（结果 `silent_degenerate`、`reason=empty_end_turn_no_marker`） |
| report 支注册拒派 | `... lane-ledger register -lane-id lane-smoke-report -branch report/bad ...` | `=== register_report_rejected rc=1 want=1 ===`；原文：`branch "report/bad" is outside ref_allow policy (fix/*, feat/*, beta, crawl/*); rename to fix/<topic>` |
| report 合并源拒派 | `bridge laneq -db $QDB enqueue ... -merge-source report/bad -merge-source-record ...` | `=== enqueue_report_rejected rc=2 want=2 ===`；原文：`bridge laneq enqueue: merge source refused: branch "report/bad" is outside ref_allow policy ... rename to fix/<topic>` |
| 账本列表 | `... outcomes -limit 10 -json` | `=== outcomes_list rc=0 want=0 ===` |
| 总 | | `SMOKE_ALL_OK` |

## 测试（包级）

| 命令 | 结果原文 |
|---|---|
| `go test ./internal/lanelledger -count=1` | `ok  github.com/stickland1101/bridge/internal/lanelledger  1.199s` |
| `go test ./internal/bridgedb -count=1` | `ok  github.com/stickland1101/bridge/internal/bridgedb  2.101s` |
| `go test ./internal/credbroker -count=1` | `ok  github.com/stickland1101/bridge/internal/credbroker  40.231s` |
| `go test ./internal/lanequeue -count=1` | `ok  github.com/stickland1101/bridge/internal/lanequeue  16.409s` |
| `go test ./cmd/bridge -count=1` | `ok  github.com/stickland1101/bridge/cmd/bridge  47.217s` |

## Shadow 出口条件（已写入代码常量 `OutcomeShadowExitConditions`）

Shadow 只记账，不自动重派/结算。转 active 需要：

- 至少 7 天 shadow 数据，且没有无法解释的 PASS_TO_PASS 被误判为 `unpushed`/`silent_degenerate`/`zombie`；
- 每条 `settled_verified` 的远端头等于 lane 头或是其祖先，或有显式报告豁免；
- `unpushed`/`silent_degenerate`/`zombie` 数量与 keeper 僵尸清单、lane inbox done/blocked 事件对账；
- ls-remote 流量有界：每 lane 最多一个显式 refspec，未命中才追加一次 beta refspec，无全量 ref 列表；
- 激活是另一次评审过的变更，负责接线重派/结算；本门保持只记账。

## 新问题

- 远端头缓存若每次都用“现在”覆盖 `checked_at`，TTL 永远不会过期。已在 `RecordOutcome` 修正：缓存命中保留原 `checked_at`，夹具 `TestOutcomeRemoteCacheTTL` 覆盖。
- 祖先证明只使用 lane 目录已有对象；不 fetch，因此无法在本地对象缺失时证明“已合祖先”，此时保守记 `unpushed`（UNKNOWN 不等于 PASS）。
- `bridgedb` 的 lane authority 测试把“当前 schema”硬编码成 `laneAuthoritySchemaVersion`；新增 V9 后改为 `CurrentSchemaVersion`（V4 只读夹具仍断言数据库自身为 4）。
- 未发现阻塞项。

## 全流程节

**碰到的资源**

- `/work/bridge`（只读基线仓）与 `/work/bridge-outcome-gate-1526`（隔离 clone，实际写入）；
- `/tmp/lane-outcome-gate-1526/`：临时 DB、临时 bare remote、临时 work 仓、构建二进制与冒烟日志；
- broker remote `https://code.stickland.top/.../stickland1101/bridge.git`（推送本分支）；
- 统一 DB `lane_outcomes` 表（迁移 V9）；
- 工具链：`go`、`git`、`python3`、`rg`。

**不存在时怎么办**

- 隔离目录不存在 → 从 `/work/bridge` clone 后把 origin 指回 broker；本次已这样做。
- insteadOf 缺失 → 先补 `https://github.com/` → broker rewrite，再隔离 clone 验证；本次四条 rewrite 已存在，未改全局配置。
- `PLAN` 文件不存在（本仓/本环境没有 keeper PLAN 实现，`BRIDGE_PLAN_PATH`/`PLAN_PATH` 未设）→ 不伪造 PLAN；欠账写在本报告“PLAN 欠账”节，需由 keeper 侧抄入 PLAN。
- 临时目录/DB 不存在 → 冒烟脚本每次 `rm -rf` 后重建，不碰生产 DB。
- git 远端不可达/凭据不可用 → 如实 blocked、零写停；本次推送前用 `ls-remote` 自核。

**不做的事**

- 不合 `beta`（整提背压）、不合 `main`；
- 不杀僵尸会话、不硬改 DB 状态；
- 不读凭据值，不把凭据写进日志/报告/提交；
- 不使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对。

## PLAN 欠账

`PLAN` 是 keeper/Muse 侧资源，本仓没有可写 PLAN 文件，以下欠账须由 keeper 抄入：

1. `active` 模式的重派/结算接线（当前只有 shadow 记账与出口条件）。
2. 远端祖先证明在本地对象缺失时的可选、受控 fetch 策略（当前保守 `unpushed`）。
3. 报告豁免的审批来源（当前只认显式 `-report-exempt` 或 lane evidence `report_exempt=true`）。
4. 历史 14 个僵尸 lane 的分类回填（本 lane 只提供分类器，未批量改历史数据）。

## 推送

只推本分支 `fix/lane-outcome-verify-gate-20261221`；推送后用 `git ls-remote origin refs/heads/fix/lane-outcome-verify-gate-20261221` 自核头，再发 done。

LANE-OUTCOME-VERIFY-GATE-DONE
