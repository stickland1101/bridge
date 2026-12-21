# dash 三池页数据面合入报告（2026-12-05）

- 远端（显式）：`https://github.com/stickland1101/bridge.git`（未从租约文件推断远端）
- 落点：backend，hostname `0f6f2bc68579`
- 基线 main：`a19f31f7f90666f1de3e66c16b0840076fb8e3d4`（D1 JS 修复已合入；控制面已部署 rev a19f31f healthy，启用门关闭）
- 被合对象：`fix/dash-pools-data-20261205` @ `a34b9e538d96703b06fa379a6ee22611f52f9c46`
- 独立复验（封板，未重验、未改修复内容）：`verify/dash-pools-data-20261205` @ `edf8f65b91dd58c60f0138bc5eb0655d3263f189` PASS

## Gate0

- `mkdir -p ~/.config/git` 后按序检查凭据源：`/work/credstage/.git-credentials` 命中（size=397，mode=600），复制到 `~/.config/git/credentials` 并 `chmod 600`（复核 mode=600 size=397，未打印内容）。
- `GIT_TERMINAL_PROMPT=0 git ls-remote https://github.com/stickland1101/bridge.git HEAD` rc=0，HEAD=`a19f31f7f90666f1de3e66c16b0840076fb8e3d4`。

## 取树与 rebase

- 独占目录 `/work/dash-pools-data-merge-20261205`，`git clone --filter=tree:0 --no-checkout --sparse` 后建双 worktree：
  - `wt-main` detached @ a19f31f（基线）
  - `wt-fix` detached @ a34b9e5，rebase `--onto a19f31f 4da252d`（merge-base）到现 main 后 detached
- Rebase 后提交（原 -> 新）：`14a970b->a5b5962`、`a77e540->77d0414`、`1414a7f->1ec54f0`、`a82c585->ae5b7ec`、`9b1ab38->f63af68`、`a34b9e5->e984e28`；rebased 头 `e984e28091b3b1913b906a43b24907a157ce66fc`。
- 检查点分支 `merge/dash-pools-data-20261205` 推送：11:07:02Z @a19f31f（开工不久首推）、11:10:15Z @e984e28、11:17:11Z @a303d8e（合入头）。

### Rebase 冲突解法（仅冲突并集，未改修复语义）

原 fix 对 main 的 `merge-tree` 预演（见下）为 `page.go`、`three_pool.go` 两文件内容冲突；rebase 在 `a77e540`（compute pool metrics）与 `1414a7f`（explain closed pool gate）两提交停下，解法均为保留两侧并集：

1. `three_pool.go` `LeaseDetail`：保留 main 的 `Sentinel/SentinelMode/Site/QueueLatency/Register` 与 fix 的 `SH30mSamples/SH2hSamples/RULSamples`；保留 main 的 `FloorContrib` 类型。`detailFor` 的样本赋值（fix）与哨兵/register 赋值（main）为自动合并结果。
2. `collectThreePool` 指标循环：`metricFor(src.key, params, eventMetrics[src.key])`（fix，会话事件指标）+ main 的 `counted = serviceable - sentinelLive` 与 `Gate.Contribs`（哨兵不计 floor）追加。首解时此处一度写出 `SentinelCount: counted0 sentinelLive` 语法错，已在 amend 该 rebased 提交时修正为 `SentinelCount: sentinelLive`，最终历史无坏提交（`gofmt`/`vet` 通过）。
3. `three_pool.go` `FloorGate`：保留 main 的 `Configured`、`Contribs` 与 fix 的 `State/Basis`。
4. 启用门逻辑：保留 main 的哨兵/Kaggle 预算加载与 `Configured=policyKnown`；分支采 fix 口径：`polErr` -> `State=unknown`（文案保留 main 的「启用门状态未知：策略文件不可读或未明确配置」）；`policyKnown` -> `Known/Configured` + `State=open/closed` 与依据；策略文件可读但缺键 -> `State=closed`、依据默认值 false、文案「缺少 floor.include_leased_pools…」；文件缺失 -> `unknown`。这只是解释口径，不翻启用门。
5. `page.go` `renderThreePool` 租约行：采 fix 的 `survivalValue(l.s_h_30m, l.s_h_30m_samples)` 等样本不足显示 + main 的哨兵徽标列，表头 13 列、`colspan=13`，并保留 main/D1 的 `threePoolFloor.innerHTML=renderFloorSeg(...)` 与 `renderFloorSeg` 函数。1414 的门状态 JS（`g.state/g.basis`、已关闭文案）与 executor 标签为自动合并。

## 双侧测试对账（长测试后台跑并轮询日志）

两 worktree 各跑 `go test ./... -count=1`（`GOPROXY=off`，本地模块缓存，go1.27.4）：

