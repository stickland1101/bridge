# 2951 静默中断修复 — rebase 到新 main + 两项扩容（分支-only）

状态：**DONE**（分支-only：不合 main、不部署）

- 远端：`https://github.com/stickland1101/bridge.git`（explicit remote）
- 分支：`fix/silent-interrupt-20261204`
- 期望起点头：`ed87d1b` ｜ 实际基线：`origin/main = 2473104`
- 当前分支头：`f8aa368`（见 §7 检查点）
- 时间：2026-12-05

## 0. Gate0（凭据 + 连通性，硬门）

| 项 | 结果 |
| --- | --- |
| `mkdir -p ~/.config/git` | OK |
| 凭据来源 | **路径差异**：任务书写 `/work/credstage/.config/git/credentials`，实际文件在 `/work/credstage/.git-credentials`。按 `cp /work/credstage/.git-credentials ~/.config/git/credentials` 落位，`chmod 600`。凭据值全程未输出（只核对存在性/权限）。 |
| `timeout 60 git ls-remote <remote> HEAD` | rc=0 → `24731042e1abe8365f58bc2fed6b527b94860ac3` |
| 骨架提交先行 | `b48a1c8` `docs: start silent-interrupt2 rebase + expansion report skeleton`，推送后回读 = `b48a1c8` |

环境准备（补记）：初始工作区 `/work/bridge` 无 `.git`（control 侧 `/home/collin/bridge` 是同一目录的符号链接），本机无 Go。`git init` + 加 origin + `fetch --all` 后开始；安装 `golang-go` 不够用（go.mod 要求 go 1.27），从 go.dev 下载 **go1.27.4**，sha256 比对 `7226736c…` 一致后装到 `/usr/local/go`，软链 `/usr/local/bin/go`。`GOMODCACHE=/tmp/go/pkg/mod`。

## 1. 基线（origin/main）

- 回读 `origin/main` 头 = **`2473104`**，**不是**任务书预期的 `2102d16`。
  - `2102d16` 是 `2473104` 的**父提交**（`docs(merge-2939): branch-side baseline/rebased test reconciliation`）；`2473104` 是其后一条 `docs(merge-2939): deploy car …` 文档提交。
  - 按任务书「若不是 `2102d16` 就用新头并记录」：**基线改用 `2473104`**，下文全量对照均以它为准。
- 基线全量测试：`go test ./...` → **47 ok / 0 FAIL**（日志 `/tmp/baseline-main.log`）。

## 2. rebase 对账（`ed87d1b` → `2473104`）

过程：

1. `git rebase origin/main`，首个 pick `a6086a5` 被识别为**重复内容**（该 patch 已随 2939 线进入 main），`--skip`。
2. 唯一冲突：`cmd/acp-remote/migrate.go`（迁移 tried-set 那段）。逐个解释见下。
3. `go build ./...` rc=0；`go test ./...` → **47 ok / 0 FAIL**（日志 `/tmp/rebase-branch.log`）。

冲突解释（本段唯一冲突）：

- **2939 侧**把迁移循环抽成 `migrateSession` / `migrateSessionRound`，tried-set 用 `tried := map[string]bool` + `markLeaseTried(...)`（键是 target 名/字符串）。
- **2951 侧**把 tried-set 改成按「租约身份 + generation」记账：`migrationTried`（`source leaseGeneration` + `attempts map[leaseGeneration]bool` + `previous`）、`migrationLeaseGeneration(source)`、`refresh(...)`、`contains(...)`。
- **合解**：保留 2939 的函数拆分与 `srcName` 结构化日志，键机制换成 2951 的 generation 记账：
  `tried := &migrationTried{source: migrationLeaseGeneration(source)}`；`i`/`targets` 由调用方折成 `source`/`srcName` 传入。
  理由：2939 拆函数只是组织方式，语义等价；tried-set 的**键**才是 2951 要修的东西（同一 target 换了租约必须重新算一次尝试），二者不冲突，故取「2939 结构 + 2951 键」。

