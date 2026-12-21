# HIB-WAKE-RETEST：休眠-唤醒修复的独立复测

日期：2026-12-02
复测分支：`verify/hibernate-wake-rebind-20261202`（只新增报告与复测 harness，不改实现）
被测分支：`fix/hibernate-wake-rebind-20261202` @ `85d8d37cf93e792b22b088692189b30d0feed055`
原始基线：`main` @ `34fec3e368e8878b725986d0fd6eeaad4c5db9df`
现行基线：`main` @ `2c837bf311dca0ce472aab9a8bdace03122f63cb`（已并入 HIB-SUSPEND-TTL）
实现报告：`reports/hibernate-wake-fix-20261202.md`（实现提交 `8698928`）

实际落地环境：按任务要求走**远端 agent / Colab lease（pi-remote）**，控制面 `hcss-ecs-47d5`，
远端根 `/work/bridge`；本复测在远端 `/tmp/hwretest/repo` 的独占克隆（`--filter=tree:0`）里跑，
不碰 `data/**`、不改被测分支、不部署。
工具链 `/opt/toolchain/go/bin/go` = `go1.27.4 linux/amd64`；`GOCACHE=/tmp/gocache`、
`GOMODCACHE=/tmp/gomodcache`。**没有本地回退**。
机器规格：2 vCPU / 12 GB，root 身份（影响权限类用例，第 4 项用 `setpriv` 降权补偿）。

## 结论（先给判定）

| 项 | 内容 | 判定 |
| --- | --- | --- |
| 0 | 分支/基线自校验 | PASS |
| 1 | 五项根因逐条核对（定位 + 单测） | PASS |
| 2 | `BRIDGE_RESUME_SESSION_ID` 注入路径（注入/未注入两条） | PASS（注入缺失但冷恢复保留 → 注入属增强，见 §2） |
| 3 | 三档停放/唤醒仿真（150s / 420s / 2100s） | PASS（三档暗号全保留、无静默新会话） |
| 4 | 预同步不可读文件快速失败 | PASS（实测 14ms 返回带路径错误） |
| 5 | 全量单测 + `-race` + 基线对比 | PASS（fix 与 baseline 均 EXIT=0 / 0 FAIL；`-race` 4 包全绿） |
| 6 | 与现行 main 的合并干净度 | PASS（CLEAN，无冲突、无改动面交集） |

## 0. 自校验（`git ls-remote`）

```text
$ git ls-remote origin refs/heads/fix/hibernate-wake-rebind-20261202 refs/heads/main
85d8d37cf93e792b22b088692189b30d0feed055	refs/heads/fix/hibernate-wake-rebind-20261202
2c837bf311dca0ce472aab9a8bdace03122f63cb	refs/heads/main

$ git rev-parse 34fec3e368e8878b725986d0fd6eeaad4c5db9df
34fec3e368e8878b725986d0fd6eeaad4c5db9df
$ git merge-base --is-ancestor 34fec3e… 85d8d37… && echo ok
baseline IS ancestor of fix
```

- 被测头 = `85d8d37cf93e792b22b088692189b30d0feed055` ✓
- 原始基线 `34fec3e…` 是被测头的祖先（`merge-base(34fec3e,85d8d37)=34fec3e`）✓
- 现行 main = `2c837bf3…` ✓

复测分支上的 fix 侧提交链（基线之后）：

```text
531ade2 fix(hibernate): re-bind parked sessions instead of silent new-session
69e6f65 fix(hibernate): make cross-process thaw offset-safe; defer empty resume
58937da fix(sessionclient): always rebase attach input to executor stdin offset
8082fb4 docs
8698928 fix(wake): wait for token thaw before Pi session-file pre-sync
85d8d37 (head)
```

改动面（`git diff --stat 34fec3e..85d8d37`）：15 个文件，+1668 / −16，集中在
`cmd/acp-remote`、`internal/sessionclient`、`internal/archive`、`internal/dispatch`。

