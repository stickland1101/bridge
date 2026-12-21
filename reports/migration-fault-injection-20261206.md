# 迁移故障注入修复（FI-FIX）— 2026-12-06

分支 `feat/migration-takeover-retry-20261206`（branch-only，不合 main）。
基线 `f0f697a`。远端显式 `https://github.com/stickland1101/bridge.git`。

## seg0 · Gate0 与机制定位（本次落盘）

Gate0：`mkdir -p ~/.config/git` → `cp /work/credstage/.git-credentials ~/.config/git/credentials` →
`chmod 600`（397B）→ `git config --global credential.helper store` →
`git ls-remote … HEAD` = `f0f697a16d4da83d03f7e14d63e65c1c700774bb` rc=0。独占克隆
`/tmp/fi-fix/bridge`（`--filter=blob:none` + cone sparse），工作分支如上。

故障注入事实（2026-12-06 04:31–04:52，conv 3577，acp-remote 0.1.25）：基线 6 轮全在 colab-b，
`kill -9` 后 lease 转 lost；首轮 takeover 到 colab-c 失败，turn_end `stopReason=auth_required`
durationMs=251575，错误串 `budget_exhausted`；之后 resume 在僵尸连接上静默 711s；第二次迁移
（MARK-1..6 逐字复述、MARK-NEW:359b25a3661b、end_turn 6913ms）才恢复。

### 缺陷 1：尝试次数与墙钟被当成同一笔预算（migrate.go）

- 559 `for leases := 0; leases < cfg.maxLeases; leases++`，576 `tried.mark(target)` 在**选中即标**：
  一次瞬时 `session/load` i/o timeout 就吃掉一条租约名额。
- `takeoverLease` 内部只重试 1 次（`takeoverAttempts=2`，`loadRetryTimeout=15s`），整段加载被
  `loadBudget=60s` 封顶；三条「admit 但实际在冷却」的租约各烧一轮后，251s 就报预算耗尽。
- 683 `msg` 硬套 `cfg.total`（10m0s），实际墙钟只用了 251s：文案与事实不符，监督层无法判读。
- `migrate.go` 全文 `Cooldown` 出现 0 次：`migrationTargetWithReason` 只看 `migrationLeaseDead`
  （租约状态/degraded/draining/expired + relay `ExecutorDead`），**不查 sched 健康冷却**
  （`r.mgr.Colab.Health[name].CooldownUntil`，由 `NoteRemoteFailure` 写入）；冷却等待既没实现，
  也无法与「尝试失败」区分记账。

### 缺陷 2：耗尽后连接不拆（migrate.go + fatal.go）

684–689 耗尽路径只做 `surfaceFatal` + `endTask` + `stepFatal`：`surfaceFatal`（fatal.go:35）
只写 agent_message_chunk + JSON-RPC error，**不拆除会话泵/连接**，也不重驱在途 prompt。
于是 codeg 侧连接半开，后续 resume 落到已废弃的 sessionclient 上静默 no-op（transcript 冻结 711s），
必须人工 `acp_cancel`+`acp_disconnect` 才能重新发起迁移。

### 缺陷 3：耗尽不可恢复性被下游误读成鉴权失败

bridge 自身不发 turn_end/stopReason，只把失败当 JSON-RPC error 上抛；
实测 turn_end `stopReason=auth_required` 是下游对该错误的解释。修复须在 surfaced 帧与任务记录里
给出结构化 `recoverable=true` 与独立 code（区别于鉴权/永久失败）。

## 修复设计（seg1 实施）

1. **预算账本**：`migrationLedger{leases, retries, cooldownWaits, started}`；`leases` 只在
   「该租约确实被判定不可用（非瞬时）」时增加；瞬时 i/o timeout 走同租约退避重试（计 `retries`），
   冷却租约按 `CooldownUntil` 等待（计 `cooldownWaits`，不计 attempts），均受墙钟 `deadline` 硬约束。
2. **选路查冷却**：`migrationTargetWithReason` 增加 sched 冷却检查，冷却中的候选报
   `cooldown: <left>` 并在墙钟内等待，而不是选中即烧名额。
