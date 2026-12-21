MERGE-BRIDGE-BX-DONE

# Bridge Merge Batch BX Settlement Report

- 日期：2026-12-19（UTC）
- lane：`fix/merge-bridge-batch-bx-20261219`
- Marker：`MERGE-BRIDGE-BX-DONE`
- 隔离目录：`/work/bridge-merge-merge-bridge-bx-done-1797676169`
- 会话临时目录：`/tmp/lane-merge-bridge-bx-done`
- 目标：将已结算待合报告/修复支合入 `beta`，仅 push `beta` 一次，不推 `main`

## 0. Gate0（唯一后缀隔离目录，非共享 checkout）

| 项 | 结果 |
|---|---|
| hostname | `5fe1d45b3776`（不是 `hcss-ecs-47d5`；12 位 hex 不能单独判沙箱，故继续正面核验） |
| `/work` 存在 | PASS |
| `/work/<repo>` 正面核验 | PASS：`/work/bridge` 为 git 工作树（`git rev-parse --show-toplevel` -> `/work/bridge`） |
| insteadOf | PASS：`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` <- `https://github.com/`、`git@github.com:`；cnb 同形 |
| 现有仓 remote | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker rewrite 后） |
| 磁盘 | PASS：`overlay 108G`，可用约 `104G`（>20G） |

克隆配方：先查 insteadOf 与现有 remote URL，二者均已就绪；再经 broker rewrite 克隆：
`git clone https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git /work/bridge-merge-merge-bridge-bx-done-1797676169`
（未匿名直连 github，未补 rewrite。）

## 1. 合前 beta 头与支头核对（ls-remote + fetch 后 rev-parse）

开工时 `beta` 头为 `4740ecaadefefa96052be11f40b4fb355e3d191b`。随后发现并发 lane 推进了 `beta`，fetch 后为 `62b557be22ed88dc7c9a54877589ebb7b79fb402`；本 lane 以 `origin/beta@62b557b` 为新基线重做合并，未 force push。

| 支 | ls-remote 头 | fetch 后本地 | 一致 | 对 `beta@62b557b` 的祖先/独有 | 冲突预判 `merge-tree --write-tree` |
|---|---|---|---|---|---|
| `fix/merge-bridge-batch-bw-20261219`（6582，优先） | `7f67f30a766294944e430ba5290f995902c8bbc7` | 同 | ✅ | 已由并发 lane 合入 beta（祖先 YES） | rc=0（在 4740eca 基线上无冲突） |
| `fix/no-self-imposed-limits`（6569） | 远端支已不在；合并点 `c758fd0` | `c758fd0ee3cfe9b12d6b42cb5d33ffb5db0c13b3` | ✅ | `c758fd0` 已是 beta 祖先（`git merge-base --is-ancestor` YES），无需再合 | n/a（no-op） |
| `fix/merge-bridge-batch-bq-20261219` | `ea8041fcba69014cdf178983a422f54527b4e9a8` | 同 | ✅ | 已由并发 lane 合入 beta（祖先 YES） | rc=0，无冲突 |
| `fix/branch-cleanup-batch7-20261219` | `272dd5a5a96a5f8d9c6df7c00736f14a0876cc12` | 同 | ✅ | 已由并发 lane 合入 beta（祖先 YES） | rc=0，无冲突 |
| `fix/disk-retention-verify-20261219` | `d81b2dcbd54fa6b1cb907154292a9ffa49ffc53d` | 同 | ✅ | NO / 独有 1（仅报告） | rc=0，无冲突 |
| `fix/branch-cleanup-batch9-20261219` | `5d3e6947136c98ff858d46c7b5ad2c5a3be618e9` | 同 | ✅ | NO / 独有 1（仅报告） | rc=0，无冲突 |

冒烟节查收：BW 报告有合后冒烟 PASS；BQ 报告有真跑冒烟；disk-retention、cleanup9、cleanup7 为纯报告，报告内已注明“无 module smoke”。全部有原结算报告可查。

## 2. 合入执行（基线 `62b557b`，逐个合入）

