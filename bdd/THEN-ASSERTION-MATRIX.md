# Then→断言追溯矩阵契约 v1（2027-01-02 BDD 机器化，keeper 侧 71218240 对齐口径）

每条 Then 绑定可执行断言：godog step（Go）/ Playwright 页面文本断言（UI）/
snapshot 断言（状态面）。CI green-gate `bdd_gate()` 产出
`bdd-artifacts/then-assertion-matrix.json`（随 bdd-artifacts artifact 上传），
ci-envelope `bdd.then_matrix` 带同内容。任一 Then 无绑定或断言未跑 = 红；
`scenario_count>0` 防假绿保留；0 Then 同样判红。

## 格式（schema=then-assertion-matrix/v1）

```json
{"schema":"then-assertion-matrix/v1","feature_hash":"<sha256>","run_id":"<Actions run id>",
 "coverage":{"then_total":3,"bound":3,"executed":3,"passed":3,"coverage_pct":100.0},
 "rows":[{"then_id":"dash_overview:<scenario>:T1","scenario":"...","feature":"bdd/features/dash_overview.feature",
          "then_text":"渲染文本不含 \"Error\" 残留",
          "assertion":{"kind":"playwright","location":"bdd/bdd_test.go:noErrorResidue","pattern":"^...$"},
          "result":"passed"}]}
```

- `then_id`：`<feature 文件名去扩展>:<scenario 名>:T<Then 段序号>`，稳定可引用。
- `assertion.kind`：`godog|playwright|snapshot`；`location`：`文件:函数`（断言位置）。
- `result`：`passed|failed|not_run|unbound`；后三者任一出现 gate 红。
- `coverage_pct` = passed/then_total×100；真行口径覆盖率 100% 才算全绑定已跑。

## 盲写 step 三分离

红阶段：场景作者只给 .feature 场景（Then 冻结入 then_hash/feature_hash），
不给实现；step 作者盲写绑定断言（只见场景不见实现 diff）；实现者绿/蓝期
禁改 .feature 与 step 断言（漂移三查 + 矩阵 result 机器判）。三者分离防
Then 被实现反向改写、断言写成恒真。
