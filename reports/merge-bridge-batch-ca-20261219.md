MERGE-BRIDGE-CA-DONE

# Bridge Merge Batch CA Settlement Report

- 日期：2026-12-19（UTC）
- lane：`fix/merge-bridge-batch-ca-20261219`
- Marker：`MERGE-BRIDGE-CA-DONE`
- 隔离目录：`/work/bridge-merge-ca-1933-20261219-113955-5117`
- 会话临时目录：`/tmp/merge-ca-1933-20261219-113955-5117`
- 目标：已结算待合报告支 6617、6615 合入 `beta`，仅 push `beta` 一次；合后只推本 lane 报告支；不推 `main`
- 保护：`main`、`live`、在飞 6591 未触碰

## 0. Gate0

| 项 | 结果 |
|---|---|
| 宿主 | executor `/work/bridge`（workspace_info：control `hcss-ecs-47d5`，remote_root `/work/bridge`）；hostname `252ee50ef3e3` 仅记录，12 位 hex 不单独作为沙箱证明；租约 `BRIDGE_CRED_LEASE=lease-cred-prod-20261214` |
| `/work/bridge` | PASS：`git rev-parse --is-inside-work-tree` -> `true`（rc=0） |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 broker） |
| insteadOf | PASS：`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` <- `https://github.com/`、`git@github.com:`；cnb 同形 |
| 磁盘 | PASS：`overlay 108G ... Avail 106G`（>=20G；合后 `Avail 101G`） |
| 隔离 | PASS：clone 目录唯一后缀 `-20261219-113955-5117`；session `/tmp` 子目录独立；未共享 checkout |

克隆配方：先查 `/work/bridge` remote 与 `git config --get-regexp insteadOf`，两者均就绪；再经 broker URL `git clone --branch beta --single-branch https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git <隔离目录>`，未匿名直连 github，无需手动补 rewrite。凭据由 capability broker 提供，不入日志。

## 1. 合前核对（ls-remote + clone 后 rev-parse）

开工时 `beta` 头：`41ea9afb2e5e2ee2c288c654e78076b2189746a6`；`main` 仅 ls-remote 记录（`f26695a03eacf03761b9837fa45e9dcfa36c0478`），未 fetch/checkout/push。

| 支 | 远端头 | 对 beta 祖先 | 独有提交 | 冒烟节 | 合并结果 |
|---|---|---|---|---|---|
| `fix/merge-bridge-batch-bz-20261219`（6617） | `a434333055ed` | NO，但 `beta` 是其祖先（落后 0） | 1（仅报告 md） | 纯报告：BZ 报告原文“纯报告，无冒烟” | fast-forward |
| `fix/bridge-disk-followup-20261219`（6615） | `5914d8a9ee46` | NO（落后 beta 23） | 2（1 个旧 merge 提交 + 1 个报告提交，均无 beta 之外的树变更，净差仅报告 md） | 纯报告：报告原文“纯报告，无冒烟” | 干净合并（ort） |

祖先 no-op 清理清单：无（两支均非 `beta` 祖先）。

## 2. 合入执行（基线 `41ea9af`）

| step | branch | 结果 | 头 |
|---|---|---|---|
| 1 | `fix/merge-bridge-batch-bz-20261219` | `Fast-forward`（86 insertions，1 文件） | `a434333` |
| 2 | `fix/bridge-disk-followup-20261219` | `Merge made by the 'ort' strategy.`（265 insertions，1 文件） | `c6e6dc7` |

- 冲突：无；未强解、未跳过。
- `beta` 新头：`c6e6dc7be258c390945288f41e623339e02f2612`
- 相对基线合计：4 个提交（3 个报告/旧 merge 提交 + 1 个 merge commit），净变更仅 2 个报告文件，+351 行（`git diff --stat 41ea9af..HEAD`）；`git diff --check` rc=0。

## 3. 合后冒烟（最终头 `c6e6dc7`）

| 模块 | 确切命令 | 结果原文 | 判定 |
|---|---|---|---|
| 全部 Go 包 | `go build ./...` | 依赖下载后无输出，`BUILD_RC=0` | 构建通过 |
| `cmd/bridge`、`internal/config` | `go test -count=1 ./cmd/bridge ./internal/config` | `ok github.com/stickland1101/bridge/cmd/bridge 53.393s`；`ok github.com/stickland1101/bridge/internal/config 0.005s`；`TEST_RC=0` | 关键包测试通过 |

说明：本批只新增报告文档，无受影响代码模块可做业务冒烟；按任务要求加跑 Go 关键包 build/test 作为合后树健康证据，不把 unit/build 冒充业务冒烟。两个源支报告均声明纯报告无冒烟（6615 报告另注明本轮只做只读检查与 `df`/`find`/`du`）。

## 4. 仅 push beta 一次

```
$ git ls-remote origin refs/heads/beta   # push 前
41ea9afb2e5e2ee2c288c654e78076b2189746a6  refs/heads/beta
$ git push origin HEAD:beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   41ea9af..c6e6dc7  HEAD -> beta
PUSH_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
c6e6dc7be258c390945288f41e623339e02f2612  refs/heads/beta
```

push 前远端 `beta` 等于本地基线；push 后等于本地头。只推 `beta` 一次，未 force，未推 `main`（推后 ls-remote 显示 `main=d8dbf4c3f18d`，为外部变动，本 lane 无 `main` push）。在飞 6591 支未读取、未合并、未删除。

## 5. 源支删除尝试

| branch | 删除命令 | rc | 远端复核 |
|---|---|---|---|
| `fix/merge-bridge-batch-bz-20261219` | `git push origin --delete fix/merge-bridge-batch-bz-20261219` | 0（`- [deleted]`） | ls-remote 0 refs |
| `fix/bridge-disk-followup-20261219` | `git push origin --delete fix/bridge-disk-followup-20261219` | 0（`- [deleted]`） | ls-remote 0 refs |

403 清单：无（未遇 403，也无瞬时 5xx 重试）。

## 6. 新问题

无。

## 7. 判定

- 目标头：`c6e6dc7be258c390945288f41e623339e02f2612`（`beta`，已 push 并 ls-remote 自核）
- 源支：6617、6615 均已合入并删除
- 本 lane 报告支：`fix/merge-bridge-batch-ca-20261219` 已推，**已结算待合**（未合入 `beta` 前不算完成）
- 综合判定：**PASS**
