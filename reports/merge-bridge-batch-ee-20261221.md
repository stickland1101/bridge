# Bridge merge lane EE 结算（7183 merge-ED / 7176 cleanup37 / 7177 precheck2；7131 collect-cron 已入 beta）

MERGE-BRIDGE-EE-DONE

- Lane：`fix/merge-bridge-batch-ee-20261221`；Marker：`MERGE-BRIDGE-EE-DONE`
- Repo：`bridge`；隔离目录：`/work/bridge-merge-ee-0018`（独立 clone，未复用共享 checkout）
- 会话临时目录：`/tmp/merge-ee-0018`（`TMPDIR`/构建/冒烟产物）
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker；未匿名直连 github.com，凭据值未入日志/报告）
- 日期：2026-12-20（UTC）；结算时间约 `2026-12-20T16:46:54Z`
- 克隆配方：`git clone --filter=blob:none --no-checkout https://github.com/stickland1101/bridge.git /work/bridge-merge-ee-0018`（insteadOf 生效；未用 `--no-filter`/`--unshallow`/`--find-object`）

## 1. Gate0

| 检查 | 实测 | 判定 |
|---|---|---|
| 落点 | `hostname`=`45735683bf64`；workspace_info control=`hcss-ecs-47d5`、executor root=`/work/bridge`。12 位 hex 主机名本身不作沙箱证明，以下三项正面条件同时成立 | PASS |
| /work | 存在；`/work/bridge` 为 git 仓（`git rev-parse --show-toplevel`=`/work/bridge`） | PASS |
| 磁盘 | `df -h /work`：overlay 108G，avail 107G（>= 20G） | PASS |
| insteadOf | `/tmp/.gitconfig` 含 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` -> broker rewrite；`credential.helper=!cred-git-helper` | PASS |
| 隔离 | 隔离 clone rc=0；会话专属 `/tmp/merge-ee-0018` | PASS |

Gate0 PASS；无 BLOCKED，无绕行 clone。

## 2. beta 头与源支核对（合并前 ls-remote / 逐支祖先核）

合前 `origin/beta`=`0c87e81c577ca18b1a796b906c6f111ab38ce9a2`（ls-remote 实核）。

| 任务/源支 | ls-remote 头 | 相对 beta | 独有内容 | 试合/处置 |
|---|---|---|---|---|
| 7183 `fix/merge-bridge-batch-ed-20261220` | `97c9941ffdb54bef470f62b91787ae9c9fb6b924` | `merge-base --is-ancestor` rc=1（合前非祖先） | 1 文件 `reports/merge-bridge-batch-ed-20261220.md` `+91` | merge-tree rc=0；实际合并 rc=0，**合入** |
| 7176 `fix/cleanup-bridge37-20261220` | `4ad6d2846b62c7c7e3a8588d09c6875b4e9b7db3` | rc=1（合前非祖先；基于 `main` `d7847e4`，main 非 beta 祖先） | 2 文件 `reports/branch-cleanup-bridge37-20261220.{md,tsv}` `+324` | merge-tree rc=0，结果仅上述报告；实际合并 rc=0，**合入** |
| 7177 `fix/merge-source-precheck2-20261220` | `a054ec9b4aa84f3358a16ba6357a43400e73f4bc` | rc=1（合前非祖先；同基于 `main`） | 1 文件 `reports/merge-source-precheck2-20261220.md` `+135` | merge-tree rc=0，结果仅上述报告；实际合并 rc=0，**合入** |
| 7131 `fix/collect-cron-solidify-20261220` | **0 行（源支已删）** | 其 merge `9b3bc6128f2f069a55da172b324c50f83747a88a` 已是 beta 祖先 rc=0；源 tip `5b087b4641298ef02c235a69cdcafb6a4a4c3804` 亦为 beta 祖先 rc=0 | 已在 beta，无独有待合代码 | 不重复合并；其报告 `reports/collect-cron-solidify-20261220.md` 冒烟节 rc=0（`ALL PASS` / `acceptance_rc=0`） |

冲突跳过：无。合后 `git diff --stat origin/beta..HEAD` 仅 4 个报告文件 `+550`，无代码变更。

## 3. 合并与推送（beta 只 push 一次）

```text
git checkout -b fix/merge-bridge-batch-ee-20261221 origin/beta    # 0c87e81
git merge --no-ff ... origin/fix/merge-bridge-batch-ed-20261220
# 5ee86dc  MERGE_7183_RC=0
git merge --no-ff ... origin/fix/cleanup-bridge37-20261220
# 44f0598  MERGE_7176_RC=0
git merge --no-ff ... origin/fix/merge-source-precheck2-20261220
# fef7a97  MERGE_7177_RC=0
git push origin HEAD:beta
# To https://code.stickland.top/.../bridge.git
#    0c87e81..fef7a97  HEAD -> beta
# PUSH_BETA_RC=0
```

推送后自核：`git ls-remote origin refs/heads/beta` = `fef7a9733ce71df9871b3da95489476a7d88c0a2`，与本地 HEAD 一致。beta 仅推送这一次。

## 4. 冒烟（模块 / 确切命令 / 结果原文 / rc）

本批合入内容均为报告（无代码模块变更），按纯报告口径不把 unit/build 当模块冒烟；仍执行全仓构建、关键包测试与真实 CLI 启动作证据。

| 模块 | 确切命令 | 结果原文（脱敏） | rc |
|---|---|---|---|
| 全仓构建 | `go build ./...` | 无错误输出（仅模块下载提示） | 0 |
| 关键包测试 | `go test ./internal/sched ./internal/bridgedb ./internal/dashcollect -count=1` | `ok github.com/stickland1101/bridge/internal/sched 3.618s`；`ok .../internal/bridgedb 3.313s`；`ok .../internal/dashcollect 2.122s` | 0 |
| CLI 真启动 | `go build -o /tmp/merge-ee-0018/bridge ./cmd/bridge && /tmp/merge-ee-0018/bridge --help` | `bridge dev — 通用执行端 / 分流代理`（用法首行正常输出） | 0 |

冒烟三态判定：**PASS**（构建、关键包测试、真实 CLI 启动均 rc=0；无代码模块可做真启动冒烟）。FAIL：无；UNKNOWN：无。

## 5. 源支删除尝试 / 403 清单

| 源支 | 命令 | 结果原文 | rc |
|---|---|---|---|
| `fix/merge-bridge-batch-ed-20261220` | `git push origin --delete ...` | `- [deleted]  fix/merge-bridge-batch-ed-20261220` | 0 |
| `fix/cleanup-bridge37-20261220` | 同上 | `- [deleted]  fix/cleanup-bridge37-20261220` | 0 |
| `fix/merge-source-precheck2-20261220` | 同上 | `- [deleted]  fix/merge-source-precheck2-20261220` | 0 |
| `fix/collect-cron-solidify-20261220` | 未尝试（源支本已不存在） | `git ls-remote origin refs/heads/fix/collect-cron-solidify-20261220` = 0 行 | - |

- 删除后逐支 `git ls-remote` 均 0 行，自核已删。
- 403/删除拒绝清单：**无**。
- 冲突跳过支：无。

## 6. 新问题

无新增阻塞问题。非阻塞观察：首次 `git ls-remote` 遇 broker 502，短重试后恢复 rc=0（未硬等）；本批未复现其他阻塞。
