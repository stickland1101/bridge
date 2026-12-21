MERGE-BRIDGE-CG-DONE

# Bridge Merge Batch CG Settlement Report

- 日期：2026-12-19（UTC）
- lane：`fix/merge-bridge-batch-cg-20261219`
- Marker：`MERGE-BRIDGE-CG-DONE`
- 隔离目录：`/work/bridge-cg-20261219153942-11173`（唯一后缀 `20261219153942-11173`）
- 会话临时目录：`/tmp/.pi/agent/sessions/tmp/merge-cg-20261219153942-11173`
- 目标：核对 6703 `fix/merge-bridge-batch-cf-20261219` 与 6720 `fix/lease-priority-survey-20261219` 的结算分支头/冒烟节，逐支祖先核后合入 `beta`，仅 push `beta` 一次；不推 `main`
- 保护：`main`、`beta` 不被删除；只推本 lane 自己的报告支与本次 `beta` 合并

## 0. Gate0（唯一后缀隔离目录，非共享 checkout）

| 项 | 结果 |
|---|---|
| hostname | `bad7336b840d`（12 位 hex，仅记录，不单独作为沙箱/物理宿主证明） |
| `/work` 存在 | PASS |
| `/work/bridge` | PASS：git 工作树（`git -C /work/bridge rev-parse --show-toplevel` -> `/work/bridge`） |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker，非匿名 github） |
| insteadOf | PASS：`https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`、`git@github.com:`；cnb 同形 |
| 磁盘 | PASS：`overlay 108G`，可用 `107G`（>=20G） |
| 隔离 | PASS：clone 目录唯一后缀；session `/tmp` 子目录独立；未在 `/work/bridge` 共享 checkout 内合并 |

克隆配方：先查 `/work/bridge` 的 remote 与 `git config --get-regexp insteadOf`，两者均已就绪；再经 broker URL `git clone https://github.com/stickland1101/bridge.git /work/bridge-cg-20261219153942-11173`（insteadOf 落到 `code.stickland.top` broker）。未匿名直连 github.com，无需手动补 rewrite。凭据由 capability broker 提供，不入日志/报告。

## 1. 合前核对（逐支祖先核）

| 支 | 远端头 (ls-remote) | 对 beta 祖先 | 独有提交 | merge-tree 预判 | 结算/冒烟节核对 |
|---|---|---|---|---|---|
| `fix/merge-bridge-batch-cf-20261219`（6703） | `148fb6603a058879442d4162106f5c9a1f79fbaf` | YES（头与 `beta` 同点） | 0 | no-op（无待合内容） | 未发现独立 `MERGE-BRIDGE-CF` 报告/marker；因头等于 `beta`、无独有提交，无待合内容，不阻塞 |
| `fix/lease-priority-survey-20261219`（6720） | `77e325492da05e14d789b3e6628d6b13ad1fd8ce` | NO（`beta` 已前进） | 1：`77e3254 docs: survey lease priority scheduling and acceptance draft` | rc=0，tree `2a7fdc4dd063279586018f9276ae9b38756590dd`，无冲突 | PASS：报告含真实 probe 原文、RC 与验收草稿预期失败节；完成定义要求 `LEASE-PRIORITY-SURVEY-DONE`，本支文件内仅在边界声明中引用该 marker |

合前 `beta` 头：`148fb6603a058879442d4162106f5c9a1f79fbaf`（ls-remote 与本地一致）。

## 2. 合入执行（基线 `148fb66`）

| step | branch | merge commit | message | 冲突 |
|---|---|---|---|---|
| 1 | `fix/merge-bridge-batch-cf-20261219` | 无（Already up to date） | 不产生合并提交 | 无 |
| 2 | `fix/lease-priority-survey-20261219` | `febb07a` | `merge(beta): batch CG 6720 fix/lease-priority-survey-20261219 (MERGE-BRIDGE-CG)` | 无（ort，2 文件 +418 行） |

- 冲突跳过：无。
- **beta 新头**：`febb07a3468fa3a2e53acca676675f110266f853`

## 3. 合后冒烟（最终头 `febb07a`，真构建/关键包测试 + 真启动）

本批 6703 为 no-op，6720 只新增 `reports/` 与 `scripts/` 验收草稿，未修改 Go 代码模块；仍对关键路径真跑。

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 无错误输出，`BUILD_RC=0` | PASS |
| 关键包测试 | `go test ./internal/sched ./internal/router ./internal/preflight ./internal/dash ./cmd/bridge -run 'Priority\|Routing\|Order\|Tier\|Settings\|Overflow' -count=1` | `ok .../internal/sched 0.613s`；`ok .../internal/router 0.073s`；`ok .../internal/preflight 0.747s`；`ok .../internal/dash 0.433s`；`ok .../cmd/bridge 0.098s`；`TEST_RC=0` | PASS |
| 验收脚本语法 | `bash -n scripts/acceptance-lease-priority-20261219.sh` | `BASH_N_RC=0` | PASS |
| 验收草稿真跑（预期失败） | `bash scripts/acceptance-lease-priority-20261219.sh` | `ACCEPT_RC=1`；`SUMMARY pass=2 fail=5`；真实启动 dash 并请求 `/api/settings`，失败项为 T1/T2/T5/T4a/T4b，PASS 项为 T3/T7/T6 | 预期失败（源报告 §4 明确“应先失败”，非本纯报告合并引入的回归） |

冒烟综合判定：**PASS**（构建、关键包、脚本语法与真实 dash 启动均通过；验收草稿按设计预期失败，已如实记录 rc 与失败项）。

## 4. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta   # push 前
148fb6603a058879442d4162106f5c9a1f79fbaf  refs/heads/beta
$ git push origin HEAD:beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   148fb66..febb07a  HEAD -> beta
PUSH_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
febb07a3468fa3a2e53acca676675f110266f853  refs/heads/beta
```

push 前远端 `beta` 等于本地基线；push 后等于本地头。只推 `beta` 一次，未 force，未推 `main`。

## 5. 源支删除与 403 清单

| branch | 删除命令 | rc | 远端复核 |
|---|---|---|---|
| `fix/merge-bridge-batch-cf-20261219` | `git push origin --delete fix/merge-bridge-batch-cf-20261219` | 0（`- [deleted]`） | ls-remote 0 refs |
| `fix/lease-priority-survey-20261219` | `git push origin --delete fix/lease-priority-survey-20261219` | 0（`- [deleted]`） | ls-remote 0 refs |

403 清单：无（两次删除均 rc=0，未遭遇 403）。

## 6. 新问题

无。（6703 无独有提交且头等于 `beta`，未发现其独立结算文件不构成待合缺口。）

## 7. 判定

- 目标头：`febb07a3468fa3a2e53acca676675f110266f853`（`beta`，已 push 并 ls-remote 自核）
- 源支：6703 merge-CF no-op、6720 lease-priority-survey 已合入并删除
- 本 lane 报告支：`fix/merge-bridge-batch-cg-20261219`
- 综合判定：**PASS**
