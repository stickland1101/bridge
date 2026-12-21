# CLEANUP22-DONE

- lane: `fix/branch-cleanup-batch22-20261220`
- repo: bridge
- isolated clone: `/work/bridge-cl22-20261219T175047Z-33139`（唯一后缀 `cl22-20261219T175047Z-33139`）
- session tmp: `/tmp/.pi/agent/sessions/tmp/cl22-20261219T175047Z-33139`
- marker: `CLEANUP22-DONE`
- date: 2026-12-19 UTC（分支名窗口 20261220）
- 性质：分支清理核对/报告。未修改代码模块，未推 `main`/`beta`，未删除任何分支。

## 1. Gate0

| 检查 | 结果 |
|---|---|
| lease host | PASS：`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`（lease id，非凭据）；hostname `60dcc9055a6f` 是 12 位 hex，**不单独作为沙箱证据** |
| /work | 存在 |
| /work/bridge checkout | PASS：`git -C /work/bridge rev-parse --is-inside-work-tree` -> `true` |
| remote | 原始 URL `https://github.com/stickland1101/bridge.git`；经 `insteadOf` 指向 `https://code.stickland.top/v1/cred/v1/git/git/github/` broker |
| insteadOf | PASS：github/cnb 两组 rewrite 均存在（见下） |
| disk | overlay 108G，Avail 104G >= 20G |
| isolation | clone 带唯一后缀；会话专属 `/tmp` 子目录；未使用共享 checkout |

insteadOf 关键行（不含凭据）：

```text
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
```

结论：Gate0 PASS。

## 2. 凭据

使用本 lane 的 `BRIDGE_CRED_TOKEN`，由 `cred-git-helper` 经 capability broker 注入；凭据值不入日志/报告。本 lane 只操作 bridge 仓库。

## 3. 远端快照与 cleanup21 去重

- `git ls-remote --heads origin`：rc=0，**110 heads**。
- heads 排序 sha256：`c92c0894779e921dca3d7c2e1c0487d8ddd82eda225e7c216397b4d13c88fd12`
- `main` = `d8dbf4c3f18d4af72b8efc6891c56318ec0991ac`（与 cleanup21 相同）
- `beta` = `2282616af99e666c7e880562d0d7ac147ebb43ce`
- PR refs：**40**，sha256 `1ef1ba447b81aead7e4b373a72d058a7d8a0704894afd070d38d5786458a2525`
- 写报告前复跑 `ls-remote --heads`：与初始快照 **NO_CHANGE**。
- 推送后复核（本报告分支已在远端）：**110 heads**；并发变化（非本 lane）：`beta` `2282616` -> `c55223f`（fast-forward），`fix/branch-cleanup-batch21-20261220` 与 `fix/merge-bridge-batch-cl-20261220` 被删，新增 `fix/merge-bridge-batch-cn-20261220`。`fetch --prune` 后重跑祖先核：非主线已证祖先仍为 **0**；`main` 不变。
- 与 cleanup21（`fix/branch-cleanup-batch21-20261220`，post-push 110-head 报告，tip `9e4c884`）核对：
  - 同名 tip 变化：`beta` `0000f96` -> `2282616`；cleanup21 自己的报告分支 `dfe2aef` -> `9e4c884`（其 post-push 提交）。
  - 新增：`fix/merge-bridge-batch-cm-20261220`；消失：`fix/merge-bridge-batch-ck2-20261220`（并发 lane 行为）。
  - cleanup21 已删/已核的分支在当前快照中不存在，**无可重复删除项**；本轮按实时快照重新核验，不猜旧名单。

## 4. 方法

1. 从 broker 经 `insteadOf` 隔离 clone：`--filter=blob:none --no-checkout`；`git rev-parse --is-shallow-repository` -> `false`。未用 `--no-filter`/`--unshallow`/`--find-object`。
2. `git fetch origin '+refs/heads/*:refs/remotes/origin/*'`，rc=0；fetched tips 与 `ls-remote` 快照逐行比对一致。
3. 对每个 head 执行 `git merge-base --is-ancestor <tip> origin/main` 与 `... origin/beta`；**rc=0 才算已合并**，rc=1/其他一律保留。
4. 保护规则（保守）：`main`/`beta`；`crawl*`/`backup*`/`live*`；`investigate/*`；`branch-cleanup*`（清理报告证据）；`merge-*` 与 `*/merge-*`（集成合并）；名字含 `20261219`/`20261220` 的在飞窗口；tip 命中 `refs/pull/*/head` 的 PR-serving 分支。
5. 只有“已证祖先 + 未保护 + `fix/*`”才进入删除尝试。

## 5. 结果

- 当前 heads：**110** = `main`/`beta` 2 + `fix/*` 95 + `feat/*` 7 + `investigate/*` 6。
- 非主线已证祖先：**0**（108 个非主线 head 对 main/beta 均为 rc=1）。
- 删除候选：**0**。
- **本 lane 删除：0**；**删除尝试：0**；**删除 403：0**（无候选，未发 `push --delete`）。
- 保护保留：**25**（按原因计：inflight-window 14、investigate 6、integration-merge 4、live/backup 3、permanent-mainline 2、cleanup-report-evidence 2、pr-head 1；原因可重叠）。
- 未证祖先而保留：**85** 个未保护分支（不猜删）。
- 本 lane 唯一远端写入：自己的报告分支。

明细见 `reports/branch-cleanup-batch22-20261220.tsv`（110 行数据 + 表头，列：branch/tip/anc_main_rc/anc_beta_rc/pr_head/protection；anc rc=0 表示祖先=已合并）。

## 6. 新问题

无。

## 7. 冒烟

纯报告任务，未改代码模块，不声称 unit/build 为冒烟；真跑相关只读 CLI（bridge remote refs）：

```text
$ git -C /work/bridge ls-remote --heads origin
rc=0  heads=110
（复跑一次：rc=0  heads=110  NO_CHANGE）

$ git -C /work/bridge ls-remote origin 'refs/pull/*/head'
rc=0  pr_refs=40
```

推送后自核（报告无法自包含其提交后的 SHA）：

```text
$ git ls-remote origin refs/heads/fix/branch-cleanup-batch22-20261220
（head 见 lane_notify done 摘要）
```
