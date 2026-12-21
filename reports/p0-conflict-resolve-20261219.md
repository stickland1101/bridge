# P0 PR #38 冲突整合解决报告（P0-CONFLICT-RESOLVE-DONE）

- 分支：`fix/p0-integrate-quarantine-zombie-20261219`（仅推该分支）
- 原支线头：`3d4b88626cf8723319661c347fd7edd2eaf8b6df`（quarantine/cooldown autoclear + zombie closeout）
- 合入的 main：`9e5fba8638b73503afca37e5c48ae944168c5c5c`（6154 no-alt suspend + session git snapshot）
- 第一次冲突解决合并提交：`95ff937855e039e894e3962625404d31d828f951`
- 随后 `origin/main` 前进到：`3300bdce6889d77d0024065ecf69e089a75a8996`（PR #39 beta-promote integration）
- 第二次合并且无冲突的合并提交：`19d94839669e6ddeaad4a9cc43d96fa8e4bc6662`
- 合并基：`b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0`
- 本报告提交位于上述合并头之上。
- 标记：`P0-CONFLICT-RESOLVE-DONE`

本轮只做 Git 冲突语义合并与验证，未向 `main`/`beta` 推送、未部署、未改生产、未关闭 PR #38。所有冲突块均逐块按双方语义合并，未使用 `-X ours` / `-X theirs` / `checkout --ours` / `--theirs` 或整文件选边。

## 1. 冲突解决清单

PR #38 实际冲突全部为 4 个块，集中在 `cmd/acp-remote/migrate.go`；`internal/sched/colab.go` 及第二次合并的 `3300bdc` 自动合并成功、无冲突标记。解决后 `git grep -n -E '^(<<<<<<<|=======|>>>>>>>)'` 无输出。

| # | 冲突块（`cmd/acp-remote/migrate.go`） | 支线侧 `3d4b886` 语义 | main 侧 `9e5fba8` 语义 | 合并后语义 |
|---|---|---|---|---|
| 1 | `migrationLedger` 结构体 | `thaw` 字段用于池级冷却解冻终局退避 | `suspendWaits` / `suspendSpent` 单独记录无替代挂起等待 | 字段同时保留：`thaw` + `suspendWaits` + `suspendSpent`；`bumpSuspend` 不占租约名额也不计失败。 |
| 2 | `migrateSessionRound` 闭包初始化 | `terminalBackoffs`、`maxMigrationTerminalBackoffs`、`tryTerminalResume` 负责有界终局退避后重开一轮 | `suspendActive` / `suspendRegistered` / `releaseSuspend` / `lastHB` / `hbSeq` / `onWait` 负责无替代挂起登记和心跳 | 两套状态都保留；`tryTerminalResume` 进入终局退避前先 `releaseSuspend()`，并清 `suspendActive` / `lastHB`，避免把活跃有界退避误登记成长时间挂起。 |
| 3 | 迁移主循环 deadline 门 | `ledger.wallExhausted(time.Now()) \|\| ctx.Err()!=nil` | `ctx.Err()!=nil \|\| !migrationNow().Before(deadline)` | 采用 main 的统一可注入时钟判断，并在 break 前先尝试 `tryTerminalResume(noAlt)`；虚拟时钟测试与终局退避都可工作。 |
| 4 | 无替代分支（`if !ok`） | 冷却等不起/滚动冷却不挂起，走终局语义 | 无租约可试时放宽到 suspend 上限，继续有界退避、心跳和接管 | `noAltCooldownUnwaitable(why)` 先于挂起放宽：能终局退避就 `tryTerminalResume`，否则不把滚动冷却伪装成 2h 挂起；只有 `!suspendActive && ledger.slotsLeft() && suspendDeadline.After(deadline) && !noAltSuspendDisabled()` 才放宽 `deadline`。挂起期间通过 `migrationTargetLedgerHB(..., onWait)` 发心跳；替代租约出现即释放挂起登记并接管。 |

`internal/sched/colab.go` 的合并结果同时保留 main 的实例/仓库维度健康字段与支线的过期隔离/冷却只读复探语义：过期 quarantine 由 `ActiveCheckoutQuarantine` 放行到放置门复探，复探成功 `DISPATCH-CHECKOUT-REPROBE-CLEARED` 并清除；仍不可达则只续期 TTL 并 `DISPATCH-CHECKOUT-REPROBE-RENEWED`，不自我续期 cooldown、不改 `CooldownUntil` / `ConsecutiveFailures`。

