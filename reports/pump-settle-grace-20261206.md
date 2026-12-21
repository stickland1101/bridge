# bridge acp-remote pump settle 宽限层（第二层防御）

- 分支：`fix/acp-pump-settle-grace-20261206`（基线 `fix/acp-terminal-display-20261206 @d744cbf`，分支-only，不合 main、不部署）
- 状态：终稿 DONE（见文末终稿一节）；分支-only，不合 main、不部署

## 合入顺序与发布车

0.1.26 发布车合入顺序：FI → termdisplay (`fix/acp-terminal-display-20261206`) → 本层 (`fix/acp-pump-settle-grace-20261206`)；合入时 rebase 到当时 main。

## 机制（计划）

在 `internal/sessionclient` 既有 `TurnRetrier` 扣响应机制上扩展（不新造平行状态机），状态随 TurnRetrier 生命周期存活（跨 serve 重连/迁移，acp-remote 复用同一 writer/retrier）。

- 触发：本 turn 出现 pi 重试证据（`Retrying (attempt N/M` / `Retry finished, resuming.` / `_meta.piAcp` 重试字段）且 stopReason ∈ {end_turn, empty} 且 tool_call≥1 → 扣住 session/prompt 响应，不注入 continue，继续转发后续 session/update。与 L4 空转重试路径互斥（无实质产出走既有 L4）。
- 释放（任一命中、只放行一次、原请求 id 与原 stopReason 不变）：(1) 终局信号 session_info_update 且 _meta.piAcp.running==false；(2) 静默窗 QuietWindow 默认 180s（BRIDGE_SETTLE_GRACE_QUIET）；(3) 总扣留上限 30min（BRIDGE_SETTLE_GRACE_CAP）；(4) session/cancel 到达：转发 cancel，等终局信号至多 5s 后放行；(5) adapter 退出/传输死亡随既有 result 路径处置（Flush 放行不悬挂）。
- 日志：扣留开始/释放原因（terminal/quiet/cap/cancel）+ prompt id + 扣留时长。

## 验收（计划）

确定性测试（禁 sleep/retry/Skip 糊弄时序，fake clock + 帧注入范式）：

1. 重试横幅+tool_call+end_turn → 响应被扣；+10s 更新被转发且仍扣；running=false → 只放行一次、id/stopReason 不变。
2. 重试横幅+end_turn、无后续更新 → 静默窗到期放行。
3. 无重试横幅 → 响应立即直通。
4. 重试横幅+无 tool_call+end_turn → 走既有 L4 continue 路径，宽限层不触发。
5. 扣留期 cancel → cancel 被转发且扣住响应放行。
6. 总上限到期 → 放行。
7. empty+横幅+tool_call → 同样扣留。
8. 扣留期 serve 重连 → 状态存活、不重复放行。

全仓 go test 双侧失败集对称差 0（基线为 termdisplay 分支头同步重跑，不预设）。

## step6 判据（真会话重试注入）

横幅后全程 prompting、真完成只发一次 turn_end、扣留日志原因=terminal。

## 进展

- Gate0：显式远端 ls-remote rc=0；凭据 helper=store（0600，值不输出）；骨架先推。

## 终稿（实现与验证）

- 状态：DONE（分支-only，未合 main、未部署、未 rebase；合入时由后续合入刀 rebase 到当时 main）
- 代码检查点：`b9fc2bb8fd9df2f805ee6b12b6936c64dbd7a938`（分支头，ls-remote 回读一致）
- 与基线 `d744cbf` 的 diff 仅 3 个文件：`internal/sessionclient/turnretry.go`（实现）、`internal/sessionclient/settlegrace_test.go`（定向测）、本报告。

### 实现摘要