## 1. 五项根因逐条核对

判定口径：修复点在代码里能定位到 file:line，且对应单测在有 `-v` 的真实运行里 PASS；
缺修复点或测试不绿 → 该项 FAIL。

| # | 根因（P2 探针原判） | 修复点（file:line） | 单测（复测实跑） | 判定 |
| --- | --- | --- | --- | --- |
| ① | ResumeToken 只在 sessionclient 进程内存里，断连即丢 | `internal/sessionclient/pump.go:28`（`ResumeState`）、`:51`（`Config.ResumeFrom`）、`:55`（`OnHead`）；`cmd/acp-remote/resume_state.go:131`（`save`）、`:162`（`persistResumeState`）、`:208`（`persistResumeHead`）、`:243`（`loadResumeState`）；`cmd/acp-remote/main.go:2587`（runSession 读回）、`:2620`（OnHead）、`:2639`（Welcome 落盘） | `TestPumpResumeFromCarriesPersistedCredentials`、`TestPumpResumeFromUnknownSessionFailsExplicitly`（`internal/sessionclient`）；`TestResumeStoreRoundTrip`、`TestPersistResumeStateDebouncesAndLoads`（`cmd/acp-remote`） | PASS |
| ② | Pi 冷恢复不恢复上下文（transcript 推送只做过 Claude） | `cmd/acp-remote/session_load.go:97`（`prepareSessionLoad` 唤醒门）、`:145`（`pushSession` 前有文件才放行）、`:163`（推不动 → 显式错误）、`:169`（`resume_context_missing`）；调用点 `cmd/acp-remote/main.go:1948` | `TestPrepareSessionLoadPushesPiCodeword`（`-v` 实跑 PASS，见 §1.1）、`TestParseSessionLoad` | PASS |
| ③ | 预同步遇到不可读文件静默 hang（fail-open） | `internal/archive/workspace_manifest.go:54`（`unreadablePerm`）、`:86`（`BuildWorkspaceManifest` 命中即返回）、`:124`↔`:129`（`hashFileSHA256` 错误升级为 typed）；`internal/archive/tar.go:106`（walk 同样升级）；`cmd/acp-remote/main.go:2340`（`workspace_unreadable` 错误码）、`:2446`、`:2432`（`unsafeWorkspaceRoot` 跳过系统目录） | `TestUnreadablePermissionIsTyped`（降权复跑 PASS，见 §4）、`TestUnreadableNonPermissionStaysFailOpen` | PASS |
| ④ | 外层超时杀进程后 ledger `started` 行残留，毒化下次派发 | `internal/dispatch/ledger.go:169`（Event.PID）、`:206`（ClaimRequest.PID）、`:391`（claim 前 `reapStaleLocked` 给死持有者补 abandoned）、`:437`/`:476`/`:493`（`terminal()` 只看每个 dispatch 最近一条 started） | `TestClaimReapsDeadOwnerAndAllowsRetry`、`TestExpireStaleIsIdempotent`（`internal/dispatch`） | PASS |
| ⑤ | 探针验收判据有缺陷（“白白跑完也算成功”那类） | 不是代码修复：`reports/hibernate-wake-fix-20261202.md` §五项根因第 5 条给出修正判据（每次新牺牲会话、`follows continues_from`、暗号原文 + `turn_end`、按 adapter 记 RSS），并在 §3 三档仿真里按该判据执行 | 判据本身由本复测 §3 harness 落地执行（暗号原文 + 禁止静默新会话 + 真实停放时长） | PASS |

### 1.1 五项对应的单测实跑（`-v` 原文，被测头独立 worktree `85d8d37`）

