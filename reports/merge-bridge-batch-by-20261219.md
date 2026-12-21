MERGE-BRIDGE-BY-DONE

# Bridge Merge Batch BY Settlement Report

- 日期：2026-12-19（UTC）
- lane：`fix/merge-bridge-batch-by-20261219`
- Marker：`MERGE-BRIDGE-BY-DONE`
- 隔离目录：`/work/bridge-merge-by1858-20261219-110211-23453`
- 会话临时目录：`/tmp/bridge-merge-by1858.LE3tZN`
- 目标：已结算待合支合入 `beta`，仅 push `beta` 一次；不推 `main`

## 0. Gate0

| 项 | 结果 |
|---|---|
| 宿主 | executor `/work/bridge`（workspace_info：control `hcss-ecs-47d5`）；hostname `325ef9a6cfd7` 仅记录，不单独作为沙箱证明 |
| `/work/bridge` | PASS：`git rev-parse --is-inside-work-tree` -> `true` |
| remote | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 broker） |
| insteadOf | PASS：`https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`、`git@github.com:`；cnb 同形 |
| 磁盘 | PASS：overlay 108G，Avail 106G（>=20G） |
| 隔离 | PASS：clone 目录唯一后缀；session `/tmp` 子目录独立 |

克隆配方：先查 `/work/bridge` remote 与 `insteadOf`，均就绪；再经 broker URL clone 到隔离目录（未匿名直连 github，未补 rewrite）。凭据由 capability broker 提供，不入日志。

## 1. 合前核对（ls-remote + clone 后 rev-parse）

开工时 `beta` 头：`212e81026ccb2e8213118f42507cf48dcf8feaf3`。

| 支 | 远端头 | 对 beta 祖先 | 独有提交 | 冒烟节 | merge-tree 预判 |
|---|---|---|---|---|---|
| `fix/merge-bridge-batch-bx-20261219`（6593） | `a4a8c01` | NO（父即 beta） | 1（仅报告） | PASS（报告含 build/test/dash/serve） | rc=0 无冲突 |
| `fix/canary-f26695a-bridge-20261219`（6598） | `f26695a` | NO | 1 / 落后 14 | **缺**（无结算报告；且支头 == `origin/main`） | rc=0（树差为空） |
| `fix/branch-cleanup-batch12b-20261219`（6588） | `c8fe7a9` | NO | 2（仅报告） | 有节但 **UNKNOWN**（纯报告，未跑构建/测试） | rc=0 无冲突 |

祖先 no-op 清理清单：无（三支均非 beta 祖先）。

跳过点名：`fix/canary-f26695a-bridge-20261219` 缺少冒烟节，且支头等于 `origin/main`（合入即等于把 main 带入 beta，违反禁合 main），故不合并、不删除。

## 2. 合入执行（基线 `212e810`）

| step | branch | merge commit | 结果 |
|---|---|---|---|
| 1 | `fix/merge-bridge-batch-bx-20261219` | `d5e30ab` | 干净合并（ort，仅新增报告） |
| 2 | `fix/branch-cleanup-batch12b-20261219` | `dec6bab` | 干净合并（ort，仅新增报告） |

- 冲突：无；未强解。
- `beta` 新头：`dec6bab3f4a992090c01bb6ab310a7aa2bd53a18`
- 未合并：`fix/canary-f26695a-bridge-20261219`（见上）。

## 3. 合后冒烟（最终头 `dec6bab`，真构建/测试 + 真启动）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | `BUILD_RC=0` | PASS |
| 关键包测试 | `go test -count=1 ./cmd/bridge ./internal/dash ./internal/dispatch ./internal/bridgedb` | `ok .../cmd/bridge 48.671s`；`ok .../internal/dash 14.048s`；`ok .../internal/dispatch 0.148s`；`ok .../internal/bridgedb 2.895s`；`TEST_RC=0` | PASS |
| dash 真启动/healthz | `./bridge-by dash -listen 127.0.0.1:18782 -interval 10 -history 5 -procs 0 -state "" -queue-state= -events-file "" -config <tmp>/backends.json -audit-file <tmp>/dash-audit.jsonl` + `curl http://127.0.0.1:18782/healthz` | `dash_pid=38131 alive=yes healthz_http=200 body={"ok":true}`；`dash_stop_rc=0` | PASS |
| serve 真启动/注册 | `RELAY_TOKEN=<redacted> ./bridge-by relay -listen 127.0.0.1:18783 -backend agent=127.0.0.1:18784` + `BRIDGE_TOKEN=<redacted> ./bridge-by serve -connect ws://127.0.0.1:18783/v1/tunnel/register -name agent -roots <tmp> -child-home <tmp>/home` | relay：`REGISTER OK name=agent remote=127.0.0.1:46632 mux=v2 close_fin=true`；serve：`reverse: connected name=agent relay=ws://127.0.0.1:18783/v1/tunnel/register mux=v2`；`relay_alive=yes serve_alive=yes`；`serve_stop_rc=0 relay_stop_rc=0` | PASS |

合后冒烟综合判定：**PASS**。

## 4. 仅 push beta 一次（含瞬时 502 重试）

```
# 第 1 次：HTTP 502，远端未变（仍 212e810）
error: RPC failed; HTTP 502 curl 22 The requested URL returned error: 502
PUSH_RC=1
# 退避后重试 1：成功
$ git push origin HEAD:beta
   212e810..dec6bab  HEAD -> beta
PUSH_RETRY_1_RC=0
```

push 前 `ls-remote beta=212e810` 等于本地基线；push 后 `ls-remote beta=dec6bab`。只推 `beta`，未推 `main`。

## 5. 源支删除尝试

| branch | 删除命令 | rc | 远端复核 |
|---|---|---|---|
| `fix/merge-bridge-batch-bx-20261219` | `git push origin --delete ...` | 0 | `[deleted]`；ls-remote 0 refs |
| `fix/branch-cleanup-batch12b-20261219` | `git push origin --delete ...` | 0 | `[deleted]`；ls-remote 0 refs |

403 清单：无。`fix/canary-f26695a-bridge-20261219` 未合并，保留未删。

## 6. 新问题

1. `fix/canary-f26695a-bridge-20261219`（6598）无结算报告/冒烟节，且支头等于 `origin/main`；本批跳过未合。建议单独确认该支是否已由 main/beta 收敛后清理。
2. `fix/branch-cleanup-batch12b-20261219` 有两个同题 settle 提交（`ac7d2cb`、`c8fe7a9`），报告冒烟为 UNKNOWN；仅文档影响，已记录。
3. push 首次遇 broker 瞬时 HTTP 502；远端未变，退避重试一次成功。

## 7. 判定

- 目标头：`dec6bab3f4a992090c01bb6ab310a7aa2bd53a18`（`beta`，已 push）
- 综合判定：**PASS**
