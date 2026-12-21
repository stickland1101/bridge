# Bridge beta/main 提升核验 2303（2026-12-20）

- Marker：`BETA-PROMOTE-VERIFY2303-DONE`
- Lane：`fix/bridge-beta-promote-verify2303-20261220`；Repo：`bridge`
- 性质：**纯核验报告**。只推本报告分支；未合并/推送 `main` 或 `beta`、未 cherry-pick、未删远端分支、未部署、未改共享 `/work/bridge`。
- 隔离目录：`/work/bridge-promote2303`；会话临时目录：`/tmp/promote2303`。
- 冒烟：**无**（纯核验报告，未修改任何模块/代码；本报告只新增本文件）。

## 1. 结论（先看）

| 项目 | 实测 | 判定 |
|---|---|---|
| 最终核验头（2026-12-20T15:32:48Z`ls-remote`） | `main=d7847e40723a06cfa32e2fc6a07ec839c2d4918e`；`beta=442b715bc2a8bc2c349f393535bb668f6be0efb4` | 已按最终头重核 |
| 分叉 | `origin/main` 非 `origin/beta` 祖先（rc=1）；`origin/beta` 非 `origin/main` 祖先（rc=1）；唯一 merge-base=`0897ee2e2b1573783decb6f596a897f48c72d016` | main 独有 1 个合并提交，beta 独有 27 个提交 |
| beta-only 构成 | 27 提交 = 11 merge + 16 非 merge；非 merge 中 9 个触及代码/测试/部署（其中 4 个混有报告文件）+ 7 个纯报告 | 代码/部署/测试为主，报告占少数 |
| 净 diff（two-dot main→beta） | 57 文件，`+6132/-105`；其中非报告 47 文件 `+4783/-105`，报告 10 文件 `+1349/-0` | 全部为 beta 前向增量，无 main 代码被删除 |
| 合前模拟 | `git merge-tree --write-tree origin/main origin/beta` rc=0，结果树 `d9464e6a12e591644258fefe699bdf9723e53e22` | 无冲突 |
| P0 包含 | `7071/7081/7082`：main+beta 双含；`7073/7137`：仅 beta 含、main 未含 | 7073/7137 随 beta 整提进入 main |
| 建议 | **代码定版：整提 GO**（`merge --no-ff origin/beta -> main`，保留 main 历史；不 cherry-pick、不作废、不用 beta 树覆盖 main）。部署五件套不在本报告范围，不得把代码整提 GO 当作部署 GO | 见 §6 |

一句话：当前 `origin/beta@442b715` 相对 `main@d7847e4` 是干净前向增量，建议整支 `--no-ff` 合入 main；`7071/7081/7082` 已在双方，无需再 PR；`7073/7137` 及后续 `7099/7100/7111/7131/7141/7147/7156/7162`、deploy-manifest-order 均已在 beta，随整提合入，不单独 cherry-pick。

## 2. Gate0、clone 与远端纪律

| 检查 | 实测 | 判定 |
|---|---|---|
| 落点 | `hostname=5524dfbd748f`（非 `hcss-ecs-47d5`，但 `/work` 存在） | PASS |
| 工作目录 | 初始 `pwd=/work/bridge` | PASS |
| 磁盘 | `df -h /work`：overlay 108G，初始 Avail 107G（>= 20G） | PASS |
| 隔离 | 独立 clone `/work/bridge-promote2303`；临时文件仅 `/tmp/promote2303` | PASS |
| 凭据/重写 | 全局 `insteadOf` 将 GitHub/cnb 地址 rewrite 至 broker；`credential.helper=!cred-git-helper`；未匿名克隆私仓，凭据值未入报告 | PASS |

Clone 配方：`git init /work/bridge-promote2303`，remote 走 broker rewrite；显式 refspec + `--filter=tree:0 --no-tags` 取 main/beta（后续为全量核对 heads 亦用显式 `+refs/heads/*:refs/remotes/origin/*` + `tree:0`），未在共享 `/work/bridge` 上写入/懒取回。所有祖先判定使用 `GIT_NO_LAZY_FETCH=1 git merge-base --is-ancestor ...`，仅用本地已有对象；`git diff`/`merge-tree` 仅对已取回对象执行。

