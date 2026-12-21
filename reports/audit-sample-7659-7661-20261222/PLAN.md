# 独立抽核 7659 / 7661 — PLAN

## 范围与硬约束

- 只读独立抽核：
  - 7659 `merge-owner-race-a`（bridge）：结算分支 `fix/merge-owner-race-a-20261222` @ `3323f713`，beta 合并头 `77e0890`（合 `6217a43`，源支已删）。
  - 7661 `merge-newapi-next4`（newapi）：结算分支 `fix/merge-newapi-next4-20261222` @ `ab38b55`，`migrate` 修复 `f593790` + gap92 合并 `e54ec55`，`beta` 仍 `be666b5` 未推。
- 只推 `fix/audit-sample-7659-7661-20261222`；不合 beta/main、不部署；凭据经 broker/staged env，不落日志/报告/提交。

## 已执行步骤与结果

1. Gate0：hostname `19202af7a685` ≠ 控制面 `hcss-ecs-47d5`；`/work` 存在；bridge/newapi 为 git 仓；4 条 insteadOf 指向 broker；df 108G/107G 可用；newapi 默认 403 rc=128 如实记录，子 shell staged env 只读核头 rc=0。
2. 机器门：
   - 7659 DS 支 `3323f713` 对 `7bb058b` unique=2、对 main unique=2；beta 合并头 `77e0890` 对 `7bb058b` unique=4、对 main unique=3；tree 与 `6217a43` 相同；marker 在头内；源支已删 0 行；race-B 不入。
   - 7661 DS 支 `ab38b55` 对 `be666b5` unique=9、祖先成立；marker 在头内；对 beta diff 10 files +800/-12；`e54ec55` 双父合并逐文件核无损、`package.json` 228 段并集；gap92/gap89b/gap93 状态如实。
3. 7659 真跑：`go build ./...` rc=0、`go build -o` rc=0、`go vet ./...` rc=0；race-a smoke rc=0（SMOKE_PASS、第二 owner rc=1、disabled rc0、重启幂等）、coldstart smoke rc=0；4 个 Python 部署测试文件 8/11/13/11 tests 全 OK；Go 定向 2 tests PASS。owner entrypoint/compose/healthcheck/Dockerfile/run-control-compose/switch auto-create 形态逐项核读。
4. 7661 真跑：`py_compile` rc=0（基线对照 rc=1 SyntaxError 原文）、`--help` rc=0、从脚本 AST 取真实索引 SQL 在 SQLite 执行 rc=0；`node --check` 5 文件 rc=0；gap090 e2e 4、gap091 e2e 4、gap051 8、admin_affinity_ui 9、gap032 17、gap032_route 10、gap031 12、gap025 17、gap056 12、gap001 19 全 passed rc=0。wrangler 缺失、node_modules 缺失，wrangler HTTP 冒烟与整树 228 汇总标 UNKNOWN。
5. 报告/证据/PLAN 提交推送并自核头≠main 且 unique>0、marker 在头内；发 done 收据。

## 新问题 / 债务

1. **[复现环境/UNKNOWN] 7661 wrangler HTTP 冒烟与整树 228 汇总未独立复跑**：当前审计容器无 `wrangler`、无 `node_modules`/`web/node_modules`；仅保留 DS 报告命令/输出原文并标 UNKNOWN，不冒充独立 PASS；已用 10 个可运行的定向/相关 node 测试与 Python/SQLite 真执行补强。
2. **[证据口径] 7661 冒烟 HTTP 行未附完整脱敏 curl 命令与 shell rc 原文**：仅给 endpoint 路径、HTTP 状态与响应原文；建议后续补齐脱敏 curl + rc 证据。
3. **[欠账-已有] 7661 `scripts/migrate.py --local` 全量遍历**：wrangler 单语句启动开销大，240s 仅推进前 11 表；全量迁移仍 UNKNOWN，需优化批处理/本地 D1 后跑完整遍历。
4. **[欠账-已有] 7661 5 条既有 GAP-005 整树红**：基线既有、本轮新增红 0，未静默修；后续需修旧断言。
5. **[欠账-已有] `cached_token_rate_mode` 无写入方**：语义无上游证据，保持 UNKNOWN。
6. **[环境/已有] 7659 Docker CLI 缺失**：Docker-daemon compose/容器健康与生产八表行仍 UNKNOWN；需在批准的 Docker-capable 控制面主机按 handoff 部署验证；本轮未部署。
7. **[基础设施-已有] 默认 lane 对 newapi 403 rc=128**：需子 shell 加载 staged per-repo 能力 env；建议控制面统一 per-repo 能力选择。
8. **[流程] 7659 源支已删除后的追溯**：`6217a43` 仍在 beta `77e0890` 父链且 tree diff rc=0；后续删除源支应继续记录合并提交可达性。
