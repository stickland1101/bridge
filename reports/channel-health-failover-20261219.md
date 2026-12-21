# 模型/通道健康与故障转移 v2（STABLE_MODEL / TEMP_MODEL 双变量定稿）— fix/channel-health-failover-20261219

- marker：`CHANNEL-HEALTH-FAILOVER-V2-DONE`
- 分支：`fix/channel-health-failover-20261219`（本补充基于远端分支 `5aa2352b6e6bf48eb5d91f8e720e3fbcacebbc5c`；不改 main/beta，不直接推 main/beta）
- 基线 `main`：`3300bdce6889d77d0024065ecf69e089a75a8996`；`beta` 远端观察值：`02131b5ae31a7be631fc058308fc516b7fe23599`
- 结论：按 keeper 02:03 dispatch 定稿双变量 failover 语义并先写失败测试再实现最小改动。`STABLE_MODEL` 是稳定兜底变量（默认保持 `gptload/deepseek-v4.1-flash`，仅用户可改绑定，failover 不改绑）；`TEMP_MODEL` 是占位变量（观察 PASS 且 quota>0 才可进入转移链，失败即回落 `subq` 并重置 PASS/quota）；三类任务的转移链统一为 `subq > TEMP_MODEL(观察 PASS) > openrouter/free > gemini-lite系 > hy系 > claude系 > minimax`；`STABLE_MODEL` 仅在 P0/normal 整条链无健康通道时兜底，量活永不回落付费/STABLE；401/402 单次确认即转移，429/503 连续两次失败才转移，瞬态成功清零计数；半开恢复必须 chat+tool 双 200。未改 dispatcher 接受标准，未改队列/调度，未读/打真实密钥或真实上游，未合并 main/beta，未部署。

## Gate0 / 分支与隔离环境（本补充实测）

```
hostname: 0c27c2933f4f
pwd: /work/bridge
/work/bridge/.git exists, origin rewrites via git insteadOf to broker URL
df /work: 105G available (overlay 108G, use 2.9G, 3%)
main worktree HEAD: 3300bdce6889d77d0024065ecf69e089a75a8996 (untracked .pi/mcp.json, 未触碰)
remote branch fix/channel-health-failover-20261219: 5aa2352b6e6bf48eb5d91f8e720e3fbcacebbc5c
isolated worktree: /tmp/bridge-01a28a5d/wt-fix-channel-health-failover-20261219-01a28a5d
```

`git ls-remote` 关键原文（补充开始前）：

```
02131b5ae31a7be631fc058308fc516b7fe23599	refs/heads/beta
5aa2352b6e6bf48eb5d91f8e720e3fbcacebbc5c	refs/heads/fix/channel-health-failover-20261219
3300bdce6889d77d0024065ecf69e089a75a8996	refs/heads/main
```

（推送后最终分支 head 以结算回复里的 `ls-remote` 原文为准；main/beta 不变。）

## 定稿规则（实现落点）