```text
### sessionclient
=== RUN   TestPumpResumeFromCarriesPersistedCredentials
--- PASS: TestPumpResumeFromCarriesPersistedCredentials (0.01s)
=== RUN   TestPumpResumeFromUnknownSessionFailsExplicitly
--- PASS: TestPumpResumeFromUnknownSessionFailsExplicitly (0.00s)
ok  	github.com/stickland1101/bridge/internal/sessionclient	0.013s

### dispatch
=== RUN   TestClaimReapsDeadOwnerAndAllowsRetry
--- PASS: TestClaimReapsDeadOwnerAndAllowsRetry (0.00s)
=== RUN   TestExpireStaleIsIdempotent
--- PASS: TestExpireStaleIsIdempotent (0.00s)
ok  	github.com/stickland1101/bridge/internal/dispatch	0.006s

### acp-remote
=== RUN   TestResumeStoreRoundTrip
--- PASS: TestResumeStoreRoundTrip (0.00s)
=== RUN   TestPersistResumeStateDebouncesAndLoads
--- PASS: TestPersistResumeStateDebouncesAndLoads (0.00s)
=== RUN   TestParseSessionLoad
--- PASS: TestParseSessionLoad (0.00s)
=== RUN   TestPrepareSessionLoadPushesPiCodeword
--- PASS: TestPrepareSessionLoadPushesPiCodeword (0.01s)
ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.019s

### archive（setpriv 降权到 uid 1000，绕开 root 不受 0000 限制的问题）
=== RUN   TestUnreadablePermissionIsTyped
--- PASS: TestUnreadablePermissionIsTyped (0.00s)
=== RUN   TestUnreadableNonPermissionStaysFailOpen
--- PASS: TestUnreadableNonPermissionStaysFailOpen (0.00s)
PASS
```

`TestPrepareSessionLoadPushesPiCodeword` 解包实际推上去的 tar.gz，检查 header id 与
CODEWORD 都在文件里，正好覆盖“只 thaw 进程不等于恢复记忆”这条。
`TestUnreadablePermissionIsTyped` 在 root 下会 skip，本复测用 `setpriv` 降权后它真跑并 PASS。

## 2. `BRIDGE_RESUME_SESSION_ID` 注入路径

### 2.1 codeg/bridge 侧是否有注入点

全仓检索（`rg BRIDGE_RESUME_SESSION_ID|BRIDGE_EXTERNAL_SESSION_ID`）只命中被测分支自己：

```text
cmd/acp-remote/resume_state.go:17,74,160,241   # 读取方（resumeSessionIDFromEnv / persistResumeState / loadResumeState）
cmd/acp-remote/main.go:1689                    # 注释
```

**结论：仓库内没有 codeg 侧注入点**（codeg 是仓外进程；实现报告 §五项根因第 1 条也自认
“codeg 侧仍需一处配合”）。所以生产路径目前落在 2.3 的冷恢复分支上，注入是增强项。

### 2.2 两条路径的实测（同一 harness，仅差一个环境变量）

harness：`cmd/acp-remote/verify_wake_retest_test.go`（只在 `WAKE_RETEST=1` 时运行，普通
`go test ./...` 全 skip）。它用**真实**执行端 `internal/server`（detach grace、SIGSTOP 冻结、
SIGCONT 唤醒、`/v1/fs/put`）、**真实** `internal/client`、**真实** `sessionclient` pump
（`ResumeFrom`/`RebaseTo`/`OnHead`/`resume_expired`）、**真实** `resumeStore`/
`persistResumeState`/`loadResumeState`/`prepareSessionLoad`/`pushSession`。
只有 ACP adapter 本体是模拟件（Pi 是 node 程序，这里用一个会写/读 Pi 风格 JSONL
会话文件的假 adapter 代替，负责“暗号写进文件 / session/load 从文件恢复”这一层）。

停放方式统一是**宿主进程猝死**（`os.Exit(0)`，不发 WebSocket 关闭帧 → 执行端看到 1006
异常断开 → detach grace → SIGSTOP 冻结），这正是“adapter 进程已退出、跨进程 thaw”的场景。

> 以下证据取自 2100s 档（真实停放 35 分钟）的同一轮运行；此前用 20s 档做过 harness 自校验，
> 结论一致（`/tmp/wakeretest/dry6.out`：`TIER-RESULT 20 PASS`）。

