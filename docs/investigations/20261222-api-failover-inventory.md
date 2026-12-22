---
kind: investigation
title: API 错误分类、重试、故障转移与密钥库配合现状盘点
status: active
created: 2026-12-22
updated: 2026-12-22
owners: [bridge]
tags: [api, failover, credbroker, channelhealth, retry, inventory]
---

# API 错误分类、重试、故障转移与密钥库配合现状盘点

## 目的与边界

盘点当前仓库中与 API 失败相关的四层能力：**错误分类 → 重试/退避 → provider/model 转移与恢复 → 密钥库（cred broker / dash creds）配合**。  
本文只记录现状与缺口，不改运行逻辑。凭据值、token、私钥和上游原始响应体均不写入本文；只标注引用语法（如 `$VAR`、`cred://<entry>`）和 `file:line` 证据坐标。

结论速览：

- **有**：通道级熔断/转移决策（`internal/channelhealth`）、租约 spawn 短熔断与后端 failover（`cmd/acp-remote/spawn_breaker.go`）、turn 级 504/429/502/503 重试（`internal/sessionclient/turnretry.go`）、`cred://` 的 fail-closed 注入链（`internal/piauth`）、cred broker 的鉴权/配额/审计与拒绝码映射（`internal/credbroker`）。
- **部分**：`channelhealth` 目前是**独立判定层**，只由 `bridge channel-health` CLI 调用，尚未接入 lanequeue/dispatcher 的实际派发路径；cred broker 对上游 4xx/5xx 仅透传/记账，不做重试、不作为通道健康信号；`relay` 的 503/空载分类只覆盖传输层；`sched` 的 `failover_on_drop` 只针对 affinity 后端离线，不是模型/供应商转移。
- **无**：统一的 API 错误分类/重试/转移状态机；`channelhealth.api_key_ref` 对 `cred://` 引用或 cred broker 密钥库的注入支持；dash 侧 API 密钥轮换到通道健康/熔断状态的联动；跨层共享的退避/冷却账本。

## 分层机制矩阵

