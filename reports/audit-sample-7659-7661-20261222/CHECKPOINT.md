# 独立抽核 checkpoint — 7659 / 7661

- 分支：`fix/audit-sample-7659-7661-20261222`
- 基线：`main` = `6e16c990f561f366b89eff60513c6ed94fa47a55`
- 目标 marker：`AUDIT-SAMPLE-7659-7661-DONE`
- 状态：IN_PROGRESS（只推本支；未合 beta/main；未部署）

## Gate0 已通过

- hostname `19202af7a685` ≠ 控制面 `hcss-ecs-47d5`；12-hex 不单独当沙箱证明。
- `/work` 存在，`/work/bridge`、`/work/newapi` 为 git 仓库；使用独立 worktree `/work/audit-7659-7661`、`/work/audit-7659-bridge`、`/work/audit-7661-newapi`。
- remote 经 insteadOf 指向 `code.stickland.top` broker；df 108G 可用 107G。
- bridge 默认 lane 可 ls-remote；newapi 默认 403，子 shell 经 capability staged env 只读 ls-remote/fetch rc=0，未打印凭据值。

## 已核事实（待最终整理）

- 7659：远端 beta `77e0890`、DS 支 `3323f713`；源支删除；merge tree 待核；owner 形态与真跑待复现。
- 7661：远端 newapi beta `be666b5`、DS 支 `ab38b55`（= e54ec55 + report）；`f593790` 修掉 `migrate.py:389` 多余逗号；待跑 py_compile/定向测试；wrangler 与 node_modules 当前缺失，HTTP 冒烟预计 UNKNOWN。
