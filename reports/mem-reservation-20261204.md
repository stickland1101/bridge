# MEM-1 内存画像 + MB 预留 + 投影准入 — 实现报告

- 分支：`feat/mem-reservation-20261204`（基线 main 9098aa2，不合 main、不部署）
- 范围：只动 sched 预留/准入与 preflight 接线面；不动候选过滤（PIN-1 面）与 H2 成本公式
- 完成标记：见文末 MEM1-DONE

## 1. 画像表（agent 类 × lane 类 p90）与播种依据

代码常量：`internal/sched/memprofile.go`。可配覆盖：sched.json 可选段
`mem_profile.lanes[lane][agent_class]=MB`（`Policy.MemProfile`，缺省 nil → 全部用播种值）。

播种来源：现有静态 EstMB（`policy.go` DefaultPolicy `Remote.EstMB`：
**pi 200 / claude 300 / qoder 410 / default 300**）。lane 系数：build/test 类
（build-go / test-go / build-node / pytest）× **1.5 保守系数**，其余 lane ×1.0；
lane 画像不低于 agent 默认画像（防低估）。系数与播种值均为 MEM-1 估值，
**待 MEM-2 用真机 RSS p90 校准**。

| lane \ agent 类 | pi | claude | qoder | default |
|---|---|---|---|---|
| （未声明，agent 默认） | 200 | 300 | 410 | 300 |
| audit / crawl / merge | 200 | 300 | 410 | 300 |
| build-go / test-go / build-node / pytest | 300 | 450 | 615 | 450 |

准入 est 取值：`Policy.ProfileEstMB(agent, lane, declared)` = max(画像 p90, 声明 est_mb)；
声明只选 lane 类、不压低画像；未声明走 agent 类默认画像。

## 2. 声明通道接线图

```
派发侧 est_mb 参数 / lane 声明
        │  BRIDGE_EST_MB / BRIDGE_LANE（spec -env 白名单已加入，随会话 env 下发）
        ▼
acp-remote 启动读入（cmd/acp-remote/main.go：-est-mb > BRIDGE_EST_MB > RemoteCost(agent)；BRIDGE_LANE→cfg.lane）
bridge exec 同款读入（cmd/bridge/exec.go）
        ▼
preflight.Options{EstMB, Lane}（字段接线，preflight.go）
        ▼ 池路径（leased runtime）
mgr.Policy.ProfileEstMB(agent, lane, EstMB) → 画像 p90 与声明取大
        ▼
sched.ColabAdmissionForPoolClaimMB(cands, now, sessionSlots, estMB)
  ├─ 投影准入门（colab.go colabAdmissionMem）
  └─ 记一笔带 est_mb 的在途预留 ReserveInflightMB（colab-inflight.json，同文件同 TTL）
```

## 3. inflight MB 预留与旧格式兼容

- 文件仍是 `colab-inflight.json`（与租约文件同目录），`Reservations[backend]`
  扩展为预留清单：每笔 `{expires, est_mb}`；同时双写 v1 的 `expires` 计数数组。
- 写入 version=2；读时接受 0/1/2：v2 用 `reservations`，v1 只有 `expires` 时
  合成 est_mb=0 条目（计数不变、MB 合计 0，安全方向），老 count+expires_at 按 0 条。
- TTL/释放/续期与会话数预留同生命周期同路径：`ReleaseInflight` 去掉最早到期
  一笔且其 est_mb 一并释放（L3FIX2 释放点 acp-remote inflight.go / preflight 一并生效）；
  `RenewInflight` 续期保留该笔 est_mb；TTL 到期自动幻影清理。
- 新增 `InflightReservedMB(now)` 供投影门读取各后端预留合计。

## 4. 投影准入门

`colabAdmissionMem`（colab.go）在既有 `usedPct > MaxMemUsedPct` 门之后追加：

```
(MemTotal - MemAvail) + Σreserved_mb + est_mb  ≤  MaxMemUsedPct × MemTotal
```

est_mb 与 reserved_mb 都为 0 时不触发（与旧行为逐字一致）；会话数门不变。
判定走结构化日志 `msg=mem_admit`（backend/kind/admitted/used_mb/reserved_mb/
est_mb/projected_mb/limit_mb/mem_total_mb/max_mem_used_pct），拒绝同时带
`ColabAdmission{MemEstMB,MemReservedMB,MemProjectedMB,MemLimitMB}` 字段。

