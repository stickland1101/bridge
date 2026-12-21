# Bridge merge lane EF 结算（7191 merge-EE 报告 / 7198 contains-unknown / 7131 collect-cron 已入 beta）

MERGE-BRIDGE-EF-DONE

- Lane：`fix/merge-bridge-batch-ef-20261221`；Marker：`MERGE-BRIDGE-EF-DONE`
- Repo：`bridge`；隔离目录：`/work/bridge-merge-ef-0048`（唯一后缀 `0048`，独立 clone，未复用共享 checkout）
- 会话临时目录：`/tmp/bridge-merge-ef-0048.Jl67xM`（`TMPDIR`/构建/冒烟产物）
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经既有 insteadOf broker rewrite；未匿名直连 github.com，凭据值未入日志/报告）
- 日期：2026-12-20（UTC）
- 克隆配方：先核 `/work/bridge` 的 remote 与 `git config --get-regexp insteadOf`，再执行 `git clone --no-checkout https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git /work/bridge-merge-ef-0048`；未使用 `--no-filter`/`--unshallow`/`--find-object`。

## 1. Gate0

| 检查 | 实测 | 判定 |
|---|---|---|
| 落租约宿主 | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；`BRIDGE_CRED_URL=https://code.stickland.top/v1/cred`；`hostname=e72030ed32f3`（12 位 hex 仅记录，不单独作沙箱证明） | PASS（配合下列正面条件） |
| /work | `/work` 存在；`/work/bridge` 为 git 仓（`git rev-parse --show-toplevel`=`/work/bridge`） | PASS |
| 磁盘 | `df -h /work`：overlay 108G，Avail 107G（`>=20G`） | PASS |
| insteadOf | `/tmp/.gitconfig`：`https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` -> `code.stickland.top` broker；`credential.helper=!cred-git-helper` | PASS |
| 隔离 | 隔离 clone rc=0；会话专属 `/tmp/bridge-merge-ef-0048.Jl67xM` | PASS |

Gate0 PASS；无 BLOCKED，无绕行 clone。

## 2. beta 头与源支核对（合并前 ls-remote / 祖先 / 冒烟节）

合前 `git ls-remote origin refs/heads/beta`：

```text
fef7a9733ce71df9871b3da95489476a7d88c0a2	refs/heads/beta
LS_REMOTE_BETA_RC=0
```

任务号到分支的定位：`7191`=本批 merge-EE 报告支 `fix/merge-bridge-batch-ee-20261221`；`7198`=contains 支 `fix/contains-unknown-5800-6162-20261221`（其报告称 `fix/contains-batch-20261220` 为 7072 报告支，故 7198 不取后者）；`7131`=collect-cron（EE 报告记录该号对应 `fix/collect-cron-solidify-20261220`，源支已删）。

| 任务/源支 | ls-remote 头 | 相对 beta | 独有内容（`beta...src`） | 冒烟节 | 试合/处置 |
|---|---|---|---|---|---|
| 7191 `fix/merge-bridge-batch-ee-20261221` | `23d3e2cca913cd9539a9f20e7ec4a89c0a8f350c` | 父=`fef7a97`；`merge-base --is-ancestor` rc=1（合前非祖先） | 1 文件 +82：仅 `reports/merge-bridge-batch-ee-20261221.md` | 有（EE 结算：构建/关键包测试/CLI 均 rc=0） | `git merge-tree --write-tree` rc=0（tree `940bac7`）；fast-forward 合入 |
| 7198 `fix/contains-unknown-5800-6162-20261221` | `3b0ed235d98bdcd0fdc8bc9e643502921ee90d38` | 父=`d7847e4`；`merge-base --is-ancestor` rc=1（合前非祖先） | 1 文件 +149：仅 `reports/contains-unknown-5800-6162-20261221.md` | 已结算（Marker `CONTAINS-UNKNOWN-DONE`）；纯调查报告，报告 §6 有真跑相关 CLI 记录 | `git merge-tree --write-tree` rc=0（tree `0857794`）；merge commit 合入 |
| 7131 `fix/collect-cron-solidify-20261220` | 0 行（源支已删，`LS_REMOTE_COLLECT_RC=0 lines=0`） | merge `9b3bc61` 已是 beta 祖先 rc=0；tip `5b087b4` 亦为 beta 祖先 rc=0 | 无（已在 beta） | 既有报告 `reports/collect-cron-solidify-20261220.md` 已在 beta | **no-op**，不重复合并，入清理清单（源支本已不存在） |