| 层/组件 | 错误分类 | 重试/退避 | provider/model 转移 | 恢复/半开 | 密钥库配合 | 结论 |
| --- | --- | --- | --- | --- | --- | --- |
| `internal/channelhealth` | 有：`ok/auth_disabled/rate_limited/upstream_down/timeout/malformed/no_data/forbidden`（`types.go:28-40`；`probe.go:483`） | 探测单次，靠周期探测；退避体现在冷却时长（`state.go:154`） | 有：按任务类策略链选择通道；`TEMP_MODEL` 观测准入、`STABLE_MODEL` 兜底（`decide.go:89-99`、`:185-279`） | 有：open/half_open/closed/no_data；冷却到期或 config 变更后 half_open 单次探测（`probe.go:351`、`state.go`） | **部分/无**：仅 `$VAR`/`${VAR}`/`{env:VAR}`/`env:VAR` 环境变量引用（`config.go:16,23,478-519`），**不认 `cred://`** | **有，但未接线** |
| `internal/credbroker`（AI/API 面） | 部分：broker 自身拒绝码完整（`capability.go:59-100`），但对上游 4xx/5xx 仅按状态码透传（`airelay.go:223-232`；`apirelay.go:195-200`） | 无：不重试上游 | 无：单 entry 转发，不做供应商/模型切换 | 无健康状态、无熔断 | 有：keystore `ResolveEntrySecret`（`keystore.go:796`）、配额 `ReserveAI/SettleAI`（`store.go:658,702`）、审计（`airelay.go:177-220`） | **部分** |
| `internal/relay` + `internal/client` | 部分：503（关闭/禁用/不可用）、空载、连接超时（`relay.go:1615-1623,2182`；`client.go:337,361-397`） | 有：`FallbackURL` 仅拨号失败重试一次（`client.go:149-171`） | 无 model/provider 概念 | 客户端健康探测/冷却（`client.go:152` 注释） | 无直接配合 | **部分** |
| `cmd/acp-remote/spawn_breaker.go` | 有：瞬时失败（503 busy、5xx/429、连接重置、冷启动超时）与确定性失败分路（`:440`） | 有：`spawnRetryBackoff` base×failures，1s 起、env `BRIDGE_DISPATCH_RECHECK`（`:129`） | 有：后端级 failover（`failoverDeterministicStep`、`handleTransientSpawnFailure` `:440`）；不是 model 级 | 有：短熔断持久化 failures/until（`:112,142`） | 与 cred gate 拒绝码联动：`CredSpawnRejected` 不走瞬时重试（`cmd/bridge/exec.go:186-243`、`shim.go:687`） | **有（后端级）** |
| `internal/sessionclient/turnretry.go` | 有：turn 级 504/429/502/503、空响应/空退避；严格排除裸 `504` 文本误判（`turnretry.go:1-43,249-293,524`） | 有：attempts=3，base 120s，max 480s，80–120% 确定性抖动，期望总等待约 840s（`:138-147,538-600`） | **无**：明确不走换后端/本地回落（`:27`） | 有：settle 宽限 + 重试（`:162-215`） | 无直接配合 | **有（turn 内重试）** |
| `internal/lanequeue/dispatcher` | 有：2xx 畸形体不重试；429 → `RateLimitError`（含 Retry-After）；408/≥500 → `ErrDispatchUnknown`；其余 4xx → `ErrDispatchRejected`；超时/网络 → `ErrDispatchUnknown`（`dispatcher.go:240-315`） | 仅分类，调用侧决定是否重试 | 无 | 无 | 无 | **部分** |
| `internal/sched` | 部分：affinity 后端离线 | 无 | 仅后端级：`failover_on_drop` 默认 false（`policy.go:259-281,463`；`decide.go:867`）；colab 租约接替（`colab.go:1903+`） | affinity 等待/遗忘 | 无 | **部分（调度层，非 API 层）** |
| `internal/preflight` | 有：`Retryable` 匹配 503/no available backend/connection refused/dial tcp/server busy/empty backend（`preflight.go:1336-1356`） | 调用方重试 | 无 provider/model | 无 | 无 | **部分** |
| `internal/credgate` + `cmd/acp-remote/cred_refresh.go` | 有：凭证面拒绝类（`refresh_backoff`、`cred_expired`、`cred_url_invalid` 等，`gate.go:555-583,900+`） | 有：gate 失败指数退避 base 1s、max 30s、最小刷新间隔 2s（`gate.go:48-50,295-302,555-558`）；renew-too-soon 用 `Retry-After`（`cred_dispatch.go:739-791,861-871`） | 无 | 租约滑动续期（`cred_dispatch.go:714-875`） | **有**：capability lease、broker 审计、env 注入 | **有（凭证面）** |
| `internal/piauth` + `cred://` | 有：resolve/audit 失败 fail-closed（`piauth.go:261-300,384`） | 无 | 无 | 无 | **有**：`cred://<entry>` → 解析 keystore → 改写为 `$PI_CRED_KEY_<hash>`，值只经进程环境下发（`credref.go:48-70,177+`） | **有** |
| `internal/dash` creds + settings | 部分：dash 面板支持 import/update/rotate/delete 与过期展示（`creds.go`、`page.go:1572+`）；routing `priority|balance` 校验（`settings.go:196-203`） | 无 | 无 | 无 | 有：broker 模式或本地 keystore（`creds_broker.go`） | **部分（管理面）** |

## 各错误码处理现状

