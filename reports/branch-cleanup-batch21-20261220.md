# CLEANUP21-DONE

- lane: `fix/branch-cleanup-batch21-20261220`
- repo: bridge
- isolated clone: `/work/bridge-cl21-1727-14571`（唯一后缀 `cl21-1727-14571`）
- session tmp: `/tmp/.pi/agent/sessions/tmp/cl21-1727-14571`
- marker: `CLEANUP21-DONE`
- date: 2026-12-19
- 性质：分支清理核对/报告。未修改代码模块，未推 `main`/`beta`，未强删任何分支。

## 1. Gate0

| 检查 | 结果 |
|---|---|
| hostname | `ade2293a8574`（12 位 hex，**不单独作为沙箱证据**） |
| /work | 存在 |
| /work/bridge checkout | PASS：`git rev-parse --is-inside-work-tree` -> `true` |
| remote | 原始 URL `https://github.com/stickland1101/bridge.git`；经 `insteadOf` 指向 `https://code.stickland.top/v1/cred/v1/git/git/github/` broker |
| insteadOf | `git config --get-regexp insteadOf` 有 github/cnb 两组 rewrite（原文见下，不含凭据） |
| disk | overlay 108G，Avail 100G >= 20G |
| isolation | clone `/work/bridge-cl21-1727-14571` 唯一后缀；会话专属 `/tmp` 子目录；未使用共享 checkout |

insteadOf 关键行：

```text
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
```

结论：Gate0 PASS。

## 2. 凭据与五仓 403 清单

本 lane 使用 `BRIDGE_CRED_TOKEN`，由 `cred-git-helper` 经 capability broker 注入，凭据值不入日志/报告。

发现共享 `/tmp/.gitconfig` 另带 `http.https://code.stickland.top.extraheader` bearer；该票绑定的不是 bridge，直接用于 bridge 会得到 403。未修改共享配置；改用隔离 HOME `/tmp/cl21-home` 加 `-c credential.helper='!cred-git-helper'`，让本 lane 的票生效。

| repo | 结果 |
|---|---|
| bridge | HTTP 200；`ls-remote --heads` rc=0 |
| newapi | **403** `repo-not-allowed`，scope `stickland1101/newapi.git` |
| okx | **403** `repo-not-allowed`，scope `stickland1101/okx.git` |
| one-agent | **403** `repo-not-allowed`，scope `stickland1101/one-agent.git` |
| colab-lab | **403** `repo-not-allowed`，scope `stickland1101/colab-lab.git` |

403 原文（脱敏）：

```json
{"code":"repo-not-allowed","entry":"git/github","hint":"capability is bound to a different repository","op":"fetch","scope":"stickland1101/<repo>.git"}
```

即：本 lane 的 capability 只绑定 bridge；另外四仓无法 fetch/核祖先/删分支，按 403 如实列出，未使用其他 lane 的票。

## 3. 远端快照

- `git ls-remote --heads origin`：rc=0，**109 heads**。
- heads 排序 sha256：`a7e40a6223d7878a9fbb3156f715f43bb4c982bc0f17cbe8fa0f13ecf4311801`
- `main` = `d8dbf4c3f18d4af72b8efc6891c56318ec0991ac`
- `beta` = `9b88019eb44abd44dfe45ad48d80814cc2b1c4cc`
- PR refs：**40**，sha256 `51d2186ee95e07c5ace2fead5aae24cf4bed627872144d635fb7e5efe3c22fc2`
- 写报告前复跑：与初始快照 **NO_CHANGE**。
- 推送后复核（本报告分支已在远端）：**110 heads**，sha256 `69dd4135fbf8cdd26f5f10e9fcf5979993dd7009bc384e0938a088366d83631f`。并发变化（非本 lane）：`beta` `9b88019` -> `0000f96`，batch20 分支被删，新增 `fix/merge-bridge-batch-cl-20261220`，以及本报告分支。已重新 fetch `beta` 并重跑祖先核：非主线已证祖先仍为 **0**；`main` 不变。

## 4. 与 cleanup20 去重

