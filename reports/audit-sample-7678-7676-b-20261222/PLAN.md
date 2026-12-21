# PLAN — audit-sample-7678-7676-b

- [x] Gate0 正面核（hostname、/work、git 仓、insteadOf broker、df）
- [x] 核 main=2fc3e39、目标头/基线差异、隔离 worktree
- [ ] 深核 7678（pool-collapse-colaba @ c4d7ab9）并独立复跑红/绿/验收/冒烟
- [ ] 深核 7676（disk-retention-check @ 6aae45f）并独立复跑测试/入口冒烟/apply gate/告警
- [ ] 核两路报告章节、marker、单真相源、shadow 出口、部署形态、数据自造
- [ ] 终判逐路 PASS/B-/退回/D、修复路径点名、evidence、自核并推支
- [ ] 推支后 ls-remote 自核 head != 基线且 unique > 0，再 lane_notify done

## 性质
纯报告/证据分支，不改产品代码；被审分支测试在隔离 worktree 复跑。

## 欠账
- 待深核登记（不代改被审分支）。
