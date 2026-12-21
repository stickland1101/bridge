# PLAN — audit sample 7613 / 7620 / 7623 / 7627 / 7628 / 7631 / 7633 / 7634 / 7637

- 目标 marker: `AUDIT-SAMPLE-7613-7637-DONE`（结算报告已写入；仅推本审计支，不合 beta/main、不部署）
- [x] Gate0 正面核验：hostname `491e1f9609f7` / 迁移后 `446d0ea5206f` != 控制面 `hcss-ecs-47d5`；`/work` 存在且 `/work/bridge` 为真正 git 仓；origin 经 `insteadOf` 指向 `code.stickland.top` broker；`df` 可用 103G
- [x] 收集 9 路收据/分支/头/独有提交证据；跨仓 403 如实记 UNKNOWN 不洗 PASS（见 `evidence/gate0_and_pins.log`、`evidence/receipts_summary.log`）
- [x] 7627 bridge audit branch @13044f6：核头、独有=4、marker、冒烟节、纯报告 diff 范围，并独立复跑 build/vet/merge-gate/reconciler smoke/7618 acceptance（raw rc 见 `evidence/7627_*.log`）
- [x] 7613/7620/7623/7628/7631/7633/7634/7637：跨仓 ls-remote 403 边界核验，全部 B-/UNKNOWN 不 PASS；本地对象缺失 rc=128
- [x] 新问题节、全流程节（触碰资源/缺失兜底/欠账入 PLAN）、发车清单 UNKNOWN 逐项核
- [x] 推送结算报告 + marker；推送后 ls-remote 自核 head != 基线且独有提交 >0（见 done 收据/自核）
- [x] 仅推本审计分支，不合并 beta/main，不部署，不删 ref，不输出任何凭据值

## 欠账（同步报告 §6.3）
- [ ] 补第 10 条抽核 lane→branch/commit/marker 映射（任务称 10 条，清单仅 9 条）。
- [ ] 修复跨仓只读 403（colab-lab/newapi/okx/one-agent），解除 8 路远端头/独有/diff/marker/测试复现 UNKNOWN。
- [ ] 收口 7613 PLAN/lane-inbox 缺失与会话迁移记录；收口 7628 源支删除 403（`0fbc52d` 仍在）。
- [ ] 403 解除后复核 7631 新问题节与 gap88@00f5e08 package.json 冲突；复核 7637 trace 修复。
- [ ] lane-inbox 收据区分控制面 host 与真实 executor host/lease id，修复 `"host": "hcss-ecs-47d5"`、`"$BRIDGE_TRACE_ID"` 字面值。
- [ ] pin main 漂移 `53f7c50 → 6e16c99`（PR #52）；审计/发车用实时 ls-remote 基线。
- [ ] 审计 lane 固定持久目录 + 每 30 分钟 checkpoint，降低 lease migration 清空 `/tmp` 风险。
- [ ] 7627 报告内未闭合欠账：7544/7554/7552 映射、nightly 报告、7603 全项冒烟、7618 事故日志/expect-pass 转 rc=0、生产 canary/部署 UNKNOWN。
