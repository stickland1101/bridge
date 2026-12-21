# WIP checkpoint 任务书模板与校验 — 结算报告

- Lane: `fix/wip-checkpoint-template-20261216`
- Marker: `WIP-CHECKPOINT-1303-DONE`
- Branch: `fix/wip-checkpoint-template-20261216`
- Base: `beta` @ `ce5feeb9791454457924d64f5d4bec24ac3eed78`
- Merge target: `beta`；`main` 不动
- 结论：模板、说明文档、校验脚本、单测与 docs bundle 回归完成；不改部署配置。

## Gate0 与隔离

- 同一 lane 的 Gate0：初始核验 `/work` 存在、`origin=stickland1101/bridge`、
  可用磁盘 ≥20G；会话迁移后重新核验（hostname 变化，`/work` 存在、可用 107G）。
  12 位 hex hostname 未单独作为沙箱证据。
- 子项 1 分支推送后，以 `origin/beta` @ `ce5feeb` 新建独立隔离 worktree
  `/work/bridge-wipcheckpoint1303` 与分支 `fix/wip-checkpoint-template-20261216`；
  会话临时目录 `/tmp/lane-lane-epochwip1303`。
- 只推本分支；未改部署配置、未重启、未改控制面。

## 复现背景

租约迁移/会话中断已多次导致只存在于本机 `/work` 的未提交 worktree 修改丢失：
执行路径模板没有强制过程中的持久化节奏，迁移若发生在收尾推送前，已完成工作会
全部消失。解决方向：任务书模板硬性要求 ≤15 分钟 checkpoint 推 WIP 分支（或
等价 bundle 持久化），并给出恢复步骤。

## 修复内容

| 文件 | 改动 |
| --- | --- |
| `docs/executor-guides/wip-checkpoint-template.md` | 新增任务书模板：强制 ≤15 分钟 checkpoint；首选 `git push origin HEAD:refs/heads/wip/<lane-id>`，备用 `git bundle` + sha256 + 持久化位置；迁移后恢复步骤（Gate0、`ls-remote` 找最新 WIP、显式 refspec `--filter=tree:0` 取回、bundle verify、继续最终分支/测试/推送/核对）；收尾 marker/`done` 顺序与安全边界。 |
| `docs/wip-checkpoint-20261216.md` | 背景、硬性要求、校验脚本用法、测试命令与范围边界说明。 |
| `scripts/validate-wip-checkpoint-template.py` | 零依赖校验脚本：检查 ≤15min 节奏、WIP push/等价持久化、恢复步骤、bundle 恢复、最终分支/marker/done 顺序、安全边界、验收清单；失败非零退出。 |
| `tests/test_wip_checkpoint_template.py` | 7 个单测：仓库模板通过、CLI 通过、缺节奏/缺持久化/缺恢复步骤/缺 done 顺序失败、CLI 负例非零退出。 |
| `docs/executor-guides/README.md` | 目录约定与 bundle 形状加入 WIP checkpoint 模板条目。 |
| `internal/docbundle/docbundle_test.go` | 仓内 executor guides bundle 回归锚点加入 `wip-checkpoint-template.md`。 |
| `Makefile` | 新增 `test-wip-checkpoint` 目标（校验脚本 + 单测）。 |

## 验收结果（相关测试）

```text
cd /work/bridge-wipcheckpoint1303
make test-wip-checkpoint
PASS: docs/executor-guides/wip-checkpoint-template.md: WIP checkpoint template valid
Ran 7 tests in 0.188s — OK

go test -timeout 90s ./internal/docbundle/...
ok  github.com/stickland1101/bridge/internal/docbundle  0.013s
```

回测说明：正例为仓内实际模板；负例分别破坏 ≤15min 节奏、WIP push/持久化、
恢复步骤、done 顺序，校验器均报 FAIL；`internal/docbundle` 回归确认新模板可从
`docs/executor-guides/` 正常打包进 manifest。未改部署配置，无部署/重启回测。

## 推送与远端核对

推送命令：`git push origin HEAD:refs/heads/fix/wip-checkpoint-template-20261216`；
远端 HEAD 以 `git ls-remote --heads origin refs/heads/fix/wip-checkpoint-template-20261216`
为准（结算摘要记录本地/远端一致 SHA）。未推送 `main`/`beta`。

## 新问题

无。
