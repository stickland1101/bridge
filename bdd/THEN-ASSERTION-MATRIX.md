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

## 三层组合（2027-01-02 16:32 用户令）

- 场景层：一条 Then 一个断言点；复合 Then 拆场景/拆 Then，不许一条 Then 塞多断言。
- step 绑定层：矩阵记 Then→step；多 Then 共用同一断言 `bound` 只计一（去重计数），
  `bound_rows` 记绑定行数，verdict 以 bound_rows=then_total 判全绑定。
- 测试层：step 内调单元/集成/页面断言；红先写 step+断言、绿写实现、蓝不动 step。
- Examples 表参数化（Scenario Outline 展开入矩阵）+ 边界喂 property 测覆盖不变量。
- 分层断言：`assertion.layer` = S6-interface（页面/接口）/ S7-db-state（DB/状态）/
  S8-page-text（页面文本）。
