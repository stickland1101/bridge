# ROOTFIX-L3FIX4：session/load 跨帧丢响应、重试参数非法、加载失败误报 resumed

日期：2026-12-02
分支：`rootfix-l3fix4-session-load-20261202`（合入 `main`）
基线：`main` @ `2d70389`（ROOTFIX-L3FIX3 merge）

## 现象（L5R2 验收，conv 1857 / 探针 P3）

- `00:35:41` kill -9 colab-c；`00:36:32` `MIGRATE phase=start result=transport_abnormal_close`
  （死亡确认 51s）；`00:36:41` 连 colab-d。
- `00:38:42` `takeover failed: session/load … i/o timeout`（约 126s）→
  `phase=takeover-retry dur=2m6.053s attempt 1/2`；`00:38:45` 第二次 CONNECT 得到
  `session/load: adapter 返回错误 -32602 Invalid params`。
- `00:38:46` `MIGRATE phase=done dur=2m9.929s result=resumed`，但同一刻 codeg 侧
  Prompting → Error → Disconnected，conv 1857 记为 `cancelled`；transcript 停在
  12 行，没有 continue prompt、没有 turn_end，turn 没有续跑。`00:49:26` 手动
  resume 成功且上下文未丢（说明会话文件本身是好的）。

判据失败三项：`cancelled=1`、迁移总时长 130s > 120s、turn 未自动续跑。
对照 P2（conv 1855，首 turn 死亡）PASS，说明 resume-inject 路径本身可用，
坏的只是迁移层。

## 三处根因

### (a) session/load 响应被切成两帧 → 半行被丢弃 → 白等超时

执行端 `internal/server/proc.go` 的 `pumpPipe` 用 32KB buffer 读 stdout，读到多少
就发一帧，**帧边界与 NDJSON 行边界无关**。`internal/sessionclient/takeover.go` 的
`takeoverIO.ReadLine` 原实现是「读到一帧就把这帧整块当成一行返回」：

- session/load 的结果报文较大（含 sessionId/cwd/models 等）时会被切成两帧；
- 第一帧是不完整 JSON，`awaitACPResult` 解析失败后丢弃；
- 第二帧同样解析失败；
- 于是 `awaitACPResult` 一直等到 `loadTimeout`（旧 120s，注释里却是 120s 与
  30s 混用）——实测 126s `i/o timeout`。

这不是 colab-d 慢，是本端把响应丢了。

### (b) 重试时重新捕参数，但 stdin 已 Rebase → mcpServers 为 nil → -32602

旧 `runMigratedSession` 每次尝试都调 `captureSessionLoadParams()`（从 stdin 日志里
捞 `session/new` 的 `mcpServers`）和 `r.in.Rebase()`。第一次尝试的 `Rebase` 把 stdin
基准前移后，旧内容被裁掉（`Read(0,…)` 返回 `ErrTrimmed`），**第二次捕到的是
nil**：`session/load.params` 少了 `mcpServers`。pi-acp 的 `zLoadSessionRequest`
要求 `mcpServers` 必填数组，缺字段直接回 `-32602 Invalid params`。

所以「重试」在参数层面就不等价于首次，必然失败。

### (c) 成功判定用 !Migratable，把 takeover 失败当成 resumed

`pump.go` 里 takeover 失败会走 `Event(KindDisconnect, "takeover failed: …")` 并返回
`outcome{outFatal}`，于是 `Result.Migratable = false`。旧 migrate 代码的判断是

```go
if mres.Exited || !mres.Migratable { /* 认为失败，换租约 */ }
```

看起来没问题，但它把「takeover 失败」和「新租约又死了」混在一个分支里，且
`takeover failed` 也命中 `takeoverRetryable`；更关键的是 `Migratable` 为 false
时旧代码**仍可能在 retry 用尽后继续用这个 mres 往下走**，并且 `MIGRATE-OK` /
`result=resumed` 与错误回传两条路径并存：日志记 `done result=resumed`，同时
pump 的 fatal 结果被抛回 codeg，codeg 侧 Prompting → Error → Disconnected，
conv 记为 `cancelled`。也就是「一边报迁移成功，一边把会话写死」。