冲突跳过：无。

## 3. 合并与推送（beta 只 push 一次）

```text
git checkout -B fix/merge-bridge-batch-ef-20261221 origin/beta    # fef7a97
git merge --ff-only --no-edit origin/fix/merge-bridge-batch-ee-20261221
# Updating fef7a97..23d3e2c
# Fast-forward
#  reports/merge-bridge-batch-ee-20261221.md | 82 +++++++++++++++++++++++++++++++
# MERGE_EE_RC=0
git merge --no-ff --no-edit origin/fix/contains-unknown-5800-6162-20261221
# Merge made by the 'ort' strategy.
#  reports/contains-unknown-5800-6162-20261221.md | 149 +++++++++++++++++++++++++
# MERGE_CONTAINS_RC=0
git ls-remote origin refs/heads/beta                                # fef7a97（推前复核）
git push origin HEAD:beta
# To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
#    fef7a97..11e7dd6  HEAD -> beta
# PUSH_BETA_RC=0
git ls-remote origin refs/heads/beta
# 11e7dd66b56896539fd81d601063745f73dcdcb3	refs/heads/beta
# POST_LS_REMOTE_RC=0
```

推送后自核：远端 beta=`11e7dd66b56896539fd81d601063745f73dcdcb3`，与本地 HEAD 一致。beta 仅推送这一次。合后相对旧 beta 只增 2 个报告文件（`+231`），无代码变更：

```text
 reports/contains-unknown-5800-6162-20261221.md | 149 +++++++++++++++++++++++++
 reports/merge-bridge-batch-ee-20261221.md      |  82 ++++++++++++++
 2 files changed, 231 insertions(+)
```

## 4. 冒烟（模块 / 确切命令 / 结果原文 / rc）

本批合入内容均为报告（无代码模块变更），按纯报告口径不把 unit/build 当模块冒烟；仍执行全仓构建、关键包测试与真实 CLI 启动作证据。

| 模块 | 确切命令 | 结果原文（脱敏） | rc |
|---|---|---|---|
| 全仓构建 | `go build ./...` | 无错误输出（仅依赖下载提示） | 0 |
| 关键包测试 | `go test ./internal/sched ./internal/bridgedb ./internal/dashcollect -count=1` | `ok  github.com/stickland1101/bridge/internal/sched 3.623s`；`ok  github.com/stickland1101/bridge/internal/bridgedb 3.245s`；`ok  github.com/stickland1101/bridge/internal/dashcollect 2.054s` | 0 |
| CLI 真启动 | `go build -o /tmp/bridge-merge-ef-0048.Jl67xM/bridge ./cmd/bridge && /tmp/bridge-merge-ef-0048.Jl67xM/bridge --help` | `bridge dev — 通用执行端 / 分流代理`（用法首行正常输出） | 0（build/help 均 0） |

冒烟三态判定：**PASS**（构建、关键包测试、真实 CLI 启动均 rc=0；无代码模块可做真启动冒烟）。FAIL：无；UNKNOWN：无。

## 5. 源支删除尝试 / 403 清单

| 源支 | 命令 | 结果原文 | rc |
|---|---|---|---|
| `fix/merge-bridge-batch-ee-20261221` | `git push origin --delete fix/merge-bridge-batch-ee-20261221` | `- [deleted]         fix/merge-bridge-batch-ee-20261221` | 0 |
| `fix/contains-unknown-5800-6162-20261221` | `git push origin --delete fix/contains-unknown-5800-6162-20261221` | `- [deleted]         fix/contains-unknown-5800-6162-20261221` | 0 |
| `fix/collect-cron-solidify-20261220` | 未尝试（源支本已不存在） | `git ls-remote origin refs/heads/fix/collect-cron-solidify-20261220` = 0 行 | - |

- 删除后 `git ls-remote` 两支均 0 行，自核已删。
- 403/删除拒绝清单：**无**。
- `main`/`beta` 未删；冲突跳过支：无。

## 6. 新问题

无新增阻塞问题；本批未遇 broker 520/502 重试。