## 3. `ls-remote` 头核与漂移

初始快照：
```text
4ac4ec7bcb476edab768b8ad571af33a31c6d1c4	refs/heads/beta
d7847e40723a06cfa32e2fc6a07ec839c2d4918e	refs/heads/main
```

核验期间 `origin/beta` 发生头漂移（新问题，已发 milestone）：
```text
2026-12-20T15:27:52Z
442b715bc2a8bc2c349f393535bb668f6be0efb4	refs/heads/beta
d7847e40723a06cfa32e2fc6a07ec839c2d4918e	refs/heads/main

2026-12-20T15:32:48Z
442b715bc2a8bc2c349f393535bb668f6be0efb4	refs/heads/beta
d7847e40723a06cfa32e2fc6a07ec839c2d4918e	refs/heads/main
0897ee2e2b1573783decb6f596a897f48c72d016	refs/pull/48/head
```
漂移内容：`4ac4ec7..442b715` 为 batch EC（`dacc101` 合 7156 EB 报告、`1a50c30` 合 7162 cleanup36 报告、`442b715` 合 `feat/deploy-manifest-order-20261217`）；`main` 未动。本报告全部以 `442b715` 重核。

源支存在性（`git ls-remote origin refs/heads/<branch>`）：
- 已删/远端不存在：`fix/spawn-45s-budget-20261220`、`fix/merge-source-precheck-20261220`、`fix/cooldown-halfopen-20261220`、`fix/lease-supply-watermark-20261220`、`fix/lease-supply-watermark-wiring-20261220`、`fix/dash-db-read3-20261220`、`fix/long-tmpdir-socket-20261220`、`fix/bridge-lane-notify-mcp-20261220`、`fix/collect-cron-solidify-20261220`、`fix/merge-bridge-batch-dz-20261220`、`fix/merge-bridge-batch-ea-20261220`、`fix/merge-bridge-batch-eb-20261220`、`fix/cleanup-bridge36-20261220`、`feat/deploy-manifest-order-20261217`。
- 远端仍存在：`fix/merge-bridge-batch-ec-20261220@784f763`、`fix/spawn-verdict-table-20261220@604b305`、`fix/laneq-auto-settle-20261219@cf9fd87`、`fix/stale-investigate-comments-20261218@37a57b8`、`fix/capmint-placement-v2-20261217@04af980`、`fix/contains-batch-20261220@99990f5` 等。

已删源支的头从 merge commit 第二父还原（见 §5），不是重新创建分支。

## 4. 拓扑与 beta 独有提交构成

本地对象判定输出：
```text
git rev-list --count origin/main..origin/beta          # 27
git rev-list --count --no-merges origin/main..origin/beta  # 16
git rev-list --count --merges origin/main..origin/beta     # 11
git rev-list --count origin/beta..origin/main          # 1
GIT_NO_LAZY_FETCH=1 git merge-base --all origin/main origin/beta
# 0897ee2e2b1573783decb6f596a897f48c72d016
GIT_NO_LAZY_FETCH=1 git merge-base --is-ancestor origin/main origin/beta  # rc=1
GIT_NO_LAZY_FETCH=1 git merge-base --is-ancestor origin/beta origin/main  # rc=1
GIT_NO_LAZY_FETCH=1 git merge-base --is-ancestor 426434b origin/beta      # rc=0
git diff --quiet origin/main 0897ee2; echo rc=$?                          # 0
git merge-tree --write-tree origin/main origin/beta                        # rc=0；tree d9464e6a12e591644258fefe699bdf9723e53e22
```
说明：main 唯一独有提交是 PR#48 合并提交 `d7847e4`（parents `426434b` + `0897ee2`），其树与 PR#48 head `0897ee2` 完全相同；`426434b` 已是 beta 祖先。因此 main/beta 双向 `is-ancestor` 均为非祖先，但内容上是 pure fast-forwardable 增量；整提用 merge commit 保留 main 的 PR#48 历史，不覆盖 main 树。

