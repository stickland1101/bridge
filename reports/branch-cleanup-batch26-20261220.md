# CLEANUP26-DONE

- lane: `fix/branch-cleanup-batch26-20261220`
- repo: bridge
- isolated clone: `/tmp/lane-branch-cleanup-batch26-20261220-39715/repo`（唯一后缀 `39715`）
- session tmp: `/tmp/lane-branch-cleanup-batch26-20261220-39715`
- marker: `CLEANUP26-DONE`
- date: 2026-12-19 UTC（分支名窗口 20261220）
- 性质：分支清理盘点/祖先核实/删除尝试/报告。未修改代码模块，未推 `main`/`beta`。

## 1. Gate0

| 检查 | 结果 |
|---|---|
| hostname | `1e488991306d`（12 位 hex，**不单独作为沙箱证据**；非控制面 `hcss-ecs-47d5`） |
| /work | 存在（`test -d /work` -> `work_exists=yes`） |
| /work/bridge checkout | PASS：`git -C /work/bridge rev-parse --is-inside-work-tree` -> `true` |
| remote | PASS：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker，非匿名直连 github.com） |
| insteadOf | PASS：github/cnb 两组 rewrite 均存在（见下） |
| credential.helper | PASS：`!cred-git-helper`（global） |
| disk | PASS：overlay 108G，Avail 102G >= 20G |
| isolation | PASS：clone 位于会话专属 `/tmp/lane-branch-cleanup-batch26-20261220-39715` 且带唯一后缀；未用共享 `/work/bridge` 做删除/写入 |

insteadOf 关键行（不含凭据）：

```text
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
```

结论：Gate0 PASS（无 BLOCKED，零写条件未触发）。

## 2. 凭据

使用本 lane 的 `BRIDGE_CRED_TOKEN`，由 `cred-git-helper` 经 capability broker 注入；`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`（lease id，非凭据）。凭据值不入日志/报告/分支。

## 3. 远端快照

- 初始 `git ls-remote --heads origin`：rc=0，**117 heads**；排序行 sha256 `87fefc049f86d5cbf7dc4fd8382765be1cd9a1833d9d2d77638b7e8ac5fbbcdb`
- `main` = `b2ae06c236b33b5636157762b85b4f2477aec147`
- `beta` = `311553e88641986b78c65cb9f26e58bbf097680a`
- PR refs：**41**（`refs/pull/*/head`，排序行 sha256 `9a251836d5c93a649a4f3de43ec1f1587b4b351da37bb40d1b16d0da752b215a`）
- 删除尝试后复跑 `git ls-remote --heads origin`：rc=0，**117 heads**，sha256 同上，**NO_CHANGE**
- 写报告前最终复核：**117 heads**，sha256 同上，**NO_CHANGE**
- 与 batch25 快照核对：batch25 为 115 heads；本轮新增 2 支（`fix/branch-cleanup-batch25-20261220`、`fix/spawn-canary-20261220-pool-recover-0645`），主线 `main`/`beta` head 未变。
- 网络备注：一次 `ls-remote` 瞬时返回 HTTP 522，重试 1 次即 rc=0；一次显式 heads fetch 遇瞬时 522 后重试 rc=0。所有 tips 与实时快照逐行比对一致。

## 4. 方法

1. 经 `insteadOf` 从 broker 隔离 clone：`git clone https://github.com/stickland1101/bridge.git <隔离目录>/repo`；`rev-parse --is-shallow-repository` -> `false`。
2. `git fetch origin '+refs/heads/*:refs/remotes/origin/*'`，重试后 rc=0；fetched tips 与 `ls-remote` 快照逐行比对：**117/117 TIPS_MATCH=YES**。
3. 祖先判定：对每个 head 执行 `git merge-base --is-ancestor <tip> refs/remotes/origin/main` 与 `... origin/beta`；**rc=0 才算被该主线包含（已合并）**，rc=1/其他一律不作为已合并。
4. 「无独有内容」证明（不依赖提交标题）：取 `main ∪ beta` 历史提交根 tree 集合（`git log --format=%T main beta`，2053 条、1896 个不同 tree）；对每个分支取 `git rev-list <tip> --not main beta` 的独有提交，若其每个提交根 tree 都在该集合中，则该分支每个快照都已存在于主线历史 → 判 `SUPERSEDED`，否则为有独有内容。
5. 保护规则（永不删）：`main`/`beta`；备份名（含 `backup`）；live 名（含 `live`）；`investigate/*` 证据；`fix/branch-cleanup*` 报告证据；集成合并支（名含 `merge`）；`crawl*`；当前在飞窗口（名字含 `20261219`/`20261220`）；tip 命中 `refs/pull/*/head` 的供 PR 支；canary 支（含 `canary`，本轮单独核验）。
6. 删除仅对「未保护 + 已证已合并/已证无独有内容」的分支执行：`git push origin --delete <b>`（绝不 force），每支只尝试一次；403 记录后**本轮不重试**。

## 5. 结果