**(a) 注入 `BRIDGE_RESUME_SESSION_ID=<sid>`**

```text
[host] SESSION-RESUME-FROM id=8a70293370ed8d2f last_seen=1（持久凭据）
[host] SESSION-RESUME-REBASE stdin_off=429（新进程输入接在旧 stdin 之后）
[host] SESSION-RESUMED id=8a70293370ed8d2f last_seen=0 stdin_off=429
[host] WELCOME sid=8a70293370ed8d2f resumed=true stdin_off=429
[host] SESSION-LOAD-ATTACHED sid=01a2t2100-…（持久凭据已接回旧 adapter，跳过文件推送）
2026/12/02 13:10:41 session thawed backend=wake-sim pid=176471 id=8a70293370ed8d2f
ADAPTER RESTORE sid=01a2t2100-… lines=5 codeword=REPROA7C31
ADAPTER ANSWER sid=01a2t2100-… text=codeword is REPROA7C31
```

→ token 跨进程解冻成功，`Welcome.Resumed=true`，执行端会话 id 未变（`8a70…`），暗号保留，
唤醒 attach **2ms**（同机 loopback，见 §3.2 说明）。**PASS**

**(b) 不注入（生产现状）**

```text
[host] WELCOME sid=379da3bbdb191383 resumed=false stdin_off=0
[host] SESSION-LOAD-PUSH-OK sid=01a2t2100-…（Pi 上下文已就位）
ADAPTER RESTORE sid=01a2t2100-… lines=5 codeword=REPROA7C31
ADAPTER ANSWER sid=01a2t2100-… text=codeword is REPROA7C31
[host] RESUME-STATE-SAVE sid=01a2t2100-… executor=379da3bbdb191383（新凭据回写）
```

→ 没有 token，先推控制面 Pi 会话文件再转发 `session/load`，adapter 从文件恢复（`RESTORE
lines=5`），暗号保留；执行端新会话 `379da3…`，但 **Pi 会话身份不变**（会话文件仍只有 1 个、
header id 仍是 `01a2t2100-…`），没有静默新建会话；Welcome 后把新执行端凭据回写，
下一次唤醒才有机会走真 thaw。**PASS**

**(c) 负向控制（缺上下文时不许空会话冒充）**

```text
drop=true msg=resume_context_missing: 控制面没有会话 never-existed 的 Pi 会话文件；
拒绝以空会话恢复（远端占位 …/--work-x--/never-existed.jsonl）
```

### 2.3 结论

- 注入路径：**生产 codeg 侧尚未注入**（仓内无注入点），但注入后 token 跨进程 thaw 正常、
  上下文保留 → **注入是增强项，不是正确性前提**。
- 未注入路径：走文件冷恢复，**上下文保留、无静默新会话**（Pi 会话文件数 1、header id 不变、
  adapter 明确 RESTORE）→ 现网可用。
- 两条路径都不出现“唤醒 = 新建空会话”，符合修复目标。

## 3. 三档停放/唤醒仿真（150s / 420s / 2100s）

### 3.1 场景与判据

每个档位都跑完整一轮「记住暗号 → 停放 → 唤醒」，停放用**真实墙钟等待**，不做时钟注入
（代码里没有可注入的时钟；三档全部真实等，最短一档也真的停了 150s）。

- 暗号：每档一个随机后缀（`REPROA7C31` / `REPROB9F42` / `REPROC2D58`），由假 adapter
  用 `session/prompt` 记进 Pi 风格 JSONL 会话文件，唤醒后用**提问**（`what is the codeword?`）
  索取；回答里出现暗号原文 = CODEWORD FOUND。