`git diff --shortstat origin/main origin/beta`：`57 files changed, 6132 insertions(+), 105 deletions(-)`。其中：
- 非报告/非根报告：`47 files changed, 4783 insertions(+), 105 deletions(-)`；
- `reports/` 下 9 文件 `1131 insertions`，根报告 `cleanup36_report.md` 1 文件 `218 insertions`；报告合计 10 文件 `+1349`。

### 4.1 代码/测试/部署提交（9 个非 merge；★=同时带报告文件）

| 提交 | 时间(UTC) | 内容 | 文件/增量 |
|---|---|---|---|
| `76abd30` | 2026-12-17 15:48:07 | deploy order 红测 + stub | 3 文件 `+524` |
| `55637e9` | 2026-12-17 15:51:47 | deploy 有序状态机/UNKNOWN stop（MANIFEST-ORDER-DONE） | 6 文件 `+797/-19` |
| `9074cb0` | 2026-12-20 11:12:02 | 7073 采样 relay supply watermark/告警 | 12 文件 `+1690/-9` |
| `7aeeff8` | 2026-12-20 12:28:22 | 7100 长 TMPDIR 短 unix socket 测试改造 | 14 文件 `+144/-53` |
| `6e6c478` ★ | 2026-12-20 12:32:57 | 7099 dash overview/keeper supply 读取侧 | 9 文件 `+1290/-1`（含报告） |
| `ae0c854` | 2026-12-20 12:47:12 | testsock 私有目录 | 1 文件 `+10` |
| `6e31132` ★ | 2026-12-20 12:56:38 | 7111 MCP tools/list 子进程超时上限 | 3 文件 `+202/-20`（含报告） |
| `9c1db8d` ★ | 2026-12-20 13:37:33 | 7131 collect-cron dry-run/临时 crontab 冒烟 | 5 文件 `+458/-22`（含报告） |
| `b75415c` ★ | 2026-12-20 14:13:13 | 7137 schema v9 水位测试 + 结算 | 2 文件 `+245`（含报告） |

注：`55637e9` 所在分支相对 merge-base 累计为 2 提交、6 个唯一文件 `+1302`（`cmd/deploy-order` + `internal/deployorder`）；`deploy/deploy_chain/*` 已在 PR#48 前的 beta/现 main 中，不是此支新增。

### 4.2 纯报告提交（7 个非 merge）

`c4e8ec1`（7073 报告，+154）、`f004c2c`（DASH-DB-READ3 settle，+2）、`5f83cd3`（long TMPDIR 报告，+88）、`ce8b122`（DZ settle，+111）、`c3a3ff8`（EA settle，+138）、`40d6610`（EB settle，+80）、`a7826e3`（cleanup36 结算，+218 根报告）。

### 4.3 merge 提交（11 个）

`25b119a`（DX 7099）、`c8c9d74`（DY 7111）、`b96ce1f`（DY 7100）、`30d3a13`（7137 支并入 beta 的本地 merge，**第一父为 7073 head `c4e8ec1`**）、`9b3bc61`（DZ 7131）、`133895c`（EA 7137）、`8a948fa`（EA 7141）、`4ac4ec7`（EB 7147）、`dacc101`（EC 7156）、`1a50c30`（EC 7162）、`442b715`（EC deploy-manifest-order）。

## 5. P0 / 关键支包含核对（本地对象；`main=rc` / `beta=rc`）

