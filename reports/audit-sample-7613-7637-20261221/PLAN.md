# PLAN — audit sample 7613 / 7620 / 7623 / 7627 / 7628 / 7631 / 7633 / 7634 / 7637

- 目标 marker: `AUDIT-SAMPLE-7613-7637-DONE`（结算报告写入；本分支仅推送本审计支，不合 beta/main、不部署）
- [x] Gate0 正面核验：hostname `491e1f9609f7` != 控制面 `hcss-ecs-47d5`；`/work` 存在且 `/work/bridge` 为真正 git 仓；origin 经 `insteadOf` 指向 `code.stickland.top` broker；`df` 可用 104G
- [ ] 收集 9 路收据/分支/头/独有提交证据；跨仓 403 如实记 UNKNOWN 不洗 PASS
- [ ] 7627 bridge audit branch @13044f6：核头、独有提交、marker、冒烟节、diff 范围，并独立复跑代表 gate/reconciler smoke/acceptance
- [ ] 7613/7620/7623/7628/7631/7633/7634/7637：跨仓 ls-remote 403 边界核验，记录本地可得证据与 UNKNOWN
- [ ] 新问题节、全流程节（触碰资源/缺失兜底/欠账入 PLAN）、发车清单 UNKNOWN 逐项核
- [ ] 推送结算报告 + marker；推送后 ls-remote 自核 head != 基线且独有提交 >0
- [ ] 仅推本审计分支，不合并 beta/main，不部署，不删 ref，不输出任何凭据值
