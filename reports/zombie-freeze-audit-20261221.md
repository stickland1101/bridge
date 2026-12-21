# 僵尸冻结根因审计：冻结后为何不续跑 / 不结算（20261221）

- Marker：`ZOMBIE-FREEZE-AUDIT-DONE`
- 任务分支：`fix/zombie-freeze-audit-20261221`
- 隔离工作区：`/work/bridge-zombie0205`（唯一后缀 `0205`，独立 clone，未共享他人 checkout）
- 会话临时目录：`/tmp/lane-0205-zombie`
- 基线：`origin/beta` `4dfc490`（`docs(report): settle MERGE-BRIDGE-EF-DONE ...`）；审计分支自其建立
- Gate0：`pwd=/work/bridge`；`hostname=e45883165c6d`（12 位 hex **不作为**沙箱判据）；正面证据：`/work` 存在、`/work/bridge` 是 git 工作树、`/work` 已有多个 checkout；`df -h /work` = `overlay 108G 3.7G used 105G avail 4%`（>20G）
- 凭据面：origin 已由 broker `insteadOf` rewrite 为 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；未匿名直连私仓，未在控制面做 git 操作
- 范围：只读代码审计 + 新增报告/验收脚本/测试草稿。**未硬改 DB、未杀会话、未改生产模块。**

## 0. 结论摘要

**不能**用本 lane 可达的证据唯一锁定 01:20 事故的触发源：这里没有执行端/控制面当时的事故日志，也没有 DB 查询通道；本报告不臆造因果。代码审计能确定的是：**至少有三类彼此独立、又能互相掩盖的缺陷，每一类都足以造成“冻结之后不续跑、不结算”**：

| # | 级别 | 结论（代码已证） | 一句话后果 |
| --- | --- | --- | --- |
| F1 | P0 | `attach` 只在 `frozen` 标记为真时 `SIGCONT`；`freeze` 在置位并**解锁之后**才 `SIGSTOP`；`thaw` 不核对内核状态且忽略 `SIGCONT` 错误 | 竞态可留下“attached、进程已 stopped、frozen=false”的永久僵尸；之后每次 resume 都不会再解冻，TTL 回调也因 `att != nil` 跳过 |
| F2 | P0 | 应用层心跳由服务端**读循环**直接写回，绕过 `writeLoop`/输出环；客户端对**任何帧**续期读 deadline；没有“无数据进展上限” | 被停住或卡死的 agent 永远看起来在线：不重连、不迁移、不结算；`close-zombies` 也因“有活连接”跳过 |
| F3 | P1 | 跨进程 resume 凭据只在 acp-remote **进程启动时**按 `BRIDGE_RESUME_SESSION_ID` 加载；`session/load` 里的 sid 来得太晚；普通 resume 不续跑被打断的 turn（`ResumeInterruptedTurn` 只在迁移路径调用） | codeg 重启后 resume 可能只是“冷加载历史”：没有新 turn，也没人给在途 prompt 一个终局 |
| F4 | P1 | `startSessionSync` 跨 `stop()` 持有 `syncMu`；`syncOnce` 持 `runMu`；迁移 push 持 `pullMu` 并用无 deadline 的 `r.ctx`；HTTP client `Timeout: 0` | 一条卡住的流处理就能把会话同步、`session/load` 转发、甚至泵读循环串行拖死 |

对 01:20→01:31 最一致的解释是**假设**（第 4 节给出判别日志）：共享断连/重启让 11 路同时 detach → 宽限后 `SIGSTOP` → codeg 01:31 重启 resume 时命中 F1 或 F3（也可能被 F4 卡住），进程与 turn 都不再前进；F2 让连接保持“活”，于是既没有自动重试，也没有任何一方去结算。

## 1. 审计路径与方法

`rg` 定位后小段精读（未整份读大文件），覆盖：

