# CLEANUP24C-DONE

- lane: `fix/branch-cleanup-batch24c-20261220`
- repo: bridge
- isolated clone: `/work/bridge-cl24c-cl24c-20261219T214315Z-214409`（唯一后缀 `cl24c-20261219T214315Z-214409`）
- session tmp: `/tmp/.pi/agent/sessions/tmp/cl24c-20261219T214315Z-214409`
- marker: `CLEANUP24C-DONE`
- date: 2026-12-19T21:43Z UTC（分支名窗口 20261220）
- 性质：分支清理核对/报告。未修改代码模块，未推 `main`/`beta`，未删除任何分支。

## 1. Gate0

| 检查 | 结果 |
|---|---|
| lease host | PASS：`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`（lease id，非凭据）；hostname `ef216e68a7f1` 是 12 位 hex，**不单独作为沙箱证据** |
| /work | 存在 |
| /work/bridge checkout | PASS：`git -C /work/bridge rev-parse --is-inside-work-tree` -> `true` |
| remote | PASS：`origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker，非匿名直连 github.com） |
| insteadOf | PASS：github/cnb 两组 rewrite 均存在（见下） |
| disk | PASS：overlay 108G，Avail 103G >= 20G |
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

使用本 lane 的 `BRIDGE_CRED_TOKEN`，由 `cred-git-helper` 经 capability broker 注入；凭据值不入日志/报告。本 lane 只操作 bridge 仓库。

## 3. 远端快照与 cleanup23 去重

- `git ls-remote --heads origin`：rc=0，**118 heads**；排序后 sha256 `b175750a90c3ea9f3f7690c8ce59542569400b8ffcb0edba116d27386aabfae9`
- `main` = `b2ae06c236b33b5636157762b85b4f2477aec147`
- `beta` = `2ad9ed70b22a77f801f674aba8fe9bbbcc5a9781`
- PR refs：**41**；排序后 sha256 `9a251836d5c93a649a4f3de43ec1f1587b4b351da37bb40d1b16d0da752b215a`
- 写报告前复跑 `ls-remote --heads`：与初始快照 **NO_CHANGE**。
- 与 cleanup23（`fix/branch-cleanup-batch23-20261220`，TSV 110-head 快照；其报告 post-push 为 112 heads）核对：
  - 主线变化：`main` `d8dbf4c` -> `b2ae06c`；`beta` `dd277fa` -> `2ad9ed7`。
  - 新增（10）：`fix/disk-rootcause-followup-20261220`、`fix/merge-bridge-batch-cp2-20261220`、`fix/merge-bridge-batch-cr-20261220`、`fix/merge-bridge-batch-cs-20261220`、`fix/merge-bridge-batch-ct-20261220`、`fix/merge-bridge-batch-cu-20261220`、`fix/relay-detach-semantic-reopen-20261220`、`fix/spawn-canary-20261220-0402`、`fix/spawn-canary-20261220-0452`、`fix/zombie6245-supersede-audit-20261220`。
  - 消失（2）：`fix/branch-cleanup-batch22-20261220`、`fix/merge-bridge-batch-cn-20261220`（并发 lane 行为；不猜旧名单）。
  - cleanup22/23 自己的报告分支在当前快照中不存在，**无可重复删除项**；本轮按实时快照重新核验。

## 4. 方法

1. 从 broker 经 `insteadOf` 隔离 clone：`--filter=blob:none --no-checkout`；`git rev-parse --is-shallow-repository` -> `false`。未用 `--no-filter`/`--unshallow`/`--find-object`。
2. `git fetch origin '+refs/heads/*:refs/remotes/origin/*'`，rc=0；fetched tips 与 `ls-remote` 快照逐行比对一致（118/118）。
3. 对每个 head 执行 `git merge-base --is-ancestor <tip> origin/main` 与 `... origin/beta`；**rc=0 才算已合并**，rc=1/其他一律保留。
4. 保护规则（保守）：`main`/`beta`；名字含 `crawl`/`backup`/`live`；`investigate/*`；名字含 `merge`（集成合并）；名字含 `branch-cleanup`（清理报告证据）；名字含 `20261219`/`20261220` 的在飞窗口；tip 命中 `refs/pull/*/head` 的 PR-serving 分支。
5. 只有“已证祖先 + 未保护 + `fix/*`”才进入删除尝试。

## 5. 结果

- 当前 heads：**118** = `main`/`beta` 2 + `fix/*` 103 + `feat/*` 7 + `investigate/*` 6。
- 非主线已证祖先：**1**（`fix/merge-bridge-batch-cp2-20261220`，对 main/beta 均 rc=0；受 integration-merge + inflight-window 保护）。
- 删除候选：**0**。
- **本 lane 删除：0**；**删除尝试：0**；**删除 403：0**（无候选，未发 `push --delete`）。
- 403 清单：**无**。
- 保护保留：**35**（按原因计，可重叠：inflight-window 22、integration-merge 9、investigate 6、live-backup 4、permanent-mainline 2、pr-head 1、sensitive-6752 1、cleanup-report-evidence 1）。
- 未证祖先而保留：**83** 个未保护分支（不猜删）。
- 6752 点名：`fix/branch-cleanup-batch19-20261220`（tip `039a4a7d878c3c7d57182c7f5cd9becfc1ebf1b3`）带敏感配置未清，**不合不删，只点名**。
- PR-serving 点名：`fix/capability-binding-live-20261216`（tip 命中 PR head）。
- 本 lane 唯一远端写入：自己的报告分支。

明细见 `reports/branch-cleanup-batch24c-20261220.tsv`（118 行数据 + 表头，列：branch/tip/anc_main_rc/anc_beta_rc/pr_head/protection；anc rc=0 表示祖先=已合并）。

## 6. 新问题

无。

## 7. 冒烟

纯报告任务，未改代码模块，不声称 unit/build 为冒烟；真跑相关只读 CLI（bridge remote refs）：

```text
$ git -C /work/bridge ls-remote --heads origin
rc=0  heads=118
（隔离 clone 复跑：rc=0  heads=118  NO_CHANGE）

$ git -C /work/bridge ls-remote origin 'refs/pull/*/head'
rc=0  pr_refs=41
```

推送后自核（报告无法自包含其提交后的 SHA）：

```text
$ git ls-remote origin refs/heads/fix/branch-cleanup-batch24c-20261220
（head 见 lane_notify done 摘要）
```