| step | branch | merge commit | message |
|---|---|---|---|
| 1 | `fix/disk-retention-verify-20261219` | `b782caf` | `merge(beta): batch BX 1 fix/disk-retention-verify-20261219 (MERGE-BRIDGE-BATCH-BX)` |
| 2 | `fix/branch-cleanup-batch9-20261219` | `212e810` | `merge(beta): batch BX 2 fix/branch-cleanup-batch9-20261219 (MERGE-BRIDGE-BATCH-BX)` |

- 冲突：无（2 支均为纯报告，rc=0）。
- 已在 beta 的 BW / BQ / cleanup7 不再重复合并；`no-self-limits@c758fd0` 已核对为 beta 祖先，无操作。
- **beta 新头**：`212e81026ccb2e8213118f42507cf48dcf8feaf3`

## 3. 合后冒烟（最终头 `212e810`，真构建/测试 + 真启动）

本次改动仅新增 `reports/*.md`，未修改代码模块；仍按要求真跑关键路径。

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | `BUILD_RC=0` | PASS |
| 关键包测试 | `go test -count=1 ./cmd/bridge ./internal/dash ./internal/dispatch ./internal/bridgedb` | `ok .../cmd/bridge 47.820s`；`ok .../internal/dash 17.292s`；`ok .../internal/dispatch 0.086s`；`ok .../internal/bridgedb 3.179s`；`TEST_RC=0` | PASS |
| dash 真启动/healthz | `./bridge-final dash -listen 127.0.0.1:18772 -interval 10 -history 5 -procs 0 -state "" -queue-state= -events-file "" -config ./backends-final.json -audit-file ./dash-audit-final.jsonl` + `curl http://127.0.0.1:18772/healthz` | `dash_healthz={"ok":true} http=200`；`dash_wait_rc=0` | PASS |
| serve 真启动/注册 | `RELAY_TOKEN=<redacted> ./bridge-final relay -listen 127.0.0.1:18773 -backend agent=127.0.0.1:18774` + `BRIDGE_TOKEN=<redacted> ./bridge-final serve -connect ws://127.0.0.1:18773/v1/tunnel/register -name agent -roots /tmp -child-home /tmp/lane-merge-bridge-bx-done/home` | relay：`relay register listening on 127.0.0.1:18773`、`REGISTER OK name=agent remote=127.0.0.1:39116 mux=v2 close_fin=true`；serve：`reverse: connected name=agent relay=ws://127.0.0.1:18773/v1/tunnel/register mux=v2`；`relay_alive=yes serve_alive=yes` | PASS |

合后冒烟综合判定：**PASS**。

## 4. 仅 push beta 一次

```
$ git push origin HEAD:beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   62b557b..212e810  HEAD -> beta
PUSH_RC=0
```

push 前再次 ls-remote 核对：远端 `beta=62b557b` 等于本地 merge base，允许 fast-forward。未推 `main`。

## 5. 源支删除尝试 + ls-remote 复核

| branch | 删除尝试 | rc | 远端复核 |
|---|---|---|---|
| `fix/disk-retention-verify-20261219` | `git push origin --delete fix/disk-retention-verify-20261219` | 0 | `[deleted]`；ls-remote 0 refs |
| `fix/branch-cleanup-batch9-20261219` | `git push origin --delete fix/branch-cleanup-batch9-20261219` | 0 | `[deleted]`；ls-remote 0 refs |

BW / BQ / cleanup7 已由并发 lane 合入，未由本 lane 删除，不列入删除清单；无 403 清单。

## 6. 新问题

1. 批处理期间 `beta` 被并发 lane 从 `4740eca` 推进到 `62b557b`（同时合入 BW/BQ/cleanup7 报告支）。处理：不 force push，重置到 `origin/beta` 后只合剩余支，并对最终头重跑构建/测试/真启动冒烟。无冲突。
2. `fix/no-self-imposed-limits` 远端支已不存在，但 `c758fd0` 已是 `beta` 祖先，确认已合，无遗留。

## 7. 判定

- 目标头：`212e81026ccb2e8213118f42507cf48dcf8feaf3`（`beta`，已 push）
- 综合判定：**PASS**