| 错误 | channelhealth 探测分类 | credbroker | sessionclient turn | lanequeue dispatch | 其他 |
| --- | --- | --- | --- | --- | --- |
| 401 | `auth_disabled`（`probe.go:483` 逻辑；`CodeAuthDisabled` 阈值 1 次，`probe.go:385-395`） | 自身 `token-*` → 401（`airelay.go:422`、`apirelay.go:382`；git `statusFor` 中 `CodeTokenInvalid` 落 default 403，见缺口）；上游 401 原样透传 | 不单独识别 401 | `ErrDispatchRejected`（4xx） | — |
| 402 | `auth_disabled`，错误码 `PAYMENT_REQUIRED`（`probe.go` 的 `doProbeRequest`）；冷却走 auth 类 | 上游 402 透传，`SettleAI(...,0)`，记 upstream-error 审计 | 不重试 402 | `ErrDispatchRejected` | — |
| 403 | `auth_disabled`（与 401/402 同分支；另有 `ClassForbidden` 用于禁用模型族） | 自身策略拒绝 → 403（`statusForAI/API/statusFor` default）；上游 403 透传 | 不重试 | `ErrDispatchRejected` | `channelhealth` 代码级拒绝 `deepseek-v4.1-flash-1214`（`types.go:47-49`、`config.go:380,399`） |
| 429 | `rate_limited`，瞬时阈值 2 次连续失败（`probe.go:388`） | 自身 `quota-exceeded` → 429（AI 面，`airelay.go:427`）；renew-too-soon → 429 + `Retry-After`/`retry_after_s`（`server.go:581`）；上游 429 透传 | 有：识别 429/overloaded/`retry_after`（`turnretry.go:249-293`） | 有：`RateLimitError{RetryAfter}`（`dispatcher.go:276`、`:102-109,315`） | relay 无 429 专门处理 |
| 500/502/503 | ≥500 → `upstream_down`，瞬时阈值 2 次 | 上游 5xx 透传；`unavailable` 固定 `HTTP/1.1 503`（`relay.go:2182`） | 识别 502/503（`:249-293`） | 408/≥500 → `ErrDispatchUnknown`（`dispatcher.go:278`） | `client.IsBusy` 识别 503 + `"busy backend or empty relay"`（`client.go:361-364`）；`preflight.Retryable` 匹配 503 文本（`:1340`）；spawn breaker 503 busy 走后端 failover |
| 504 | 网络错误/超时 → `timeout`（`probe.go` `timeout`/`timeout_read`），无单独 504 类 | 上游 504 透传；不触发转移 | 有：核心场景；`end_turn` 仅严格 504 文本才重试（`:20-23,357-367`） | 走 ≥500 `ErrDispatchUnknown` | `client.FailTimeout="timeout"`（`client.go:337,393`） |
| timeout/网络 | `timeout` / `upstream_down(network_error)`；读错误 `timeout_read`/`response_read_error` | 请求失败固定 `upstream-error` → 502（`airelay.go:208,217`） | 不直接按网络错误重试（走空响应/504 文本路径） | `classifyTransportError` → `ErrDispatchUnknown`（`dispatcher.go:286-312`） | spawn breaker 冷启动 `coldstart_timeout`（`:440`）；cred gate 刷新退避 |
| malformed/无效响应 | `malformed`（非 200 且非上述；探测校验 tool result） | 缺失/不可读响应 → 502 `upstream-error`（`airelay.go:252-259`） | 空响应退避重试（`turnretry.go:85,98`） | **2xx 畸形 body 不触发重试**（`dispatcher.go:240+`） | — |

## Provider / Model 转移与恢复

### 1. 通道级（`internal/channelhealth`）

- 任务类别：`p0` / `normal` / `volume`（`types.go:18-22`）。默认转移链 `DefaultFailoverChain()`：`subq > TEMP_MODEL > openrouter/free > gemini-lite > hy > claude > minimax`（`config.go:58-61`）。
- 触发：
  - auth 类（401/402/403/`api_key_disabled`/`payment_required`）**1 次**确认即开闸；
  - 429/5xx/timeout/网络等瞬时类需 **2 次连续失败**（`probe.go:385-395`）；
  - 熔断状态：`closed/open/half_open/no_data`；认证类长冷却最短 6h（`types.go:69`、`config.go:257-258`），短冷却 `30s` 起按 `base*2^(failures-1)` 增长、封顶 `15m`（`state.go:154`、`types.go:70-71`）。
- 转移决策（`decide.go:89-279`）：
  - `subq` 为主通道；`TEMP_MODEL` 仅在探测观测 PASS 且配额 >0 后才可进入转移链，失败会重置观测/配额（测试 `failover_v2_test.go:319-343`）；
  - `p0`/`normal` 链耗尽时兜底 `STABLE_MODEL`，原因 `stable_model_fallback`，且**不改写其绑定**（默认 `gptload/deepseek-v4.1-flash`，`config.go:70-88`、`decide.go:186-243`）；
  - `volume` 永不回落付费/`STABLE_MODEL`，并在拒绝列表标记 `<id>:paid_fallback_suppressed` 与告警（`decide.go:210-219`）；
  - 禁用模型族 `deepseek-v4.1-flash-1214` 即使配置注入也拒绝（`config.go:380,399`、`types.go:47-49`）。
  - 其他 reason：`temp_model_failed_fallback_subq`、`p0_primary_unhealthy_degraded_to_<id>`、`normal_fallback_<id>`、`volume_fallback_<id>`、`p0_no_healthy_channel`、`volume_no_healthy_free_channel[_paid_suppressed]`（`decide.go:254-279,215-228`）。