| 编号 / 源支（已删） | 还原头（来源） | main | beta | 说明与定版处置 |
|---|---|---|---|---|
| 7071 `fix/spawn-45s-budget-20261220` | `4d2f2fac84cadceae72753e36ebc374de1f8a13b`（merge `28c1a1b` 第二父；含 code `4d2f2fa` + test `48b78be`） | 0 | 0 | **已双含**；PR#48 已带入 main。无需 PR/cherry-pick/重复合 |
| 7081 `fix/merge-source-precheck-20261220` | `606bc5db0a5199420758f9ac07049cf281fce98c`（merge `b3fef09` 第二父；code `5c36a06`） | 0 | 0 | **已双含**；无需再合 |
| 7082 `fix/cooldown-halfopen-20261220` | `e576ffb1a7f1e89a24b83147b0315d7deb66eef5`（merge `0897ee2` 第二父；code `6667a63`） | 0 | 0 | **已双含**；无需再合 |
| 7073 `fix/lease-supply-watermark-20261220` | `c4e8ec124a0fe11e2cbcf0071f836f9a5a82aca4`（`30d3a13` 第一父；code `9074cb0`） | 1 | 0 | **仅 beta**；无直接的 7073 merge 标题，但 `c4e8ec1`/`9074cb0` 经 7137 支（`30d3a13`→`b75415c`→`133895c`）成为 beta 祖先；随整提进 main，不单独 cherry-pick |
| 7137 `fix/lease-supply-watermark-wiring-20261220` | `b75415cae0e83fc2dce764d919db6b0dae25b544`（merge `133895c` 第二父） | 1 | 0 | **仅 beta**；随整提进 main，不单独 cherry-pick |
| 7099 `fix/dash-db-read3-20261220` | `f004c2c1241d259eaff7f2d35dac203698709d37`（merge `25b119a` 第二父） | 1 | 0 | 仅 beta；随整提 |
| 7100 `fix/long-tmpdir-socket-20261220` | `5f83cd37d8424fa21416891f3543327502ada0a4`（merge `b96ce1f` 第二父） | 1 | 0 | 仅 beta；随整提 |
| 7111 `fix/bridge-lane-notify-mcp-20261220` | `6e31132274867edeff527b3f2e61296e83806c0f`（merge `c8c9d74` 第二父） | 1 | 0 | 仅 beta；随整提 |
| 7131 `fix/collect-cron-solidify-20261220` | `9c1db8db98a473477c99a3734103bb7c4c11e766`（merge `9b3bc61` 第二父） | 1 | 0 | 仅 beta；随整提 |
| 7141 `fix/merge-bridge-batch-dz-20261220` | `ce8b122236dc691a920becae78b34feadb5a2383`（merge `8a948fa` 第二父） | 1 | 0 | 纯报告；仅 beta；随整提/无需单独 PR |
| 7147 `fix/merge-bridge-batch-ea-20261220` | `c3a3ff859677e7976fde4a00bf2a03e76e245be5`（merge `4ac4ec7` 第二父） | 1 | 0 | 纯报告；仅 beta；随整提/无需单独 PR |
| 7156 `fix/merge-bridge-batch-eb-20261220` | `40d6610ca00462f6b0bde905e9b83ca9425c435a`（merge `dacc101` 第二父） | 1 | 0 | 纯报告；仅 beta；随整提/无需单独 PR |
| 7162 `fix/cleanup-bridge36-20261220` | `a7826e3c8eaa945466891ea909713df4f04773a9`（merge `1a50c30` 第二父） | 1 | 0 | 纯报告；仅 beta；随整提/无需单独 PR |
| deploy-manifest `feat/deploy-manifest-order-20261217` | `55637e9b7b2fbc1199bc17f5545f070d6082cd6c`（merge `442b715` 第二父；含 `76abd30`） | 1 | 0 | 代码支；仅 beta；随整提 |

祖先判定均以 `GIT_NO_LAZY_FETCH=1 git merge-base --is-ancestor <头> origin/{main,beta}` 执行；结果为 0 表示已包含，1 表示未包含。7073/7137 的 30d3a13/133895c 证据链：
```text
30d3a13 parents = c4e8ec1 (7073 head) + b96ce1f (beta snapshot)
b75415c parent  = 30d3a13
133895c parents = 9b3bc61 (beta) + b75415c (7137 head)
```
因此 `c4e8ec1`、`9074cb0`、`30d3a13`、`b75415c` 对 `origin/beta` 均为 rc=0，对 `origin/main` 均为 rc=1。

## 6. 定版建议（整提 / cherry-pick / 作废）

