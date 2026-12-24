# ETH-TX443 ROOT R3 — checkpoint (假设表 + 探针证据)

Marker: CHECKPOINT-ETH-TX443-ROOT-R3-20261224

## 现网形态摘要（keeper 2026-12-24 09:19-09:24 CST）

- eth0 三窗: 93.66 (RX84.64 / TX9.02), 83.17 (RX2.40 / TX80.77), 39.63 (RX1.14 / TX38.49) MiB/min
- lo: 143.12 MiB/min 内 churn
- broker 15m bytes_out 仅 22KB（非 broker push）；60m 5.72MB 旧 push
- 外部连接全为本机 443 入站，对端 Cloudflare 段（162.158 / 104.22 / 104.23 / 108.162），一连接 Send-Q 235998
- docker stats NetIO 全 0B（host 网络，容器计数不可见）
- bridge sha-4a29a5f healthy
- BRIDGE_RELAY_ZSTD=on 但 executor zstd=false / frames=0 未生效
- BRIDGE_PUSH_SHADOW manifest 真行 UNKNOWN；8519 已静默 length 结算无实活 lane 仍 TX 高
- keeper 10:06 实测 eth0 30s 窗 RX17.16/TX16.30 总 33.47 MiB/min FAIL（09:49 窗 1.28 PASS 尖峰型）
- keeper 10:15 eth 回落 2.16MiB/min PASS 尖峰型；broker 60m 370KB PASS
- beta 新头 d1103c59（8523 merge-r29 合 8516/8517/8518）
- 前路 8520 fix/eth-tx443-root-20261224：远端不存在（ls-remote 无）
- 前路 8524 fix/eth-tx443-root-r2-20261224：远端不存在（ls-remote 无）
- 结论：从 beta 重做 checkpoint 先推，不依赖前路分支

## 假设表

| # | 假设 | 证据来源 | 待验证 |
|---|---|---|---|
| H1 | 443 外送来自控制面 relay 对执行端（经 Cloudflare 代理）的响应数据面，不是 broker push（15m bytes_out 22KB，60m 5.72MB 旧 push） | keeper 三窗 TX 尖峰、broker bytes_out | 探针 eth0 TX + 443 Send-Q + 服务计数 |
| H2 | 主要路径为 workspace-push（autopush / pushWorkspaceWithMode）或 session sync/transcript-sync 的全量重同步，无增量判据 | 8519 静默 length 结算无实活 lane 仍 TX 高；push-shadow manifest 真行 UNKNOWN | file:line + 日志计数 |
| H3 | 压缩未生效：BRIDGE_RELAY_ZSTD=on 但 executor zstd=false/frames=0，导致 443 外送为未压缩全量 | keeper 记录 | relay zstd 计数（frames=0） |
| H4 | push-shadow 未真正启用/未覆盖 autopush（shim.go:547 直接 PushDir），导致 shadow 不生效、仍全量推送 | 前序 push-shadow-wire-r3 报告新问题#1 | 清点调用面与 manifest 真行 |
| H5 | 无退避/去重/增量判据，单次或重复推送导致 TX 尖峰（30s/60s 窗 FAIL） | 09:49 vs 10:06 尖峰型 | 探针复测 + 代码 diff |

## 探针脚本

- 路径：`scripts/probe-eth-tx443-r3-20261224.sh`
- 指标：eth0 60s 窗 TX MiB/min + 443 对端 Send-Q + 相关服务进程计数
- 判据阈值：TX<=30 MiB/min, Send-Q<=1,000,000 bytes, procs<=200
- lane 不得修改判据；只做消费与复测

## 探针首跑（修改前）

```text
待执行：bash scripts/probe-eth-tx443-r3-20261224.sh 60
（本 checkpoint 环境为隔离 worktree /tmp/wt-eth-tx443-r3-20261224，无法读取控制面真实 eth0；
 现网数据以 keeper 三窗口径为基线，脚本供控制面复测使用。）
```