| 侧 | HEAD | 窗口 (UTC) | ok 包 | FAIL 包 | [no test files] | EXIT |
|---|---|---|---|---|---|---|
| 基线 wt-main | a19f31f | 11:10:35–11:16:27 | 47 | 0 | 4 | 0 |
| rebased wt-fix | e984e28 | 11:10:35–11:16:05 | 47 | 0 | 4 | 0 |

- ok 集对称差 = 0，业务 FAIL 集对称差 = 0（两侧 FAIL 均为空集），[no test files] 集对称差 = 0；无 flake，故无需双侧重跑证伪。
- 合入后树与 rebased fix 树一致（见下），另定向 `go test ./internal/dash/ -count=1` PASS（8.010s）。

## 文件面冲突预检（merge-tree）

- fix 原头 -> main：`git merge-tree --write-tree a19f31f a34b9e5` rc=1，结果树 `fe24b84e73a83bc93321a8e15e5f1c138ef0e1b7`，冲突文件仅 `internal/dash/page.go`、`internal/dash/three_pool.go`（`three_pool_test.go` 自动合并）。
- rebased fix -> main：rc=0，结果树 `c083b09d7541458698a8f1a21adcaf357f94ea30`（即合入树）。
- 下一刀 `feat/dash-list-ux-20261205` @ `e1a085bb170a17e30c3b6fb57d99dc9f596e8fd7` 对合入后树（e984e28/a303d8e 树）：rc=1，结果树 `827637b861cdbfece468cad5df6784b461274536`，冲突仅 `internal/dash/page.go` 1 处：在 `renderThreePool` 中，合入侧的「survivalValue + 哨兵列 + renderFloorSeg」整行渲染 vs list-ux 的 `leaseRows=(tp.leases||[]); renderLeases();` 按需分页渲染。下一刀需并集：分页 `renderLeases` 须保留哨兵列、`survivalValue` 与 floor 段。对 a19 基线单独预演同为仅 `page.go` 冲突；对复验头 `8d6ae6f` 同样仅 `page.go` 冲突。
- 移动端候选树（对合入后树预演，均干净 rc=0）：
  - `feat/dash-mobile-20261205` @ `cc15f5707c76437f6c5ff29fd8f9fff85533f7b8`：结果树 `c8e8df735dfd0d9cc86db1b17b40a387b0e3bc8f`
  - `verify/dash-mobile-20261205` @ `b52f4c6bc4a64eec3bbc1c3d19c6bf8ec978d5a2`：结果树 `af6824e00876295e05c68ff9e1288b44e85eb919`
  - `verify/dash-mobile-20261205-r2` @ `ec9c4fbcd3658ff02907d81b6a2d1f8c4cbb9f87`：结果树 `945e8694f11521eede27440fba929472242a29dd`
  - `merge/dash-mobile-mergeprep-20261205` @ `24731042e1abe8365f58bc2fed6b527b94860ac3` 为 main 祖先，合入为 no-op（结果树即合入树 `c083b09d…`）。

## 合入

- `--no-ff` 合入：merge commit `a303d8e71a3ca02126a5cd08fe7a3556e851353f`（`merge(dash): land three-pool data fix (rebased onto D1 main)`），父提交 a19f31f + e984e28，树 `c083b09d7541458698a8f1a21adcaf357f94ea30`，与 rebased fix 树逐行 `ls-tree -r` 一致。变更面：`internal/dash/{agents_test,executors_test,page,three_pool,three_pool_sessions,three_pool_test}`、`reports/dash-pools-data-fix-20261205.md`、`reports/evidence/dash-pools-390px.png`（8 文件）。
- 推送：先 merge 检查点分支、再 main；`ls-remote` 回读 `refs/heads/main` = `a303d8e71a3ca02126a5cd08fe7a3556e851353f`，`merge/dash-pools-data-20261205` 同头。

## GitHub Actions 证据（合入头 a303d8e）

- Run：`47513677266`，Docker images，https://github.com/stickland1101/bridge/actions/runs/47513677266
- 结论：completed / success；三 job：`relay`=completed/success、`executor`=completed/success、`control`=completed/success（以凭据文件内 token 调 GitHub API 查询，只打印 run id 与各 job conclusion，未打印 token）。

## 部署与启用门

- 本刀不部署（租约无 Docker，禁止本地打包 Docker）：部署待收割轮在控制面执行。
- 启用门保持关闭：未翻启用门、未改 sched 配置（sched 无 `include_leased_pools` 前提不变），S5 未 PASS 不变。
- 本刀只写 bridge 仓 main 一次合入（+紧随 docs 报告提交），未碰其他仓与无关文件。

## 结论

合入头 a303d8e 已推 main、Actions run 47513677266 三 job 均 success（详见上）；本报告随紧随的 docs 提交推送。部署待收割轮在控制面执行，启用门保持关闭。
