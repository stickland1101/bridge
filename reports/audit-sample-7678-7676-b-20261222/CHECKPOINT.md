# 独立抽核续跑 checkpoint — 样本 7678 / 7676（bridge）

- 分支: `fix/audit-sample-7678-7676-b-20261222`
- marker: `AUDIT-SAMPLE-7678-7676-B-DONE`
- 基线: `main` / `origin/main` = `2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21`
- 上轮 checkpoint: `fix/audit-sample-7678-7676-20261222@20217d0`（7690 部署窗 cancelled，续跑）
- 状态: IN_PROGRESS（只推本支；未合并 main/beta；未部署）

## Gate0（实际执行）
- hostname `9e8255c7ea1b` != 控制面 `hcss-ecs-47d5`；12 位 hex 不单独证明沙箱。
- `/work` 存在；`/work/bridge` 为 git 仓；`/tmp/audit-b-wt` 为隔离 worktree。
- `origin` 经 `url.*.insteadOf` 指向 `https://code.stickland.top/v1/cred/.../bridge.git` broker（github/cnb https+ssh 共 4 条 rewrite）。
- `df -h /work`: overlay 108G，可用 106G（2%）。
- 未匿名直连 github.com 私仓；凭据值未入日志/报告/提交。

## 审计目标（当前远端头）
- 7678 `fix/pool-collapse-colaba-20261222` @ `c4d7ab956b1cdbc0cb10be884351f4f8a1c304d9`
- 7676 `fix/disk-retention-check-20261222` @ `6aae45fdf2bbf5516ebf6440ca7a42d2a1860d6b`
- 注意: 两目标支基于 `6e16c990`，当前 main `2fc3e39c` 含 PR#53 race-A；`diff main..target` 会显示删除 race-A 文件，属基线落后而非本支改动。

## 待办
- [ ] 7678 深核 + 隔离复跑红夹具/绿测试/验收/全包或定向包
- [ ] 7676 深核 + 隔离复跑 retention/wiring/install 冒烟/apply gate/告警
- [ ] 逐路结论、新问题节、全流程节、PLAN 欠账、最终报告与自核