另外降级路径（空会话 + resume-inject）在旧代码里仅覆盖「控制面没有会话文件」，
load 失败时不会走到，且 `forceBootstrap` 直接用本地副本覆写远端，风险大。

## 改动

只改迁移层（迁移/takeover/session-load），未动准入门限、打分语义、pi 本体。

### `internal/sessionclient/takeover.go`（根因 a）

- 新增 `takeoverMaxLine = proto.MaxFrame` 与 `takeoverIO.buf []byte`：跨帧行缓冲。
- `appendData()` 追加帧数据，超长时丢弃前缀保持有界。
- `takeLine()` 取一条完整行（去 `\r`、跳过空行、若缓冲里还有下一行则递归取）。
- `ReadLine()` 先 `takeLine()`（上一帧可能塞了多行），再读帧；stdout/stderr 帧
  一律 `appendData` + `takeLine`，只有拿到完整行才返回。

### `cmd/acp-remote/migrate.go`（根因 b、c + 预算）

- `migrationInputs{initLine, mcpServers, sid, base}` + `r.migrationInputs()`：
  **在任何 Rebase 之前捕一次**，`migrateSession` 开头调用，所有接管尝试复用同
  一份参数。重试与首次在参数上完全等价。
- `buildSessionLoadParams(sid, cwd, mcpServers)`：`mcpServers` 必填，捕不到/非数组
  补 `[]`；`cwd` 必须绝对路径；空 `sid` 拒绝。任何情况下都不会再发缺字段的
  请求，绕开 pi 的 zod `-32602`。
- `takeoverResult`（值类型，可安全复制）/ `takeoverState`（mutex + res）：
  `Takeover` 闭包把真实结果写进 state，`runMigratedSession` 返回 `(Result, *client.Client, takeoverResult)`。
  只有 `att.ok`（`session/load` 真的返回了 result）才算成功。
- `takeoverLease()` 三阶段，全部受 `loadBudget` 硬约束：
  1. 首次 load：`clampTimeout(loadTimeout=25s)`
  2. 暂时性错误（`loadFailureRetryable`：i/o timeout、unexpected EOF、connection
     reset…；`-32602`/`invalid params` 明确不重试）：`clampTimeout(loadRetryTimeout=15s)`，
     且要求重试之后**仍够一次降级**（`fitsAfter`），否则直接降级。
  3. 降级：`forceDegradedSession()` 只把同 sid 的空会话写到目标租约（不碰控制面
     副本）+ `promptInFlight()` 时 resume-inject 重放最后一条 user prompt，
     `clampTimeout(loadDegradedTimeout=12s)`。
- `migrateSession` 成功判定：`att.ok` → `done result=resumed`；`att.degraded` →
  `done result=degraded_replay`；否则 `MIGRATE-LOAD-FAILED` + `load-failed` 事件 +
  `NoteRemoteFailure`，换下一条租约。**不再用 `mres.Migratable` 判成功**，也不会
  再把传输错误抛回 codeg（重建后若立刻又断，预算内继续换租约）。
  另：`push-session` 阶段已经降级的情况也会把 `att.degraded` 置上，结果标签准确。
- 预算参数化：`loadTimeout=25s`、`loadRetryTimeout=15s`、`loadDegradedTimeout=12s`、
  `loadBudget=60s`、`minLoadTimeout=200ms`、`takeoverDelay` 3s→2s；新增
  `loadPhaseWorstCase()`、`deathConfirmReserve=55s`、`migrationDeadline=120s`、
  `canAttempt()`、`fitsAfter()`、`clampTimeout()`、`waitDelay()`、`shortErr()`；
  env 覆盖 `BRIDGE_MIGRATE_LOAD_TIMEOUT` / `_RETRY_TIMEOUT` / `_DEGRADED_TIMEOUT` /
  `_BUDGET`。`canAttempt` 只要求「剩余 ≥ 间隔 + 最小可用窗口」，不拿名义超时
  卡边界（进程启动要几十毫秒，卡边界会把最后的降级挡在门外）。
