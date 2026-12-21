MERGE-BRIDGE-CD-DONE

# Bridge Merge Batch CD Settlement Report

- 日期：2026-12-19（UTC）
- lane：`fix/merge-bridge-batch-cd-20261219`
- Marker：`MERGE-BRIDGE-CD-DONE`
- 隔离目录：`/work/bridge-merge-cd-2103`（唯一后缀 `2103`）
- 会话临时目录：`/tmp/.pi/agent/sessions/tmp/mbcd-2103`
- 目标：已结算待合报告支 6649（`fix/merge-bridge-batch-cc-20261219`）与 6655（`fix/branch-cleanup-batch15-20261219`）合入 `beta`，仅 push `beta` 一次；不推 `main`
- 保护：`main`、`beta` 不被删除；只推本 lane 自己的报告支

## 0. Gate0（唯一后缀隔离目录，非共享 checkout）

| 项 | 结果 |
|---|---|
| hostname | `cc29d19d2091`（12 位 hex，仅记录，不单独作为沙箱证明） |
| `/work` 存在 | PASS |
| `/work/bridge` | PASS：git 工作树（`git rev-parse --show-toplevel` -> `/work/bridge`） |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker，非匿名 github） |
| insteadOf | PASS：`https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`、`git@github.com:`；cnb 同形 |
| 磁盘 | PASS：`overlay 108G`，可用 `105G`（>=20G） |
| 隔离 | PASS：clone 目录唯一后缀 `-2103`；session `/tmp` 子目录独立；未共享 checkout |

克隆配方：先查 `/work/bridge` 的 remote 与 `git config --get-regexp insteadOf`，两者均已就绪；再经 broker URL `git clone https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git /work/bridge-merge-cd-2103`。未匿名直连 github，无需手动补 rewrite。凭据由 capability broker 提供，不入日志/报告。

## 1. 队列窗口与合前核对

队列窗口为 `fix/merge-bridge-batch-*` / `fix/branch-cleanup-batch*` 报告支。逐支核对后，除 CC 与 cleanup15 外全部已是 `beta` 祖先；这两支是唯一的“已结算待合、未合 beta”支。

| 支 | 远端头 (ls-remote) | fetch 后本地 | 一致 | 对 beta 祖先 | 独有提交 | merge-tree 冲突预判 | 原结算冒烟节 |
|---|---|---|---|---|---|---|---|
| `fix/branch-cleanup-batch15-20261219`（6655） | `b92df91d557374517847a0cb9c64c392c99d5a1a` | 同 | ✅ | NO | 1：`b92df91 report(branch-cleanup): batch15 classification against 121-head snapshot; 0 deletable` | rc=0（tree `9e3b5db`），无冲突 | PASS：报告含 `CLEANUP-BATCH15-DONE`；冒烟节注明纯报告无启动冒烟，`ls-remote` rc=0 原文 |
| `fix/merge-bridge-batch-cc-20261219`（6649） | `3a185b4b4890e6f8e8daa29ba4379dfddcfd453c` | 同 | ✅ | NO | 1：`3a185b4 docs(report): settle MERGE-BRIDGE-CC-DONE (batch CC -> beta)` | rc=0（tree `1183feb`），无冲突 | PASS：CC 报告有 `go build ./...`、`go test` 关键包、dash 真启动 + `healthz` 原文与 rc |

合前 `beta` 头：`effaaf97f7183cb56fb7f36a2b78c36774350511`（ls-remote 与本地一致）。

### 已祖先 no-op 清单（不重复合并）

`fix/merge-bridge-batch-{bp,bq,bt,bv,bw,z}-*`、`fix/merge-bridge-batch54-20261217`、`fix/branch-cleanup-batch{7,10,11,13,14}-20261219` 等报告支均已是 `beta` 祖先，逐支 rc=0，未重复合并。

## 2. 合入执行（基线 `effaaf9`）

| step | branch | merge commit | message | 冲突 |
|---|---|---|---|---|
| 1 | `fix/branch-cleanup-batch15-20261219` | `862d218` | `merge(beta): batch CD 6655 fix/branch-cleanup-batch15-20261219 (MERGE-BRIDGE-CD)` | 无（ort，2 文件 +380 行） |
| 2 | `fix/merge-bridge-batch-cc-20261219` | `dfe9e5a` | `merge(beta): batch CD 6649 fix/merge-bridge-batch-cc-20261219 (MERGE-BRIDGE-CD)` | 无（ort，1 文件 +105 行） |

- 冲突跳过：无。
- **beta 新头**：`dfe9e5a8ea583365338f0f59dd74b32c101ed98f`

## 3. 合后冒烟（最终头 `dfe9e5a`，真构建/关键包测试 + 真启动）

本次两个源支都只新增 `reports/` 文件，未修改代码模块；仍真跑关键路径。

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 无错误输出，`BUILD2_RC=0`。首跑 600s 预算内模块下载未完成而超时（`BUILD_RC=124`，非代码错误）；加大预算重跑完成 | PASS |
| 关键包测试 | `go test -count=1 ./cmd/bridge ./internal/config ./internal/dash ./internal/dispatch ./internal/bridgedb` | `ok github.com/stickland1101/bridge/cmd/bridge 90.598s`；`ok .../internal/config 0.042s`；`ok .../internal/dash 37.804s`；`ok .../internal/dispatch 0.221s`；`ok .../internal/bridgedb 16.908s`；`TEST_RC=0` | PASS |
| dash 真启动/healthz | `/tmp/.pi/agent/sessions/tmp/mbcd-2103/smoke/bridge dash -config /tmp/.pi/agent/sessions/tmp/mbcd-2103/smoke/cfg/backends.json -listen 127.0.0.1:18774 -interval 10 -history 5 -procs 0 -state "" -queue-state= -events-file ""` + `curl -fsS -m 5 http://127.0.0.1:18774/healthz` | `HEALTHZ={"ok":true}`，`CURL_RC=0`；启动日志 `bridge dash 已启动: http://127.0.0.1:18774/`；冒烟后进程已停止 | PASS |

冒烟综合判定：**PASS**。

## 4. 仅 push beta 一次

```
$ git ls-remote origin refs/heads/beta   # push 前
effaaf97f7183cb56fb7f36a2b78c36774350511  refs/heads/beta
$ git push origin HEAD:beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   effaaf9..dfe9e5a  HEAD -> beta
PUSH_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
dfe9e5a8ea583365338f0f59dd74b32c101ed98f  refs/heads/beta
```

push 前远端 `beta` 等于本地基线；push 后等于本地头。只推 `beta` 一次，未 force，未推 `main`。

## 5. 源支删除与 403 清单

| branch | 删除命令 | rc | 远端复核 |
|---|---|---|---|
| `fix/branch-cleanup-batch15-20261219` | `git push origin --delete fix/branch-cleanup-batch15-20261219` | 0（`- [deleted]`） | ls-remote 0 refs |
| `fix/merge-bridge-batch-cc-20261219` | `git push origin --delete fix/merge-bridge-batch-cc-20261219` | 0（`- [deleted]`） | ls-remote 0 refs |

403 清单：无（两次删除均 rc=0，未遭遇 403）。

## 6. 新问题

无。

## 7. 判定

- 目标头：`dfe9e5a8ea583365338f0f59dd74b32c101ed98f`（`beta`，已 push 并 ls-remote 自核）
- 源支：6649 CC、6655 cleanup15 均已合入并删除
- 本 lane 报告支：`fix/merge-bridge-batch-cd-20261219` 已推，**已结算待合**（未合入 `beta` 前不算完成）
- 综合判定：**PASS**