- 执行端会话生命周期：`internal/server/session.go`（1378 行；输出环、detach/grace/reclaim、freeze/thaw、attach、心跳、读写循环）、`internal/server/server.go`、`internal/server/procactive.go`、`internal/procutil/*`
- 客户端会话泵：`internal/sessionclient/pump.go`（1286 行；握手/Hello/Welcome、`ResumeFrom`、takeover、应用层心跳、读 deadline、Ack）
- resume 状态：`cmd/acp-remote/resume_state.go`、`cmd/acp-remote/session_load.go`、`cmd/acp-remote/main.go`（runAcp 的 pump 装配）
- 会话文件同步与迁移：`cmd/acp-remote/session_sync.go`、`cmd/acp-remote/migrate.go`、`internal/sessionfile`
- 反向隧道/relay：`internal/tunnel/tunnel.go`、`internal/relay/relay.go`、`internal/executorlink/executorlink.go`
- 僵尸收口兜底：`internal/sched/zombieclose.go`

相关历史背景：`docs/audit-2026-11-22.md`（A1/A4/A8）、`reports/zombie-session-close-20261218b.md`。

## 2. 发现详情

### F1（P0）attach 的解冻依赖布尔标记，而 STOP 发生在标记解锁之后

**代码事实**

- `internal/server/session.go:588` `freeze(gen)`：持锁检查 `frozen/destroyed/att/exited/detachGen` → 置 `s.frozen = true`、记 `frozenAt` → **解锁** → 才 `procutil.SuspendGroup(s.p.pid)`（SIGSTOP 整组）→ 归还槽位 → 起 TTL 定时器。
- `internal/server/session.go:484` `attach(a)`：持锁把 `a` 设为当前附件、`detachGen++`，记 `wasFrozen := s.frozen`，解锁；**只有 `wasFrozen` 为真才调用 `thaw()`**（`:498-502`）。
- `internal/server/session.go:622` `thaw()`：`if !s.frozen { return }`；然后先 `s.frozen = false`，再 `_ = procutil.ResumeGroup(s.p.pid)`（**错误被丢弃**），之后才处理槽位。
- TTL 回调（`:612-620`）的 stale 条件是 `s.att != nil || s.detachGen != gen || s.destroyed || !s.frozen`；att 非空就永远不销毁。

**竞态终态**

1. `freeze` 置 `frozen=true` 并解锁；
2. 重连线程 `attach` 读到 `wasFrozen=true`，`thaw` 把 `frozen=false` 并 `SIGCONT`（此时进程还没停，空操作）；
3. `freeze` 的 `SIGSTOP` 此刻才落地。

结果：`att != nil`、`frozen == false`、进程组处于 `T`。此后：

- 任何 attach 都不再 `SIGCONT`（`wasFrozen=false`）；
- TTL 因 `att != nil` 永不清算；
- 服务端心跳仍会应答（F2），客户端永不重连；
- codeg 重启后的 resume 同样 attach，同样不解冻 → **resume 无增长**。

这不是纯理论：`thaw` 的错误路径同样会留下该状态（`SIGCONT` 失败一次即永久放弃），外部 `SIGSTOP`（Ctrl-Z、调试器、运维误停）也会。验收测试 A 正是用 `procutil.SuspendGroup` 造出该终态，断言“attach 必须解冻”。

**修复方向**

- `attach` 必须**以真实进程状态为准**：无条件（或在 `/proc` 显示 `T/t` 时）发 `SIGCONT`；`SIGCONT` 对运行中进程是幂等的。
- `freeze` 在 `SIGSTOP` 成功后**重新加锁复核**：若期间出现 `att != nil` 或 `frozen` 已被清除，立即 `SIGCONT` 并放弃冻结（不要归还槽位）。
- `thaw` 不先清标记：`SIGCONT` 成功并确认状态后才清；失败要重试/记 `session thaw-err`，并把 `frozen` 保留，让 TTL/下一次 attach 还能再试。
- TTL 回调遇到 `att != nil` 时不应静默返回：至少记录 `suspend ttl skipped: still attached`，并复核进程状态。