- 恢复：
  - 冷却到期进入 `half_open`，同一时刻只允许一次探测（`probe.go:351` 与 `ProbeAll` 状态机）；
  - 配置变更时 `auth_disabled` 的长 open 态可过期进入 `half_open`（`probe.go:144-149`）；
  - 探测成功回 `closed`，记录转换事件到 `inbox-root`（`events.go:47,141`）。
- **关键现状**：包注释明确声明与 lane 队列/调度、credential keystore 解耦（`types.go:1-9`）。仓库内 `channelhealth` 只被 `cmd/bridge/channelhealth.go` 与 `cmd/bridge/main.go:136` 调用，未在 `internal/lanequeue`、`internal/sched`、`cmd/acp-remote` 中引用。即：**规则已实现，但运行时派发尚未消费该决策**。

### 2. 后端级（`cmd/acp-remote`）

- `spawn_breaker.go` 持久化后端 failures/until（`fslock` + 原子写，`:112,142`）；`spawnRetryBackoff(failures)` 线性增退避，base 1s，env `BRIDGE_DISPATCH_RECHECK`（`:129`）。
- `handleTransientSpawnFailure`（`:440`）是 backend-local 瞬时失败唯一 failover 路径：503 busy、5xx/429、连接重置、冷启动超时；若还有候选则换后端，仅剩最后候选时退避重试；预算耗尽消息 `transient backend failure retry budget exhausted: ...`。
- 成功转发后 `schedMgr.SetBackend(schedKey, b.Name, "remote")`（`cmd/bridge/shim.go:640-780`），避免下次再选失败后端。
- `schedule` 层仅对会话 affinity 后端离线提供 `failover_on_drop`（默认 false）。false 时 `normal`/远端会话等待重连（`decide.go:867-882`），不悄悄换后端，因为换后端丢上下文。

### 3. Turn 内重试（`internal/sessionclient/turnretry.go`）

- 只恢复网关瞬断打死的 turn，**不做 provider/model 切换**（`:27`）。
- 默认：最多 3 次，`BaseDelay=120s`（对齐 504 `retry_after=120`）、`MaxDelay=480s`、抖动 80–120% 且按 `sessionID:attempt` 确定性生成（`deterministicTurnBackoff`，`:538-560`），期望总等待约 840s，低于 codeg idle 1800s；空响应地板 35s 覆盖 Pi 30s 退避（`:85,98`）。
- env：`BRIDGE_TURN_RETRY_ATTEMPTS`（默认 3，0 关闭，上限 10）、`BRIDGE_TURN_RETRY_BASE_DELAY`、`BRIDGE_TURN_RETRY_MAX_DELAY`、`BRIDGE_TURN_RETRY_EMPTY_FLOOR`、`BRIDGE_SETTLE_GRACE_QUIET`（默认 180s）、`BRIDGE_SETTLE_GRACE_CAP`（默认 30m）（`:162-215`）。
- 另有 `piauth.WithGatewayRetrySettings` 为远端 `settings.json` 补 `retry` 块（maxRetries=8/base=10s/maxAgentDelay=30s，`piauth.go` 的 `WithGatewayRetrySettings` 调用点），形成 Pi 侧第一层重试 + bridge turn 侧第二层退避。
- `internal/session/backoff.go` 的 full-jitter `Backoff`（默认 base 500ms/cap 30s/factor 2，`:37`）存在但 turn 重试并未使用它。

### 4. 传输/派发层（`internal/relay` / `internal/client` / `lanequeue` / `preflight`）

