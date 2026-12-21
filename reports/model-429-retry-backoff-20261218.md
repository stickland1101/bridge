# MODEL-429-RETRY-BACKOFF（2026-12-18）

MODEL-429-RETRY-BACKOFF-DONE

分支：`fix/model-429-retry-backoff-20261218`
基线：`4c29f40`（main，bridge sha-4c29f40）

## 任务

默认模型上游 429 全池重试：期望指数退避 + jitter + 认 Retry-After + 上限，
且 503/429 分类不误标 billing。

## 定位结论（先钉调用方）

**模型请求级的 429 重试不在 bridge 仓内。** 真正发模型 HTTP 请求并处理
429/Retry-After 的是 pi / pi-ai（部署产物在 `deploy/docker/` 之外），
模型网关是 gpt-load（外部服务）。bridge 仓没有模型 HTTP 客户端或模型池，
无法在本仓内改「全池重试」本身。

bridge 仓内与之相关的只有两处：

1. `internal/sessionclient/turnretry.go`：turn 级网关瞬断重试（429/502/503/504
   等），是 bridge 侧的兜底退避工具。
2. `internal/piauth/piauth.go:43`：向 pi 的 `settings.json` 注入网关重试预算
   （配置模板）。

## main 现状核实：已具备，未重写

按「若核实已在 main 修好，只补回归测试+报告，别重写」执行。main 上：

- 退避 + jitter：`turnretry.go` `deterministicTurnBackoff`
  （标称 `min(cap, base·2^(attempt-1))`，再乘 80–120% 确定性抖动）。
- 认 Retry-After：`parseRetryAfterSeconds` + `computeRetryDelay`
  （与本地退避取大者，并封顶 `MaxDelay`，避免 retry_after=3600 撑爆 idle 窗）。
- 429/503 分类：`retryableCodeRe`/`silentGatewayCodeRe` 含 429/503；
  billing 只由 `billingStatusRe`（401/402）与 `billingKeywordRe`
  （insufficient_quota 等真实计费语义）判定；配额耗尽走
  `veto:budget-exhausted`。

因此本 lane 不改生产代码，只补 429 专项回归（此前 Retry-After 只被 504
用例钉死）。

## 改动文件

- `internal/sessionclient/turnretry_test.go`
  - `TestClassifyProviderFatal` 增加 429/503 不标 billing、429+insufficient_quota
    才标 billing 的用例。
  - 新增 `TestComputeRetryDelay429RetryAfter`：429 无 Retry-After 仍退避
    （96–144s，不是立即重试）、retry_after=130 取大者、3600 封顶 480s。
  - `TestTurnRetrierEndTurnSilent429Retried` 增加断言：排期日志必须是
    `rule=end_turn_silent_code:429` 且带 `delay=`（不是立即注入）。

## 测试

修前失败：无（main 已实现上述行为；新增用例在 main 上即通过，属回归钉死）。
未把 UNKNOWN 当 PASS。

```
go test ./internal/sessionclient -run 'TestClassifyProviderFatal|TestComputeRetryDelay429RetryAfter|TestTurnRetrierEndTurnSilent429Retried|TestComputeRetryDelayRetryAfter|TestDeterministicTurnBackoff' -count=1
ok  github.com/stickland1101/bridge/internal/sessionclient

go test ./internal/sessionclient ./internal/piauth -count=1
ok  github.com/stickland1101/bridge/internal/sessionclient  12.082s
ok  github.com/stickland1101/bridge/internal/piauth          0.242s
```

## 新问题

无。模型级全池重试仍需在 pi / gpt-load 侧处理；本仓已用 turn 级退避兜底。