第二合并 `19d9483` 合并 `3300bdc`：仅将 `cmd/acp-remote/migrate.go`、`internal/sched/colab.go` 与其余 main 变更无冲突并入；`git merge-base --is-ancestor origin/main HEAD` 返回 0。

## 2. 交互语义（含 UNKNOWN 保守选择）

### 2.1 suspend + quarantine / lease selection

- 无替代挂起只在选路器没有选中任何可尝试租约时进入；`ledger.slotsLeft()` 为假（名额耗尽/无可换租约）不会进入挂起，也不消耗租约名额。挂起等待时间计入 `suspendWaits/suspendSpent`，不计入 `attempts` / `retries` / `cooldownWaits`。
- 冷却等不起（`noAltCooldownUnwaitable(why)`）优先于挂起放宽，避免把池级滚动冷却或 `tier=short` 冷却等不起包装成 2h suspend；有 `ledger.thaw` 时先做最多 3 次有界 `terminal-backoff`，等待解冻并重开一轮，仍无解则按结构化 blocked 终局（不产生 `auth_required`）。
- 租约筛选看到的 quarantine/cooldown 是合并后的健康账本：未过期隔离按 `(instance, repo)` 拦截；过期隔离不再在准入阶段永久拦截，交由放置门 `ensureCheckoutReadyFor` 只读复探，origin 可达才清除并绑定；不可达只延长隔离 TTL，仍保持阻塞。
- **UNKNOWN**：当同一目标同时存在“未过期/仍阻塞的 cooldown”和“已过期 quarantine”时，准入阶段会先因 cooldown 拒绝，放置门复探不会被执行；这是保留的既有优先级，未见自续期。采用保守语义：保持 cooldown 阻塞优先，不绕过冷却、不为消除隔离而伪造成功；等待 cooldown 到期后再由放置门只读复探。该组合路径没有在真实二进制中强制绕过 cooldown 验证。

### 2.2 suspend + zombie closeout

- `internal/sched/zombieclose.go` 的收口条件（全部满足且读失败 fail-closed）：conversation 仍 `in_progress`；`updated_at` 停长达到阈值（默认 6h，最低 1h）；转录文件存在且 mtime 也停长；采样窗口（默认 30s，最低 1s）两次 stat 大小与 mtime 不变；`acp_list_connections` 中没有任何活连接绑定到该 conversation；更新后回读校验为 `cancelled`。更新只走 codeg 官方 HTTP API，不直接改 SQLite。
- 挂起中的真实 `acp-remote` 进程仍在原 codeg 连接上等待替代租约，因此 `acp_list_connections` 能看到活连接，zombie closeout 会命中 `skipped_live_connection` 而跳过；默认 suspend 上限 2h 小于默认僵尸停长阈值 6h，正常挂起会在成为僵尸候选前结束或接管。挂起登记本身不参与 zombie 判据，zombie 也不会读取 bridge 的 suspend 台账。
- **UNKNOWN**：若运维把 suspend TTL 配到大于 zombie 停长阈值（例如 >6h），且等待进程已失去 codeg 活连接，则 zombie closeout 仅看 API 连接/转录/状态，可能把已无活连接的 `in_progress` 会话 cancel。保守选择：不新增跨模块持久化耦合，继续以“无活连接 + 双快照不增长 + 6h 默认阈值”fail-closed 为准；失去活连接且长时间无产出的挂起会话按僵尸收口，符合“绝不误杀活会话、无法证明则跳过”的方向。该极端组合未做真实二进制注入验证。

### 2.3 snapshot timing + migration retries

