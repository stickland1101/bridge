# 独立抽核 checkpoint — 7659 / 7661

- 分支：`fix/audit-sample-7659-7661-20261222`
- 基线：`main` = `6e16c990f561f366b89eff60513c6ed94fa47a55`
- 目标 marker：`AUDIT-SAMPLE-7659-7661-DONE`
- 状态：FINAL_READY（只推本支；未合 beta/main；未部署）

## Gate0 已通过

- hostname `19202af7a685` ≠ 控制面 `hcss-ecs-47d5`；12-hex 不单独当沙箱证明。
- `/work` 存在，`/work/bridge`、`/work/newapi` 为 git 仓库；独立 worktree `audit-7659-7661`、`audit-7659-bridge`、`audit-7661-newapi`。
- remote 经 insteadOf 指向 broker `code.stickland.top`；df 108G 可用 107G；newapi 默认 403 rc=128，子 shell staged env 只读核头/fetch rc=0，未打印凭据值。

## 结论

- 7659 **PASS**：beta `77e0890` 树等于源 `6217a43`（diff 空）、对基线 13 files +1006/-5；源支已删、race-B 不入；owner entrypoint/healthcheck/compose/Dockerfile/switch auto-create 形态齐全；race-a smoke/coldstart rc=0、4 个 Python 测试全 OK、Go build/vet + 定向 2 tests rc=0；Docker/prod UNKNOWN 如实声明。
- 7661 **PASS（含独立未复跑 UNKNOWN）**：beta 未推仍 `be666b5`；DS 支 `ab38b55` unique=9；`f593790` 修复 `migrate.py:389`（py_compile rc=0、基线对照 SyntaxError rc=1、--help rc=0、真实索引 SQLite rc=0）；`e54ec55` 双父合并逐文件无损、package.json 228 段并集；10 个定向节点测试 rc=0；wrangler HTTP 冒烟/整树 228 汇总因缺 wrangler/node_modules 标 UNKNOWN，不冒充 PASS。

## 证据

`reports/audit-sample-7659-7661-20261222/evidence/`：machine_gate_7659/7661、merge_integrity_7659/7661、tests_7659/7661、go_tests_7659、extra_7661、gap89b_check_7661、receipts；另见 `evidence/post_push_selfcheck.txt`。
