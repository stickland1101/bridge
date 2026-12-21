# 阶段 4 回测：探活分级 + 事件化推送

分支：`fix/probe-tiering-phase4-20261212`　标记：`PROBE-TIERING-PHASE4-DONE`
基线：`beta@590f8e5`　改动范围：`internal/dash`、`internal/router`（仅新增 `AllDue`/缓存行，路由判定不变）、`cmd/bridge/dash.go`

## 1. 做了什么

### 1.1 探活分级（probe tiering）

- 分档规则、间隔、容差、计数权重全部集中在 `internal/dash/probe_tier.go`：
  - 默认档位常量：`DefaultProbeCriticalS=5` / `DefaultProbeNormalS=15` / `DefaultProbeLowS=30`；
  - 默认规则（`DefaultProbeTierPolicy`）：`kind=colab` → low；`priority>=20` → critical；
    `priority>=10` → normal；其余 → default(low)。规则列表顺序匹配，先命中先用；
  - `probeDueSlack=1s`：采集 ticker 与档位同量级时的到点容差（保证关键档在抖动下不漏轮）；
  - `ProbeTierPolicy` 可用 `-probe-tiers <json>` 覆盖（`critical_s`/`normal_s`/`low_s`/`rules`/
    `default`/`promote_on_change`/`promote_rounds`），`-probe-tiers off` 回滚成改动前的每轮全量采集。
- 只对到点的对象真采：
  - 传统后端：`router.AllDue(ctx, due)` 只对到点的后端探活（先清该后端健康缓存），
    未到点的用 `cachedRowLocked` 合成本轮行，**不发任何请求**；
  - sysinfo / procs：`sampleSys`/`sampleProcs` 只在到点轮真打，未到点回填上一轮样本
    （卡片显示 `fresh:false` + `probe_ts`，趋势不重复补点）；
  - 动态卡片（colab 租约卡 / server 卡）：只探到点的，未到点用 `carryPrevCard` 搬回上一轮
    探活字段（不重打请求、不伪造健康台账观察）。
- 状态变更提升：`PromoteOnChange` 打开时，观察到状态变化（ok/err 文本变化）后把该对象
  提升回 critical 档确认 `PromoteRounds`（默认 2）轮 —— 慢档后端的状态变更以 5s 粒度被确认。

### 1.2 事件化推送（eventization）

`internal/dash/event_push.go`：

- `stateSignature(snapshot)` 给**结构性状态**算指纹：后端 ok/note/err/state、租约、colab 控制、
  relay 组与成员、任务历史、档位上限等；曲线指标（latency/active/sessions/sys/history/procs/
  probe_ts/fresh）、queue、providers、sched 水位、relay 的 updated/stale **不计入指纹**。
- 指纹变化才推进 `Snapshot.Rev`。页面每 5s 拉 `GET /api/state?rev=<上一轮 rev>`：
  - rev 相同 → 回增量 `{"unchanged":true, backends:[曲线指标], queue, providers, sched_live,
    relay_live, probe}`，不含整份趋势/进程表/租约列表；
  - rev 不同、`rev` 缺失（首屏）、或 `?full=1` → 回全量快照。
- 前端 `internal/dash/page.go` 的 `applyDelta()` 把增量合进上一份全量再重绘，曲线仍每 5s 前进一格；
  手上没有全量时会立刻重拉一次全量（不会渲染空帧）。
- 计数：`/api/dash/probe-stats` 暴露 `state_pushes.full_pushes/heartbeats/full_bytes/heartbeat_bytes`。

## 2. 订单要求的复测证据（本分支已跑）

```bash
export PATH=/usr/local/go/bin:$PATH
cd <repo>
go vet ./internal/dash/ ./internal/router/ ./cmd/bridge/
go test ./internal/dash/ -run 'TestProbe|TestState' -v
go test ./internal/dash/ ./internal/router/ ./cmd/bridge/
```

关键单测（都已绿）：