rebase 后本分支相对 `2473104` 的提交（自上而下）：

```
f8aa368 turnretry: surface freeblock and billing failures as visible fatal   (扩容 B)
3e2bb34 turnretry: gate empty retries on Pi auto-retry backoff                (扩容 A)
f51ee90 docs: start silent-interrupt2 rebase + expansion report skeleton      (骨架)
826542e Stop migration polling when migration is disabled                     (刀3)
9ff6ab9 Keep polling an attempted lease through degradation                   (刀3)
93b2f0c Refresh migration attempts after lease changes                        (刀3)
e5bc09b Retry empty ACP turns with a bounded backoff                          (刀2)
5da4c76 Surface terminal ACP failures before exit                              (刀1)
4afea6f chore: start silent interrupt fix
```

## 3. 三刀在 rebase 后的位置（逐一核对仍 intact）

| 刀 | 内容 | rebase 后代码位置 |
| --- | --- | --- |
| 刀1 致命错误显形 | 终止性失败必须在退出前发出 `session/update`（agent_message_chunk 错误文本）+ JSON-RPC error，不得静默退出 | `cmd/acp-remote/fatal.go:35 surfaceFatal`（配 `fatal.go:10 notePromptRequest` / `fatal.go:18 notePromptResponse`）；调用点 `cmd/acp-remote/main.go:2413`、`main.go:2963`、`migrate.go:687`；prompt 关联 `main.go:1966/1968`、`session_sync.go:562`；文本构造 `internal/sessionclient/acp_update.go:6 AgentMessageChunk` |
| 刀2 empty 有界重试 | empty turn 有界重试 + 上下文 >90% 否决（不得无限重试/静默 end_turn） | `internal/sessionclient/turnretry.go`：empty 判定分支 `:1312`（`!t.sawText && !t.sawToolCall` → `rule=empty-turn`）、上限 `:1334 limit = min(limit, EmptyRetryLimit)`、可见错误 `:1379-1380`、`emptyBudgetExhaustedText :989-992`、退避下限 `:966 turnInPiAutoRetryBackoffLocked` / `:979 applyEmptyBackoffFloor`；适配器侧 `deploy/docker/pi-acp-mcp-patched-dist.js`（`turnEmpty` → `stopReason="empty"`，diff 3 处，rebase 后仍在） |
| 刀3 迁移 tried-set 按租约身份+generation | 同一 target 换租约必须重新尝试；同一租约反复失败不得无限轮询 | `cmd/acp-remote/migrate.go:204 leaseGeneration`、`:209 migrationLeaseGeneration`、`:215-218 migrationTried`（source/attempts/previous）、`:228 refresh`、`:254 contains`；候选/健康度按 generation 记账 `:387-388` |

## 4. 扩容 A：empty 重试感知 Pi 自动重试退避

证据形态（12-05）：Pi 侧已经在 auto_retry 退避（30s 档）里，bridge 的 empty 重试**立刻**再注入 continue，于是又撞一次 empty；同时该回合唯一的「文本」是适配器的状态行 `Retrying (attempt 1/3, waiting 30s)...`，旧判定把它当成有产出，连重试都不肯做。结果整轮静默收尾。

实现（`internal/sessionclient/turnretry.go`，提交 `3e2bb34`）：

