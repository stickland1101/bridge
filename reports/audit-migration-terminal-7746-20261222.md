# 独立审计 7746：池塌迁移终局 P0（checkpoint）

- marker: `AUDIT-MIGRATION-TERMINAL-7746-DONE`（本文件为进行中 checkpoint，最终节完成后置 DONE 结论）
- audit branch: `fix/audit-migration-terminal-7746-20261222`
- audited: `fix/migration-exhausted-terminal-20261222@1be08e26`
- baseline: `2fc3e39c`（origin/main；与 origin/beta 176a35c 的 merge-base）
- auditor: subq（DS 作者，独立复核）

## Gate0

- hostname `d1785448cde5`（12 位 hex 仅记录，不单独证明沙箱；非控制面 `hcss-ecs-47d5`）。
- `/work` 存在，`/work/bridge` 为 git 仓；origin 经 `url.*.insteadOf`（github/cnb → code.stickland.top broker）访问，未匿名直连 github.com。
- `df -h /work`：overlay 108G，可用 106G。
- 未读取/记录任何凭据值。

## 已完成核验（checkpoint）

- 基线红：`/work/audit-7746-base`（2fc3e39c + 分支 acceptance 脚本）`acceptance.sh` → F2P-1/2/3 fail、PROBE-1/2 pass，`BASE_ACCEPT_RC=0`。
- 修复绿：`/work/audit-7746`（1be08e26）`acceptance.sh --expect-pass` → 全 5 项 pass，`FIX_ACCEPT_RC=0`。

## 待完成

- 静态深核：FI recoverable 分类、noalt-wait `suspendActive`、checkpoint `dirty_target` 误报、告警窗口、池轮转。
- 整树 `go build ./... && go vet ./...`；`cmd/acp-remote` 全包 test。
- 二进制冷启冒烟 + `BRIDGE_SESSION_NOALT_SUSPEND=off` 逃生开关实测。
- shadow/双写登记核对；与 beta `176a35c` 试合冲突预判（仅 7746 一支）。
- 最终结论 PASS / B- / 退回 / D+ 与确切修复路径。