| 测试 | 断言 |
|---|---|
| `TestProbeTierBoundaries` | priority 20/25→critical、19/10→normal、9/0→low；`kind=colab, priority=30` → low（规则顺序） |
| `TestProbeTierGlobRule` | `name_globs` 规则可覆盖 priority 规则 |
| `TestProbeTierIntervalsDefault` / `...FromFile` | 默认 5/15/30；JSON 覆盖生效且缺项沿用默认 |
| `TestProbeVolumeReduction` | 关键1/普通1/低2、5s 轮次 36 轮：**基线 432 → 实探 180，降幅 58.3%**（目标 ≥50%），critical 档实探 == 36 轮 × 权重 |
| `TestProbeDueSlackKeepsCriticalEveryRound` | ticker 提前 200ms 时关键档仍每轮到点（显示延迟不劣化） |
| `TestProbeGatePromotesOnChange` | low 档状态翻转后 5s 内必再探（变更确认回到 5s 档） |
| `TestStateSignatureIgnoresCurve` | 只有曲线/TS/queue 变化时指纹不变；`ok` 翻转、后端增减时指纹必变 |
| `TestStatePushFullOnlyOnChange` | 状态未变 → `stateResponse` 回 `stateHeartbeat{unchanged:true}`；rev 落后/首屏/`?full=1` → 回全量 |
| `TestStateEndpointEventizedPush` | 走真实 Handler：首屏全量含 `history`；带相同 rev 回增量且**字节显著更小**（实测 full=6204B / heartbeat=1085B）；后端下线后 rev 前进并回全量；计数 `full=2 heartbeat=1` |
| `TestProbeTierCutsLowPrioritySampling` | priority=0 的后端 3 轮内 sysinfo/procs 各只打 **1** 次；未到点轮次仍有画像、`fresh=false`、趋势只 1 点；`-probe-tiers` 关闭后恢复每轮都采 |
| `TestProbeStatsEndpoint` | `/api/dash/probe-stats` 的 `enabled`、`intervals_s`（5/15/30）、计数已累计 |

## 3. 上线后在线复验项

### 3.1 探活请求量下降

```bash
# 控制面 dash 进程的计数（每 5 分钟还会往 stderr 打一行 probe-stats）
curl -s http://127.0.0.1:8765/api/dash/probe-stats | jq '{enabled,round,probes,baseline_probes,reduction,by_tier,intervals_s}'
```

判据：

- `baseline_probes` 每轮应等于「传统后端数 × 3 + 动态卡片数 × 1」；
- `reduction` 稳定在 **0.5 以上**（默认分档、priority 分布正常时约 0.55～0.7）；
  `by_tier.critical` 应 ≈ 关键后端数 × 3 × 轮数（关键档不降速）。
- 交叉验证（执行端侧）：在执行端 `ss -i`/网卡计数或 nginx access log 上数 `/v1/health`、
  `/v1/sysinfo`、`/v1/procs` 的速率，改前后对比应为同比例下降。

### 3.2 dash 显示延迟不劣化

```bash
# 关键后端：每轮都应探（5s 一轮，与改前一致）
curl -s 'http://127.0.0.1:8765/api/state?full=1' | jq '.backends[] | select(.priority>=20) | {name,probe_ts,fresh,ok}'
# 隔 5s 再拉一次，probe_ts 必须前进
```

在线制造一次状态变更（例如给某关键后端 `systemctl stop bridge-serve` 或改 backends.json 让其不可达）：

- 关键后端：下一次 5s 轮次即翻红（`ok:false` + `state_text`），与改动前一致；
- 慢档后端：最迟 `档位间隔 + 5s` 翻红（默认 low 为 ≤35s），随后 2 轮按 5s 确认；
- 页面侧：`rev` 在同一时刻前进，浏览器收到的响应由 `unchanged:true` 变为全量，
  Network 面板可见「全量只在状态变更时出现」。

### 3.3 事件化推送的收益核对

```bash
curl -s http://127.0.0.1:8765/api/dash/probe-stats | jq '.state_pushes'
```

- 稳态（状态不变）时 `heartbeats` 应远多于 `full_pushes`；
- `heartbeat_bytes / heartbeats` 应显著小于 `full_bytes / full_pushes`（首屏/变更才有全量）；
- 若 `full_pushes` 异常增长，说明指纹里混进了每轮都变的字段：先看 `probe-stats` 的 `last_rev`
  增速，再对照 `stateSignature` 的注释确认该字段是否应计入。

### 3.4 后端状态显示正确性

- 概览里每张卡片的 `ok/state/state_text/online` 应与执行端真实状态一致；
- 慢档卡片的 `probe_ts` 会落后于当前时间（≤档位间隔），`fresh:false`，但**数值不得为空/归零**；
- 趋势图每个后端仍是每 5s 一点（关键档）或按档位间隔出点（慢档），不得出现重复同秒点。

## 4. 回滚

- 关闭分级：`bridge dash -probe-tiers off`（立刻回到改动前每轮全量采集，事件化推送仍在）；
- 完全回到旧行为：回滚本分支（`git revert`），`/api/state` 在无 `rev` 时本来就走全量，
  旧页面也能正常工作（新旧进程/页面混跑安全：无 `rev` → 全量）。
