# MEM-ADMIT-CGROUP-PSI-C-20261222（续 7708）

- 分支：`fix/mem-admit-cgroup-psi-c-20261222`
- marker：`MEM-ADMIT-CGROUP-PSI-C-DONE`（尚未声明）
- 续跑基线：`449736a8cd2aeabe0eeb88a5629d6b57d283c679`
  （`origin/fix/mem-admit-cgroup-psi-b-20261222`，基于 beta `176a35c2`）
- 约束：从 `449736a8` 续，只补剩余项；不整读大文件、不重做已在 checkpoint 的改动；
  只推本分支，不合 beta/main、不部署。

## Gate0（实核）

| 检查 | 结果 |
|---|---|
| hostname 不是 `hcss-ecs-47d5` | `cf3a990c1785`，通过 |
| `/work` 存在 | 通过（`/work/bridge` 等） |
| 目标仓是 git 仓 | `/work/bridge`，通过 |
| remote 经 insteadOf 指向 `code.stickland.top` broker | github https/ssh、cnb https/ssh 四条 rewrite，通过 |
| df 充足 | `/work` overlay 可用 100G（8% used），通过 |

结论：继续，非 BLOCKED。

## 初始 checkpoint

已从 `449736a8` 建分支并推送。`branch OK`（初推）。
后续按 30 分钟节奏补 checkpoint，完成后再声明 marker。
