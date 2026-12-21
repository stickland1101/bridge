# 分支清理 CLEANUP32 结算（20261220）

- lane: `fix/branch-cleanup32-20261220`
- repo: bridge
- 隔离 clone: `/work/bridge-cleanup32-1548`（唯一后缀 `cleanup32-1548`）
- 会话专属 tmp: `/tmp/cleanup32-1548`
- marker: `CLEANUP32-DONE`
- date: 2026-12-20 UTC
- 性质：纯报告/核对 lane。未修改代码模块；未推 `main`/`beta`；未删除任何分支。

## 1. Gate0

| 检查 | 结果 |
|---|---|
| lease host | PASS：hostname `f712afba7f15`。12 位 hex 主机名**不单独作为沙箱证据**，仅作环境记录 |
| /work | 存在 |
| /work/bridge checkout | PASS：`git -C /work/bridge rev-parse --show-toplevel` -> `/work/bridge` |
| remote | PASS：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` |
| insteadOf | PASS：github/cnb 两组 rewrite 均存在（见下） |
| disk | PASS：overlay 108G，Avail 102G >= 20G |
| isolation | PASS：clone 带唯一后缀；会话专属 `/tmp` 子目录；未使用共享 checkout |

insteadOf 关键行（不含凭据）：

```text
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
```

结论：Gate0 PASS。

## 2. 凭据

使用本 lane 的 `BRIDGE_CRED_TOKEN`，由 `cred-git-helper` 经 capability broker 注入。凭据值不入日志/报告。

## 3. 快照与方法

- `git ls-remote --heads origin`（2026-12-20T08:20Z）：**119 heads**；排序后 sha256 `591a1e394dae8866ee580bdcd9b253bbb0254f663caa1d715fec270369506d40`。
- `main` = `426434bc2fdb547e970fec41e57c817d85afdb2d`
- `beta` = `2d318752546ec63eb2d3b628e3cf2aba18bd3168`
- `refs/pull/*`：42 refs。其中 PR head 对应的 head 分支：`fix/capability-binding-live-20261216`（`eba7d64`）。
- 写报告前复跑 `ls-remote --heads`（08:23:51Z）：与 08:20 快照 **NO_CHANGE**。
- 隔离 clone 直接来自 broker：`git clone --filter=blob:none --no-checkout <broker> /work/bridge-cleanup32-1548`；`git rev-parse --is-shallow-repository` -> `false`。未用 `--no-filter` / `--unshallow` / `--find-object`，未做 promisor 懒取全量比对。
- 祖先判定：`git merge-base --is-ancestor <tip> origin/main` 与 `... origin/beta`（119 分支 x 2）。无 stderr 错误。
- 并发观测：08:05 至 08:20 之间 `beta` 移动，4 个 head 消失、1 个新增（非本 lane）。本报告以 08:20 快照 + 08:23 复跑为准，属时点审计。

## 4. 分类（119 heads）

| 分类 | 数量 |
|---|---|
| 已合未删 merged-not-deleted | **0** |
| 保护 protected | **39** |
| 被取代 superseded | **5** |
| 冲突 conflict（路径重叠启发式） | **47**（38 high / 9 medium） |
| 未合有价值 unmerged-valuable | **28** |
| 报告已入账 report-booked | **107 / 119**（12 个新分支未见于既有报告） |

逐分支明细（tip、祖先 rc、PR、保护原因、冲突风险、是否已入账）见 `reports/branch-cleanup32-20261220.tsv`。

保护 reasons 汇总（可重叠）：`permanent-mainline` 2、`pr-head` 1、`live` 3、`live-backup` 4、`backup` 1、`investigate` 8、`integration-merge` 9、`inflight-window` 18、`canary-inflight` 7、`cleanup-report-evidence` 1。

被取代（tip 是另一分支的祖先）：

- `fix/bridge-beta-promote-preflight-20261218` <- `fix/bridge-beta-promote-preflight2-20261218`
- `fix/cred-install-rewrite-20261218-rebased-beta` <- `fix/cred-relay-rebase-beta-20261218`
- `fix/double-heartbeat-v4-20261216` <- `fix/double-heartbeat-v5-20261216`
- `fix/lane-hibernate-wake-v2-20261216` <- `fix/lane-hibernate-wake-v4-20261216`
- `fix/lane-hibernate-wake-v3-20261216` <- `fix/lane-hibernate-wake-v4-20261216`

冲突列为 tree 级路径交集启发式（merge-base 两侧 changed paths），**不是**真实 merge 试跑；blob 未取回，未据此删除任何分支。

未见于既有报告的 12 个分支（新入账）：

`fix/laneq-shadow-wiring-20261220`, `fix/merge-bridge-batch-cr-20261220`, `fix/merge-bridge-batch-cs-20261220`, `fix/merge-bridge-batch-cv-20261220`, `fix/merge-bridge-batch-di-20261220`, `fix/merge-bridge-batch-dn-20261220`, `fix/relay-entrypoint-perm-test-20261218-rebased-beta`, `fix/spawn-canary-20261220-0402`, `fix/spawn-canary-20261220-0452`, `fix/spawn-canary-20261220-pool-recover-0645`, `fix/spawn-canary-20261220-poolrecover-1110`, `fix/unicom-codeg-auto-20261220`

## 5. 删除尝试

- 可删候选（已证祖先且非保护）：**0**。
- 因此本轮**未执行删除命令**：无 403、无重试、无额度消耗。
- 历史 403 仍如实保留在 `reports/branch-cleanup-batch20-20261220.md`；本轮无重复尝试。
- 未删除任何分支；没有因本 lane 产生的 ref 变化。孤儿/不明项一律不盲删。

## 6. 冒烟

纯报告支，**无功能冒烟**；未把 unit/build 冒充冒烟。真实 CLI 证据：

- `git ls-remote --heads origin | wc -l` -> `119`，rc=0
- `git rev-parse --is-shallow-repository` -> `false`，rc=0
- 祖先扫描（119 分支 x main/beta）：每条 rc 为 0/1，stderr 共 0 行，无 error
- 本 lane 未修改代码模块，无模块冒烟可跑

## 7. 新问题

无。

## 8. 推送后自核

见同分支后续提交 `reports/branch-cleanup32-20261220.postpush.txt`：`git ls-remote --heads origin refs/heads/fix/branch-cleanup32-20261220` 的 head 与本地 `HEAD` 相等。

`CLEANUP32-DONE`