| 项 | 定稿实现 |
|---|---|
| STABLE_MODEL 绑定 | 默认通道 `STABLE_MODEL`：provider `gptload`, model `deepseek-v4.1-flash`, `Paid=true`, 规范化绑定 `gptload/deepseek-v4.1-flash`。`Decide` 输出 `stable_model_binding`，只读不改写；`ProbeAll`/`Decide` 前后 config 绑定快照保持不变（单测断言结构体相等）。 |
| TEMP_MODEL 占位 | 默认通道 `TEMP_MODEL`：`Placeholder=true`（校验时强制 true）。`ChannelState`/报告增加 `observed_pass`、`quota`；成功探针置 `observed_pass=true, quota=1`；失败/配置变更/绑定未解析重置为 `false/0`。`HealthyForDecision` 在 `RequiresObservation(ch)` 时要求 `observed_pass && quota>0`，否则拒绝 `placeholder_not_observed_quota_zero`（从未探测过且无 `LastProbeAt` 时为 `no_data`），绝不进入链。 |
| 转移链顺序（p0/normal/volume 三类统一） | `DefaultFailoverChain() = ["subq","TEMP_MODEL","openrouter/free","gemini-lite","hy","claude","minimax"]`，三类 `DefaultConfig().Chains` 均使用该顺序。`subq` 为三类主通道；`TEMP_MODEL` 仅在观察 PASS 后位于第二；family token 展开匹配 `gemini-lite系`、`hy系`、`claude系`（精确/`-`/`_`/`/`/`.` 前缀或 provider 匹配），`minimax` 殿后。 |
| STABLE_MODEL 兜底 | 非 volume 类整条链（`subq..minimax`）均不可用时，若 `STABLE_MODEL` 自身健康则 `dispatch STABLE_MODEL`，`reason=stable_model_fallback`, `degraded=true`；P0 额外 `alert=true/alerts`。`volume` 永不回落付费/`STABLE_MODEL`，返回 `no_dispatch` + `volume_no_healthy_free_channel_paid_suppressed` 且 `alert=true`，`rejected` 含 `STABLE_MODEL:paid_fallback_suppressed`。 |
| 使用额度（usage） | `UsagePolicy{primary:"subq", stable_model:"STABLE_MODEL", stable_model_ref:<binding>, stable_model_inflight_min:1, stable_model_inflight_max:2, stable_model_hard_cap:2}` 出现在 `Decision.usage_policy` 与 `Status.usage_policy`（CLI 人类输出也打印）。配置校验拒绝 `max>2`、`hard_cap>2`、`min<1`、`min>max`、`hard_cap<max`；`AllowStableModelStart(inFlight)` 仅允许 `inFlight < min(max, hard_cap=2)`。本层不接线队列，强制派发仍属于 dispatcher 接线边界。 |
| 转移阈值 | `401/402/403`（含 `api_key_disabled`/`payment_required`/`API_KEY_DISABLED`/`PAYMENT_REQUIRED`）分类 `auth_disabled`，`failureThreshold=1`：第一次确认即 `open`，cooldown 至少 6h；`402` 明确 `code=PAYMENT_REQUIRED`。`429/503/timeout/malformed` 等 `failureThreshold=2`：第一次仅保持 `closed` 并计 `consecutive_failures=1`，成功探针清零；第二次连续失败才 `open`，短冷却按 `base * 2^(failures-1)` 指数增长（默认 30s 起、封顶 15m，可配）。 |
| half-open 双 200 | 冷却到期 `open -> half_open`（事件 `cooldown_elapsed`），只跑一轮 chat+tool 双探；成功必须 chat 200 + tool 200 双成功才 `half_open -> closed`（事件 `probe_ok`），失败继续 open 并加倍冷却。auth_disabled 配置 hash 变更可提前 `open -> half_open`（`config_changed`）。 |
| 禁入族 | 代码级拒绝 `deepseek-v4.1-flash-1214`、`gpt`/`gpt-*`/`gpt_*`/`gpt.*` 分段、`apimoor`（大小写不敏感，含 provider/model/canonical/channel id/chain token）。配置校验报错 `FORBIDDEN ...` + warnings；运行时若手工注入非法结构，`ProbeAll` 跳过且不发任何请求（`classification=forbidden`, `code=forbidden_model`, `stage=policy`, `skipped=true`），`Decide` 拒绝并记录 `<id>:forbidden_model` + `alert=true`。provider `gptload` 明确允许。 |

## 测试驱动过程

1. 先在隔离 worktree 新建 `internal/channelhealth/failover_v2_test.go`，覆盖默认 STABLE_MODEL 绑定/占位 TEMP_MODEL/三类链顺序/usage、401/402 单确认、429/503 双连续、成功清零、禁入族拒绝与跳过、TEMP 观察 PASS 门槛与失败回落、STABLE 兜底不改绑、volume 拒付费、half-open 双 200 事件。
2. 实现前运行 `go test ./internal/channelhealth -run 'TestV2' -count=1` 失败原文（存于 `/tmp/bridge-01a28a5d/v2_fail_before.txt`，关键摘录）：