### 判定日志样例（6 路模拟验收实测节选，见 §6）

```json
{"msg":"mem_admit","backend":"colab-a","admitted":true,"used_mb":5000,"reserved_mb":0,"est_mb":200,"projected_mb":5200,"limit_mb":6800,"mem_total_mb":8000,"max_mem_used_pct":85}
{"msg":"mem_admit","backend":"colab-a","admitted":true,"used_mb":5000,"reserved_mb":1400,"est_mb":200,"projected_mb":6600,"limit_mb":6800,"mem_total_mb":8000,"max_mem_used_pct":85}
{"msg":"mem_admit","backend":"colab-a","admitted":true,"used_mb":5000,"reserved_mb":1600,"est_mb":200,"projected_mb":6800,"limit_mb":6800,"mem_total_mb":8000,"max_mem_used_pct":85}
{"msg":"mem_admit","backend":"colab-a","admitted":false,"used_mb":5000,"reserved_mb":1800,"est_mb":200,"projected_mb":7000,"limit_mb":6800,"mem_total_mb":8000,"max_mem_used_pct":85}
```

## 5. 单测与全量对账

新增（internal/sched/memprofile_test.go、colab_mem_test.go）：
- 画像播种值（全部 agent×lane 组合）、声明防低估取大、sched.json 覆盖与缺省回落；
- 投影门拒绝（6900>6800）、放行（6700≤6800）、含预留合计、est=0 旧行为不变；
- MB 预留记账/合计/释放同步、TTL 幻影清理、v1 旧格式双读 + 双写验证；
- 6 路混合 lane 验收测试 `TestMEM1SixLaneBurstAcceptance`。

对账：分支 `go test ./...` 全量绿（rc=0）；main 4da252d 同步重跑全量绿
（47 包 ok，0 FAIL）。期间 main 侧 `internal/sessionclient TestPumpAbnormalCloseExhaustion`
出现一次失败，双侧隔离重跑均通过 → 判定为 flake，失败集对称差为 0，无回归。

## 6. 验收（分支内实证 + 真机复验步骤）

分支内：`TestMEM1SixLaneBurstAcceptance` 用测试夹具模拟 6 路混合 lane
（audit/build-go/test-go/build-node/pytest/crawl，pi agent）对单台
8000MB/已用 5000MB/上限 85% 的池租约顺序 claim：6 路全部放行、零撞门等待，
预留合计 1600MB；第 7 路 merge 压线 6800 放行，第 8 路投影 7000>6800 拒绝且
不记账。判定日志节选见 §4。

生产真机验收（留复验 lane，不在本分支执行）：
1. 真机 6 路同时派发 6 个混合 lane 类会话（codeg 批量或 6 个 acp-remote，
   BRIDGE_LANE/BRIDGE_EST_MB 由派发侧注入）；
2. 核对 `colab-inflight.json` 出现 6 笔带 est_mb 的预留（version=2）；
3. 核对 journal 中 `msg=mem_admit` 6 条放行 + 预留合计递增序列，
   与影子对照一致；
4. 绑定完成后预留应被 L3FIX2 释放点清掉（TTL 60s 兜底）。

## 7. 与 PIN-1 的文件面协调记录

PIN-1（feat/pin-lease-20261204，现头 b6d0065）动 sched pin 实现/单测与
preflight pin_test；本 lane 动 `internal/sched/{memprofile.go,policy.go,
colab_pool.go,colab.go}` 与 `internal/preflight/preflight.go` 接线面、
cmd/acp-remote、cmd/bridge/exec、internal/agents/spec.go。重叠文件
（colab.go、preflight.go）按「先到先得、后者 rebase 并注明」处理；
本分支未改候选过滤与成本公式，与 PIN-1 无语义冲突。

## 8. 后续前置说明

- MEM-2（RSS 校准）：用真机各 lane 峰值 RSS p90 回填 `mem_profile.lanes`，
  替换 1.5 保守系数播种值；
- MEM-3（预测扩容）：在投影门之上叠加趋势预测（历史斜率 × 窗口），
  提前触发扩容/排空，与本 lane 的静态画像正交。

MEM1-DONE