- 配置：`TurnRetryConfig.EmptyBackoffFloor`；`DefaultEmptyBackoffFloor = 35s`（覆盖 Pi 30s 档）；`EmptyRetryLimit = 3`；`migrateContinueBackoffWindow = 5min`；`emptyBackoffFloor()`；env 覆盖 `BRIDGE_TURN_RETRY_EMPTY_FLOOR`（非法值忽略、回落默认）。
- 退避感知：`turnInPiAutoRetryBackoffLocked()` — 本回合转录命中重试标记（`retrying\s*\(\s*(?:attempt\s*)?\d+/…`、`retry finished` 等，复用 `providerNoticeLineRe`）**或**距上次迁移 continue 注入（`migrateContinueAt`，在 `ResumeInterruptedTurn` 注入处置 `time.Now()`）仍在窗口内 → 视为在退避。
- 等待抬升：`applyEmptyBackoffFloor(cfg, delay, rule, inPiBackoff)` 把延迟抬到 ≥ floor，规则串追加 `+pi-backoff-floor`（可观测）。
- 有界：empty 分支 `limit = min(limit, EmptyRetryLimit)`（≤3），与 `cfg.Attempts` 取小。
- 判定修正：empty 判定从 `sawAgentText`（任何文本）改为 `sawText`（实质产出，`isSubstantiveAgentText` 已滤状态提示行）。**不这样改，退避期的 empty 回合会被状态行误判成有产出、永不重试**——正是 12-05 的形态。
- 收尾不静默：预算耗尽时先发可见 `AgentMessageChunk`（`error_code=empty_turn_exhausted`，文案含「≥35s 等待」）再把原响应放行；日志 `TURN-RETRY-VISIBLE-ERROR code=empty_turn_exhausted`。
- 上下文 >90%：仍否决重试（原刀2 语义），并补断言确认**不发注入**。

回归测试（`internal/sessionclient/turnretry_test.go`，全部通过）：

| 用例 | 断言 |
| --- | --- |
| `TestTurnRetrierEmptyWaitsPastPiBackoffThenRetrySucceeds` | 退避期 empty → 扣住响应、日志含 `pi-backoff-floor`、floor 之前**不注入**、注入后重试 turn 以原 prompt id `end_turn` 结束、`OUTCOME saved` |
| `TestTurnRetrierEmptyBoundedAtThreeThenVisibleError` | 连续 3 次退避期 empty → 每次都排期重试（上限被夹到 3）；第 4 次 empty 时**先发可见错误文本**（含 `empty_turn_exhausted`）再放行 id 改回 7 的原响应，记 `TURN-RETRY-VISIBLE-ERROR`，之后不再注入 |
| `TestTurnRetrierEmptyBackoffFloorDefault` | 默认 floor=35s、`EmptyRetryLimit=3`；`applyEmptyBackoffFloor`：5s→35s 且带 `pi-backoff-floor`、96s 不改写、非退避期不抬；env `BRIDGE_TURN_RETRY_EMPTY_FLOOR=40s` 生效 |
| `TestTurnRetrierEmptyHighContextUsageVeto`（加强） | 90% 允许重试；91% 发可见错误 + 原响应放行 + `Attempts()==0` + **无注入** |

## 5. 扩容 B：freeblock / billing 显形

证据形态（12-04）：上游以 HTTP 200 回一条 freeblock 通知（`model=notice` / id 前缀 `chatcmpl-freeblock` / 正文含「当前客户端不支持」），billing 类是 402/403/401。旧行为：都归成「不可重试」→ 直接放行 → codeg 只看到 turn 正常结束（`end_turn`/`empty`），会话静默死亡。

实现（`internal/sessionclient/turnretry.go`，提交 `f8aa368`）：

- 分类：`ProviderFatalFreeblock = provider_freeblock` / `ProviderFatalBilling = provider_billing_blocked`；
  `ClassifyProviderFatal(text)` 用三条判据：
  - `freeblockNoticeRe`：`chatcmpl-freeblock` ｜ `"model":"notice"` ｜ `当前客户端不支持`；
  - `billingStatusRe`：**只在错误形状里认** `API Error: 401/402/403`、`status(status_code)=…`、或 `401/402/403` + `unauthorized|payment required|forbidden`（避开正常回复里讨论 HTTP 403 的误判）；
  - `billingKeywordRe`：`insufficient_quota|insufficient_credit(s)|payment required|billing … required/blocked/…`。