```
--- FAIL: TestV2DefaultStableModelBindingChainAndUsageOrder
    failover_v2_test.go:47: default config missing channel "STABLE_MODEL"
--- FAIL: TestV2TransferThresholds401_402_429_503AndReset/402_one_confirmation
    failover_v2_test.go:114: 402 must open/transfer on first confirmation: {Channel:subq Classification:malformed State:open HTTPStatus:402 Code:http_402 ...}
--- FAIL: TestV2TransferThresholds401_402_429_503AndReset/rate_two_consecutive_failures
    failover_v2_test.go:139: first rate must only count, not transfer/open: {... Classification:rate_limited State:open ...}
--- FAIL: TestV2TransferThresholds401_402_429_503AndReset/down_two_consecutive_failures
    failover_v2_test.go:139: first down must only count, not transfer/open: {... Classification:upstream_down State:open ...}
--- FAIL: TestV2ForbiddenFamiliesNeverEnterChainOrProbe
    failover_v2_test.go:211: IsForbiddenModel("gpt") = false, want true
FAIL
```

3. 最小实现后单测通过：`ok github.com/stickland1101/bridge/internal/channelhealth 1.034s`；`ok github.com/stickland1101/bridge/cmd/bridge 30.169s`（最终复跑：1.034s / 30.169s）（`go test ./internal/channelhealth ./cmd/bridge -count=1`）。并补充回归覆盖：`TestV2PlaceholderObservationLifecycleUsageCapAndStableBinding`、`TestV2FamilyChainOrderAndForbiddenExclusion`，保留并更新原有分类/熔断/冷却/状态/判定测试。

## 冒烟（真实运行本地假上游，未打真上游）

确切命令（隔离 worktree 内）：

```bash
cd /tmp/bridge-01a28a5d/wt-fix-channel-health-failover-20261219-01a28a5d
go build -o /tmp/bridge-01a28a5d/bridge-v2-final ./cmd/bridge
bash test/channel_health_smoke.sh /tmp/bridge-01a28a5d/bridge-v2-final
```

真实结果：**exit code 0**，stderr 为空，stdout 638 行保存于 `/tmp/bridge-01a28a5d/smoke_v2_final.out`。原始断言摘要（逐字）：

```
=== 1. missing state => no_data (not healthy), finalized usage policy + chain ===
SMOKE ASSERT OK: missing state no_data + usage policy
=== 2. all ok => chat+tool probe observed PASS/quota=1, subq primary for p0/normal/volume, STABLE_MODEL binding untouched ===
SMOKE ASSERT OK: probe ok chat+tool observed PASS
SMOKE ASSERT OK: decide finalized primary + chain + usage
=== 3. 401/402 single confirmation => open 6h; 429/503 need two consecutive failures ===
SMOKE ASSERT OK: first probe: 401/402 open 6h; single 429/503 counts only
SMOKE ASSERT OK: second probe: 429/503 open at failures=2 with exponential 10s cooldown
SMOKE ASSERT OK: open transition events recorded
SMOKE ASSERT OK: P0 subq open/TEMP unobserved/openrouter open => gemini-lite degraded alert
=== 4. timeout single failure counts only, second consecutive opens ===
SMOKE ASSERT OK: timeout classification + count only
SMOKE ASSERT OK: second timeout opens
=== 5. cooldown skip, half-open double-200 recovery, events ===
SMOKE ASSERT OK: inside cooldown skipped zero requests
SMOKE ASSERT OK: half-open recovers only after chat+tool double-200
SMOKE ASSERT OK: half-open transition events include open->half_open->closed probe_ok
=== 6. TEMP_MODEL failure resets observation/quota and normal switches back to subq ===
SMOKE ASSERT OK: TEMP failure resets observation quota while counting
SMOKE ASSERT OK: TEMP failed => normal falls back to subq
=== 7. unobserved TEMP (quota 0) skipped; STABLE_MODEL fallback; volume refuses paid STABLE_MODEL ===
SMOKE ASSERT OK: TEMP unresolved no_data, subq open, STABLE observed
SMOKE ASSERT OK: fallback STABLE_MODEL binding unchanged; volume suppresses paid
=== 8. forbidden models/families rejected at config validation (1214, gpt family, apimoor) ===
SMOKE ASSERT OK: forbidden deepseek-v4.1-flash-1214 rejected
SMOKE ASSERT OK: forbidden gpt rejected
SMOKE ASSERT OK: forbidden apimoor rejected
=== 9. keeper health JSON freshness/usage on all-healthy main state ===
SMOKE ASSERT OK: status JSON freshness + usage
=== 10. no secret/raw response body in outputs, state, events, or configs ===
SMOKE ASSERT OK: no secret or raw body leaked; all v2 smoke checks passed
```