- 会话同步每 20s 一轮（`sessionSyncInterval`），每轮先 `pull` 会话文件再 `gitSync`；远端 git 快照默认按 90s 间隔节流（`BRIDGE_SESSION_GIT_INTERVAL`，旧名兼容），单次抓取超时 45s，远端失败只记 `SESSION-GIT-REMOTE-ERR` 并在下周期重试，不影响会话存活。只有快照变化才落盘并记 `SESSION-GIT`；`head`/`dirty`/`repos` 与未跟踪内容均来自真实执行端 `/v1/exec`。
- 迁移重试期间同步循环独立运行；接管目标前先 `applyGitSnapshot` 把最新保存快照应用到目标租约。若源租约已不可达（`isoHarvest.Unreachable`）且存在周期快照，则走 `recoveryGitSnapshot` + `restoreGitSnapshotIsolation`：只有目标 HEAD 与快照 HEAD 一致才 apply，HEAD 不一致、diff 截断、目标无 `.git` 等情况降级为保留 recovery bundle 并写 `preserve-isolation-warn`/`MIGRATE-PRESERVE-ISO-WARN`，绝不静默丢弃或误报成功；源租约可达时仍优先现捞源隔离目录。
- **UNKNOWN**：快照存在周期延迟（默认 20s tick + 90s 节流 + 最长 45s 抓取）或源租约在首次成功抓取前死亡时，最后一次落盘之后的新未提交改动可能只存在于源端/已丢失；当前保守语义是保留最后快照 bundle 并输出明确 warning/事件，不宣称可恢复未捕获改动。由于 `migrate.go` 重试与同步 `gitSync` 并发且无持久化序列号，无法证明“迁移最后一次重试必定包含最新一次 diff”；本报告不把该点标为 PASS。

## 3. 构建、包测试与回归验证（raw redacted）

工作克隆：`/tmp/lane-p0conflict-4991094b-r5`，`GOCACHE=/tmp/lane-p0conflict-4991094b-gocache-r5`，`TMPDIR=/tmp/lane-p0conflict-4991094b-tmp`；未读取或回显任何真实凭据。

### 3.1 构建与空白检查

```
BUILD_FINAL_RC=0
DIFF_CHECK_RC=0
```

### 3.2 关键包全量测试

```
ok  	github.com/stickland1101/bridge/internal/sched	3.447s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	90.152s
ok  	github.com/stickland1101/bridge/cmd/bridge	41.975s
ok  	github.com/stickland1101/bridge/internal/preflight	22.654s
```

（对应命令 `go test ./internal/sched -count=1`、`./cmd/acp-remote`、`./cmd/bridge`、`./internal/preflight`，均 rc=0。）

### 3.3 验收脚本与 PASS_TO_PASS / FAIL_TO_PASS

`bash scripts/acceptance-quarantine-integrate-20261218.sh` 结果：`ACCEPTANCE_RC=0`，脚本末尾 `acceptance_rc=0`。通过用例 19 个（raw 摘要）：

```
--- PASS: TestBak1600OldInstanceCooldownBlocksSelfNotNewInstance
--- PASS: TestAcceptanceCheckoutQuarantineOldInstanceDoesNotBlockNewInstance
--- PASS: TestCheckoutQuarantineBlocksMatchingInstanceAndRepo
--- PASS: TestLegacyCooldownAndOldInstanceCooldownDoNotBlockNewInstance
--- PASS: TestCheckoutQuarantineExpiredAllowsReadOnlyReprobe
--- PASS: TestCheckoutQuarantineUnexpiredStaysIsolated
--- PASS: TestRenewCheckoutQuarantinePreservesReasonSinceAndCooldown
--- PASS: TestClearCheckoutQuarantineKeepsCooldownSemantics
--- PASS: TestCooldownOldInstanceDoesNotBlockNewInstance
--- PASS: TestCooldownLegacyRecordWildcardOnlyForIdentitylessCaller
--- PASS: TestCooldownSameInstanceStillBlocks
--- PASS: TestCooldownFailureForNewInstanceResetsOldLedger
--- PASS: TestCheckoutGateAllowsReadyLease
--- PASS: TestCheckoutGateQuarantinesUnreachableOrigin
--- PASS: TestCheckoutGateExpiredReprobeClearsWhenOriginRecovered
--- PASS: TestCheckoutGateExpiredReprobeRenewsWhenOriginStillUnreachable
--- PASS: TestSpawnShapeRemoteSessionCwdSkipsLocalMirrorPushAndAllows
--- PASS: TestCooldownExpiredReprobeDoesNotSelfRenew
--- PASS: TestMigrationTerminalCooldownBacksOffAndResumes
acceptance_rc=0
```

### 3.4 四组重点回归