- 停放方式（覆盖“adapter 进程已退出、跨进程 thaw”）：宿主进程 `os.Exit(0)` **猝死**
  （不发 WebSocket 关闭帧 → 执行端 1006 → detach grace 8s → **SIGSTOP 冻结进程组**、
  归还槽位、TTL=停放时长+20min）；420s 档另外对 adapter 进程组做一次 OS 级 `SIGSTOP`，
  叠加“适配器被冻住 + 宿主已死”。
- 唤醒两条路径都测：**(a)** 注入 `BRIDGE_RESUME_SESSION_ID` → 持久 token 跨进程 thaw；
  **(b)** 不注入 → 送控制面 Pi 会话文件后冷恢复。
- 每个档位记录：停放期间执行端会话状态、唤醒延迟（attach ms）、暗号是否保留、
  是否出现静默新会话（Pi 会话文件数 >1 / RESTORE 行数为 0 / `LOAD-MISS` 任一命中即 FAIL）。
- 负向控制（每档都跑）：控制面没有该会话文件时，`prepareSessionLoad` 必须回
  `resume_context_missing` 并丢弃该行。

### 3.2 结果

| 档位 | 停放方式（实测） | 停放期间执行端 | 唤醒 (a) 注入 | 唤醒 (b) 冷恢复 | 暗号 | 静默新会话 | 判定 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 2100s | 宿主猝死 → detach grace → SIGSTOP + 进程组 SIGSTOP；**真实停放 35m0s** | `sessions=0 suspended=1 resumable=1`，adapter `state=T`（全程 71 次采样都是 T），Pi 会话文件恒为 1 | `resumed=true`、执行端会话 id 未变（`8a70…`）、attach **2ms**、`stdin_off=429` 重定基、`SESSION-LOAD-ATTACHED`（跳过推送） | 推送成功 → `RESTORE lines=5 codeword=REPROA7C31`、attach **4ms**、Pi 会话文件仍为 1 | 两路都 `codeword is REPROA7C31` | 无 | PASS |
| 420s | 宿主猝死 → detach grace → SIGSTOP + 进程组 SIGSTOP；**真实停放 7m0s** | `sessions=0 suspended=1 resumable=1`，adapter `state=T` 全程，Pi 会话文件恒为 1 | `resumed=true`、会话 id 未变（`b303…`）、attach **2ms**、`stdin_off=429`、`SESSION-LOAD-ATTACHED` | `RESTORE lines=5 codeword=REPROB9F42`、attach **3ms**、文件数 1 | 两路都 `codeword is REPROB9F42` | 无 | PASS |
| 150s | 宿主猝死 → detach grace → SIGSTOP；**真实停放 2m30s** | `sessions=0 suspended=1 resumable=1`，adapter `state=T`，Pi 会话文件恒为 1 | `resumed=true`、会话 id 未变（`4b55…`）、attach **3ms**、`stdin_off=429`、`SESSION-LOAD-ATTACHED` | `RESTORE lines=5 codeword=REPROC2D58`、attach **4ms**、文件数 1 | 两路都 `codeword is REPROC2D58` | 无 | PASS |

### 3.3 420s / 150s 档关键行

```text
TIER-RESULT 420 PASS park=7m0s  wake_inject=2ms wake_cold=3ms
TIER-RESULT 150 PASS park=2m30s wake_inject=3ms wake_cold=4ms

# 420s 档
[tier 420s] park t=420s sessions=0 suspended=1 resumable=1 adapter_pid=200839 state=T
[host] SESSION-RESUMED id=b3030bb1286246d4 last_seen=0 stdin_off=429
ADAPTER ANSWER sid=01a2t0420-… text=codeword is REPROB9F42        # (a) 注入
ADAPTER RESTORE sid=01a2t0420-… lines=5 codeword=REPROB9F42      # (b) 冷恢复
ADAPTER ANSWER sid=01a2t0420-… text=codeword is REPROB9F42

# 150s 档
[tier 150s] park t=150s sessions=0 suspended=1 resumable=1 adapter_pid=204088 state=T
[host] SESSION-RESUMED id=4b55b167beaca5d6 last_seen=0 stdin_off=429
ADAPTER ANSWER sid=01a2t0150-… text=codeword is REPROC2D58        # (a) 注入
ADAPTER RESTORE sid=01a2t0150-… lines=5 codeword=REPROC2D58      # (b) 冷恢复
ADAPTER ANSWER sid=01a2t0150-… text=codeword is REPROC2D58
```