- 扩展既有 `TurnRetrier`（不新造平行状态机）：新增 `SettleGraceQuiet`/`SettleGraceCap` 配置（env `BRIDGE_SETTLE_GRACE_QUIET` 默认 180s、`BRIDGE_SETTLE_GRACE_CAP` 默认 30min，复用 `parseRetryDelay`，非法值退默认）；宽限状态（扣住响应/时刻/代际/单一定时器）放在 `TurnRetrier` 结构体上，与其生命周期一致（acp-remote 的 writer/retrier 在 pump serve 重连与迁移之外复用，扣留状态跨重连/迁移存活）。
- 触发：`stopReason ∈ {end_turn, empty}` 且本 turn `sawToolCall` 且 pi 重试证据（既有 `retryMarkerRe` 于 errText/evidence，或 `_meta.piAcp` 重试字段 `piAcpHasRetry`）且重试扣留槽为空 → `holdGraceLocked` 扣住响应、武装单一定时器、记 `SETTLE-GRACE-HOLD`；不注入 continue。与 L4 互斥（L4 要求零产出，本层要求 tool_call≥1）；与 end_turn_text_504 同 turn 命中时本层优先（pi 自身重试在途，防双倍驱动）。无重试证据时响应直通。
- 释放（恰好一次：取出即清状态并递增代际，过期定时器靠代际失效）：`terminal`（`session_info_update` 且 `_meta.piAcp.running==false`，按规格新认，`isSettleTerminalLine`）、`quiet`（距最后 session/update 超静默窗）、`cap`（总扣留超上限）、`cancel`（扣留期 cancel 记时刻、转发 cancel 行本身、等终局至多 5s）、`session-end`（Flush，adapter 退出/传输死亡既有路径）。放行改回原请求 id（注入 id 时按原 prompt id 改写，与既有 takeHeld 规则一致）、原 stopReason 不变；日志 `SETTLE-GRACE-RELEASE reason=<…> id=<…> origID=<…> heldFor=<时长>`。
- 时钟/emit 注入：`nowFn`/`afterFunc`/`emitDownstream`（writer 构造时注册 `emitAsync`，定时器放行直达下游；未注册时暂存由下次 Observe/Flush 带出）。迁移共存：`ResumeInterruptedTurn` 时 `discardGraceLocked` 丢弃扣留（记 `SETTLE-GRACE-DISCARD`），迁移 continue 的响应为准，不重复放行。扣留期新 session/prompt 不拦截（不释放宽限扣留）。

### 定向测结果

`internal/sessionclient/settlegrace_test.go`，fake clock 同步推进 + 帧注入，无 sleep 冒充同步：

1. `TestSettleGraceHoldThenTerminalReleasesOnce`：横幅+tool_call+end_turn 扣留；+10s 更新转发且仍扣；running=true 不放行；running=false 放行恰一次、id/stopReason 不变；重复终局/静默窗到期不重复。
2. `TestSettleGraceQuietWindowReleases`：静默窗（30s 测试档）到期 `reason=quiet` 放行。
3. `TestSettleGraceNoBannerPassthrough`：无横幅直通，无 HOLD 日志。
4. `TestSettleGraceNoOutputGoesL4`：横幅无 tool_call 走 L4 `TURN-RETRY-SCHEDULED`，无 HOLD。
5. `TestSettleGraceCancelWaitsForTerminal`：cancel 后 5s 窗到期 `reason=cancel` 放行；终局先到以 `reason=terminal` 放行。
6. `TestSettleGraceCapReleases`：持续更新推后静默窗，总上限（60s 测试档）到期 `reason=cap` 放行。
7. `TestSettleGraceEmptyHeld`：empty+横幅+tool_call 扣留，终局原样放行。
8. `TestSettleGraceSurvivesServeReconnect`：扣留后换 writer 段（同 TurnRetrier）状态存活，终局只放行一次，两段下游均不重复。
- 附加：`TestSettleGraceMigrateResumeDiscardsHeld`（迁移共存只放行一次）、`TestSettleGracePiAcpMetaEvidence`（_meta 重试字段触发）、`TestSettleGraceConfigFromEnv`（env 合法/非法退默认）。
- 结果：`go test ./internal/sessionclient/ -run TestSettleGrace -count=1` PASS，`-race` 同样 PASS；包级全量在双侧全仓对账中均为 ok。

### 双侧对账（全仓 go test）

- 基线：`d744cbf`，`/tmp/pumpgrace-base.log`，`BASE_RC=0`；候选：`b9fc2bb`，`/tmp/pumpgrace-cand.log`，`CAND_RC=0`。
- 包计数双侧一致：ok=47、无测包=4（共 51，与 `go list ./...` 一致）。
- 失败集原文（`grep '^--- FAIL' | sed 's/ (.*//' | sort -u`）双侧均为空；`comm` 对称差原文为空，对称差行数 = 0。sessionclient 两侧均为 ok（基线 16.190s / 候选 24.337s，候选含新增宽限用例）。

### 落点自证

- 主机：`f5c2db855c17`（本租约 hostname）；后端：pi-remote（本 lane 派发第一序，qoder 仅回落）。

### 与 0.1.26 发布车合入顺序

FI → termdisplay（已合入 main=`067535629177905b5d0bd825dbadff720d260dc2`）→ 本层。合入时由后续合入刀把本分支 rebase 到当时 main；本 lane 不 rebase、不动 main。

### step6 判据（真会话重试注入）

1. 横幅后全程 prompting：扣留期间响应不转发、后续 session/update 照常落前台（定向测例 1 已证 +10s 更新转发且仍扣）。
2. 真完成只发一次 turn_end：放行恰好一次（代际+清状态保证，测例 1/8 重复终局不重复）。
3. 扣留日志原因=terminal：`SETTLE-GRACE-RELEASE reason=terminal`（测例 1/5B）。
- 上线前（合入发布车后）真会话步：注入网关错误触发 pi 重试横幅，观察横幅后 codeg 全程 prompting、工具更新落前台、真终局只发一次 turn_end 且日志 reason=terminal。