| 组 | 命令范围 | 结果 |
|---|---|---|
| 1 no-alt suspend | `cmd/acp-remote -run '^(TestNoAlt|TestMigrationNoAlt)'` | rc=0，8 个 PASS |
| 2 snapshot | `cmd/acp-remote -run '^(TestSessionGitSnapshot|TestSnapshot|TestRemoteGitSnapshot|TestRestoreGitSnapshot|TestSmokeSessionGitSnapshot|TestF2PRemoteGitSnapshot|TestSessionSyncerGitSync|...)'` | rc=0，10 个 PASS |
| 3 quarantine/checkout gate | `cmd/acp-remote -run '^TestCheckoutGate'` + `internal/sched` checkout/quarantine/cooldown 范围 | rc=0，9 + 24 个 PASS |
| 4 terminal cooldown + zombie | `cmd/acp-remote` terminal/MigCool 范围 + `internal/sched` zombie/codeg/reap 范围 + `cmd/bridge` zombie 验收 | rc=0，22 + 66 + 1 个 PASS |

四组原始尾部：

```
ok  	github.com/stickland1101/bridge/cmd/acp-remote	3.014s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	4.269s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.103s
ok  	github.com/stickland1101/bridge/internal/sched	0.359s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	3.437s
ok  	github.com/stickland1101/bridge/internal/sched	0.192s
ok  	github.com/stickland1101/bridge/cmd/bridge	6.395s
```

## 4. 冒烟（真实二进制 / 隔离状态）

真实二进制由本分支构建：`bridge`、`acp-remote` 位于 `/tmp/lane-p0conflict-4991094b-smoke/bin/`；真实执行端测试壳 `smoke-executor` 服务真实 HTTP `/v1/health` 与 `/v1/exec`，只作本地 fixture，未纳入分支提交，也不改生产。所有测试都在独立 `/tmp/lane-p0conflict-4991094b-smoke/...` 状态目录和 localhost 随机端口运行；fixture token 已脱敏且非真实凭据。

### 4.1 冒烟 A：无替代 suspend → 替代租约接管 + 实际 diff 快照落盘

场景：真实 `acp-remote` 连真实 executor A；执行端 A 的租约健康失效后无替代；执行端 B 出现后接管；同时真实远端 git 仓库含未提交 diff 与未跟踪文件。关键日志（redacted）：

```
[acp-remote] trace=p0a-smoke SESSION-SYNC-START sid=sid-smoke ... interval=20s
[acp-remote] trace=p0a-smoke SESSION-GIT sid=sid-smoke head=69d8ee2a78e9 branch=master dirty=true repos=1 skipped=0 source=remote reason=start
[acp-remote] trace=p0a-smoke MIGRATE-START trace=p0a-smoke from=colab reason=ws read: websocket: close 1006 (abnormal closure): unexpected EOF code=transport_abnormal_close budget=5s suspend_cap=5m0s leases=3
[acp-remote] trace=p0a-smoke MIGRATE-NOALT-WAIT trace=p0a-smoke wait=150ms n=1 elapsed=5s reason=colab: ... connection refused (failure cooldown until ...Z) suspend=true
[acp-remote] trace=p0a-smoke MIGRATE-NOALT-HB trace=p0a-smoke seq=1 from=colab elapsed=5s reason=colab: ... connection refused (failure cooldown until ...Z) suspended=1
[acp-remote] trace=p0a-smoke MIGRATE-TAKEOVER-OK trace=p0a-smoke sid=sid-smoke
P0A_SMOKE=PASS
P0A_MARKERS=MIGRATE-START,MIGRATE-NOALT-WAIT,MIGRATE-NOALT-HB,MIGRATE-TAKEOVER-OK,from-home-b,SESSION-GIT
SNAPSHOT_FILE=/tmp/lane-p0conflict-4991094b-smoke/p0a/home/.local/state/bridge/session-git/p0a-smoke.json
SNAPSHOT_HEAD=69d8ee2a78e92cacb1c7c43e645d8a86b67b8305
SNAPSHOT_DIFF_HAS_MARKER=yes UNTRACKED_HAS_MARKER=yes
```

实际落盘快照文件解析：`repos=1`，`dirty=true`，`diff` 含 `+SMOKE_DIRTY_DIFF_MARKER`，`untracked_contents` 含 `SMOKE_UNTRACKED_MARKER`；captured output 无 `auth_required`（`grep -c auth_required p0a.out` = 0）。第二次 prompt 输出来自 `from-home-b`，确认迁移后在替代租约继续。

### 4.2 冒烟 B：过期 quarantine 到期只读复探 + origin 恢复后清除

