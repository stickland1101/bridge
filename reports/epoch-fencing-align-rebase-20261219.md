# attempt epoch/fencing 对齐分支核验（EPOCH-FENCING-ALIGN-DONE）

- 分支：`fix/epoch-fencing-align-rebase-20261219`（仅报告提交，**no-op**）
- Marker：`EPOCH-FENCING-ALIGN-DONE`
- 基线：`origin/beta` @ `787e1d663da106ff8042f3d829f510b43ef7fb5d`（起支前 `git ls-remote` 实测）
- 源分支：`fix/epoch-fencing-align-beta-20261217` @ `058ef4b6eb10a7e08aa6d92beaa9e80c91a92a0e`（任务 `5741@058ef4b`）
- 对照基线：`fix/attempt-epoch-fencing-v2-20261216` @ `18789a71631a46b402f479e8420ba8b1ac6a29f4`（已合 beta）
- 状态：**已结算待合**；只推本分支供 merge 批，未推送 `main`/`beta`，未删分支。

## 结论（纯报告判定，供删支）

`058ef4b` 相对 `18789a7` 是**后代**（`18789a7` 是 `058ef4b` 祖先，rc=0），但 `058ef4b`
本身**已经是现 beta `787e1d6` 的祖先**（`git merge-base --is-ancestor 058ef4b origin/beta`
rc=0）。其独有 fencing 语义（phase-2 receiver latch、fenced refill、epoch 校验与 unified
authority）已经 `8d6a560` → `5666b92` → `916abbc` 合入 beta；当前 beta 关键 fencing 源码/测试
相对 `058ef4b` 无差异：

```text
git diff --stat 058ef4b origin/beta -- \
  internal/lanequeue/dispatch_fence.go \
  internal/lanequeue/dispatch_fence_test.go \
  internal/lanequeue/fenced_refill_test.go
# 输出为空，rc=0
```

`058ef4b..origin/beta` 后续仅见非语义覆盖的 beta 演进（迁移号顺延 v5→v8、ledger settle
接线、其他批次功能）；`schema.go` 保留 `lane_queue_attempt_epoch` v3 与
`lane_queue_authority` v8，文档已同步，无丢失/回退旧语义。因此判定为**已合入且已被现 beta
吸收**，无需也不重复 cherry-pick/语义 rebase；建议旧分支 `fix/epoch-fencing-align-beta-20261217`
（`058ef4b`）进入删支清单。按规则本次不执行删分支。

## Gate0 / 隔离

- `hostname` = `d1f88e1b752c`（12 位 hex，仅弱证据，不单独证明沙箱）。
- `/work` 存在；`/work/bridge` 是 git 仓（共享 checkout 未改动）。
- `remote.origin.url` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；
  `git config --get-regexp insteadOf` 已含 `https://github.com/` 与 `git@github.com:` 到
  broker `https://code.stickland.top/v1/cred/v1/git/git/github/` 的 rewrite（另含 cnb）。
- `df -h /work` 可用约 `106G`（>=20G）。
- 隔离 clone 至 `/work/bridge-epoch-0748`（唯一后缀 `0748`），会话临时目录
  `/tmp/epoch-0748-session`；未直连 github.com，未输出/记录凭据。

## 验收判定（旧 epoch / 正常 attempt）

当前 beta 已包含源分支全部 fencing 语义，故不存在“现 beta 先接受旧 epoch → rebase 后才拒绝”
的失败阶段；按规则跳过无必要的“先失败改码/再 rebase”。直接在现 beta 运行验收：

- 旧 epoch 写入：`MarkDispatchedFenced` / `RequeueFenced` / `CompleteFenced` 在 claim2
  epoch=2 后传旧 epoch=1 均返回 `ErrStaleEpoch`；`bridgedb` 的旧 epoch heartbeat/complete
  同样被拒。
- PASS_TO_PASS：当前 epoch 的 mark/complete 及正常 claim→heartbeat→complete 流程均通过。

## 相关测试（真跑）