- 当前 heads：**117** = `main`/`beta` 2 + `fix/*` 102 + `feat/*` 7 + `investigate/*` 6。
- 状态统计：`PERMANENT` 2、`MERGED` 1、`SUPERSEDED` 3、`UNPROVEN` 111。
- 非主线已证祖先（MERGED）：**1**
  - `fix/merge-bridge-batch-cp2-20261220` = `ff96102c033f633c031746949ae31f695aba20eb`（对 main/beta 均 rc=0；受 `integration-merge;inflight-window` 保护，**不删**）。
- 被取代且确认无独有内容（SUPERSEDED，未保护）：**3**
  - `fix/cred-beta-push-retest-probe-20261218` = `a24d8279e9212119efff428c23e1c48ef28d6c60`（独有提交 1，未覆盖 tree 0）
  - `fix/cred-deploy-retest-20261217` = `0cd704050381fe6fe0053eecf6d52e72d78dd869`（独有提交 1，未覆盖 tree 0）
  - `fix/emptyws-writecheck-20261218` = `a0376d27ee3f973512f3eae9db74f182ea1e24fd`（独有提交 1，未覆盖 tree 0）
- **删除尝试：3；删除成功：0；403：3**（逐支一次，本轮未重试）。
- 保留不明/未证祖先：**111**（未保护 78 个 + 受保护 33 个）。受保护分支总数 36（含 main/beta；非主线 34）。
- 保护保留（按原因计，可重叠）：inflight-window 21、integration-merge 9、canary-verify 6、investigate-evidence 6、live 3、permanent-mainline 2、cleanup-report-evidence 2、pr-head 1、backup 1。
- 保护点名：`fix/capability-binding-live-20261216` tip 命中 `refs/pull/16/head`；`fix/branch-cleanup-batch19-20261220` 为敏感配置点名支，证据保留不删。

### 403 清单（原文，脱敏）

三支返回相同 stderr（每支 `git push origin --delete <b>`，rc=1）：

```text
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
Everything up-to-date
```

- `fix/cred-beta-push-retest-probe-20261218`：403，未重试（仍存在，tip 不变）
- `fix/cred-deploy-retest-20261217`：403，未重试（仍存在，tip 不变）
- `fix/emptyws-writecheck-20261218`：403，未重试（仍存在，tip 不变）

### Canary 支核验

- 分支：`fix/spawn-canary-20261220-pool-recover-0645`
- tip：`6c1358356052fa1d2499379b82afc2beddd8b117`，与 `ls-remote` 一致
- 父提交：`b2ae06c236b33b5636157762b85b4f2477aec147`（= 当前 `main`）
- 祖先核实：`anc_main rc=1`、`anc_beta rc=1`（**未合入 main/beta**）
- 独有提交：1（`report: spawn canary pool-recover-0645`），仅新增 `reports/spawn-canary-20261220-pool-recover-0645.md`；独有未覆盖 tree 1
- PR head：否
- 保护原因：`inflight-window;canary-verify`（分支名含 20261220）
- 判定：**UNPROVEN → 保留，不删、不重复合入**。其报告记录 pool-recover-0645 的 clone/push/ls-remote smoke 通过（本 lane 只读核验分支存在、tip 与报告提交）。

明细见 `reports/branch-cleanup-batch26-20261220.tsv`（117 行数据 + 表头；列：branch/tip/anc_main/anc_beta/ahead_main/ahead_beta/pr_head/protection/status/n_unique/n_uncovered；`anc_*` 为该分支 tip 相对 base 的 `merge-base --is-ancestor` 返回码，`0`=祖先/已合并）。

## 6. 新问题

无新增持续问题。已知问题延续：分支删除被 broker/远端以 HTTP 403 拒绝（本轮 3/3），已按任务要求逐支一次、列清单且不重试。另见瞬时网络 522（一次 ls-remote / 一次 heads fetch），重试后恢复（rc=0），快照 NO_CHANGE，未影响判定。

## 7. 冒烟

纯报告/盘点任务，未修改代码模块，无代码启动/接口改动，**纯文档无模块冒烟**（不将 unit/build/vet 冒充冒烟）。实际执行的相关远端 CLI 调用如下：

```text
$ hostname
1e488991306d
$ git -C /work/bridge rev-parse --is-inside-work-tree
true
$ git -C /work/bridge remote get-url origin
https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
$ git ls-remote --heads origin
rc=0  heads=117  sha256=87fefc049f86d5cbf7dc4fd8382765be1cd9a1833d9d2d77638b7e8ac5fbbcdb
$ git ls-remote origin 'refs/pull/*/head'
rc=0  pr_refs=41  sha256=9a251836d5c93a649a4f3de43ec1f1587b4b351da37bb40d1b16d0da752b215a
$ git fetch origin '+refs/heads/*:refs/remotes/origin/*'
rc=0  (retry after transient 522)
```

删除尝试真实输出（rc=1，逐支一次）：

```text
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
Everything up-to-date
```

报告分支推送后自核（报告无法自包含其提交后的 SHA）：

```text
$ git ls-remote origin refs/heads/fix/branch-cleanup-batch26-20261220
（head 见 lane_notify done 摘要）
```
