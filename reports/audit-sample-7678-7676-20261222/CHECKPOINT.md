# 独立抽核 checkpoint — 样本 7678 / 7676（bridge）

- **分支**: `fix/audit-sample-7678-7676-20261222`
- **基线**: bridge `main` / `origin/main` = `6e16c990f561f366b89eff60513c6ed94fa47a55`
- **目标 marker**: `AUDIT-SAMPLE-7678-7676-DONE`
- **状态**: IN_PROGRESS（只推本支；未合并 beta/main；未部署；背压/canary UNKNOWN）
- **checkpoint 1**: 2026-12-21 17:30 UTC（早推，防池塌）

## Gate0（已实际执行）

- hostname `ba6b8d04279a` ≠ 控制面 `hcss-ecs-47d5`；12 位 hex 不单独证明沙箱。
- `/work` 存在；`/work/bridge` `rev-parse --is-inside-work-tree=true`。
- `origin` 经 `insteadOf` 指向 broker `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；GitHub/CNB rewrite 共 4 条存在。
- `df -h /work`：overlay 108G，可用 102G（6%），充足。
- 未匿名直连 github.com 私仓；无凭据值入日志/报告/提交。

## 抽核范围

|#|lane|分支|远端头|基线|unique|
|---|---|---|---|---|---|
|7678|pool-collapse-colaba|`fix/pool-collapse-colaba-20261222`|`c4d7ab956b1cdbc0cb10be884351f4f8a1c304d9`|`6e16c99`|9|
|7676|disk-retention-check|`fix/disk-retention-check-20261222`|`6aae45fdf2bbf5516ebf6440ca7a42d2a1860d6b`|`6e16c99`|5|

## 待办

- [ ] 深核 7678 diff：suspendCap 残留四态先红后绿、terminal4 覆盖缺口、pool 轮转/cooldown、单真相源与 shadow 登记。
- [ ] 深核 7676 diff：retention 接线 apply 门 / ack / realpath 复验 / codeg 永不入选。
- [ ] 逐路机器门、marker、冒烟节、新问题节、全流程节、PLAN 欠账。
- [ ] 独立隔离复跑关键测试与真冒烟（不信结算原文），保存原始 rc。
- [ ] 终判逐路 PASS/B-/退回/D+ 证据；推支后 ls-remote 自核 + lane_notify done。
