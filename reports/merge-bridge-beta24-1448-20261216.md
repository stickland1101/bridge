# Bridge beta 批24合入结算报告（MERGE-BRIDGE-BETA-241448-DONE）

- lane_id: `lane-mergebridge241448`
- 目标分支: `beta`
- marker: `MERGE-BRIDGE-BETA-241448-DONE`
- 初始基线 beta: `f90ea98ed15c70d6e429592dd79eea6bd8b04186`（任务时点，本 lane `ls-remote` 实测一致）
- 合入后 HEAD（报告提交前）: `f830afed823069a157e60c4ed7dcf1aefa12069c`（push 前复核发现 beta 已被批23推进至此，本 lane fetch 后 fast-forward 至新 beta 并重做未合支，见下）
- 隔离 worktree: `/tmp/lane-lane-mergebridge241448/wt-lane-mergebridge241448`（本地分支 `lane-mergebridge241448-beta`，带唯一后缀 lane-mergebridge241448）
- 会话临时目录: `/tmp/lane-lane-mergebridge241448/`
- 约束: 只合入/推送 `beta`，非 force，不直推 `main`，不部署/重启/改配置；禁匿名 clone，未读取密钥值

## Gate0

- hostname: `f23b6b34a5f3`（非控制面 `hcss-ecs-47d5`）
- 租约: 环境存在 `BRIDGE_CRED_LEASE`/`BRIDGE_CRED_LANE` 等 capability broker 租约变量（未打印密钥值）；`/work` 与 `/work/bridge` 存在且可写；`origin` 为 capability broker URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（目标仓 `stickland1101/bridge`），`ls-remote` 可达
- 磁盘预检: `df` 可用约 107G（>= 20G），未拒绝
- 抓取方式: capability broker 显式 fetch（`beta`、4 支源分支）；初始克隆 `--filter=blob:none`，未匿名 clone 私仓

## 分支核查与合并

合并前逐支 `ls-remote` 核实远端头均与任务指定短 sha 一致：beta `f90ea98`、main `ad49480`、hibernate `ef92534`、cnb-cred-broker `d5b273a`、capability-grant-self `9afd6b3`、cred-lease-renew `5293b68`。以 `git merge-base --is-ancestor` 对初始 beta `f90ea98` 判定：后 3 支已是祖先，hibernate 不是祖先（merge-base `faf48f5eab15dfba517d26efcf10fd9574d11d06`）。按任务顺序处理：

| # | 源分支 | 远端头 | 合并前 beta 祖先判定 | 处置 |
|---|---|---|---|---|
| 1 | `fix/lane-hibernate-wake-20261216` | `ef9253434603134c2443a961b78f2548b9d917e0` | NOT_ANCESTOR | **冲突跳过 OUT**（`merge --abort`，未强解；新 beta 上重做仍冲突，再 abort） |
| 2 | `fix/cnb-cred-broker-20261216` | `d5b273a1f13f4def8658bc920178736cf1871da9` | ALREADY_ANCESTOR | **已祖先 IN**，跳过不重复 merge |
| 3 | `fix/capability-grant-self-20261215` | `9afd6b36df8aa6d05066dba693a940ce884402c2` | ALREADY_ANCESTOR | **已祖先 IN**，跳过不重复 merge |
| 4 | `fix/cred-lease-renew-too-soon-20261215` | `5293b68622136219b7bcf7eea564d4a31507b7cc` | ALREADY_ANCESTOR | **已祖先 IN**，跳过不重复 merge |

### 第 1 支冲突详情（hibernate/wake vs beta lanequeue Stats）

在初始 beta `f90ea98` 上 `git merge ef92534` 自动合并失败，唯一 `UU` 文件 `internal/lanequeue/store.go`，2 处 content 冲突（标记行约 212 / 914）：

- `Stats` 结构体：beta 的 backtest 深度字段（`BacktestQueued/BacktestDepth/MaxBacktestDepth`，及 `Depth` 口径）vs 该支的 hibernate 字段（`Hibernated/OccupiedSlots`）
- `Stats()` 计算：beta 的 `st.BacktestDepth = st.BacktestQueued; st.Depth = st.Queued - st.BacktestQueued` vs 该支的 `st.Depth = st.Queued; st.OccupiedSlots = st.Granted + st.Dispatched`

其余文件自动合并干净（`dispatcher.go`、`export.go`、`unified.go`、`lanequeue_test.go`、`reports/lane-hibernate-wake-20261216.md`），但按规则不能只合部分：已 `merge --abort` 回到基线，未保留冲突现场到仓库、未改冲突内容、未强行解决；冲突副本仅存会话目录 `/tmp/lane-lane-mergebridge241448/conflict-store-newbeta.txt`（不随仓库交付）。

## 批23 并行推进与重做