- relay：关闭中 / relay group disabled / 空载返回 503（`relay.go:1615-1623,2182`，文件头空载语义注释）。
- client：`/v1/health` 免签（旧密钥签名会 401 自相矛盾，`client.go:92`）；`IsBusy` 识别 503 + busy/empty relay（`:361-364`）；`FailTimeout` 对 net 错误/超时归类（`:337,393-397`）；`FallbackURL` 仅在主 URL 拨号失败时回退一次（`:45-48,149-171`）。
- lanequeue：429 返回 `RateLimitError` 并从 `Retry-After` 解析等待；408/5xx/超时/网络错误返回 `ErrDispatchUnknown`（请求可能已到达，不能盲目重放）；其余 4xx 明确拒绝；对 2xx 畸形响应不重试（`dispatcher.go:240-315`）。
- preflight：`Retryable` 仅匹配“请求未被执行端接住”的字符串片段；明确注释超时/EOF 不重试以免重复副作用（`preflight.go:1336-1356`）。

## 退避与冷却参数汇总

| 组件 | 参数/公式 | 默认值 | env / 配置 | 位置 |
| --- | --- | --- | --- | --- |
| channelhealth | auth 冷却 | 6h（下限 6h） | `auth_cooldown_s` | `types.go:69`、`config.go:257` |
| channelhealth | 瞬时短冷却 | 30s 起 `base*2^(n-1)`，封顶 15m | `short_cooldown_s`/`max_cooldown_s` | `state.go:154`、`config.go:78-79` |
| channelhealth | 探测超时 | 20s | `probe_timeout_s` | `types.go:72`、`probe.go:110` |
| channelhealth | 状态新鲜度 | 5m | `DefaultFreshness` | `types.go:68` |
| sessionclient turn | attempts / base / max / 抖动 | 3 / 120s / 480s / 80–120%（总期望约 840s） | `BRIDGE_TURN_RETRY_*` | `turnretry.go:138-147,162-215,538+` |
| sessionclient turn | empty floor / settle grace | 35s / quiet 180s、cap 30m | `BRIDGE_TURN_RETRY_EMPTY_FLOOR`、`BRIDGE_SETTLE_GRACE_*` | `turnretry.go:98,162-215` |
| acp-remote spawn | 线性退避 | base 1s × failures（受检查间隔 env 影响） | `BRIDGE_DISPATCH_RECHECK` | `spawn_breaker.go:129` |
| credgate refresh | 失败退避 / 最小刷新间隔 | base 1s 指数封顶 30s / 2s | `BRIDGE_CRED_REFRESH_BACKOFF_*`、`BRIDGE_CRED_REFRESH_MIN_INTERVAL_MS` | `gate.go:48-50,295-302,555-558` |
| cred lease heartbeat | renew-too-soon / 其它 | 用 broker `Retry-After`；否则 `DefaultLeaseRenewInterval` | — | `cred_dispatch.go:739-791,861-871` |
| session generic | full-jitter 指数退避 | base 500ms、cap 30s、factor 2（turn 重试未用） | — | `session/backoff.go:37` |
| cli/session 启动 | remote resume/start 重试 | start 10 次 0.5s 翻倍封顶 15s（约 90s）；resume 预算 240 | `BRIDGE_START_RETRY_ATTEMPTS`、`BRIDGE_RESUME_MAX_ATTEMPTS` | `cmd/bridge/shim.go:640-780` |

## 密钥库（cred broker / dash creds）配合点

