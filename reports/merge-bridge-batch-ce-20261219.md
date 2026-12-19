MERGE-BRIDGE-CE-DONE

# Bridge Merge Batch CE Settlement Report

- 日期：2026-12-19（UTC）
- lane：`fix/merge-bridge-batch-ce-20261219`
- Marker：`MERGE-BRIDGE-CE-DONE`
- 隔离目录：`/work/bridge-merge-ce-2148`（唯一后缀 `2148`）
- 会话临时目录：`/tmp/merge-ce-2148.jq1Umk`
- 目标：已结算待合报告支 6669（`fix/merge-bridge-batch-cd-20261219`）与 6671（`fix/branch-cleanup-batch16-20261219`）合入 `beta`，仅 push `beta` 一次；不推 `main`
- 保护：`main`、`beta` 不被删除；只推本 lane 自己的报告支

## 0. Gate0（唯一后缀隔离目录，非共享 checkout）

| 项 | 结果 |
|---|---|
| hostname | `d3fe4c708024`（12 位 hex，仅记录，不单独作为沙箱证明） |
| `/work` 存在 | PASS |
| `/work/bridge` | PASS：git 工作树（`git rev-parse --show-toplevel` -> `/work/bridge`） |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker，非匿名 github） |
| insteadOf | PASS：`https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`、`git@github.com:`；cnb 同形 |
| 磁盘 | PASS：`overlay 108G`，可用 `105G`（>=20G） |
| 隔离 | PASS：clone 目录唯一后缀 `-2148`；session `/tmp` 子目录 `/tmp/merge-ce-2148.jq1Umk` 独立；未共享 checkout |

克隆配方：先查 `/work/bridge` 的 remote 与 `git config --get-regexp insteadOf`，两者均已就绪；再经 broker URL `git clone https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git /work/bridge-merge-ce-2148`。未匿名直连 github，无需手动补 rewrite。凭据由 capability broker 提供，不入日志/报告。

## 1. 队列窗口与合前核对

队列窗口为 `fix/merge-bridge-batch-*` / `fix/branch-cleanup-batch*` 报告支。合前 `beta` 头：`dfe9e5a8ea583365338f0f59dd74b32c101ed98f`（ls-remote 与 fetch 后本地一致）。

| 支 | 远端头 (ls-remote) | fetch 后本地 | 一致 | 对 beta 祖先 | 相对 beta | 独有提交 | merge-tree 冲突预判 | 原结算冒烟节 |
|---|---|---|---|---|---|---|---|---|
| `fix/merge-bridge-batch-cd-20261219`（6669） | `3a26d367a48a98eee28edb331e5ba9724945e5e5` | 同 | ✅ | NO | +1 | 1：`3a26d36 docs(report): settle MERGE-BRIDGE-CD-DONE (batch CD -> beta)` | rc=0（tree `83c25a9`），无冲突 | PASS：报告含 `MERGE-BRIDGE-CD-DONE`；纯报告支，无启动冒烟（正文引用上一批 CC/cleanup15 的冒烟原文与 rc） |
| `fix/branch-cleanup-batch16-20261219`（6671） | `1799de8a86499cd30f310c772a29bdbc33d6c4db` | 同 | ✅ | NO | +3 / -14 | 3：`1799de8`、`3a11b42`、`d8dbf4c` | rc=0（tree `84158ec`），无冲突 | PASS：报告含 `CLEANUP-BATCH16-DONE`；纯报告支，冒烟节为 `ls-remote` rc=0 原文 |

祖先补充：`beta` 是 CD 支的祖先（YES）；cleanup16 的 merge-base `41ea9afb2e5e2ee2c288c654e78076b2189746a6` 是 `beta` 祖先（YES）。两支均无冲突，未跳过任何支。

## 2. 合并记录