### F2（P0）应用层心跳绕过了数据面，僵尸永远“在线”

**代码事实**

- `internal/server/session.go:1287-1290`：`case proto.TypeHeartbeat` 在 `serve` 的读循环里直接 `a.write(proto.HeartbeatFrame(...))`；`a.write` 只拿写锁，不经过 `writeLoop`，也不代表 adapter 产出了任何东西。
- `internal/sessionclient/pump.go:838-841` 的注释声称“TypeHeartbeat 的应答走执行端的真实输出路径（sink / writeLoop）”，与执行端实现**相反**。
- `internal/sessionclient/pump.go:968+` `setupHeartbeat`：读 deadline = 3×`PingEvery`；`readLoop` 每收到一帧都调用 `alive()` 续期。心跳应答是帧，所以即使 stdout 永远为零，客户端也不会超时。
- `internal/sched/zombieclose.go`：兜底收口要求 `in_progress`、停长 ≥ `DefaultZombieStalledMinAge = 6h`、双快照不增长、且 **`acp_list_connections` 无活连接**；假活连接会让它 `skipped_live_connection`。

**后果**

被 `SIGSTOP` 的 agent、或 `writeLoop` 之后无产出的会话，会无限期保持“连接健康”。于是 `AbnormalCloseRetries`、resume/thaw、迁移、settle-grace、lane 结算都没有触发点。这是“冻结后不续跑”的**放大器**：即使 F1 修好，只要没人重连，就不会解冻。

**修复方向**

1. 服务端心跳应答改由 `writeLoop` 出队发送，并在应答里带 `head`（已写出的输出序号）与进程状态（`running/stopped/exited`）；心跳不再由读循环直接回。
2. 客户端不把心跳应答计入“数据进展”：单独维护 `lastDataAt`，超过 `BRIDGE_ACP_MAX_SILENCE`（新配置，默认建议 20m，0=关闭）即主动断开并走 resume；日志写 `pump no-progress: ...`。
3. 服务端在“attached 且进程 stopped”时的心跳里返回 `stopped`，并顺手 `SIGCONT` 自愈（与 F1 同一条路径）；多次仍 stopped 则让客户端重连。
4. 给 `close-zombies` 增加“连接存在但无数据进展”的可观测输入（例如 pump 上报的 last-data 时间），不要只看连接数。

### F3（P1）resume 凭据加载太早，普通 resume 又不续跑被打断的 turn

**代码事实**

- `cmd/acp-remote/resume_state.go` 文件头：凭据写到 `$BRIDGE_RESUME_STATE_DIR/<sha256(sid)>.json`；“新进程只有在 codeg 显式传入 `BRIDGE_RESUME_SESSION_ID` 时才加载并作为 Hello 凭据；否则仍走全新会话……若 codeg 侧尚未注入该环境变量，本文件只写不读”。
- `cmd/acp-remote/main.go:4473-4489`：`resumeFrom` 在 pump 启动前一次性构造；`cmd/acp-remote/session_load.go:107-109` 才从 `session/load` 的 `params.sessionId` 补 `r.resumeSID`（若启动时为空）。也就是说：**codeg 不注入 env 时，session/load 带来的 sid 无法让本次进程用上持久 token**。
- `internal/sessionclient/pump.go` 的 `OnResume` 只触发一次会话文件同步（`cmd/acp-remote/session_sync.go` `onResume`），不重放/续跑 turn。
- `ResumeInterruptedTurn` 只在迁移路径被调用：`cmd/acp-remote/migrate.go:2058`、定义/调用 `:2331`、`:2342`；`migrationResumeInfo` 也只在 `:1211`。普通 resume 没有对应逻辑。
- `session_load.go` 的 HIB-WAKE-FIX 只在**未 attach**时推 Pi 会话文件；attach 成功时“旧 adapter 进程还在，进程内上下文就是真相”。但若 adapter 已被重建，历史恢复了，**在途 prompt 的响应不会再来**。