1. **`cred://` 注入链（有）**：`internal/piauth/credref.go:48-70` 识别 `cred://<entry>`，`newKeystoreCredResolver` 用 `BRIDGE_PI_CRED_STORE` + `BRIDGE_PI_CRED_KEY_FILE` 打开 `credbroker.KeyStore`（仅允许 `KindAI`/`KindAPI`），解析值写进子进程环境 `$PI_CRED_KEY_<hash>`，`auth.json`/`models.json` 远端副本只含环境变量引用；resolve/audit 失败在推送前 fail-closed 返回错误（`credref.go:177+`、`piauth.go:261-300,384`）。测试断言远端文件不含 `cred://`（`credref_test.go`）。
2. **cred broker 自身鉴权/配额/审计（有，AI/API 面）**：
   - `AuthorizeAIKey` 用于 `/v1/models`（不扣额度，`store.go:517`、`airelay.go` `handleModels`）；`ReserveAI` 原子检查请求/Token 配额并预留（`store.go:658`），`SettleAI` 按上游 usage 结算（`:702`），转发前写 allow 审计、失败 fail-closed（`airelay.go:177-220`）。
   - 拒绝码映射：`writeAIError` 输出 OpenAI 兼容错误信封（`airelay.go:439`）；AI `statusForAI`（`:422`）将 token 类→401、`quota-exceeded`→429、`bad-request`→400、`audit-unavailable`/`upstream-error`→502；API `statusForAPI`（`apirelay.go:382`）token 类→401、bad request→400、audit/upstream→502；git `statusFor`（`gitrelay.go:1374`）另把 `renew-*`/duplicate/watcher 冲突映射 429，bundle 冲突 409，过大 413；统一拒答 `writeDenial` 在 401 时补 `WWW-Authenticate: Basic`，带 `RetryAfter` 时同时写 `Retry-After` 与 `retry_after_s`（`server.go:581`）。
   - API 面（Stage3 `/v1/api/<entry>/<path>`）只转发白名单头、剔除 lane 的 Authorization/Cookie/X-Bridge-*，响应剥离 `Set-Cookie`/`WWW-Authenticate`，禁止 link-local/metadata，重定向上限 2（`apirelay.go`）。
3. **dash creds 管理面（有）**：`internal/dash/creds.go` 维护版本/过期/轮转/使用计数，`ops=import|update|rotate|delete`，rotate 走 `KeyStore.Rotate`（`keystore.go:678`）；`creds_broker.go` 在 broker socket 存在时经 broker 操作 keystore，否则本地直连；UI 支持 git/ai/api/site 类型、上游、refs、models、过期（`page.go:1572+`）；`cmd/bridge/dash.go:138-142` 提供 `-creds-broker-socket`/`-creds-store`/`-creds-key-file`/`-creds-audit`/`-creds-db`。凭据值永不进详情输出（`redactCredDetail` 去 HMAC 指纹）。
4. **`STABLE_MODEL`/`TEMP_MODEL` 变量解析（有）**：`internal/laneqsink/model.go:36,158` 定义默认绑定（均指向 `gptload/deepseek-v4.1-flash` 不同 thinking/reserve 档），未知模型字面量以 `ErrUnboundModel`/`ErrBannedModel` 拒绝。`channelhealth` 也把 `STABLE_MODEL`/`TEMP_MODEL` 作为通道 ID 处理，但二者是**两套独立配置来源**。

## 缺口与建议（分阶段）

### P0（正确性与安全，先补）

1. **`channelhealth` 未接入运行时派发**：目前只有 CLI 可调用，lanequeue/sched/acp-remote 不消费其 `Decision`。需要明确接线点（dispatcher 取 task class → 调 `Decide` → 选择 channel 并回写 probe 结果），或至少让 `Decide` 输出被派发器/值守进程查询；否则故障转移不会真实发生。
2. **`channelhealth.api_key_ref` 不支持 `cred://` / cred broker**：`config.go:16,332-334,478-519` 只解析 env 引用，与 `piauth/credref.go` 的 keystore 注入链割裂。建议在 `ResolveChannel` 增加 resolver 接口（env + `cred://`），复用 `credbroker.KeyStore` 的 `KindAI`/`KindAPI` 校验与 audit，并保持凭据值不进状态/日志。
3. **broker 错误码映射不一致**：`gitrelay.go:1374 statusFor` 未列 `CodeTokenInvalid`，会落到 default 403；AI/API 面为 401（`airelay.go:422`、`apirelay.go:382`）。建议统一为单一映射函数或表驱动测试，至少补齐 `CodeTokenInvalid`、`CodeQuotaExceeded` 等跨面语义。
4. **cred broker 上游 401/402/429/5xx 不产生通道健康信号**：`airelay.go:223-232` 仅透传并 `SettleAI(...,0)`，不标记通道/密钥异常，也不触发转移。建议把“上游状态码 + entry/model”低成本写入 `channelhealth` 观测源或 cred_events，供熔断决策消费。

### P1（可用性与恢复）

