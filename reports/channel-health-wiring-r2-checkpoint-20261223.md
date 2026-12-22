# channel-health 接线盘点 checkpoint (r2)

- Lane: `fix/channel-health-wiring-r2-20261223`
- Marker: `CHANNEL-HEALTH-WIRING-R2-DONE`
- Repo: `bridge`
- Base: `main` @ `3bd5903` (Merge pull request #66 from stickland1101/beta)
- Isolated checkout: `/work/bridge-chanhealthr2`
- Session tmp: `/tmp/chanhealthr2-53054`
- Scope: **盘点 / 规格 / 先失败验收草稿 only**。本 checkpoint 不改生产代码，不合并，不直推 main/beta。

---

## 0. Gate0 证据

| 条件 | 结果 | 证据 |
|---|---|---|
| 落租约宿主 | 是 | 会话在 `/work` 租约工作区；`cwd=/work/bridge`。主机名为 12 位 hex `7dece4dca8f9`，仅作辅助，**不单独作为沙箱证明**。 |
| `/work/bridge` 是 git 仓 | 是 | `git -C /work/bridge rev-parse --is-inside-work-tree` -> `true` |
| remote 经 insteadOf 指向 broker | 是 | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --global --get-regexp 'url\..*\.insteadof'` 含 `https://github.com/` -> broker、`git@github.com:` -> broker |
| `df >= 20G` | 是 | `df -h /work` -> `105G` available (`overlay 108G 2.9G 105G 3% /`) |
| 隔离目录唯一 | 是 | `/work/bridge-chanhealthr2`（不存在，重新 clone）；不使用共享 checkout |
| 会话专属 /tmp | 是 | `/tmp/chanhealthr2-53054`，二进制在 `/tmp/chanhealthr2-bin` |

Clone 配方（未匿名直连 github.com，凭据未入日志）：

```bash
git clone --quiet --branch main /work/bridge /work/bridge-chanhealthr2
cd /work/bridge-chanhealthr2
git remote set-url origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
```

---

## 1. 结论摘要

| 盘点项 | 结论 | 一句话 |
|---|---|---|
| 探活单写者 | **成立** | 生产代码里 `channelhealth.ProbeAll` 只有一个调用点（CLI `probe`）；channel-health state 的唯一 `SaveState` 也在 `ProbeAll` 的 `withStateLock` 内。 |
| 消费者零探活 | **对 channel-health 消费者成立** | `status` / `decide` / coldstart canary 只读 state，从不调用探活。注意：`internal/router` 另有一套自己的探活平面，和 channel-health state 没有接线。 |
| 状态真行 | **成立** | `BuildStatus` 按配置逐 channel 生成真实行；缺失 state 时全部 `no_data`/`unhealthy`，不会伪装 healthy。 |

---

## 2. 证据清单

### 2.1 探活单写者

| 证据 | 命令 / 位置 | 结果 |
|---|---|---|
| ProbeAll 定义 | `internal/channelhealth/probe.go:80` | `func ProbeAll(...)` |
| 生产调用点唯一 | `rg -n 'ProbeAll\(' --glob '*.go' -g '!*_test.go'` | `cmd/bridge/channelhealth.go:163`（另一条为定义本身） |
| 状态锁 | `internal/channelhealth/probe.go:113` | `withStateLock(statePath, func() error { ... })` |
| 唯一 state 写入 | `rg -n 'SaveState\(' --glob '*.go' -g '!*_test.go'` | channel-health 仅 `internal/channelhealth/probe.go:341`；其余为 `internal/dynconc` 的另一套 state |
| 锁与原子写 | `internal/channelhealth/state.go:123` / `:71` | 独占 flock（`path + ".lock"`）；临时文件 + fsync + rename，权限 0600 |
| CLI probe | `cmd/bridge/channelhealth.go:145-220` | flags: `-config -state -inbox-root -lane-id -timeout -branch -commit -trace -json` |

结论：**探活是单写者**，且写路径有进程间锁。当前缺的不是互斥，而是“谁来定期运行这个唯一写者”。

### 2.2 消费者零探活

| 消费者 | 证据 | 行为 |
|---|---|---|
| `status` | `cmd/bridge/channelhealth.go:112`; `internal/channelhealth/status.go:72`, `:109` | `BuildStatus` 只 `LoadState`，不探活 |
| `decide` | `cmd/bridge/channelhealth.go:203-208`; `internal/channelhealth/decide.go:101` | CLI 先 `LoadState`，`Decide` 只对已存 state 调 `HealthyForDecision`（`decide.go:175`），不探活 |
| coldstart canary | `scripts/coldstart-canary:64`, `:580-582` | 组件 `bridge-channel-health` 只跑 `channel-health status` |
| 生产包引用 | `rg -n 'internal/channelhealth"' --glob '*.go' -g '!*_test.go'` | 只有 `cmd/bridge/channelhealth.go:12` 引用该包 |
| router | `internal/router/router.go:353`, `:590-602`, `:690`, `:1185`, `:1209` | 有独立 `probeAll`/`healthy` 探活平面；**不 import channelhealth，也不读其 state** |

结论：channel-health 的消费者确实零探活；但运行时 router 另有自己的探活/路由平面。两条平面目前**互不相通**，这是后续接线必须明确的部分，不能简单把 `ProbeAll` 塞进 router（会造成双探活/双写者）。

### 2.3 状态真行

| 证据 | 命令 / 位置 | 结果 |
|---|---|---|
| 行来自配置 | `internal/channelhealth/status.go:113` | `for i := range cfg.Channels`，一 channel 一行 |
| 缺 state 明确 no_data | `internal/channelhealth/status.go:120-150` | `StateMissing=true`；`missing_state`；`CircuitNoData`；`Summary.NoData++`；`Unhealthy++` |
| 真实行数 | `bridge channel-health status -state <missing> -json` | `rc=0`; `state_missing=true`; `rows=8`; `summary={"total":8,"healthy":0,"unhealthy":8,"no_data":8}`; ids=`STABLE_MODEL,subq,TEMP_MODEL,openrouter/free,gemini-lite,hy,claude,minimax` |
| 探活后真实 healthy | `test/channel_health_smoke.sh` 第 9 节 | 8/8 healthy，带真实 `last_probe_at`/`age_s`/`config_hash`/`observed_pass`/`quota` |

---

## 3. 最小接线规格（checkpoint-sized）

原则：**一个写者，多个只读消费者；先读后写；每步可回滚；不做大改。**

### CP0（前置，不改行为）：把唯一写者跑起来

- 只保留一个调度入口定期执行 `bridge channel-health probe`（systemd timer / 现有 cron / 现有 sched 之一），并用 state 自带的 flock 串行化。
- 禁止在 status/decide/router/shim 内调用 `ProbeAll`。
- 配置沿用 `BRIDGE_CHANNEL_HEALTH_CONFIG` 与 `$BRIDGE_STATE_DIR/channel-health.json`（`internal/channelhealth/config.go:194`）。
- 验收：同时启动两个 probe，state 不损坏；`status` 的 `age_s` 小于 `freshness_ttl_s`。

### CP1（最小代码 checkpoint）：只读 Gate API

- 在 `internal/channelhealth` 增加纯只读函数（不写 state、不发网络）：
  - 输入：`Config`、`StateFile`、`now`、channel id（或 backend name 映射）。
  - 输出：`(allow bool, reason string)`，内部复用 `HealthyForDecision`（`status.go:226`）。
- 新增一个映射约定：`client.Backend.Name` -> channel-health channel id（显式表，缺失即 deny 并记 reason）。
- 不改 router 现有探活；Gate 只做“是否允许该 backend 进入候选”的第二层过滤。
- 验收：state 为 open/stale/config_changed 时 Gate 必须 deny；state 为 closed+fresh 时 allow。

### CP2（单点接线，默认关闭）：运行时消费

- 只在**一个**派发入口接 Gate（优先 `cmd/bridge` 的 shim/sched 调用点，而不是 router 内部多点），开关默认 off。
- Gate 读失败（文件缺失/损坏）时：默认 deny + alert，不触发探活。
- 打开开关前先跑 canary；不改变 router 自己的探活平面。
- 验收：人为把首选 channel 置 open，派发必须落到下一候选；全程 state 的 mtime 不变（证明消费者不写）。

### CP3（可观测性收口）

- `status` 作为唯一 keeper 读模型；canary 保持 status-only。
- 增加“全部 no_data / 全部 stale / 全部 open”告警条件（目前 `status` 即使 8/8 unhealthy 仍 `rc=0`，见 §7 N3）。
- 文档登记 `docs/`（当前 channel-health 只在 reports 中被记录，见 §6）。

非目标：

- 不把 `ProbeAll` 接进 `Decide` 或 `BuildStatus`。
- 不合并 router 探活与 channel-health 探活（至少本 checkpoint 不做）。
- 不在 `ProbeAll` 之外新增任何 state 写路径。

---

## 4. 先失败验收草稿（failing-first）

> 下面是下一 checkpoint 应落成的测试名/断言。标注 `NOW: PASS` 的是现状保护性测试；`NOW: FAIL` 的是接线后才应转绿的先失败测试。

| # | 测试 | 断言 | 现在 |
|---|---|---|---|
| A1 | `TestOnlyProbeWritesChannelHealthState` | 静态扫描：`channelhealth.SaveState` 的生产调用点集合 == `{probe.go}` | NOW: PASS（保护性） |
| A2 | `TestGateDeniesOpenChannel` | `Gate(state{ch: open}, ch)` -> `allow=false`；`Gate(state{ch: closed,fresh}, ch)` -> `allow=true` | NOW: FAIL（Gate API 不存在） |
| A3 | `TestRuntimeDispatchConsultsGate` | 首选 channel 在 state 中 open，单点派发必须选下一候选 | NOW: FAIL（运行时未消费） |
| A4 | `TestConsumerDoesNotWriteState` | 调 `status`/`decide`/Gate 前后 state 文件 hash 与 mtime 不变 | NOW: PASS for status/decide；Gate 待加 |
| A5 | `TestDecideNeverProbes` | 注入会 panic/计数的 probe hook，`Decide` 路径计数必须为 0 | NOW: PASS（保护性） |
| A6 | `TestStatusRowsOnePerConfiguredChannel` | `len(status.channels) == len(cfg.channels)`，id 顺序一致 | NOW: PASS（characterization） |
| A7 | `TestMissingStateNeverHealthy` | 缺 state 时每行 `healthy=false`、`state=no_data`、`summary.no_data=total` | NOW: PASS |
| A8 | `TestCanaryUsesStatusOnly` | `scripts/coldstart-canary` 的 channel-health 组件命令行不含 `probe` | NOW: PASS（保护性） |
| A9 | `TestStaleStateGateDenies` | `age > freshness_ttl` 时 Gate deny，reason 含 `stale` | NOW: FAIL（Gate API 不存在） |
| A10 | `TestConcurrentProbeSerializes` | 两个 `ProbeAll` 并发，state 可解析且无丢更新 | NOW: 待补（可用 flock 行为验证） |

建议的 A2 草图：

```go
func TestGateDeniesOpenChannel(t *testing.T) {
    cfg := DefaultConfig()
    st := newState()
    st.Channels["subq"] = &ChannelState{
        State: CircuitOpen, Classification: ClassRateLimited,
        LastProbeAtMS: nowMS(time.Now().UTC()), ConsecutiveFailures: 2,
    }
    // 目标 API（尚不存在，故先失败）
    allow, reason := Gate(cfg, st, "subq", time.Now().UTC(), os.LookupEnv)
    if allow { t.Fatalf("open channel must be denied, reason=%q", reason) }
}
```

---

## 5. 冒烟（真跑相关 CLI，附命令与 rc）

模块：`internal/channelhealth` + `cmd/bridge channel-health`。
环境：本地 fake OpenAI-compatible upstream（`test/channel_health_fake_upstream.py`），仅 127.0.0.1，无真实上游；密钥为 smoke 生成的 dummy，未打印。
二进制：`/tmp/chanhealthr2-bin/bridge`。

| # | 确切命令 | 结果（脱敏） | rc |
|---|---|---|---|
| S1 | `go build -o /tmp/chanhealthr2-bin/bridge ./cmd/bridge` | 构建成功 | 0 |
| S2 | `go test ./internal/channelhealth/` | `ok github.com/stickland1101/bridge/internal/channelhealth 1.138s` | 0 |
| S3 | `bash test/channel_health_smoke.sh /tmp/chanhealthr2-bin/bridge` | 10 节全部通过；末行 `SMOKE ASSERT OK: no secret or raw body leaked; all v2 smoke checks passed` | 0 |
| S4 | `/tmp/chanhealthr2-bin/bridge channel-health status -state /tmp/chanhealthr2-53054/manual-state.json -json` | `state_missing=true`; `rows=8`; `total=8 healthy=0 unhealthy=8 no_data=8` | 0 |
| S5 | `/tmp/chanhealthr2-bin/bridge channel-health decide -state /tmp/chanhealthr2-53054/manual-state.json -kind normal` | `action=no_dispatch ... reason=no_healthy_channel alert=true` | 0 |

S3 覆盖的关键真路径（原文断言节选）：

- `missing state no_data + usage policy`
- `probe ok chat+tool observed PASS`
- `first probe: 401/402 open 6h; single 429/503 counts only`
- `second probe: 429/503 open at failures=2 with exponential 10s cooldown`
- `inside cooldown skipped zero requests`
- `half-open recovers only after chat+tool double-200`
- `TEMP failed => normal falls back to subq`
- `fallback STABLE_MODEL binding unchanged; volume suppresses paid`
- `status JSON freshness + usage`
- `no secret or raw body leaked; all v2 smoke checks passed`

说明：S4/S5 是“缺失 state”的真 CLI 行为；S3 是完整探活->状态->决策链路。没有对真实外部模型发起请求。

---

## 6. 登记面清单

| 登记面 | 位置 | 已登记 | 备注 |
|---|---|---|---|
| CLI dispatch | `cmd/bridge/main.go:136` | [x] | `channel-health` |
| CLI help | `cmd/bridge/main.go:214` | [x] | `status|probe|decide` |
| 子命令实现 | `cmd/bridge/channelhealth.go` | [x] | status / probe / decide |
| 包 API | `internal/channelhealth` | [x] | `ProbeAll` / `Decide` / `BuildStatus` / `HealthyForDecision` |
| 配置环境变量 | `BRIDGE_CHANNEL_HEALTH_CONFIG` | [x] | `channelHealthConfigPath` |
| 默认 state 路径 | `internal/channelhealth/config.go:194` | [x] | `$BRIDGE_STATE_DIR/channel-health.json` 或 `~/.local/state/bridge/channel-health.json` |
| coldstart canary | `scripts/coldstart-canary:64`, `:580-582` | [x] | 仅 `status` |
| CLI smoke | `test/channel_health_smoke.sh`, `test/channel_health_fake_upstream.py` | [x] | 本地 fake upstream |
| 定期 probe 调度 | 无 | [ ] | **缺口**：生产无 timer/cron 运行唯一写者 |
| 运行时分发消费 | 无 | [ ] | **缺口**：router/shim 不读 channel-health state |
| keeper/dash 读模型 | 无 | [ ] | **缺口**：未见 channel-health status 接入 |
| docs 正式文档 | 仅 `reports/` | [ ] | **缺口**：无 `docs/` 条目 |

---

## 7. 新问题

> 均为接线缺口/观察项，不阻塞本 checkpoint；已按 milestone 上报。

### N1：唯一写者没有生产调度

- 现象：`ProbeAll` 只有手动 CLI 调用点。
- 证据：`rg 'ProbeAll\('` -> 仅 `cmd/bridge/channelhealth.go:163`；无 timer/cron 引用。
- 影响：state 会过期，`decide`/`status` 长期 `stale`，熔断状态不更新。
- 建议 executor：CP0 增加单一日程调度，复用 flock，不新增写者。

### N2：运行时消费者与 channel-health state 未接线

- 现象：router 有自己的探活，但不读 channel-health circuit state；channel-health 的 `decide` 只服务 CLI。
- 证据：`channelhealth` 生产引用仅 `cmd/bridge/channelhealth.go`；`internal/router/router.go:590-602` 为独立 probeAll。
- 影响：channel-health 的熔断/冷却/占位符 observation 规则不影响真实派发；两套健康判断可能矛盾。
- 建议 executor：CP1/CP2 只加只读 Gate，单点接线、默认关闭；不合并两套探活。

### N3：status 在全部 unhealthy/no_data 时仍返回 0

- 现象：缺 state 时 8/8 unhealthy，但 `status` rc=0。
- 证据：S4 输出 `rows=8 healthy=0 unhealthy=8 no_data=8`，rc=0；`ok` 只由 errors 决定（`cmd/bridge/channelhealth.go:113`）。
- 影响：脚本/canary 若只看 rc 会漏掉“全挂”状态。
- 建议 executor：CP3 增加显式告警条件；保持 status 只读。

---

## 8. 结算

- Branch: `fix/channel-health-wiring-r2-20261223`
- Base: `main` @ `3bd5903`
- Marker: `CHANNEL-HEALTH-WIRING-R2-DONE`
- Push: 仅本 fix 分支；未推 main/beta；未删除任何分支。
- Head 自核：见下方 `git ls-remote --heads origin fix/channel-health-wiring-r2-20261223` 输出。
- 状态：**已结算待合**（合并后才算完成）。