1. **整提 GO（代码范围）**：`origin/beta@442b715` 以 `--no-ff` 整支合入 `main`（或由 merge lane 执行同等 PR 合并），保留 `main@d7847e4`（PR#48）父链；合前 `merge-tree` rc=0，结果树 `d9464e6`。此举一次带入 27 个 beta-only 提交及全部代码/测试/报告，包括 deploy-manifest-order、supply watermark、dash supply、MCP timeout、collect-cron、TMPDIR socket 等修复。
2. **不用 cherry-pick**：27 个 beta-only 提交包含 11 个 merge 及其历史链；逐条 cherry-pick 会重复合并提交、破坏 7073→7137 祖先链并可能重复报告。只有落在 beta 之外、需单独评审的未合支才考虑 rebase 后另案 PR，不在本次整提中 cherry-pick。
3. **无需重复合/作废项**：`7071/7081/7082` 已在 main+beta（作“已合/无需 PR”处理，不再合、不再删）；`7141/7147/7156/7162` 报告提交已在 beta；已删源支不重建。`7073/7137/7099/7100/7111/7131` 及 deploy-manifest 只在 beta，随整提自然进入 main，不另开重复 PR。
4. **主树保留**：main 唯一独有 `d7847e4` 是 PR#48 合并提交，其树等于 `0897ee2`，无独立代码需 cherry-pick；整提时保留其父链即可，**不得用 beta 树强推/覆盖 main 历史**。
5. **待定支不夹带**：`fix/spawn-verdict-table-20261220@604b305`、`fix/laneq-auto-settle-20261219@cf9fd87`、`fix/stale-investigate-comments-20261218@37a57b8`、`fix/capmint-placement-v2-20261217@04af980` 均在 beta/main 之外，且 EC 报告记录为冲突跳过；不纳入本次整提、不擅自标作废，待各自 rebase 后另案 PR。`fix/merge-bridge-batch-ec-20261220@784f763` 为报告支（父 `442b715`），当前不在 beta；属审计链 loose end，可由 merge lane 补合，不阻塞代码整提。
6. **部署**：本报告仅做包含/合入核验，未核部署五件套、manifest、precheck/preflight；部署定版不在本报告范围，代码整提 GO 不等于部署 GO。

## 7. 供 PR / 支@头 清单（截至 2026-12-20T15:32:48Z）

| 类别 | 支@头（完整 SHA） | 与 main / beta | 建议 |
|---|---|---|---|
| 目标 | `origin/main@d7847e40723a06cfa32e2fc6a07ec839c2d4918e`；`origin/beta@442b715bc2a8bc2c349f393535bb668f6be0efb4`；`refs/pull/48/head@0897ee2e2b1573783decb6f596a897f48c72d016` | PR#48 已入 main；beta 领先 27 提交 | **整提 beta→main**；不重复 PR#48 |
| P0/已合（远端支已删） | `fix/spawn-45s-budget-20261220@4d2f2fac84cadceae72753e36ebc374de1f8a13b`；`fix/merge-source-precheck-20261220@606bc5db0a5199420758f9ac07049cf281fce98c`；`fix/cooldown-halfopen-20261220@e576ffb1a7f1e89a24b83147b0315d7deb66eef5` | main=0/beta=0 | 已双含；**无需再合/无需 PR** |
| P0/仅 beta（远端支已删） | `fix/lease-supply-watermark-20261220@c4e8ec124a0fe11e2cbcf0071f836f9a5a82aca4`；`fix/lease-supply-watermark-wiring-20261220@b75415cae0e83fc2dce764d919db6b0dae25b544`；`fix/dash-db-read3-20261220@f004c2c1241d259eaff7f2d35dac203698709d37`；`fix/long-tmpdir-socket-20261220@5f83cd37d8424fa21416891f3543327502ada0a4`；`fix/bridge-lane-notify-mcp-20261220@6e31132274867edeff527b3f2e61296e83806c0f`；`fix/collect-cron-solidify-20261220@9c1db8db98a473477c99a3734103bb7c4c11e766` | main=1/beta=0 | **随 beta 整提**；不单独 cherry-pick |
| 报告/结算（远端支已删） | `fix/merge-bridge-batch-dz-20261220@ce8b122236dc691a920becae78b34feadb5a2383`；`fix/merge-bridge-batch-ea-20261220@c3a3ff859677e7976fde4a00bf2a03e76e245be5`；`fix/merge-bridge-batch-eb-20261220@40d6610ca00462f6b0bde905e9b83ca9425c435a`；`fix/cleanup-bridge36-20261220@a7826e3c8eaa945466891ea909713df4f04773a9` | main=1/beta=0 | 已随 beta；无需单独 PR |
| 代码（远端支已删） | `feat/deploy-manifest-order-20261217@55637e9b7b2fbc1199bc17f5545f070d6082cd6c`（含 `76abd30`） | main=1/beta=0 | 已随 beta EC；随整提 |
| 未合报告支（现存） | `fix/merge-bridge-batch-ec-20261220@784f763096f74631469249c5d97af4e2559b90bb`（父 `442b715`，仅 `reports/merge-bridge-batch-ec-20261220.md`） | main=1/beta=1（beta 是其祖先） | 审计链补合候选；非代码阻塞 |
| 未合代码支（现存，冲突跳过） | `fix/spawn-verdict-table-20261220@604b3053671b42083fa4b2a2fadfc67c58c61682`；`fix/laneq-auto-settle-20261219@cf9fd87f927a37c4c00394d0f926d4deade31e57`；`fix/stale-investigate-comments-20261218@37a57b8bcaad52f163c03774b7b26cb9c5abcae4`；`fix/capmint-placement-v2-20261217@04af980c5ac5f70799780be040465f7ac3bf6f45` | 均 main=1/beta=1 | 不纳入本次整提；rebase/解冲突后另案 PR |
| 未合历史报告支（现存） | `fix/contains-batch-20261220@99990f5c3c061b97aefa3273fd3c82eda0be72cf` | main=1/beta=1 | 纯报告、快照较旧；不阻塞，按治理需要补合 |