三档的负向控制都是同一结果：

```text
drop=true msg=resume_context_missing: 控制面没有会话 never-existed 的 Pi 会话文件；拒绝以空会话恢复
```

**关于唤醒延迟**：2–4ms 是同一台机器上 loopback 的数字（执行端 `internal/server` 跑在
复测进程里），只用来证明“attach/推送本身不是瓶颈”；它不是跨网络唤醒的延迟承诺。

### 3.4 2100s 档原始证据（节选）

```text
[tier 2100s] park t=2100s sessions=0 suspended=1 resumable=1 adapter_pid=176471 state=T
2026/12/02 12:34:34 session frozen backend=wake-sim pid=176471 id=8a70293370ed8d2f grace=8s ttl=55m0s（进程保活，槽位已归还）

# (a) 注入 BRIDGE_RESUME_SESSION_ID
[host] SESSION-RESUME-FROM id=8a70293370ed8d2f last_seen=1（持久凭据）
[host] SESSION-RESUME-REBASE stdin_off=429（新进程输入接在旧 stdin 之后）
[host] SESSION-RESUMED id=8a70293370ed8d2f last_seen=0 stdin_off=429
[host] WELCOME sid=8a70293370ed8d2f resumed=true stdin_off=429
[host] SESSION-LOAD-ATTACHED sid=01a2t2100-…（持久凭据已接回旧 adapter，跳过文件推送）
2026/12/02 13:10:41 session thawed backend=wake-sim pid=176471 id=8a70293370ed8d2f
ADAPTER ANSWER sid=01a2t2100-… text=codeword is REPROA7C31

# (b) 未注入（生产现状）
[host] WELCOME sid=379da3bbdb191383 resumed=false stdin_off=0
[host] SESSION-LOAD-PUSH-OK sid=01a2t2100-…（Pi 上下文已就位）
ADAPTER RESTORE sid=01a2t2100-… lines=5 codeword=REPROA7C31
ADAPTER ANSWER sid=01a2t2100-… text=codeword is REPROA7C31
[host] RESUME-STATE-SAVE sid=01a2t2100-… executor=379da3bbdb191383（新凭据回写）

# 负向控制
drop=true msg=resume_context_missing: 控制面没有会话 never-existed 的 Pi 会话文件；拒绝以空会话恢复
TIER-RESULT 2100 PASS park=35m0s wake_inject=2ms wake_cold=4ms
```

## 4. 预同步不可读文件：快速失败实测

复测方式：干净路径上 root 不受 0000 权限约束，因此用 `setpriv --reuid=1000 --regid=1000
--clear-groups` 降权跑真实预同步入口（`archive.BuildWorkspaceManifest` 与
`archive.TarGz`，即 `maybePushWorkspace` 扫描阶段的同一份实现）。

```text
$ WAKE_RETEST=1 WAKE_ROLE=presync-orch go test ./cmd/acp-remote -run '^TestWakeRetestPreSyncFastFail$' -v
PRESYNC-WALL 14ms waitErr=<nil>
{
 "euid": 1000,
 "manifest_err": "archive: 工作区文件不可读: /tmp/wakeretest/presync/ws-locked/locked.log: open …: permission denied",
 "manifest_err_path": "/tmp/wakeretest/presync/ws-locked/locked.log",
 "manifest_unreadable": true,
 "targz_ms": 0,
 "targz_err": "archive: 工作区文件不可读: …/locked.log: open …: permission denied",
 "targz_err_path": "/tmp/wakeretest/presync/ws-locked/locked.log",
 "targz_unreadable": true,
 "ok_manifest_entries": 1,
 "unsafe_tmp": true, "unsafe_home": true, "unsafe_normal": false
}
PRESYNC-RESULT PASS wall_ms=14 targz_ms=0
```