关键原始 JSON 节选（真实 stdout，本地临时路径/端口/时间；无 dummy key）：

```json
{
  "ok": true,
  "class": "p0",
  "action": "dispatch",
  "channel": "subq",
  "channel_model": "subq/smoke-subq-model",
  "channel_state": "closed",
  "reason": "p0_primary_ok",
  "alert": false,
  "degraded": false,
  "stable_model": "STABLE_MODEL",
  "stable_model_binding": "gptload/deepseek-v4.1-flash",
  "usage_policy": {
    "primary": "subq",
    "stable_model": "STABLE_MODEL",
    "stable_model_ref": "gptload/deepseek-v4.1-flash",
    "stable_model_inflight_min": 1,
    "stable_model_inflight_max": 2,
    "stable_model_hard_cap": 2
  },
  "chain": ["subq","TEMP_MODEL","openrouter/free","gemini-lite","hy","claude","minimax"],
  "rejected": []
}
```

```json
{
  "ok": true,
  "class": "normal",
  "action": "dispatch",
  "channel": "subq",
  "reason": "temp_model_failed_fallback_subq",
  "degraded": true,
  "stable_model_binding": "gptload/deepseek-v4.1-flash"
}
```

```json
{
  "ok": true,
  "class": "volume",
  "action": "no_dispatch",
  "reason": "volume_no_healthy_free_channel_paid_suppressed",
  "alert": true,
  "stable_model_binding": "gptload/deepseek-v4.1-flash"
}
```

（volume `rejected` 含 `subq:open:upstream_down`、`TEMP_MODEL:no_data`/占位未观察、`STABLE_MODEL:paid_fallback_suppressed`；完整原文见 `/tmp/bridge-01a28a5d/smoke_v2_final.out`。）

状态最终摘要原文（全健康 main state）：`"summary":{"total":8,"healthy":8,"unhealthy":0,"no_data":0}`，每通道 `observed_pass=true, quota=1, healthy=true, fresh=true`；`"usage_policy":{"primary":"subq","stable_model":"STABLE_MODEL","stable_model_ref":"gptload/deepseek-v4.1-flash","stable_model_inflight_min":1,"stable_model_inflight_max":2,"stable_model_hard_cap":2}`。

## 改动文件

