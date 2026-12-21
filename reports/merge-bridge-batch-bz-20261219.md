MERGE-BRIDGE-BZ-DONE

# Bridge Merge Batch BZ Settlement Report

- 日期：2026-12-19（UTC）
- lane：`fix/merge-bridge-batch-bz-20261219`
- Marker：`MERGE-BRIDGE-BZ-DONE`
- 隔离目录：`/work/bridge-merge-bz-1918`
- 会话临时目录：`/tmp/bridge-merge-bz-1918-sess`
- 目标：已结算待合报告支 6611、6609 合入 `beta`，仅 push `beta` 一次；不推 `main`
- 保护：`main`、`live`、在飞 6615 未触碰

## 0. Gate0

| 项 | 结果 |
|---|---|
| 宿主 | executor `/work/bridge`（workspace_info：control `hcss-ecs-47d5`，remote_root `/work/bridge`）；hostname `b0f0ce00f784` 仅记录，12 位 hex 不单独作为沙箱证明；租约 `BRIDGE_CRED_LEASE=lease-cred-prod-20261214` |
| `/work/bridge` | PASS：`git rev-parse --is-inside-work-tree` -> `true`（rc=0） |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 broker） |
| insteadOf | PASS：`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` <- `https://github.com/`、`git@github.com:`；cnb 同形 |
| 磁盘 | PASS：`overlay 108G ... Avail 107G`（>=20G） |
| 隔离 | PASS：clone 目录唯一后缀 `-1918`；session `/tmp` 子目录独立；未共享 checkout |

克隆配方：先查 `/work/bridge` remote 与 `git config --get-regexp insteadOf`，两者均就绪；再经 broker URL `git clone --no-tags https://github.com/stickland1101/bridge.git /work/bridge-merge-bz-1918`（insteadOf 自动改写到 broker，未匿名直连 github，无需手动补 rewrite）。凭据由 capability broker 提供，不入日志。

## 1. 合前核对（ls-remote + clone 后 rev-parse）

开工时 `beta` 头：`dec6bab3f4a992090c01bb6ab310a7aa2bd53a18`。

| 支 | 远端头 | 对 beta 祖先 | 独有提交 | 冒烟节 | 合并结果 |
|---|---|---|---|---|---|
| `fix/branch-cleanup-batch13-20261219`（6611） | `4544f7e` | NO（落后 beta 5） | 2（仅报告 md+tsv） | 纯报告：报告原文“no code module was changed ... 0 x 403”，无冒烟 | 干净合并（ort） |
| `fix/merge-bridge-batch-by-20261219`（6609） | `9569fcd` | NO，但 `beta` 是其祖先 | 1（仅报告 md） | 有：BY 报告含 build/test/dash/serve 冒烟节 | fast-forward |

祖先 no-op 清理清单：无（两支均非 `beta` 祖先；6609 反向包含 `beta`，以 ff 合入）。

## 2. 合入执行（基线 `dec6bab`）

| step | branch | 结果 | 头 |
|---|---|---|---|
| 1 | `fix/merge-bridge-batch-by-20261219` | `Updating dec6bab..9569fcd` / `Fast-forward`（93 insertions） | `9569fcd` |
| 2 | `fix/branch-cleanup-batch13-20261219` | `Merge made by the 'ort' strategy.`（347 insertions，2 文件） | `41ea9af` |

- 冲突：无；未强解。
- `beta` 新头：`41ea9afb2e5e2ee2c288c654e78076b2189746a6`
- 相对基线合计：4 个提交（3 个报告提交 + 1 个 merge commit），仅 3 个报告文件，+440 行。

## 3. 合后冒烟（最终头 `41ea9af`）

| 模块 | 确切命令 | 结果原文 | 判定 |
|---|---|---|---|
| 受影响代码模块 | 无（仅 `reports/*.md`、`reports/*.tsv` 变更） | `git diff --stat dec6bab..41ea9af`：3 files changed, 440 insertions(+)；无 `.go`/构建/配置/前端文件 | 纯报告，无冒烟 |

说明：本批只新增报告文档，无代码模块可冒烟；不把 unit/build 冒充冒烟。源支冒烟证据见各自报告（6609 报告含真构建/测试/启动节；6611 报告明确声明纯报告无冒烟）。

## 4. 仅 push beta 一次

```
$ git push origin HEAD:beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   dec6bab..41ea9af  HEAD -> beta
PUSH_RC=0
```

push 前 `ls-remote beta=dec6bab` 等于本地基线；push 后 `ls-remote beta=41ea9af` 等于本地头。只推 `beta` 一次，未推 `main`，未 force。

## 5. 源支删除尝试

| branch | 删除命令 | rc | 远端复核 |
|---|---|---|---|
| `fix/branch-cleanup-batch13-20261219` | `git push origin --delete fix/branch-cleanup-batch13-20261219` | 0（`- [deleted]`） | ls-remote 0 refs |
| `fix/merge-bridge-batch-by-20261219` | 第 1 次同上 | 1（`HTTP 502`，未删） | 仍在 `9569fcd` |
| `fix/merge-bridge-batch-by-20261219` | 退避 5s 后第 1 次重试 | 0（`- [deleted]`） | ls-remote 0 refs |

403 清单：无（未遇 403）。

## 6. 新问题

1. 删除 6609 源支首次遇 broker 瞬时 `HTTP 502`（`send-pack: unexpected disconnect`），远端未变；退避重试一次成功。非阻塞，已解决。
2. 无其他新问题。

## 7. 判定

- 目标头：`41ea9afb2e5e2ee2c288c654e78076b2189746a6`（`beta`，已 push 并 ls-remote 自核）
- 源支：6611、6609 均已合入并删除
- 综合判定：**PASS**