**后果**

codeg 01:31 重启后，如果它没有把 external id 作为 env 传给新 acp-remote（或先发 session/load），本次 resume 就退化成冷加载：transcript 有历史、没有新增；codeg 仍在等原 prompt 的响应 → lane 永不结算。现有 `session_load.go` 能明确拒绝“空会话恢复”，但**不能**解决“历史恢复成功、turn 已丢”的情况。

**修复方向**

- 让 `ResumeFrom` 惰性化：在 `prepareSessionLoad` 获知 sid 后（或 Welcome 前）再查 resume store，而不是仅在进程启动时。
- codeg 契约：`acp_connect`/`session_load` 时把 external id 通过 env 或 argv 传入（报告只需指出依赖，不改 codeg）。
- 普通 resume 在 `session/load` 成功后复用迁移的尾部判定：若 tail 是“被传输死亡打断的 turn”且 prompt 在途，则
  - 优先用投递证据注入一次 continue（与迁移同一套 `ResumeInterruptedTurn`），或
  - 明确给在途 prompt 回一个 JSON-RPC error（`resume_turn_lost`），让 codeg 显示失败并结算，**绝不静默挂起**。
- 该判定必须 fail-closed：没有投递证据、tail 完整、或可能双执行时只做显式失败，不重放 prompt。

### F4（P1）同步 / 迁移锁链上存在无界等待

**代码事实**

- `cmd/acp-remote/session_sync.go:91-127` `startSessionSync`：持 `syncMu`，换 sid 时调用旧 `s.stop()`。
- `:190-193` `stop()`：`close(stopc)` + `wg.Wait()`（等 `loop`）。
- `:195-208` `loop`：ticker 里同步调用 `syncOnce`；`:210-220` `syncOnce` 持 `runMu` 整轮，`pull` 在 `:238` 拿 `pullMu`。
- `:315-351` `pushSessionForLoad` 在 `:322` 拿 `pullMu`，随后做 `remoteSessionsRoot`（Health HTTP）与 `PutFile`；迁移路径 `migrate.go:1176/1199` 用 `r.ctx` 调用它。
- `cmd/acp-remote/coldstart.go:569-570`：`coldStartContext()` 就是 `context.WithCancel(context.Background())`，**没有 deadline**；`internal/client/client.go:141-144` HTTP client `Timeout: 0`（超时由 ctx 控制）。
- 泵热路径：`onSessionLine` → `currentSyncer()`（`syncMu`），以及 `prepareSessionLoad` → `startSessionSync`，都在等这把锁。
- `prepareSessionLoad` 的 `startSessionSync` 没有包在 `sessionLoadPushTimeout` 里（只有后面的 `pushSession` 有 45s）。

**后果链**

迁移 push 卡在一条不返回的流处理上（隧道本身有读写 deadline/PONG 看门狗，见 `internal/tunnel/tunnel.go:96-100,518-540`，但**流处理器**卡住时隧道仍健康）→ `pullMu` 不释放 → `syncOnce` 卡在 `pull` → `loop` 卡在 `runMu` → `stop()` 的 `wg.Wait()` 不返回 → `syncMu` 永不释放 → `session/load` 永不转发、泵读循环也卡住 → 输出环背压 → detach → 90s 后冻结。之后即使 codeg 重连，`prepareSessionLoad` 还可能卡在同一把锁上。

**修复方向**

- `startSessionSync` 在锁内只换指针，`stop()` 放到锁外；`stop()` 加超时（如 5s）并记 `SESSION-SYNC-STOP-TIMEOUT`，不无限等。
- `syncOnce` 用带 deadline 的 ctx 获取 `pullMu`（或把 pull 改成可取消的队列）；迁移 push 使用迁移预算 ctx，不用 `r.ctx`。
- 泵热路径不要同步取 `syncMu`：缓存当前 syncer 指针（atomic）或异步投递。
- `session/load` 的同步器建立同样要有硬超时。

