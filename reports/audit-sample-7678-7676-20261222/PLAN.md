# PLAN — audit-sample-7678-7676

- [x] Gate0 正面核（hostname、/work、git 仓、insteadOf broker、df）
- [x] 拉取目标远端头，核头 = ls-remote、基线 `6e16c99`、unique 9/5 > 0
- [ ] 深核 7678（pool-collapse-colaba @ c4d7ab9）：suspendCap 四态先红后绿、terminal4 覆盖缺口、真实 diff 与测试
- [ ] 深核 7676（disk-retention-check @ 6aae45f）：apply 门、ack、realpath 复验、codeg 永不入选
- [ ] 核两路报告 marker/冒烟节/新问题节/全流程节/shadow 登记/单真相源 lint
- [ ] 隔离 worktree 独立复跑关键测试与真冒烟，原始 rc 落盘 evidence/
- [ ] 终判逐路 PASS/B-/退回/D+ + 新问题节 + 全流程节 + 自核
- [ ] 推支后 ls-remote 自核并 lane_notify done（本提交推送后执行）

## 本审计支性质

纯报告/证据分支，无产品模块改动；修改模块冒烟不适用（已对可复现目标做独立定向复跑并附原始 rc）。

## 登记欠账（发现项，不代改被审分支）

- 待深核后登记。
