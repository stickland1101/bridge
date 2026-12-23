# OSS failsafe shadow pilot r2 (20261223)

marker: OSS-FAILSAFE-SHADOW-R2-CHECKPOINT

Branch: feat/oss-failsafe-shadow-r2-20261223
Base: origin/main (880dd982)

## 目标

在现网最小决策面接入 failsafe-go 做**shadow 对照**：同输入双跑，只记录
decision diff，不改变现网决策。r2 successor（8395 Gate0 误判零交付后重派）。

## 选定面

spawn 熔断最小面：`cmd/acp-remote/spawn_breaker.go`
- live 决策：`spawnBreakerOpen` / `filterSpawnBreakerTargets`（失败即开，
  TTL 固定窗口）。
- shadow：failsafe-go circuit breaker，按同一失败样本序列独立演进，
  仅在 live/shadow 决策不同时写一行 diff。
- 出口：`BRIDGE_FAILSAFE_SHADOW_LEDGER`（JSONL，未设置则不落盘）。

## Shadow 出口（登记）

- 切流条件：观察期内 diff 样本 >=N 且 shadow 未出现 live 为 closed、
  shadow 为 open 的误开方向；由 owner 复核后另行任务切流。
- 观察期：>=7 天。
- 拆旧日期：切流后 <=7 天复审，删除 live 熔断或 shadow 代码。
- 本任务不切流，不改现网决策。

## 计划

1. checkpoint 分支（本文件）。
2. fail-first 脚本：证明现网无 shadow diff 记录（红）。
3. 引入 failsafe-go，实现 shadow 对照 + diff 记录。
4. 同脚本变绿；PASS_TO_PASS 现网决策不变。
5. 真冒烟：起被改模块关键路径、注入失败样本、实读 diff 行。
6. 结算：marker、分支头自核、登记面、冒烟命令+rc、新问题节。

## 登记面（待实现后补全）

- registry/env/双写面/冲突面/schema：实现后逐项登记。