- `resumeInterruptedTurn` 改返回 `bool`（是否真的注入了 continue prompt），
  供 `takeoverResult.resumed` 使用。

### `cmd/acp-remote/session_sync.go`（降级只写远端）

- `forceBootstrap(ctx, c, remoteCwd)`：用 `pushData` 只写目标租约，绝不覆写控制面
  本地 transcript（那里是完整历史，pull 游标按它算）。
- 抽出 `putSessionFile()` 供 `pushSession` / `pushData` 复用；`puller` 为 nil 时安全。

### 测试

- 新增 `internal/sessionclient/takeover_io_test.go`（4 例）：一条响应在 cut=1/2/7/20/74
  处切帧、一帧里塞多行、空行跳过、超长缓冲有界。
- 新增 `cmd/acp-remote/migrate_l3fix4_test.go`（6 例）：
  - `TestMigrationLoadRetryKeepsLegalParams`：首次超时后重试，两次 load 都带
    `mcpServers`（adapter 自检，缺字段回 -32602），最终 resumed 且 turn_end。
  - `TestMigrationLoadPersistentFailureDegrades`：两次都超时 → 降级 → 空会话重建
    + resume-inject → turn 续跑、`id=3` turn_end 正常、控制面副本未被覆写、
    事件里没有 `done result=resumed`，而是 `degraded_replay`。
  - `TestMigrationLoadResponseSplitAcrossFrames`：32KB pad + load 响应构造跨帧，
    验证响应重组（旧实现此例会 70s 超时失败）。
  - `TestMigrationLoadPhaseStaysWithinBudget`：预算 1.2s 下必然降级，加载阶段
    时长受 clamp 约束。
  - `TestMigrationLoadBudgetFitsDeadline`：`deathConfirmReserve + loadPhaseWorstCase() ≤ 120s`。
  - `TestBuildSessionLoadParamsAlwaysLegal` / `TestLoadFailureRetryClassification`。
- `session_sync_test.go`：3 处 `runTakeover` 调用补 `30*time.Second` 预算参数。

## 验证

```
$ go vet ./...                              # 无输出

$ go test ./cmd/acp-remote/ ./internal/sessionclient/ ./internal/sessionfile/ -count=1
ok  github.com/stickland1101/bridge/cmd/acp-remote        28.298s
ok  github.com/stickland1101/bridge/internal/sessionclient 8.494s
ok  github.com/stickland1101/bridge/internal/sessionfile   0.022s

$ go test ./... -count=1
ok  ... 47 packages, 0 FAIL
```

失败用例先行的证据：把 `takeLine` 临时改回「每帧当一行」（旧行为）后，
`TestMigrationLoadResponseSplitAcrossFrames` 与 `takeover_io_test.go` 全部失败
（拆帧用例 70s 超时），改回新实现即通过。

`TestNewRelayGroupErrors`（`cmd/bridge/misc_cover_test.go`）本轮**通过**，
`go test ./cmd/bridge/ -run TestNewRelayGroupErrors -count=1` = PASS，无需豁免。

## 提交

- 分支提交：`b8f9fdd` fix(migrate): 修 session/load 跨帧重组、重试参数与成功判定
- 合入 main：`9d34a49` merge: ROOTFIX-L3FIX4 session/load 跨帧重组、重试参数与成功判定

## 影响与回滚

- 迁移成功后不再有「resumed 与错误并存」的状态；加载失败一定走
  `degraded_replay`（控制面 sessionId 不变、transcript 保留、turn 续跑）。
- 预算收紧后单次迁移最长耗时：死亡确认 ≤55s + 加载阶段 ≤56s（25+2+15+2+12），
  合计 ≤120s，仍有 `loadBudget` 硬裁短兜底。
- 回滚：`git revert 9d34a49`（单点，未触碰其它层）。

ROOTFIX-L3FIX4-DONE