| 命令 | 结果原文（节选/脱敏） |
|---|---|
| `go test ./internal/lanequeue -run 'TestAttemptEpochFencingRejectsOldAllowsCurrent\|TestAttemptEpochFencingPreservesBetaTicketColumns\|TestOpenMigratesLegacyTicketsWithoutEpoch\|TestDispatchStart\|TestRecoverStaleLegacyEvidenceFailsClosed\|TestRefillKeepsFirstPendingCompletion\|TestFencedRefillLatencyHarness\|TestUnifiedShadowMirrorPromptFreeAndFallback' -count=1 -v` | `--- PASS: TestAttemptEpochFencingRejectsOldAllowsCurrent (0.09s)`；`--- PASS: TestDispatchStartRejectsInvalidGrants (0.17s)`；`--- PASS: TestFencedRefillLatencyHarness (1.07s)`；`ok github.com/stickland1101/bridge/internal/lanequeue 2.431s`（rc=0） |
| `go test ./internal/bridgedb -run 'TestLaneQueueAttemptEpochFencing\|TestLaneQueueClaimHeartbeatComplete\|TestUpsertLaneTicketEpochNeverRewinds\|TestLaneAuthority\|TestLaneQueueConcurrentClaimsAreUnique' -count=1 -v` | `--- PASS: TestLaneQueueAttemptEpochFencing (0.07s)`；`--- PASS: TestLaneQueueClaimHeartbeatComplete (0.05s)`；`ok github.com/stickland1101/bridge/internal/bridgedb 0.511s`（rc=0） |
| `go test ./internal/lanequeue ./internal/bridgedb -count=1` | `ok github.com/stickland1101/bridge/internal/lanequeue 11.722s`；`ok github.com/stickland1101/bridge/internal/bridgedb 2.621s`（rc=0） |

## 冒烟（真二进制 / 真调用 CLI）

- 模块：`cmd/bridge` `laneq` CLI + 真实 SQLite（隔离 DB/ledger），验证正常 attempt 入队/
  查看/取消/pause/resume 路径；epoch fencing 拒绝路径由上述真实 Go 测试覆盖（CLI 未暴露
  指定 epoch 参数）。
- 确切命令：
  ```bash
  cd /work/bridge-epoch-0748
  SM=/tmp/epoch-0748-session
  mkdir -p "$SM/bin" "$SM/smoke/work"
  go build -o "$SM/bin/bridge" ./cmd/bridge
  BIN="$SM/bin/bridge"; DB="$SM/smoke/laneq.db"; LEDGER="$SM/smoke/dispatch.jsonl"; WORKDIR="$SM/smoke/work"
  "$BIN" laneq -db "$DB" -ledger "$LEDGER" enqueue -dispatch-id epoch-smoke-1 -agent pi -dir "$WORKDIR" -prompt 'epoch smoke normal attempt' -json
  "$BIN" laneq -db "$DB" -ledger "$LEDGER" list -json
  "$BIN" laneq -db "$DB" -ledger "$LEDGER" complete epoch-smoke-1 -detail 'smoke complete' -json
  "$BIN" laneq -db "$DB" -ledger "$LEDGER" cancel epoch-smoke-1 -reason 'smoke normal queued cancel' -json
  "$BIN" laneq -db "$DB" -ledger "$LEDGER" pause -pause-reason 'smoke pause' -json
  "$BIN" laneq -db "$DB" -ledger "$LEDGER" resume -resume-reason 'smoke resume' -json
  ```
- 结果原文（脱敏；`BUILD_RC=0`）：
  ```text
  enqueue rc=0: {"dedup":false,"depth":1,"ok":true,...,"ticket":{"ticket_id":"lq-20261219-a64711971c9eb8e0","dispatch_id":"epoch-smoke-1","state":"queued","attempts":0,...}}
  list rc=0: {"ok":true,...,"stats":{"total":1,"queued":1,...},"tickets":[{"dispatch_id":"epoch-smoke-1","state":"queued","attempts":0,...}]}
  complete rc=1: bridge laneq complete: lanequeue: ticket is not completable: ticket lq-20261219-a64711971c9eb8e0 state=queued
  cancel rc=0: {"ok":true,"ticket":{"dispatch_id":"epoch-smoke-1","state":"cancelled","last_error":"smoke normal queued cancel",...}}
  pause rc=0: {"ok":true,"state":{"paused":true,"reason":"smoke pause",...}}
  resume rc=0: {"ok":true,"state":{"paused":false,...}}
  CLI_SMOKE_RC=0
  ```
  说明：对 `queued` 票直接 `complete` 被拒为既有状态机守卫（rc=1）；正常 claimed 路径由上述
  `TestLaneQueueClaimHeartbeatComplete` / `TestAttemptEpochFencingRejectsOldAllowsCurrent`
  真实测试覆盖并通过。

## 新问题

无。

## 推送与 ls-remote 自检

仅推送 `fix/epoch-fencing-align-rebase-20261219`；`main`/`beta` 未由本分支改动，未删分支。
报告提交后最终远端头以结算 `ls-remote` 回执为准。

EPOCH-FENCING-ALIGN-DONE