- `internal/channelhealth/types.go`（改）：`ClassForbidden`，`StableModelID/DefaultStableProvider/DefaultStableModel/DefaultStableModelRef`，`TempModelID`，usage 常量。
- `internal/channelhealth/config.go`（改）：`DefaultFailoverChain` 新顺序，`DefaultConfig` 8 通道（STABLE_MODEL 默认绑定 + subq + TEMP_MODEL 占位 + 免费族），`UsagePolicy`/`UsagePolicyFor`/`AllowStableModelStart` 与校验，`TempModelID` 强制 placeholder，禁入 token 校验（1214/gpt/apimoor）与 family token 展开校验。
- `internal/channelhealth/state.go`（改）：`ChannelState.ObservedPass`、`Quota` 持久化。
- `internal/channelhealth/probe.go`（改）：禁入通道不探测跳过、401/402 单确认、429/503 双连续计数与成功清零、TEMP/placeholder 观察 PASS/quota 生命周期、half-open 双 200 恢复、配置变更过期、402 code `PAYMENT_REQUIRED`。
- `internal/channelhealth/decide.go`（改）：三类统一主链顺序与 family 展开、TEMP 观察门槛、禁入拒绝告警、STABLE_MODEL 兜底不改绑、volume 拒付费、`UsagePolicy`/`StableModelBinding` 输出。
- `internal/channelhealth/status.go`（改）：状态/健康判定纳入 observed/quota 门槛与 usage policy，禁入通道标记 `forbidden_model`。
- `internal/channelhealth/channelhealth_test.go`（改）：同步原有测试到新默认（8 通道、双连续失败、半开恢复、新判定规则）。
- `internal/channelhealth/failover_v2_test.go`（新）：先行失败测试 + 回归测试。
- `cmd/bridge/channelhealth.go`（改）：人类输出增加 usage/binding/in-flight 展示。
- `test/channel_health_fake_upstream.py`（改）：本地假上游支持 402 `PAYMENT_REQUIRED` 与 8 个假通道 key。
- `test/channel_health_smoke.sh`（改）：端到端冒烟更新到 v2 双变量与转移阈值；本地假上游、零真实上游。
- `reports/channel-health-failover-20261219.md`（改）：本报告。

## 新问题 / 观察（new issues）

1. 全仓 `go test ./... -count=1` 在 180s 工具限制内未完整跑完（超时前已打印的包均 `ok`，包括 `internal/channelhealth`、`cmd/bridge`、`cmd/acp-remote` 等；无失败输出），因此本报告只对目标包 `go test ./internal/channelhealth ./cmd/bridge -count=1`（均 `ok`）与真实 smoke exit 0 作通过结论，不宣称全仓 suite 已完整跑完。
2. `TEMP_MODEL` 从未探测且绑定未解析时，状态层没有 `LastProbeAt`，`Decide` 拒绝原因先返回 `TEMP_MODEL:no_data`；若曾经探测过但未 PASS/quota=0，则返回 `TEMP_MODEL:placeholder_not_observed_quota_zero`。两种都保证不进链/不选路，接线方若做精确 reason 匹配需同时兼容这两个前缀。
3. 默认 `STABLE_MODEL`/`subq`/免费族的 `base_url`/`model`/`api_key_ref` 使用环境引用占位名（`$BRIDGE_CHANNEL_*`），本 lane 未连接真实网关/密钥库，也未验证线上真实 401/402/429/503/超时行为；接线时需由现有 cred/环境注入，且 failover 仍只读 `STABLE_MODEL` 绑定。
4. usage 硬上限目前只做配置校验与 `AllowStableModelStart` 纯函数/输出契约，未修改 dispatcher 接受标准或队列派发（按任务约束“不改 dispatcher 接受标准”）；真正并发 in-flight 计数和硬拦截需在 dispatcher/队列接线点调用该函数，否则本层只提供策略与可读 JSON。
5. 冒烟包含一段不可省略的约 10.2s 休眠用于验证短冷却到期；脚本已改为每次运行约 45s，属于预期耗时而非卡死。真实运行时全部本地 `127.0.0.1` 假上游，不消耗真实额度。

## UNKNOWN（如实标注）

- 未对真实 subq/TEMP_MODEL/gptload 上游发起任何请求，真实模型名与网关行为未线上验证。
- 未验证 keeper/队列 6240/ dispatcher 实际接线后的并发 in-flight 行为；本 lane 仅提供独立层、CLI、单测与本地假上游冒烟。
- 未合并 main/beta、未部署、未重启任何服务。

CHANNEL-HEALTH-FAILOVER-V2-DONE
