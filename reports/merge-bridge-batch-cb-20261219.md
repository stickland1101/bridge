MERGE-BRIDGE-CB-DONE

# Bridge Merge Batch CB Settlement Report

- 日期：2026-12-19（UTC）
- lane：`fix/merge-bridge-batch-cb-20261219`
- Marker：`MERGE-BRIDGE-CB-DONE`
- 隔离目录：`/work/bridge-merge-cb-2018b`
- 会话临时目录：`/tmp/merge-cb-2018b-sess`
- 目标：已结算待合报告支 6627（`fix/branch-cleanup-batch14-20261219`）、6622（`fix/merge-bridge-batch-ca-20261219`）等未合 beta 者合入 `beta`，仅 push `beta` 一次；合后 go 关键包测试 + 真启动冒烟 rc 原文；源支删除尝试 403 列清单。保护 main/beta/供PR支。
- 保护：`main`、`beta`、供 PR 支未误推。

## 0. Gate0

| 项 | 结果 |
|---|---|
| 宿主 | executor `/work/bridge`（workspace_info：control `hcss-ecs-47d5`，remote_root `/work/bridge`）；hostname `b0f0ce00f784` 仅记录，12 位 hex 不单独作为沙箱证明；租约 `BRIDGE_CRED_LEASE=lease-cred-prod-20261214` |
| `/work/bridge` | PASS：`git rev-parse --is-inside-work-tree` -> `true`（rc=0） |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 broker） |
| insteadOf | PASS：`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` <- `https://github.com/`、`git@github.com:`；cnb 同形 |
| 磁盘 | PASS：`overlay 108G ... Avail 104G`（>=20G；合后 `Avail 104G`） |
| 隔离 | PASS：clone 目录唯一后缀 `-2018b`；session `/tmp` 子目录独立；未共享 checkout |

克隆配方：先查 `/work/bridge` remote 与 `git config --get-regexp insteadOf`，两者均就绪；再经 broker URL `git clone --branch beta --single-branch https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git /work/bridge-merge-cb-2018b`，未匿名直连 github，无需手动补 rewrite。凭据由 capability broker 提供，不入日志。

## 1. 合前核对（ls-remote + clone 后 rev-parse）

开工时 `beta` 头：`c6e6dc7be258c390945288f41e623339e02f2612`（随前序 batch 推进）。

| 支 | 远端头 | 对 beta 祖先 | 独有提交 | 冒烟节 | 合并结果 |
|---|---|---|---|---|---|
| `fix/branch-cleanup-batch14-20261219`（6627） | `f893c75f5cff` | NO（落后 beta 2） | 2（report md + tsv） | 纯报告：报告原文“batch14 classification of 121 heads; 0 deletable”，无冒烟 | 干净合并（ort） |
| `fix/merge-bridge-batch-ca-20261219`（6622） | `f5a957e355a8` | NO（落后 beta 1） | 1（report md） | 纯报告：报告原文“纯报告，无冒烟”，无冒烟 | 干净合并（ort） |

祖先 no-op 清理清单：无（两支均非 `beta` 祖先，均带有独立报告提交）。

## 2. 合入执行（基线 `c6e6dc7`）

| step | branch | 结果 | 头 |
|---|---|---|---|
| 1 | `fix/branch-cleanup-batch14-20261219` | `Merge made by the 'ort' strategy.`（387 insertions，2 文件） | `92c95f8` |
| 2 | `fix/merge-bridge-batch-ca-20261219` | `Merge made by the 'ort' strategy.`（90 insertions，1 文件） | `e68048e` |

- 冲突：无；未强解、未跳过。
- `beta` 新头：`e68048e1256203d77d76f68862eba405f4be539c`
- 相对基线合计：4 个提交（2 个报告/tsv 提交 + 2 个 merge commit），净变更 3 个报告文件，+477 行；`git diff --check` 发现 tsv 文件的 trailing whitespace，非核心代码阻塞但已通过报告留痕。

## 3. 合后冒烟与关键包测试（最终头 `e68048e`）

| 模块 | 确切命令 | 结果原文 | 判定 |
|---|---|---|---|
| 全部 Go 包 | `go build ./...` | 无输出，`BUILD_RC=0` | 构建通过 |
| `cmd/bridge`, `internal/config` | `go test -count=1 ./cmd/bridge ./internal/config` | `ok  	github.com/stickland1101/bridge/cmd/bridge	46.782s`；`ok  	github.com/stickland1101/bridge/internal/config	0.005s`；`TEST_RC=0` | 测试通过 |
| 业务冒烟 / 关键路径 | `go run ./cmd/bridge --help`（真调用关键路径） | `Usage of bridge:\n  -config string ...`，`RC=0` | 冒烟通过 |

说明：本批合并对象均为已结算的报告和清理清单文档（6627/6622），无产品代码变更；按规定执行 Go 关键包测试与真启动/CLI 调用（`go run ./cmd/bridge --help`）验证树健康与核心命令响应。

## 4. 仅 push beta 一次

```
$ git ls-remote origin refs/heads/beta   # push 前
c6e6dc7be258c390945288f41e623339e02f2612  refs/heads/beta
$ git push origin HEAD:beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   c6e6dc7..e68048e  HEAD -> beta
PUSH_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
e68048e1256203d77d76f68862eba405f4be539c  refs/heads/beta
```

push 前远端 `beta` 等于本地基线；push 后等于本地头。只推 `beta` 一次，未 force，未推 `main`。

## 5. 源支删除尝试与 403 清单

| branch | 删除命令 | rc | 远端复核 |
|---|---|---|---|
| `fix/branch-cleanup-batch14-20261219` | `git push origin --delete fix/branch-cleanup-batch14-20261219` | 0（`- [deleted]`） | ls-remote 0 refs |
| `fix/merge-bridge-batch-ca-20261219` | `git push origin --delete fix/merge-bridge-batch-ca-20261219` | 0（`- [deleted]`） | ls-remote 0 refs |

403 清单：无（删除操作均正常返回 rc=0，未遭遇 403）。

## 6. 新问题

无。

## 7. 判定

- 目标头：`e68048e1256203d77d76f68862eba405f4be539c`（`beta`，已 push 并通过 `ls-remote` 自核）
- 源支：6627、6622 均已合入并删除
- 综合判定：**PASS**