- **实测上界：14ms**（含进程启动与降权），远低于任何“被拖住”的量级；`targz_ms=0`。
- 错误是**带绝对路径的 typed 错误**（`UnreadableFileError`），能映射成
  `workspace_unreadable`（`cmd/acp-remote/main.go:2340`），不再是无路径的 420s 超时。
- 对照组：可读工作区正常生成 1 条清单（不是“一律判死”）。
- 放大器：`unsafeWorkspaceRoot("/tmp")=true`、`/home=true`、普通项目目录 `false`
  → 系统目录不再被当工作区扫描（`cmd/acp-remote/main.go:2432`）。
- 原先“root 下 skip”的 `TestUnreadablePermissionIsTyped` 同样用降权复跑为 PASS。

判定：**PASS**。

## 5. 全量单测与 `-race`

两个独立 worktree，跑法完全一致（`go test ./... -count=1`，go1.27.4）：

```text
# 被测头 85d8d37（/tmp/hwretest/fixw，detached，无本地改动）
$ go test ./... -count=1
EXIT=0，ok 47 个包，0 FAIL

# 基线 34fec3e（/tmp/hwretest/base，同方法同机器）
$ go test ./... -count=1
EXIT=0，ok 47 个包，0 FAIL
```

```text
$ go test -race ./internal/sessionclient ./internal/dispatch ./internal/archive ./cmd/acp-remote -count=1
ok  	internal/sessionclient	12.036s
ok  	internal/dispatch	1.217s
ok  	internal/archive	1.223s
ok  	cmd/acp-remote	62.352s
EXIT=0
```

**必须如实记录的插曲**：第一次全量跑时我把三档仿真的 dry-run 和全量测试同时压在一台
2 vCPU 机器上，`cmd/acp-remote` 出现 2 个 FAIL：

```text
--- FAIL: TestMigrationDoesNotReplayCompletedTurn (30.19s)   # migrate_integration_test.go:594: 没有同步器
--- FAIL: TestMigrationLoadPhaseStaysWithinBudget (71.33s)   # MIGRATE … result=initialize: … i/o timeout
```

隔离复跑同两条用例：`--- PASS (0.34s)` / `--- PASS (0.77s)`（`/tmp/mig-isolated-fix.log`）；
随后无并发的干净全量（fix 与 baseline 各一次）都是 0 FAIL。判定：**负载导致的时序抖动，
不是本次修复引入的新失败**（原始日志保留在 `/tmp/full-test-fix.log`）。已知的
`TestNewRelayGroupErrors` 本次未出现在失败列表。

判定：**PASS**（fix 与 baseline 结果一致，无新增失败）。

## 6. 与现行 main（`2c837bf3`，含 HIB-SUSPEND-TTL）的合并干净度

```text
$ git merge-base 2c837bf3 85d8d37
34fec3e368e8878b725986d0fd6eeaad4c5db9df
$ git merge-tree --write-tree --name-only 2c837bf3 85d8d37; echo EXIT=$?
91b4bd6dddd23f4c86eed41499e79003e5952bef
EXIT=0
```

- `merge-tree` 退出码 0、无冲突行 → **CLEAN**。
- 改动面交集（`comm -12 <(main 改动文件) <(fix 改动文件)`）为**空**：
  - main 侧：`README.md`、`cmd/bridge/serve.go`、`cmd/bridge/shim.go`、
    `cmd/bridge/shim_resume_test.go`、`deploy/*`、`docs/session-lifecycle-design.md`、
    `internal/client/client.go`、`internal/dash/executors*`、`internal/server/capacity*`、
    `internal/server/server.go`、`reports/*`
  - fix 侧：`cmd/acp-remote/*`、`internal/sessionclient/*`、`internal/archive/*`、
    `internal/dispatch/*`、`reports/hibernate-wake-fix-20261202.md`
