# 独立抽核 7659 / 7661 — PLAN

## 范围与硬约束

- 只读独立抽核：
  - 7659 `merge-owner-race-a`（bridge）：结算分支 `fix/merge-owner-race-a-20261222`，beta 合并头 `77e0890`，源提交 `6217a43`，源支已删。
  - 7661 `merge-newapi-next4`（newapi）：结算分支 `fix/merge-newapi-next4-20261222`，`migrate` 修复 `f593790` + gap92 合并 `e54ec55`，报告 `ab38b55`，`beta` 未推。
- 逐路核：远端头≠基线且 unique>0、marker、diff 真解、冒烟/测试真跑、owner entrypoint 部署形态；跨仓 403 如实 UNKNOWN，UNKNOWN≠PASS。
- 只推 `fix/audit-sample-7659-7661-20261222`；不合 beta/main、不部署；凭据经 broker/staged env，不落日志/报告/提交。

## 步骤

1. Gate0（hostname、/work、git、insteadOf、df）。
2. 机器门：bridge/newapi 远端 ls-remote 核头/基线/unique/marker/diff；7659 核源支删除与 merge tree 真解。
3. 7659 真跑：从 beta `77e0890` 隔离 worktree 构建二进制，跑 race-a smoke、coldstart smoke、Python 部署测试、Go 定向测试；核 owner entrypoint/compose/healthcheck/switch 形态。
4. 7661 真跑：核 `f593790` 修复与 `e54ec55` 合并树，跑 `py_compile`/`migrate.py --help`、gap92/gap90 等定向 node 测试；缺 wrangler/node_modules 时如实 UNKNOWN。
5. 写报告/证据/新问题/全流程，checkpoint 推送，最终自核并 done。

## 新问题 / 债务（待补全）

- 待审计后落盘。