- push 前再次 `ls-remote` + `fetch origin beta` 复核时，远端 beta 已由批23由 `f90ea98` 推进至 `f830afed823069a157e60c4ed7dcf1aefa12069c`（批23 settlement: `docs: record MERGE-BRIDGE-BETA-231448-DONE settlement report`；main 仍 `ad49480`）。
- 本 lane HEAD 在此之前无成功 merge（仅 abort 的冲突尝试），故在新 beta 上重做：`git merge --ff-only origin/beta` fast-forward 至 `f830afe`，逐支复核祖先——后 3 支仍 ALREADY_ANCESTOR IN，hibernate 仍 NOT_ANCESTOR。
- 批23 变更（41 files）未触及 `internal/lanequeue` / `internal/credbroker`；在新 beta 上重新 `git merge ef92534` 结果与首次完全相同（唯一 `UU internal/lanequeue/store.go`，2 处冲突，标记行 212/914），再次 `merge --abort` 跳过。未做任何代码合并，本 lane 对 beta 的代码面无新增变更，仅本报告 docs commit。

## 验收与回测

环境：`go version go1.27.5 linux/amd64`。

初始 beta `f90ea98`（合并尝试 abort 后）：

```text
go build ./...                                        -> BUILD_EXIT=0
go test ./internal/lanequeue ./internal/credbroker
  ok  github.com/stickland1101/bridge/internal/lanequeue   2.616s
  ok  github.com/stickland1101/bridge/internal/credbroker  129.685s
TEST_EXIT=0
```

新 beta `f830afe`（批23 整合、重做冲突 abort 后，报告提交前最终代码面）：

```text
go build ./...                                        -> BUILD_EXIT=0
go test ./internal/lanequeue ./internal/credbroker
  ok  github.com/stickland1101/bridge/internal/lanequeue   2.041s
  ok  github.com/stickland1101/bridge/internal/credbroker  (cached)
TEST_EXIT=0
```

说明：受影响包取任务 4 支涉及面——hibernate 的 `internal/lanequeue`（未合入，测 beta 现有版回归），cnb-cred-broker / capability-grant-self / cred-lease-renew 的 `internal/credbroker`（已祖先版回归）；批23 新增包不在本批范围、其自身报告已结算，本 lane 未改动。

## 推送与合入后核验

- 本报告以 docs-only commit 追加在 `f830afe` 之上；push 前已 fetch 复核远端 beta 为 `f830afe`（无进一步推进）。随后单次非 force push `HEAD:refs/heads/beta`（含本报告 docs commit，未推 `main`）；若 push 因 beta 再次被推进被拒或 thin-pack 403，按任务规则分别在 fetch 后重做未合支再 push 一次 / 以 `pack.window=0` 重试一次，不做第三次。
- push 后以另行 `ls-remote origin refs/heads/beta` 核验 beta 新头与本地 HEAD 一致，并复核祖先关系：`d5b273a` IN（已祖先）、`9afd6b3` IN（已祖先）、`5293b68` IN（已祖先）、`ef92534` OUT（冲突跳过）；最终 beta 头与每支 IN/OUT/已祖先结论见本 lane `lane_notify done` 消息（marker `MERGE-BRIDGE-BETA-241448-DONE`）。
- push 后对已合入（IN，已祖先）的 3 支源分支尝试各删除一次；403/无删除权限记 PENDING 不重试。未合入的 `fix/lane-hibernate-wake-20261216` 不尝试删除，保留远端待后续 rebase。

## 新问题

1. **hibernate/wake 支与 beta lanequeue Stats 冲突未合入（需后续处理）**：
   `fix/lane-hibernate-wake-20261216@ef92534` 与 beta 在 `internal/lanequeue/store.go` 2 处 content 冲突
   （`Stats` 结构体 backtest 深度字段 vs `Hibernated/OccupiedSlots`；`Stats()` 中 `Depth` 口径与 `OccupiedSlots` 计算）。
   影响：hibernate/wake slot skeleton（dispatcher/export/unified/test 等其余文件本可干净合入）未进入 beta。
   建议后续 lane：在最新 beta 上 rebase 该支，人工 union `Stats` 两组字段（保留 `Backtest*` 与 `Hibernated/OccupiedSlots`），
   `Stats()` 同时计算 `BacktestDepth`、`Depth = Queued - BacktestQueued`（须核对 hibernated 是否应从 Depth/OccupiedSlots 扣除）、
   `OccupiedSlots = Granted + Dispatched`，并跑 `internal/lanequeue` 全测后再合入。
2. **批23 并行推进（已处理，无遗留阻塞）**：push 前复核发现 beta 已至 `f830afe`，已 fetch fast-forward 并在新 beta 上重做未合支（结果不变：仍冲突 abort）。若 push 时 beta 再被推进，按规则只重试一次，不循环覆盖。
3. **源分支删除权限（预期内）**：capability 可能无删 ref 权限（往批均为 HTTP 403）。已合入的 3 支 push 后只试删一次，403 记 `BRANCH-DELETE-PENDING` 移交控制面清理，不阻塞本 lane、不强删、不重试；hibernate 未合入支不删。
4. 除上述外，无其他新问题：后 3 支均已祖先无需重复 merge，本批无代码面变更，build 与相关包测试全过。
