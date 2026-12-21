# WIP checkpoint — tool unclosed watchdog + dead auto-reclaim (2026-12-21)

- Lane: bridge-watchdog-1547
- Branch: `fix/tool-unclosed-watchdog-20261221`
- Marker: `TOOL-UNCLOSED-WATCHDOG-DONE`
- Work dir: `/work/bridge-watchdog-1547` (session `/tmp/lane-watchdog-1547`)
- Base: `db7bb3a8` (7512 `fix/lane-outcome-verify-gate-20261221`, stacked so outcome taxonomy/table reuse is single-source)
- Note: executor migrated mid-lane (gateway error); previous host uncommitted workspace was not preserved, so edits were reconstructed from session summary and re-verified on the new host (`9eeab00b4166`). No push yet.

## PLAN / status
- [x] Heartbeat extension: `proto.Heartbeat` 7414 additive omitempty fields (`tool_call_id/current_tool/tool_elapsed_ms/waiting_token/progress`), `proto.SessionInfo`, `sessionlog.HeartbeatState`/`EmitHeartbeat`/`Event.TSMS`, `sessionclient.Config.HeartbeatState`, `TurnRetrier.observeToolStateLocked`/`HeartbeatFields`/`SessionID`, server stores fields for `/v1/sessions`.
- [x] Unclosed-tool watchdog (`internal/toolwatch/watchdog.go`): suspect vs dead, heartbeat liveness, waiting_token exemption, connection-state evidence (relay_no_session, lease dead/expired, executor dead mark, failed session end, stale/no heartbeat beyond threshold), `0 = unlimited` thresholds, measured defaults 10m/10m/30m/75s.
- [x] Dead auto-reclaim (`internal/toolwatch/reclaim.go`): 7512 `RecordOutcomeWithState` → `lane_outcomes` zombie row (no lane mutation), payload snapshot lookup + checkpoint artifact, re-dispatch ticket (original ticket + checkpoint) — shadow default generates only; active requires `-activate -activation-reason` referencing `lanelledger.OutcomeShadowExitConditions`.
- [x] Tool-level timeout/no mis-kill: fresh heartbeat = never dead; long tool with fresh progress alive, stale progress at most suspect; no heartbeat escalation only.
- [x] STREAM-DROP: `dispatch.InspectTranscript` structured `OpenTools`/`WaitingTokens`; `dispatch.ToolFailureUpdateLines` emits explicit `tool_call_update status=failed` with UNKNOWN text + `_meta.bridgeUnknown`; acp-remote `maybeWriteUnknown` writes to raw stdout chain best-effort and logs `DISPATCH-TOOL-FAIL-RETURN`.
- [x] CLI: `bridge tool-watchdog [-json] [-activate -activation-reason ...]` shadow default.
- [x] Unit first-fail fixtures: frozen batch dead, 7487 stop-long heartbeat suspect not killed, long go test alive, waiting_token exempt, zero=unlimited, shadow/active reclaim against real temp ledger+queue and session-git snapshot.
- [ ] Real module smoke + metrics (P90 survival / 0 false kills / reclaim rate) with isolated temp DB/session rc.
- [ ] Full scoped tests / build, commit, push branch only, ls-remote self-verify, settlement report.

## Resources touched / non-existent behavior / debts
- No production DB/lease/session mutation; smoke uses `/tmp/lane-watchdog-1547/smoke` isolated SQLite + synthetic sessionlog/reclaim artifacts.
- New package `internal/toolwatch`; new CLI `cmd/bridge/toolwatch.go`; additive heartbeat fields tolerate old peers via `omitempty`.
- Active path is gated by written 7512 shadow exit conditions; production promotion is a separate reviewed change (debt).
- Relay-no-session evidence is supported by `Evidence.RelayNoSession` (provider/API integration deferred); CLI currently derives lease/executor/sessionlog evidence (debt noted in settlement).

## 完成状态（最新）
最终结算报告见 `reports/tool-unclosed-watchdog-20261221.md`；全部实现、隔离冒烟、指标、测试、债务与 UNKNOWN 已记录。分支待提交/推送。