## 3. relay / tunnel 流本身的结论

反向隧道传输层**不是**这次“静默冻结”的首选嫌疑：v2 有读 deadline（45s 无任何帧）、写 deadline（15s）、PONG 看门狗（45s 无 PONG）与每流写队列/流控（`internal/tunnel/tunnel.go:96-100` 及文件头注释）。这能解释“为什么不续跑”的**上层**问题：隧道健康只证明传输活着，不能证明某条流的 HTTP handler、adapter 或 turn 在前进；F2/F4 正好利用了这个空隙。

## 4. 对 01:20 事件的解释与判别证据（假设）

以下每条都给出“若成立，日志里应看到什么”。本 lane 无法访问当时的执行端/控制面日志，因此不选边。

| 假设 | 与已知事实的吻合 | 判别证据（事后日志） |
| --- | --- | --- |
| H1 共享断连 → 11 路 detach → 冻结 → resume 时 F1 竞态/未解冻 | 01:20 同一分钟 11 路；01:31 codeg 重启后无增长 | `session detached ... reason=...` 11 条；`session frozen ...` 11 条；重启后 `session resumed ...` 有，但**没有** `session thawed ...`；进程组状态 `T` |
| H2 resume 命中 F3（冷加载，turn 丢失） | restart 后“resume”看似成功却无新内容 | `RESUME-STATE-SKIP/LOAD`；`SESSION-LOAD-ATTACHED` vs `SESSION-LOAD-PUSH-OK`；没有 turn 终局响应 |
| H3 F4 锁链（迁移/同步卡住） | 冻结前后可能有 `MIGRATE-*` 或 `SESSION-SYNC-*` 异常 | `MIGRATE-SESSION-PUSH` 无后续；`SESSION-SYNC-ERR`；`session/load` 未到 adapter；`startSessionSync` 之后无 `SESSION-SYNC-START` |
| H4 共享组件（relay/codeg）重启导致全体断连 | 同时刻 11 路 | relay/codeg 重启时间线；隧道 `stream drop` / `pong timeout` 计数 |

最快的分流办法：先查 01:20 前后每条 lane 的 `detached/frozen/thawed/resumed` 四类日志是否成对。**有 frozen、无 thawed** → F1/H1；**有 resumed、无数据、无 turn 终局** → F2/F3；**有迁移或同步开始但无结束** → F4。

## 5. 修复设计（建议顺序）

1. **P0-1（F1）状态化解冻**：`attach` 无条件 `SIGCONT`（或按 `/proc` 状态）；`freeze` STOP 后复核并回滚；`thaw` 成功才清标记、失败保留并重试；TTL 不再静默跳过 attached。
2. **P0-2（F2）心跳端到端有界**：心跳应答走 `writeLoop` 并携带 `head`/进程状态；客户端以“数据帧进展”而不是“任意帧”续命；新增 `BRIDGE_ACP_MAX_SILENCE`；超时断开走既有 resume；服务端对 stopped 会话自愈 `SIGCONT`。
3. **P1-3（F3）resume 闭环**：`ResumeFrom` 惰性重查；普通 resume 对被打断的 turn 做“有证据就 continue，无证据就显式 error”，绝不挂起；记录 `RESUME-TURN-LOST`。
4. **P1-4（F4）锁纪律**：`syncMu` 不跨 `stop()`；`stop()` 有界；`pullMu` 可取消；迁移 push 用迁移预算 ctx；热路径不同步等锁。
5. **P2（兜底）**：`close-zombies` 接入“无数据进展”信号；把 6h 阈值与“假活连接”写到文档/告警中。

