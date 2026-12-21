# F 收尾报告：Tier 1 turnretry live 验证（F2）+ command-code 清单（F1 摘要）

分支：`closeout-artifacts-turnretry-20261128`（bridge 侧为 F2；colab-lab 侧为 F1，见 colab-lab 仓同名报告）
基线：bridge main `de2fc63`；colab-lab main `a558d51`（F1 合入后）；租约 colab `8ef89a2a3852` 至 2026-11-29 03:21
协调员：F 组；时间：2026-11-28 19:31–（CST）

## F2. Tier 1 turnretry 深层行为 live 验证

### 方法：可控故障注入（stub ACP agent）

- stub：`/work/turnretry-stub/stub.py`（已 `bridge sync push` 到 Colab 租约，`bridge exec` 冒烟通过：
  initialize→protocolVersion 1，session/new→sessionId，F2-401 prompt→chunk + `stopReason=rejected`）。
- 注册：`custom:turnretry-stub`（`acp_save_custom_agent`，binary 0.1.0-test；
  adapter `/work/turnretry-stub/stub.py`，`-backend colab -log -fallback`；
  env `BRIDGE_TURN_RETRY_BASE_DELAY=2s`、`BRIDGE_TURN_RETRY_MAX_DELAY=5s`，Attempts 默认 3）。
- 判定/观测：控制面 `turn-retry.log`（SCHEDULED/INJECT/SKIP/OUTCOME 行）+ 各会话 transcript；
  确定性回退用独立 FNV-1a 计算复核（已与 Go `hash/fnv` 逐值对过：`stub-c3808bf5:1→90%` 等一致）。

### 离线门禁（bridge worktree @de2fc63，全绿）

- `go test ./internal/sessionclient/ -run "TurnRetry|..."`：ok。
- `go vet ./internal/sessionclient/ ./cmd/acp-remote/`：干净。
- 部署二进制等价性：部署的 acp-remote（`/home/collin/.local/bin/acp-remote`，
  sha256 `7a191f6d…`，`go version -m` 标 `079f53a`）含 Tier 1 两提交 `f7f9894`/`ba4ed7c`；
  `turnretry.go` 在 `079f53a..de2fc63` 零改动，`main.go` 的 261 行差异中零 turnretry 接线改动；
  TURN-RETRY token 集合与 `de2fc63` 现编译的二进制逐项一致。live 验的是部署二进制，即等价于 `de2fc63` 的 turnretry 行为。

### 探针结果（进行中；批处理 `/tmp/f2-batch.sh`，日志 `/tmp/f2-batch.log`）

容量背景：Colab load 10.3–11.4 > 10.00 准入上限，派发多次 60s Initialize 超时；
批处理按 `admit=true` 开窗逐路跑，单路等窗上限 20 分钟，超时记 BLOCKED-capacity。

| 场景 | 预期 | 结果 |
|---|---|---|
| F2-504-THEN-OK（attempt 1） | 504→SCHEDULED code:504，延迟=确定性值，注入后成功、OUTCOME saved | **部分通过**：SCHEDULED `delay=1.68s rule=code:504`，与 FNV 预测 `1.680s`（nominal 2s×84%）**精确一致**；INJECT 已发；DONE marker 已进 transcript。但 stub 首版用 spaced JSON，`TURN-RETRY-ID-REWRITE-MISS`，重试响应未改回原 id，codeg 侧无 turn_end（见下）。已修 stub 为 compact JSON 并重推，批处理重跑。 |
| F2-504-THEN-OK（attempt 1 重跑） | 同上 + OUTCOME saved + turn_end | **通过（2026-11-28 20:03–20:04 CST）**：会话 `stub-067df0d2`（conv 953，trace `75cf5c5c`）。SCHEDULED `delay=2.16s` 与 FNV 预测 `2.160s`（nominal 2s×108%）**精确一致**；INJECT 后 OUTCOME `saved attempts=1/3`；transcript：504 chunk → DONE marker chunk → `turn_end stopReason=end_turn durationMs=2632`，codeg 侧一次正常 turn。 |
| F2-504-ALWAYS | 3 次重试延迟 1.68s/4.64s/5.35s 量级（按 session 定），第 4 次失败后 OUTCOME exhausted | 待批处理 |
| F2-401 / F2-403 | SKIP rule=non-retryable:401/403，无注入 | 待批处理 |
| F2-CTX-VETO | SKIP rule=veto:context-window（否决优先于 504） | 待批处理 |
| F2-BUDGET-VETO | SKIP rule=veto:budget-exhausted | 待批处理 |
| F2-413-VETO | SKIP rule=veto:payload-too-large | 待批处理 |
| F2-RETRY-AFTER | 429+retry_after=30 → delay=5s（min(30,MaxDelay)），rule=retry-after:5 | 待批处理 |
| F2-ENDTURN-504 | end_turn 含 API Error:504 → 重试，rule=end_turn_text_504 | 待批处理 |
| F2-ENDTURN-BARE504 | end_turn 裸 504 → 不重试 | 待批处理 |
| F2-KEYWORD-OVERLOADED | overloaded 关键词 → 重试 rule=keyword:overloaded | 待批处理 |

### 探针 artifact 说明（非产品 bug）

- `TURN-REWRITE-MISS`：stub 首版 `json.dumps` 默认 spaced（`"id": "bridge-turn-retry-1"`），
  而 `rewriteResponseID` 按字节找 `"id":"bridge-turn-retry-1"`。真实 agent（claude/pi/qoder）
  发 compact JSON，生产 11-27 探针与线上重试均无此 miss；已把 stub 改为 compact 分隔符。
  miss 本身有日志且原样放行，未丢响应。

## F1. command-code 清单（摘要；详见 colab-lab 仓同名报告）

- 清单 + tarball（`command-code@1.93.2`，sha `15de5afb…`，`.bin` wrapper 修法）已合 main：colab-lab `32358d8 → a558d51`。
- 镜像已建并部署：GHCR `latest` digest `sha256:5f3ac59a…`，控制器重建为 `2523979e95e1`（revision `a558d51`），
  healthy，容器内 manifest 含 6 项（含 command-code）；租约未断（同一 `8ef89a2a3852`）。
- 离线：真实 bootstrap 代码 `ensure_artifact` 全过（downloaded→cached，`--version 1.93.2`，错 sha→sha-mismatch，
  ACP initialize 通）；全仓 `pytest 714 passed`。
- Live：待容量窗口跑探针（删 `/work/commandcode` → 新清单 ensure 恢复 → 验 `--version`）。
  轮转实测等不到（租约至 11-29 03:21），届时另验；本次只认 ensure 路径。
