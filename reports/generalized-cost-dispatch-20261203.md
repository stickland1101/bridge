# P3-H2 广义成本派发（影子模式）报告（原任务文件名指针）

完整报告见：[`generalized-cost-dispatch-h2-20261203.md`](./generalized-cost-dispatch-h2-20261203.md)。

- 分支 `feat/generalized-cost-dispatch-20261203`（分支-only，未合 main、未部署、未打包）
- 基线 `origin/main` = `74fbe58`；实现 `f8e32b9`；单测 `db26f34`
- 结论：默认关打分逐字一致；`floor.include_leased_pools=true` 时启用危害感知广义成本排序；
  全量 47 包绿（run2 47 ok/0 FAIL，与基线一致；run1 的 sessionclient 用例经单跑 3/3 定性为 flaky）。

H2-COST-DISPATCH-DONE