3. **耗尽后拆连接/重驱**：`migration_exhausted` 路径显式拆除会话泵与 client，并按
   `promptInFlight` 自动重驱一次；`surfaceFatal` 增加 `recoverable` 结构化字段。
4. **stopReason 区分**：耗尽 code 改为可恢复类（`migration_exhausted_recoverable`，保留
   `migration_exhausted` 供旧判读），任务记录写 `recoverable=true`。
5. **单测**：load 超时后重试成功、冷却租约等待、耗尽后拆连接/重驱、stopReason/code 区分；
   定向 + 双侧全量对账（失败集对称差 0）。

（后续段落填充故障注入全过程、证据、测试结果与终稿 marker。）

## seg1–seg2 · 修复落地（4 个代码块 + 2 个测试块，逐块 push）

提交：`efbe53b` 账本+冷却探针 / `582cd8b` 选路等冷却 / `5e3b2bf` 同租约重试 /
`60e7f82` 耗尽拆除+重驱+可恢复码 / `e0bd7e3`、`dba72b6` 单测。

1. **账本（migrate.go: migrationLedger）**：`attempts`（占「最多 N 条租约」名额）、
   `retries`（同租约瞬时重试）、`cooldownWaits/cooldownSpent`（冷却等待）、`roundUsed`
   分开记；`wallExhausted()` 只看墙钟；`text()` 输出
   `attempts=N(round=x/y) retries=r cooldown_waits=w cooldown=… wall=…`。
   只有「该租约确实不可用」才 `bumpLease()`，瞬时失败只 `bumpRetry()`。
2. **选路查冷却（migrationCooldownLeft / migrationTargetLedger）**：读
   `r.mgr.Colab.Health[name].CooldownUntil`（`NoteRemoteFailure` 写入、可跨进程）；
   冷却中的候选记 `cooldown: Xs left` 并**等到最早解冻**（`minCooldownMargin=5s`
   余量，受 deadline 硬约束），不再「选中即烧名额」，也不会为冷却候选空等
   （有健康候选时直接选健康的）。
3. **同租约重试（migrateSessionRound 内层循环）**：`session/load` i/o timeout 等
   瞬时失败先在同租约上退避重试（`BRIDGE_SESSION_MIGRATE_LEASE_RETRIES`，默认 3），
   若该租约已被 sched 记冷却则等到解冻再试；`takeoverLease` 已跑过降级
   （目标端会话已被换成空会话）时不原地重试，直接换租约——语义安全。
4. **耗尽后拆除 + 重驱（teardownExhausted / MIGRATE-REDRIVE）**：耗尽时对**真正尝试过**
   的目标租约 kill 同 sid 会话 + 适配器进程（源租约不动），交还在途预留并 flush；
   若还有在途 prompt 且墙钟够，自动重驱**一次**（重置本轮名额、重建 tried）。
5. **可恢复码（surfaceFatalRecoverable）**：error 帧带
   `data:{error_code, recoverable, stop_reason}`；耗尽可恢复时
   `stop_reason=migration_exhausted_recoverable`（永久失败不带 stop_reason、
   `recoverable=false`）。文字文案保留原 error_code，旧 grep 不受影响。

设计取舍：keep `takeoverAttempts=2`/`loadBudget=60s` 不变（L5「死亡确认+加载≤120s」
判据不破），把「再来一次」上移为租约级重试，受 10m 墙钟与 `leaseRetries` 双重约束。

## seg2 · 定向测试（全部通过）

`go test ./cmd/acp-remote/ -run 'TestFI' -count=1` → ok（7 个新用例，2.87s）：