5. **缺少统一的 API 错误分类接口**：目前各层各自 `strings.Contains` / 状态码判断（`dispatcher.go`、`preflight.go`、`turnretry.go`、`probe.go`、`client.go`），容易漂移。建议提取共享 classifier（401/402/403/429/5xx/timeout/malformed/network，带“是否幂等可重试/是否可能已到达上游”标志）。
6. **`api_key_ref`/dash credentials 轮换与通道健康无联动**：dash rotate 后没有刷新 channelhealth 的 `ResolveChannel`/状态，也没有自动 half_open。建议 key version/rotated_at 进入 config fingerprint，触发 `probe.go:144-149` 的 config-changed half_open 语义。
7. **429/Retry-After 仅有局部消费**：lanequeue 解析了 `Retry-After`，turnretry 机会性解析，cred broker 只对 renew-too-soon 输出；建议把 `Retry-After` 统一传入通道冷却与 turn 退避。
8. **`STABLE_MODEL` 双源配置**：laneqsink 绑定与 channelhealth 通道配置各自维护；建议由一份变量表生成/校验，避免模型漂移。

### P2（可观测性与收敛）

9. 把 `channelhealth` 的转换事件、cred broker 的 `upstream-error` 审计、spawn breaker 的 `transientRetryExhausted` 汇总到统一 provider-status/告警面，区分“凭证问题 / 供应商故障 / 传输故障”。
10. 清理未使用的退避实现或明确用途：`internal/session/backoff.go` 与 turnretry 的确定性退避并存，容易误用。
11. 补齐端到端故障注入测试：401/402（auth 1 次转移）、429/503（2 次转移）、504/timeout、TEMP_MODEL 观测回退、volume 抑制付费兜底、broker 上游错误与 half_open 恢复。

## 证据与复核命令

以下命令均在隔离 checkout `/work/bridge-temp-observe-20261222` 运行：

```sh
# channelhealth 调用面（仅 CLI，未进调度/队列）
rg -n 'channelhealth|channel-health' --glob '*.go' cmd internal | grep -v '_test.go'

# 分类/状态/冷却/转移理由
rg -n 'ClassAuthDisabled|ClassRateLimited|CircuitHalfOpen|shortCooldown|failureThreshold' internal/channelhealth
rg -n 'func DefaultFailoverChain|ForbiddenModel|MinAuthCooldown' internal/channelhealth/{config.go,types.go}
rg -n 'stable_model_fallback|temp_model_failed_fallback_subq|paid_fallback_suppressed' internal/channelhealth/decide.go

# cred broker 拒绝码与状态映射 / 上游透传
rg -n 'Code[A-Za-z]+\s+DenialCode' internal/credbroker/capability.go
rg -n 'func statusFor|func statusForAI|func statusForAPI|resp.StatusCode >= 400' internal/credbroker/{gitrelay.go,airelay.go,apirelay.go}
rg -n 'func \(a \*AIRelay\) handleChat|ReserveAI\(|SettleAI\(' internal/credbroker/{airelay.go,store.go}

# cred:// 与 keystore 注入
rg -n 'func ParseCredRef|func rewriteCredRefs|BRIDGE_PI_CRED_STORE' internal/piauth/credref.go

# 重试/退避
rg -n 'func DefaultTurnRetryConfig|deterministicTurnBackoff|BRIDGE_TURN_RETRY_ATTEMPTS' internal/sessionclient/turnretry.go
rg -n 'func spawnBreakerOpen|func spawnRetryBackoff|func markSpawnBreaker|func \(r \*acpRunner\) handleTransientSpawnFailure' cmd/acp-remote/spawn_breaker.go
```

## 未验证 / UNKNOWN

- 本报告为**纯文档调研**，未做代码冒烟与故障注入运行；`channelhealth` 规则虽由单测/fake upstream 覆盖（`channelhealth_test.go`、`failover_v2_test.go`、`test/channel_health_smoke.sh`），但生产派发是否另有外部进程消费其 JSON 未在本仓库代码中查到，记为 **UNKNOWN**（不宣称已生效）。
- 仓库外的 dash/broker 部署配置是否额外做上游重试/转移，不在本次代码盘点范围。