兼容性：F1/F2 的服务端改动对旧客户端保持协议兼容（新增字段放在心跳 JSON 里，旧客户端忽略；心跳帧类型不变）；`BRIDGE_ACP_MAX_SILENCE` 默认值需大于常见长工具调用，建议 20m 起步并按实测调整。

## 6. 验收（先失败脚本已落地）

目录：`scripts/acceptance/zombie-freeze-20261221/`

- `acceptance.sh`：用 `go test -overlay` 把 3 个测试挂进对应包，**不改工作树**。
  - `./acceptance.sh`：修复前要求全部 **FAIL**（当前结果：A/B/C 全部按期望失败，脚本 exit 0）。
  - `./acceptance.sh --expect-pass`：修复后要求全部 PASS。
- `attach_revive_test.go`（A，`internal/server`）：直接 `SuspendGroup` 造出“stopped 但 frozen=false”，再 attach；断言进程恢复 `S/R`。当前失败信息：`attach 后进程应恢复运行，实际 'T'`。
- `pump_no_progress_test.go`（B，`internal/sessionclient`）：`fakeSessionServer(replyHeartbeat=true)` 只回心跳、不发数据，`BRIDGE_ACP_MAX_SILENCE=300ms`；断言发生重连。当前失败：`超时未满足：无数据进展时即使心跳有应答也应重连`。
- `sync_stop_test.go`（C，`cmd/acp-remote`）：用 `wg` 计数模拟旧 loop 未退出；断言 `startSessionSync` 1s 内返回。当前失败：`startSessionSync 在旧同步器 stop 未完成时阻塞（syncMu 被跨 stop 持有）`。

三个失败都来自断言本身（不是编译错误），且 A 连跑 5 次稳定失败。

## 7. 新问题

- F1 的竞态终态（attached + stopped + frozen=false）目前没有任何日志或指标能直接看到；建议加 `session stopped-while-attached` 计数。
- F2 使 `close-zombies` 的“无活连接”条件对假活连接失效；6h 阈值也意味着即使在理想条件下也要很久。
- F3 依赖 codeg 注入 `BRIDGE_RESUME_SESSION_ID`；bridge 侧目前只能在 `session/load` 之后才缩短这个差距，需要 codeg 侧配合。
- F4 的锁链跨了 `cmd/acp-remote` 的同步、迁移与泵读循环三个子系统，单点修复不够，需要按第 5 节的顺序做。
- `thaw` 丢弃 `SIGCONT` 错误（`_ = procutil.ResumeGroup`）是 F1 的放大器，修复时应一并处理。

## 8. 冒烟 / 测试

本路**纯报告 + 验收草稿**：没有修改生产模块，因此没有“修改模块冒烟”（真启动/关键路径/接口真调用）可做；下述为相关既有测试与先失败验收，不是生产冒烟。

在 `/work/bridge-zombie0205` 实跑（全部通过）：

```text
go test ./internal/server -run 'Freeze|Resumable|Destroy|Lifecycle|Queue' -count=1
ok  github.com/stickland1101/bridge/internal/server  9.697s

go test ./internal/sessionclient -run 'Resume|Takeover|Heartbeat|DeadDataPath|Migrat' -count=1
ok  github.com/stickland1101/bridge/internal/sessionclient  2.322s

go test ./cmd/acp-remote -run 'SessionSync|ResumeState|MigrationResume|Resume' -count=1
ok  github.com/stickland1101/bridge/cmd/acp-remote  4.795s

go test ./internal/tunnel -count=1
ok  github.com/stickland1101/bridge/internal/tunnel  6.000s
```

先失败验收（`./acceptance.sh`，见第 6 节）：A/B/C 全部 FAIL，符合修复前预期。

## 9. 边界与未做

- 未连接生产执行端、未读事故当时的日志、未查 DB：因此第 4 节是假设与判别方法，不是定论。
- 未修改任何生产代码；三个验收测试只是草稿，未接入 CI。
- 未杀任何会话、未改任何 DB 行。