| 用例 | 覆盖 |
|---|---|
| `TestFILedgerSeparatesAttemptsFromWall` | 重试/冷却不占名额；`resetRound` 不伪造 attempts；墙钟耗尽 |
| `TestFICooldownCandidateWaitedNotBurned` | 冷却候选等到解冻才选中；`cooldownWaits>0`、`attempts=0`；`MIGRATE-COOLDOWN-WAIT` |
| `TestFICooldownSkipsToHealthyCandidate` | 有健康候选时不空等（<500ms、无冷却等待） |
| `TestFIExhaustionTeardownKillsSession` | 耗尽向目标租约 kill 同 sid 会话；`attempted=false` 时不动源租约 |
| `TestFIExhaustionRedrivesOncePendingPrompt` | 在途 prompt → 恰好重驱 1 次；帧带 `recoverable=true` 与 `migration_exhausted_recoverable` |
| `TestFISurfaceFatalRecoverableDistinguishesCode` | 可恢复 vs 永久失败：`data.recoverable`/`stop_reason` 区分，文案无 `auth_required` |
| `TestFILoadTimeoutRetriesOnSameLease` | 端到端：load 连续 2 次 i/o timeout 后同租约第 3 次成功——1 次 `MIGRATE-START`、2 次 `MIGRATE-LEASE-RETRY`、0 次 `LOAD-FAILED`/`EXHAUSTED`，turn 续跑并正常 turn_end |

既有回归：`-run "Migrat|Takeover|Load|Exhaust"` → ok（16.9s），L3FIX4 的
重试/降级/预算用例、F2 的选路用例、`TestMigrateExhaustionSurfacesACPFrames`
（chunk+error 两帧契约）全部保持通过。

## seg3 · 双侧全量对账

配置：基线 = `f0f697a`（独立克隆 `/tmp/fi-fix/base`，同一 sparse 集），分支 =
`feat/migration-takeover-retry-20261206`；两侧同一 Go 1.27.4、`GOTOOLCHAIN=local`、
`go test ./... -count=1 -timeout 1800s`，顺序执行避免端口/临时目录互相污染。

第一轮（sparse 不含 `deploy/`）：两侧失败集完全相同 —— 15 项（13 个 deploy
脚本类用例 + 2 个包级 FAIL），
`only-base=[] only-branch=[] symmetric_diff=0`。这 13 项是 sparse 缺 `deploy/`
造成的采集伪影，与本次改动无关，两侧一致故不影响对称差。

第二轮（sparse 含 `deploy/`，消除采集伪影）：
- 基线 `f0f697a`：`BASE2_RC=0`，失败集 **∅**；
- 分支 `dba72b6`+文档提交：`BRANCH3_RC=0`，失败集 **∅**；
- `only-base=[] only-branch=[] symmetric_diff_size=0`。

中间有一次 `internal/sessionclient/TestPumpAbnormalCloseExhaustion` 失败（10.06s，
`connection reset by peer` 与 1006 分类竞态），单独连跑 3×/3× 在**两侧**均通过，
判定为负载下的 flake（该包本次未改动：`git diff --stat f0f697a..HEAD` 仅
`cmd/acp-remote/{migrate.go,fatal.go}` 与两份测试、一份报告）；空载重跑全量
`BRANCH3_RC=0`。故按失败集对称差口径不记入差异。

## 结论

- 缺陷 1（尝试次数/墙钟混账 + 不查 sched 冷却）：账本分离、冷却等待与同租约
  退避重试落地，瞬时 i/o timeout 不再一次吃掉整段预算或一条租约名额。
- 缺陷 2（耗尽后僵尸连接）：耗尽即拆（目标租约 kill 同 sid 会话+适配器进程）
  并在有在途 prompt 时自动重驱一次，后续 resume 能真正重新发起迁移。
- 缺陷 3（stopReason 不可判读）：结构化 `error.data.{error_code,recoverable,stop_reason}`
  + 任务记录 `*_recoverable` 码，与 `auth_required` 类永久失败可区分。
- 定向测试 7 项 + 既有迁移回归全绿；双侧全量失败集对称差 0。分支-only，未合 main。

分支：`feat/migration-takeover-retry-20261206`（远端 head 见最后一次 push）。
复现命令：`go test ./cmd/acp-remote/ -run 'TestFI' -count=1`；
`go test ./... -count=1`（基线/分支各一次取失败集做对称差）。

FI-FIX-DONE