- 显形：`providerFatalNotice(...)` → `AgentMessageChunk` 文本 `会话中断 (error_code=…): …`；日志 `TURN-RETRY-VISIBLE-ERROR code=…`。
- 停止重试循环：`detectProviderFatalLocked` 命中即停定时器、`gen++` 作废已排期注入、放开扣住的响应；响应路径在 `providerFatal != ""` 时短路所有重试分支（原响应照常放行，`fatalNoticeSent` 防重）。**结构化日志照旧**：`TURN-RETRY-SKIP rule=…(底层判定) fatal=…` + `TURN-RETRY-OUTCOME skipped …`，显形不等于静默。
- 与开关无关：`Attempts=0`（重试关闭）时走 `surfaceProviderFatalDisabled`，同样显形（每 turn 一次，新 prompt 复位），保证「不静默」不依赖重试配置。

回归测试（全部通过）：

| 用例 | 断言 |
| --- | --- |
| `TestTurnRetrierFreeblockNoticeSurfacesVisibleFatal`（子用例 ×3：正文「当前客户端不支持」/ id 前缀 `chatcmpl-freeblock` / `model=notice`） | 先出可见 `provider_freeblock` 文本、原行仍放行、随后 `end_turn` 原样放行（不重复显形）、`noInject`、无 `TURN-RETRY-SCHEDULED`、有 `TURN-RETRY-VISIBLE-ERROR` |
| `TestTurnRetrierBillingSurfacesVisibleFatal`（子用例 ×3：402 / 403 / 401） | 先出可见 `provider_billing_blocked`、chunk 仍放行、`rejected` 原样放行、无注入、无重试排期、有可见日志 |
| `TestTurnRetrierBillingVisibleReleasesHeldResponse` | 已扣住 504 待重试响应时命中 billing → 作废排期、放行扣住的响应（id=7, rejected），不再注入 |
| `TestClassifyProviderFatal` | 正样本（两类）与负样本（`Done. Crawl is running…`、`we returned 403 rows…`、`API Error: 504`、空串）分类正确、不误判 |
| `TestTurnRetrierFreeblockSurfacedWhenRetryDisabled` | `Attempts=0` 时仍显形，且同一会话不重复 |

## 6. 测试证据（定向 + 全量对照）

- 定向：`go test -count=1 ./internal/sessionclient` → ok（含上述全部新用例；既有 401/402/403 不重试、上下文否决、empty-with-output、resume 等用例一并回归通过）。
- 全量：`go test ./...` → **47 ok / 0 FAIL**，rc=0（日志 `/tmp/branch-final.log`）。
- 与基线失败集对照：`diff`（按 `包 → 状态` 归一化后排序比较）→ **完全一致，symdiff = 0**；包数 47 = 47，FAIL 0 = 0。
- `gofmt -l internal/sessionclient cmd/acp-remote` → 空。

## 7. 检查点（远端头回读）

| 段 | 本地提交 | 远端 readback（`git ls-remote origin refs/heads/fix/silent-interrupt-20261204`） |
| --- | --- | --- |
| 骨架 | `b48a1c8` | `b48a1c8` ✅ |
| rebase（3 条刀 + 骨架重放） | `f51ee90` | `f51ee906ec818a34e2010269d9d68a3d9d391120` ✅ |
| 扩容 A | `3e2bb34` | 与扩容 B 同一次 push 覆盖（见下） |
| 扩容 B | `f8aa368` | `f8aa368dd9fba857a33e774f10962156a5bddcf2` ✅ |

说明（如实记录）：扩容 A、B 两个 commit 都已各自独立提交，但**推送是一次完成的**（`--force-with-lease=f51ee90` → `f8aa368`），因此 A/B 之间少一次中间 readback；远端头回读为 `f8aa368`，即 A 的 `3e2bb34` 与 B 的 `f8aa368` 都已在远端。

## 8. 约束遵守

- 只动分支 `fix/silent-interrupt-20261204`：未合 main、未部署、未跑 deploy 流程。
- 分段落盘：骨架 / rebase / 扩容 A / 扩容 B / 本报告，各自独立提交。
- 凭据值未出现在任何输出、日志、提交或本报告中（只出现路径与权限）。

SILENT2-DONE