- `origin/fix/branch-cleanup-batch20-20261220`（9699446）的 `reports/branch-cleanup-batch20-20261220.md` 只写“identified merged branches / list in session / delete 403 / no branches deleted”，**没有逐支 name+tip 清单**，因此无法按名单逐项去重。
- 与 `reports/branch-cleanup-verify-20261219.tsv` 交叉核对：该表 193 个“确已合”分支，在当前 109-head 快照中仍存在的为 **0**（全部已被后续 lane 删除）。
- 结论：以本次实时 `ls-remote` 快照重新核验，不做旧名单猜测。

## 5. 方法

1. 从 broker URL 隔离 clone：`--filter=blob:none --no-checkout`；`git rev-parse --is-shallow-repository` -> `false`。未用 `--no-filter`/`--unshallow`/`--find-object`。
2. 对每个 head 分别执行 `git merge-base --is-ancestor <tip> origin/beta` 与 `... origin/main`；rc=0 才算已合，rc=1/其他一律保留。
3. 保护规则：`main`/`beta`、`crawl*`、`backup*`、`live*`、`investigate/*`、`branch-cleanup*`（清理报告证据）、`merge-*`（集成合并）、名字含 `20261219`/`20261220` 的在飞窗口、tip 命中 `refs/pull/*/head` 的 PR-serving 分支。
4. 只有“已证祖先 + 未保护 + `fix/*`”才会进入删除尝试；本次候选为 0，故没有 `push --delete`。

## 6. 结果

- 当前 heads：**109** = `main`/`beta` 2 + `fix/*` 94 + `feat/*` 7 + `investigate/*` 6。
- 非主线已证祖先：**0**。
- 删除候选：**0**。
- **本 lane 删除：0**；**删除尝试：0**；**删除 403：0**（无候选，未发 `push --delete`）。
- 非主线保护保留：**26**（推送前 109-head 快照；按原因计：inflight-window 13、investigate 8、integration-merge 4、live 3、cleanup-report-evidence 2、pr-head 1、backup 1；原因可重叠）。推送后 110-head 复核为 **27**（新增本报告分支与 merge-bridge-batch-cl）。
- 未证祖先而保留：**81** 个未保护分支（推送前后均为 81；不猜删）。
- 本 lane 唯一远端写入：自己的报告分支。

明细见 `reports/branch-cleanup-batch21-20261220.tsv`（109 行，列：branch/tip/anc_beta/anc_main/pr_head/protection）。

## 7. 新问题

1. **capability 只覆盖 bridge**：newapi/okx/one-agent/colab-lab 均为 403 `repo-not-allowed`。影响：五仓清理在本 lane 只能完成 bridge。建议 executor 为每仓下发独立 capability 或拆成每仓 lane。
2. **共享 HOME 配置中的旧 bearer 干扰 bridge**：`/tmp/.gitconfig` 的 `http.https://code.stickland.top.extraheader` 票绑定别的仓库，导致 bridge 也 403。影响：容易被误判为 bridge 无权限。建议 executor 不要共享全局 extraheader，或按仓库隔离 HOME；本 lane 已用隔离 HOME 规避。
3. **cleanup20 报告缺少分支清单**：无法做 name 级去重。建议清理报告必须内嵌候选 name+tip。

## 8. 冒烟

纯报告任务，未改代码模块，因此不声称 unit/build 为冒烟；真跑相关 CLI：

```text
# bridge 实时 ls-remote
$ HOME=/tmp/cl21-home git -c credential.helper='!cred-git-helper' \
    -c url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof=https://github.com/ \
    ls-remote --heads origin
rc=0  heads=109

# 其余四仓（同一命令，换 -C 目录）
/work/newapi   rc=128  HTTP 403
/work/okx       rc=128  HTTP 403
/work/one-agent rc=128  HTTP 403
/work/colab-lab rc=128  HTTP 403
```

推送后自核：

```text
$ git ls-remote --heads origin refs/heads/fix/branch-cleanup-batch21-20261220
（输出 head 见 lane_notify done 摘要；报告无法自包含其提交后的 SHA）
```

## 9. 结算

- 报告分支 `fix/branch-cleanup-batch21-20261220` 已推 bridge；未推 `main`/`beta`。
- 合并后才算完成；本结算是“已结算待合”。
- `lane_notify done` 在分支推送后写，marker `CLEANUP21-DONE`，并附 ls-remote 自核 head。
