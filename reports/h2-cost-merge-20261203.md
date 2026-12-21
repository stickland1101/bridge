VERDICT: PASS

# H2 广义成本派发合并报告

- 合并 lane：`merge/h2-cost-20261203`
- 显式远端：`https://github.com/stickland1101/bridge.git`
- 工作区：`/work/bridge-h2-cost-merge-20261203`
- 部署：不在本 lane 执行；禁止本地打包，待统一部署车从 Actions 出图后拉 GHCR 镜像。

## Gate0 与检查点

凭据存在性检查通过：`/work/credstage/.git-credentials` 存在；未读取或打印其内容。

远端头（显式 URL `https://github.com/stickland1101/bridge.git`）复核如下：

| 引用 | 头 |
|---|---|
| `main` | `d1a9f253356703ef642a00a768c0627c838403ae` |
| `feat/generalized-cost-dispatch-20261203` | `9318d77942147542688ed7c5255bdefbb46d1b33` |
| `merge/h2-cost-20261203` | `a3fc9dd67ba12a08bb19f6d375c35825e71005d5` |
| `verify/h2-cost-20261203` | `8be0790a945eb71593ef5f85aec1ee2984dd9c56` |

本地独占克隆的 repo-local identity 已设置；检查点分支在继续本段前为 `a3fc9dd`，与远端一致。

## 段 A：合并预检

- 预检命令：`git merge-tree --write-tree d1a9f253356703ef642a00a768c0627c838403ae 9318d77942147542688ed7c5255bdefbb46d1b33`
- 结果：`rc=0`，无冲突文件。
- 合并提交：`a3fc9dd67ba12a08bb19f6d375c35825e71005d5`（`Merge generalized cost dispatch H2`）。
- 语义核对：feat 的广义成本公式保留 `τ + 排队 + 危害惩罚 + 冷启动惩罚 − 打包奖励 − 存活增益` 与 RUL 护栏；基线中的 Lane1 Plateau/记账字段保留。

## 段 B：测试与基线对照

合并检查点 `a3fc9dd` 已执行：

- `PATH=/work/go/bin:$PATH go test ./... -count=1`：51 个有测试包，`0 FAIL`，退出码 0。
- 定向 sched 成本/影子测试：12 项通过，退出码 0。
- 失败集与基线 `d1a9f25` 对照：空集，未发现新增失败。

基线 `d1a9f25` 已用同一命令 `go test ./... -count=1` 重算：51 个有测试包，`0 FAIL`，退出码 0。合并树与基线的测试结果一致。

## 段 C：影子验收

定向验收均通过：

- 默认影子关闭：`Floor.IncludeLeasedPools` 默认保持 `false`；`TestCostShadowDisabledScoreEqualsOld` 证明 `Score == OldScore == poolScore`，`TestPoolDecideShadowOffOrderUnchanged` 证明排序逐字保持旧口径。
- 影子开启：`TestPoolDecideShadowOnUsesCostOrder` 证明开启后使用广义成本排序并填充成本分项。
- `sched why`：`cmd/bridge` 的 `TestPrintWhy`、`TestPrintWhyFallbackAndRejected`、`TestPrintWhyLeaseOnly`、`TestCmdExecWhy` 全部通过；租约候选输出 `cost[shadow]` 或 `cost[shadow-off]`，包含候选上下文、旧分数、新/最终分数、危害率、有效分钟、τ、排队、危害惩罚、冷启动、打包、档位/供给权重、护栏、年龄和槽位等字段。
- 准入与拒绝：`internal/preflight` 全包定向测试通过；静态差异确认 `colabAdmission`、`poolBestReason`、拒绝字符串、储备槽门控及 `ServiceableCount` 未被成本排序改写。
- 启用门：未修改 `floor.include_leased_pools` 的默认关闭语义；储备租约只在影子对照/成本排序路径中观察，未加入一般池准入。
- `internal/sched` 全包定向测试通过，覆盖成本分项、冷启动/打包、忙碌长活 RUL 护栏、危害排序及影子开关。

与 `d1a9f25` 的差异面限于：新增 `costdispatch.go` 及其测试，候选补充可选 `tier`/租约开始时间，池排序在开关开启时接入成本分数，以及 `sched why` 影子分项输出；没有改动默认启用门或准入拒绝语义。

## 段 D：报告、推送与 main 漂移保护

本报告提交到检查点分支 `merge/h2-cost-20261203` 后立即推送，并用显式远端 `ls-remote` 核对新头。随后再次核对远端 `main` 必须仍为 `d1a9f253356703ef642a00a768c0627c838403ae`；只有未漂移时才执行 `git push origin HEAD:main` 快进推送，之后用 `ls-remote` 自证新的 `main` 头。若核对发现漂移，流程停止且不 force push。

待部署的新 main 头：段 D 推送后由最后一次显式 `ls-remote` 核验的 `main` 头；部署由统一 GHCR 部署车执行，不在本 lane 执行。

H2-COST-MERGE-DONE
