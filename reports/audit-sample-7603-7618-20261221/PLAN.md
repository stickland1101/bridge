# PLAN — audit sample 7603 / 7610 / 7618

## 已完成
- [x] Gate0 正面核落点（hostname `0b1423202689` ≠ `hcss-ecs-47d5`、`/work` 存在、`/work/bridge` git、origin 经 broker insteadOf、df 102G 可用）
- [x] 隔离 clone `/work/audit-sample-7603-7618-20261221T1452`；仅推 `fix/audit-sample-7603-7618-20261221`
- [x] live `ls-remote`：beta=`7bb058b`、main 当前=`6e16c990`（原基线 `53f7c50`，已记录漂移）、三支头独有提交 3/2/3
- [x] 7603：beta 402346e..7bb058b 11 个 first-parent 合并、11 支祖先 beta、11 源 ref 删除；真跑 build/vet/gate rc=0 + reconciler coldstart smoke rc=0
- [x] 7610：分支独有 2、marker/0-7 节/PLAN/17 evidence 齐；跨仓 403 复核 rc=128、newapi 本地对象命中、okx shallow 缺对象，UNKNOWN 边界保持
- [x] 7618：分支独有 3、报告 0-5 节/marker/脚本齐；真跑 fail-first rc=0、expect-pass rc=1 与报告原文一致
- [x] 发车清单与 UNKNOWN 逐项核；新问题/全流程/最终自核节写入报告

## 欠账（待同步到 Muse/keeper PLAN）
- [ ] 记录/处理 main 基线漂移 `53f7c50 → 6e16c990`（PR #52 from beta，14:40:58Z 外部合并）；审计/部署口径需 pin 结算时点基线并归因并发合并。
- [ ] lane-inbox done 收据区分控制面 host 与 executor host/lease id（当前均记 `hcss-ecs-47d5`，不能证明执行器落点）。
- [ ] 审计 lane 使用持久隔离目录并保持 checkpoint 推送，避免 lease migration 清空 `/tmp` 隔离 clone/证据。
- [ ] 7576 UNKNOWN 收口：补 `7544`/`7554` 权威映射；处理 `7552` race-b；清理 `fix/reconciler-owner-wiring2-20261221@25067a6` ref；补 `nightly-postsubmit` 仓库内报告。
- [ ] 跨仓只读能力 403（newapi/okx/one-agent/colab-lab）修复后复核 7596 B- 与 7594 远端头 UNKNOWN。
- [ ] 7603 待部署验证（授权后）：生产 canary 五表、`unicom-win`/WinRM、Docker compose 运行时、nightly 完整 PASS/cron、bridge-canary-owner 生产重跑（均保持 UNKNOWN）。
- [ ] 7618 后续修复 lane 让 `--expect-pass` 转 rc=0；事故现场状态归档；结构化错误分类等按 7618 报告 §4。
- [ ] 如需全项重放 7603 dash/retention/unicom/nightly/canary-owner smoke，在授权 `/work` checkout 执行并处理 `/tmp` 隔离路径门冲突。
