MERGE-BRIDGE-CC-DONE

# Bridge Merge Batch CC Settlement Report

- 日期：2026-12-19（UTC）
- lane：`fix/merge-bridge-batch-cc-20261219`
- Marker：`MERGE-BRIDGE-CC-DONE`
- 隔离目录：`/work/bridge-merge-cc-2033`
- 会话临时目录：`/tmp/lane-merge-bridge-cc-2033`
- 目标：已结算待合报告支 6644（`fix/merge-bridge-batch-cb-20261219`）合入 `beta`，仅 push `beta` 一次；不推 `main`
- 保护：`main`、`beta`、供 PR 支未误推

## 0. Gate0（唯一后缀隔离目录，非共享 checkout）

| 项 | 结果 |
|---|---|
| 租约宿主 | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`，task/trace `1f828276`（凭据值不打印） |
| hostname | `4d8bc25e14ba`（12 位 hex，仅记录，不单独作为沙箱证明） |
| `/work` 存在 | PASS |
| `/work/bridge` | PASS：git 工作树（`git rev-parse --show-toplevel` -> `/work/bridge`） |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker，非匿名 github） |
| insteadOf | PASS：`https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`、`git@github.com:`；cnb 同形 |
| 磁盘 | PASS：`overlay 108G`，可用 `104G`（>=20G） |
| 隔离 | PASS：clone 目录唯一后缀 `-2033`；session `/tmp` 子目录独立；未共享 checkout |

克隆配方：先查 `/work/bridge` remote 与 `git config --get-regexp insteadOf`，两者均已就绪；再经 broker URL `git clone https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git /work/bridge-merge-cc-2033`，未匿名直连 github，无需手动补 rewrite。凭据由 capability broker 提供，不入日志/报告。

## 1. 队列窗口与合前核对

队列窗口内 `fix/merge-bridge-batch-*` / `fix/branch-cleanup-batch*` 报告支逐支核对：除 CB 外全部已是 `beta` 祖先；CB 是唯一“已结算待合、未合 beta”的支。

| 支 | 远端头 (ls-remote) | fetch 后本地 | 一致 | 对 beta 祖先 | 独有提交 | merge-tree 冲突预判 | 原结算冒烟节 |
|---|---|---|---|---|---|---|---|
| `fix/merge-bridge-batch-cb-20261219`（6644） | `aa7776fd4923e54058b56ed30cdb8884353f372d` | 同 | ✅ | NO | 1：`aa7776f docs(report): settle MERGE-BRIDGE-CB-DONE (batch CB -> beta)` | rc=0（tree `a767e1e`），无冲突 | PASS：CB 报告有 `go build ./...`、`go test ./cmd/bridge ./internal/config`、`go run ./cmd/bridge --help` 原文与 rc |

合前 `beta` 头：`e68048e1256203d77d76f68862eba405f4be539c`（ls-remote 与本地一致）。

### 已祖先 no-op 清理清单（不重复合并）

| branch | 说明 |
|---|---|
| `fix/merge-bridge-batch-bp-20261219` | 已是 beta 祖先（batch BP） |
| `fix/merge-bridge-batch-bq-20261219` | 已是 beta 祖先（batch BQ） |
| `fix/merge-bridge-batch-bt-20261219` | 已是 beta 祖先（batch BT/BU） |
| `fix/merge-bridge-batch-bv-20261219` | 已是 beta 祖先（batch BV/BW） |
| `fix/merge-bridge-batch-bw-20261219` | 已是 beta 祖先（batch BW/BX） |
| `fix/merge-bridge-batch-z-20261218` | 已是 beta 祖先 |
| `fix/merge-bridge-batch54-20261217` | 已是 beta 祖先 |
| `fix/branch-cleanup-batch7/10/11-20261219` | 已是 beta 祖先（报告已入账） |
| 6627 `fix/branch-cleanup-batch14-20261219`、6622 `fix/merge-bridge-batch-ca-20261219` | 已由 CB 合入 beta（CB 报告第 2 节） |

## 2. 合入执行（基线 `e68048e`）

| step | branch | merge commit | message | 冲突 |
|---|---|---|---|---|
| 1 | `fix/merge-bridge-batch-cb-20261219` | `effaaf9` | `merge(beta): batch CC 6644 fix/merge-bridge-batch-cb-20261219 (MERGE-BRIDGE-CC)` | 无（ort，1 文件 +90 行） |

- 冲突跳过：无。
- **beta 新头**：`effaaf97f7183cb56fb7f36a2b78c36774350511`

## 3. 合后冒烟（最终头 `effaaf9`，真构建/关键包测试 + 真启动）

本次变更仅新增 `reports/merge-bridge-batch-cb-20261219.md`，未修改代码模块；仍真跑关键路径。

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 无错误输出，`BUILD_RC=0` | PASS |
| 关键包测试 | `go test -count=1 ./cmd/bridge ./internal/config ./internal/dash ./internal/dispatch ./internal/bridgedb` | `ok github.com/stickland1101/bridge/cmd/bridge 46.935s`；`ok .../internal/config 0.004s`；`ok .../internal/dash 15.990s`；`ok .../internal/dispatch 0.096s`；`ok .../internal/bridgedb 2.925s`；`TEST_RC=0` | PASS |
| dash 真启动/healthz | `bridge dash -config <tmp>/backends.json -listen 127.0.0.1:18773 -interval 10 -history 5 -procs 0 -state "" -queue-state= -events-file ""` + `curl -fsS http://127.0.0.1:18773/healthz` | `HEALTHZ={"ok":true}`，`CURL_RC=0`；启动日志 `bridge dash 已启动: http://127.0.0.1:18773/` | PASS |

冒烟综合判定：**PASS**。

## 4. 仅 push beta 一次

```
$ git ls-remote origin refs/heads/beta   # push 前
e68048e1256203d77d76f68862eba405f4be539c  refs/heads/beta
$ git push origin HEAD:beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   e68048e..effaaf9  HEAD -> beta
PUSH_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
effaaf97f7183cb56fb7f36a2b78c36774350511  refs/heads/beta
```

push 前远端 `beta` 等于本地基线；push 后等于本地头。只推 `beta` 一次，未 force，未推 `main`。

## 5. 源支删除尝试与 403 清单

| branch | 删除命令 | rc | 远端复核 |
|---|---|---|---|
| `fix/merge-bridge-batch-cb-20261219` | `git push origin --delete fix/merge-bridge-batch-cb-20261219` | 0（`- [deleted]`） | ls-remote 0 refs |

403 清单：无（删除正常返回 rc=0，未遭遇 403）。

## 6. 新问题

无。

## 7. 判定

- 目标头：`effaaf97f7183cb56fb7f36a2b78c36774350511`（`beta`，已 push 并 ls-remote 自核）
- 源支：6644 CB 已合入并删除
- 本 lane 报告支：`fix/merge-bridge-batch-cc-20261219` 已推，**已结算待合**（未合入 `beta` 前不算完成）
- 综合判定：**PASS**