## 8. 新问题 / 限制与观察

1. **beta 头漂移（已通知 milestone）**：核验开始 `beta=4ac4ec7`，15:17:47Z EC 批合入 `feat/deploy-manifest-order-20261217` + 7156/7162 报告后变为 `442b715`；main 始终 `d7847e4`。本报告已全部重核 `442b715`，勿引用旧 `4ac4ec7` 作为最终头。
2. **7073 无直接 merge 标题**：`git ls-remote` 无 7073 源支，merge 记录也没有“7073”标题，但 `c4e8ec1`/`9074cb0` 通过 7137 分支祖先（`30d3a13` 第一父）包含在 beta；只按 merge 标题 grep 会误判未合。
3. **EC 结算报告计数偏差**：`reports/merge-bridge-batch-ec-20261220.md`（@784f763）§2 称 feat/deploy-manifest-order “13 文件 +3365 含 deploy/deploy_chain”；实测该支 2 提交（`76abd30`+`55637e9`）为 6 个唯一文件 `+1302`，`deploy/deploy_chain` 11 文件已在 PR#48 的 `0897ee2` 中、不是该支新增。代码本身与祖先成立，但报告计数/文件清单不准确，需审计时更正。
4. **EC 结算报告尚未入 beta**：`fix/merge-bridge-batch-ec-20261220@784f763` 仅比 `442b715` 多一个报告文件，beta/main 均未含；导致 beta 最新 EC 合并缺少对应结算报告在树内（审计链 loose end，不阻塞代码整提）。
5. **未合支冲突状态沿用 EC 报告**：`spawn-verdict-table`（4 冲突）、`laneq-auto-settle`（4）、`stale-investigate-comments`（2）、`capmint-placement-v2`（9）均在 beta/main 外；本报告只核包含关系，不把其标为作废或纳入整提。
6. **partial clone 限制**：`tree:0` promisor clone 上部分旧分支对象懒取回曾遇 broker HTTP 522；后续改用 `ls-tree`/定向 `git show`/显式 refspec 取回，并把最终祖先判定全部置于 `GIT_NO_LAZY_FETCH=1` 之下。`git grep` 对带 pathspec 的大 ref 曾超时，未作为判断依据。
7. **纯报告无冒烟**：本任务未改任何模块代码，故没有真启动/真调用模块冒烟节；§4 中既有测试/冒烟证据来自对应分支报告，非本次新跑。

`BETA-PROMOTE-VERIFY2303-DONE`