场景：真实 `acp-remote` 启动前写入过期 `checkout_quarantined=true`（`checkout_until = now-120s`，`checkout_since=now-3600s`，匹配 `instance=id-lease-a` 与远端 repo；无活跃 cooldown），真实 executor 上 origin 可达。运行真实 `acp-remote` `session/new` 后原始日志：

```
[acp-remote] DISPATCH-DECISION trace=p0b-smoke decision=selected backend=colab tier=colab ...
[acp-remote] trace=p0b-smoke DISPATCH-CHECKOUT-CLEARED trace=p0b-smoke backend=colab instance=id-lease-a path=/tmp/lane-p0conflict-4991094b-smoke/p0b/remote-work
[acp-remote] trace=p0b-smoke DISPATCH-CHECKOUT-REPROBE-CLEARED trace=p0b-smoke backend=colab path=/tmp/lane-p0conflict-4991094b-smoke/p0b/remote-work（TTL 到期只读复探：origin 可达，解除隔离）
P0B_SMOKE=PASS
QUARANTINE_CLEARED_ON_DISK=yes checkout_quarantined=False records=0
```

落盘健康文件复核：`checkout_quarantined=False`、`checkout_quarantines` 0 条；没有自我续期或新增冷却。

### 4.3 冒烟 C：真实 `bridge sched close-zombies` 经 fake codeg HTTP API 收口

场景：Python fake codeg HTTP 服务（仅 localhost，Bearer 校验，fixture token 脱敏）提供 `/api/list_all_conversations`、`/api/acp_list_connections`、`/api/acp_get_session_snapshot`、`/api/update_conversation_status`；准备 `in_progress` 会话 5663、36h 未更新、对应转录 36h 未变且无 ACP 连接。真实 `bridge` 二进制执行 `sched close-zombies -apply -allow-short-window -sample-window 100ms`，原始输出：

```
zombie-close: candidates=1 closed=1 would_close=0 verified=1 dry_run=false skipped_live=0 skipped_growing=0 skipped_recent=0 skipped_missing_transcript=0 skipped_limit=0
  cancelled conversation=5663 status=in_progress->cancelled age=129600s agent=custom:pi-remote branch=fix/fixture transcript_bytes=15 reason=zombie: stalled + transcript non-growing + no live connection
P0C_SMOKE=PASS
CODEG_UPDATE={"conversationId": 5663, "status": "cancelled"}
AUDIT_LINE={"ts":"...","event":"zombie-close","dry_run":false,"candidates":1,"closed":1,"would_close":0,"verified":1,...,"actions":[{"conversation_id":5663,...,"status_before":"in_progress","status_after":"cancelled",...,"result":"cancelled"}]}
```

同时 `cmd/bridge` 包内 `TestZombieSessionClosedViaOfficialAPI`（自建真实 bridge 二进制 + fake codeg）rc=0，输出同样为 `candidates=1 closed=1 verified=1`；`internal/sched` 僵尸单测组 66 个 PASS 覆盖 live connection / growing transcript / recent / missing transcript / API error fail-closed / dry-run / max close / update warning。

## 5. 新问题与风险

1. **无新的构建/测试失败**：`go build ./...`、3 个关键包全测、`internal/preflight`、验收脚本和四组重点回归均为 rc=0。
2. **既有 main 报告空白告警**：`git diff --check` 在当前工作树 rc=0；仓库中 main 侧历史 `reports/*.md` 的既有空白告警不是本次冲突解决引入，未改写历史报告。
3. **未解决的 UNKNOWN**：见 §2.1（活跃 cooldown 与过期 quarantine 叠加时先由 cooldown 拦截）、§2.2（suspend TTL > zombie 停长阈值且失去活连接时 zombie 不读取 suspend 台账）、§2.3（首次快照前源端死亡/迁移最后重试与最新 diff 的并发时序无法证明完整恢复）。均已按保守语义实现或保留明确告警，不宣称超出验证范围的保证。
4. **测试壳未入库**：本地 `cmd/p0smokeexecutor/main.go` 仅用于构造真实 HTTP 执行端 fixture，已在最终提交前删除，不属于产品代码/分支 diff。
5. **推送边界**：只推送 `fix/p0-integrate-quarantine-zombie-20261219`；未 merge/push 到 `main`/`beta`，未部署，未改动生产，未关闭 PR #38。

P0-CONFLICT-RESOLVE-DONE