| # | 支 | merge commit | message | 冲突/文件 |
|---|---|---|---|---|
| 1 | `fix/merge-bridge-batch-cd-20261219` | `85c393d` | `merge(beta): batch CE 6669 fix/merge-bridge-batch-cd-20261219 (MERGE-BRIDGE-CE)` | 无（ort，1 文件 +97 行） |
| 2 | `fix/branch-cleanup-batch16-20261219` | `148fb66` | `merge(beta): batch CE 6671 fix/branch-cleanup-batch16-20261219 (MERGE-BRIDGE-CE)` | 无（ort，2 文件 +334 行） |

- 合前 `beta`：`dfe9e5a8ea583365338f0f59dd74b32c101ed98f`
- **beta 新头**：`148fb6603a058879442d4162106f5c9a1f79fbaf`
- 合后相对旧 `beta` 仅 3 个报告文件 +431 行：`reports/merge-bridge-batch-cd-20261219.md`、`reports/branch-cleanup-batch16-20261219.md`、`reports/branch-cleanup-batch16-20261219.tsv`

## 3. 合后验证与冒烟

| 项 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 无错误输出，`BUILD_RC=0` | PASS |
| 关键包测试 | `go test -count=1 ./cmd/bridge ./internal/config ./internal/dash ./internal/dispatch ./internal/bridgedb` | `ok github.com/stickland1101/bridge/cmd/bridge 51.687s`；`ok .../internal/config 0.004s`；`ok .../internal/dash 14.424s`；`ok .../internal/dispatch 0.095s`；`ok .../internal/bridgedb 4.003s`；`TEST_RC=0` | PASS |
| dash 真启动/healthz | `HOME=/tmp/merge-ce-2148.jq1Umk/home /tmp/merge-ce-2148.jq1Umk/smoke/bridge dash -config /tmp/merge-ce-2148.jq1Umk/smoke/cfg/backends.json -listen 127.0.0.1:18775 -interval 10 -history 5 -procs 0 -state "" -queue-state= -events-file "" -admin-file "" -logs-file "" -audit-file ""` + `curl -fsS -m 2 http://127.0.0.1:18775/healthz` | `HEALTHZ={"ok":true}`，`CURL_RC=0`；启动日志 `bridge dash 已启动: http://127.0.0.1:18775/`；冒烟后进程已停止，`DASH_STOPPED_RC=0` | PASS |
| serve CLI | `/tmp/merge-ce-2148.jq1Umk/smoke/bridge serve -h` | 无错误输出，`SERVE_HELP_RC=0` | PASS |

冒烟综合判定：**PASS**（真启动 dash 并请求 healthz；非仅 unit/build）。

## 4. 仅 push beta 一次

```
$ git ls-remote origin refs/heads/beta   # push 前
dfe9e5a8ea583365338f0f59dd74b32c101ed98f  refs/heads/beta
$ git push origin HEAD:beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   dfe9e5a..148fb66  HEAD -> beta
PUSH_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
148fb6603a058879442d4162106f5c9a1f79fbaf  refs/heads/beta
```

push 前远端 `beta` 等于本地基线；push 后等于本地头。只推 `beta` 一次，未 force，未推 `main`。

## 5. 源支删除与 403 清单

| branch | 删除命令 | rc | 远端复核 |
|---|---|---|---|
| `fix/merge-bridge-batch-cd-20261219` | `git push origin --delete fix/merge-bridge-batch-cd-20261219` | 0（`- [deleted]`） | ls-remote 0 refs |
| `fix/branch-cleanup-batch16-20261219` | `git push origin --delete fix/branch-cleanup-batch16-20261219` | 0（`- [deleted]`） | ls-remote 0 refs |

403 清单：无（两次删除均 rc=0，未遭遇 403）。

## 6. 新问题

无。

## 7. 判定

- 目标头：`148fb6603a058879442d4162106f5c9a1f79fbaf`（`beta`，已 push 并 ls-remote 自核）
- 源支：6669 CD、6671 cleanup16 均已合入并删除
- 本 lane 报告支：`fix/merge-bridge-batch-ce-20261219` 已推并自核
- 综合判定：**PASS**