- TTL 合并确实动了 `internal/server`（`capacity*`、`server.go`）与 `cmd/bridge`
  （`serve.go`/`shim.go`），但 fix 分支在这两处**没有改动** → 交集为空，
  与 HIB-SUSPEND-TTL 不冲突。

判定：**PASS**。

## 7. 缺陷清单

**未发现阻断性缺陷**（五项根因、两条注入路径、三档停放、快速失败、全量测试、合并干净度
全部 PASS）。以下是复测过程中确认、但不构成 FAIL 的事实，供主 agent 决策：

1. **codeg 侧注入仍未落地**（增强项，非缺陷）。仓内没有 `BRIDGE_RESUME_SESSION_ID` 的
   注入点；生产唤醒目前靠 §2.2(b) 的冷恢复，实测上下文保留且不新建会话。代价是每次
   唤醒都要走一次 `PUT` 推 Pi 会话文件（几百字节）并新起一条执行端会话；把
   `sessionId` 注入 adapter env 之后可省掉这次推送（§2.2(a) 已验证可行）。
2. **假 adapter 的边界**：ACP adapter 本体是模拟件（Pi 真实实现是 `deploy/docker/`
   里的 node 程序）。本复测验证的是 bridge 侧语义（冻结/解冻、token attach、stdin
   重定基、文件推送与唤醒门），**没有**验证 Pi 自己的 `loadSession` 解析；后者在实现
   §机制定位里是引用 `pi-acp-mcp-patched-dist.js:2734` 的代码阅读，不是本次实测。
3. **`TestMigration*` 对 CPU 饥饿敏感**（两个分支同病，非本次引入）：我把 dry-run
   与全量测试同时压在一台 2 vCPU 机器上时，`TestMigrationDoesNotReplayCompletedTurn`
   (30.19s) 与 `TestMigrationLoadPhaseStaysWithinBudget` (71.33s) 会超时失败；隔离复跑
   分别是 0.34s / 0.77s 并 PASS，干净全量在 fix 与 baseline 上都 0 FAIL。记录在此，
   避免以后把这类失败误判成回归。
4. **测试环境是 root**：`0000` 权限对 root 无效，所以权限类用例（
   `TestUnreadablePermissionIsTyped`、第 4 项实测）都必须用 `setpriv` 降权到 uid 1000
   才有意义；直接用 root 跑会得到 SKIP 或假绿。

## 8. 复测方法可复现性
## 8. 复测方法可复现性

- harness：`cmd/acp-remote/verify_wake_retest_test.go`（新增，只加测试；`WAKE_RETEST=1` 才跑，
  普通 `go test ./...` 全部 skip）。
- 三档仿真的入口（三档串行跑，真实墙钟，无时钟注入）：

```bash
WAKE_RETEST=1 WAKE_ROLE=orchestrator WAKE_TIER_S=2100 \
  WAKE_SID=01a2t2100-7c31-4a10-9d55-a1b2c3d4e901 WAKE_CODEWORD=REPROA7C31 \
  WAKE_OUT=/tmp/wakeretest/tier-2100 \
  go test ./cmd/acp-remote -run '^TestWakeRetestParkWake$' -count=1 -v
# 420s: WAKE_TIER_S=420 WAKE_SID=01a2t0420-9f42-… WAKE_CODEWORD=REPROB9F42
# 150s: WAKE_TIER_S=150 WAKE_SID=01a2t0150-2d58-… WAKE_CODEWORD=REPROC2D58
```

- 三档总耗时（真实等待）：35m0s + 7m0s + 2m30s，逐档结果见各档
  `summary-<tier>.json` 与 `TIER-RESULT` 行。

- item 4 入口：`WAKE_RETEST=1 WAKE_ROLE=presync-orch WAKE_OUT=… go test ./cmd/acp-remote -run '^TestWakeRetestPreSyncFastFail$'`

HIB-WAKE-RETEST-DONE
