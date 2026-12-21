# channel-health failover 语义合入 beta — 20261219

- marker：`CHANNEL-HEALTH-BETA-INTEGRATE-DONE`
- 任务分支：`fix/channel-health-beta-integrate-20261219`
- 合并提交：`31c3ed18074059b9761e064d95fe1dbba8508cb6`（parents：`02131b5ae31a7be631fc058308fc516b7fe23599` + `5af4f8b5a82b66b1f9e0a706f5d115bdac622579`）
- 隔离工作区：`/tmp/lane-chbeta-0303`（未写共享 `/work/bridge`）
- 结论：将 `fix/channel-health-failover-20261219`（`5af4f8b`）语义合入 `beta`（`02131b5`），仅冲突 `cmd/acp-remote/migrate.go` 与 `cmd/acp-remote/migrate_preserve_source.go`；已按下列语义逐块解决。failover 双变量语义（`STABLE_MODEL` 绑不改、`TEMP_MODEL` 观察 PASS+quota 才入链、双连续/单确认阈值、half-open chat+tool 双 200、禁入族等）与 beta 的迁移/保留语义同时保留并通过目标包测试及真实运行冒烟。

## 冲突逐块解决与语义依据

1. `cmd/acp-remote/migrate.go` 冲突 1（`migrateSessionRound` no-alt 处理，约 L974）：
   - 保留 beta 的 `if why != "" { noAlt = why }`：ledger 边界越过 deadline 时 `why` 可能为空，不能覆盖最后一次具体 no-alt 原因，终局 blocked 仍报 `no_alternative_lease` 而不是泛化的 `budget_exhausted`（beta `13388fc` 语义）。
   - 同时采用 failover 分支的 `now := r.migrationNow()` 可注入时钟与 `if r.ctx.Err() != nil { break }`，并保留 `noAltCooldownUnwaitable(why)` 对旧冷却终局语义的直接收场（`冷却等不起`/`冷却没有随等待缩短`，不含英文 `cooldown`，避免误伤失败冷却路由文案）。
2. `cmd/acp-remote/migrate.go` 冲突 2（exhausted 报文与事件，约 L1263）：
   - 采用 failover 分支的 `nowDone := r.migrationNow()`、`recoverable := nowDone.Before(deadline)`、`deadline.Sub(start).Round(time.Second)`、`doneElapsed`/`doneLedger` 及事件格式，保留 suspend/心跳改造后的耗时与 ledger 原文。
   - 结果码采用 beta 的 `exhaustedCode(noAlt)`，与 beta 的结构化 blocked/decision 输出分类一致；不改变 `recoverable` 终局判据。
3. `cmd/acp-remote/migrate_preserve_source.go` 冲突 1（`isoExec` 事件输出，约 L129）：
   - 保留 beta 的 `func(ev client.Event) { out.WriteString(isoEventText(ev.D)) }`：真实 executor 的 Exec 事件 `D` 为协议 base64，`isoEventText` 负责解码；beta 回归 `TestIsoExecDecodesRealProtocolBase64` 依赖此路径。
4. `cmd/acp-remote/migrate_preserve_source.go` 冲突 2（isolation 发现脚本，约 L381）：
   - 采用 failover 分支集中常量 `isolationDiscoveryScript` 与 `/bin/sh -c <script> sh` 调用方式（`harvestIsolation` 与周期远端口令/会话快照共享同一脚本，避免两份漂移）。
   - 在 beta 的发现 glob 基础上补齐 `/work/*`：`seen=":"; for d in /tmp/lane-* /work/lane-* /work/bridge-* /work/*-* /work/*; do`，保留 beta 的 `isoSectionGitDir`/worktree 识别逻辑。
5. 自动合并但已复核的语义：
   - `migrationNoAltBackoff` 采用 failover 分支「默认 15s 起翻倍封顶 60s，测试小 recheck 按比例收缩且至少 100ms」；这是 suspend 心跳/等待预算配套改动（beta 侧相对 merge-base 未改此函数），不覆盖 beta 独有逻辑。
   - `migrate_preserve.go` 中新的 `execEventText` 与 `session_git_snapshot.go` 用于通用 exec 快照；`migrate_preserve_source.go` 的隔离执行保留 beta `isoEventText`，两条协议解码路径各自保持原有语义。
   - failover 双变量单测与本地假上游冒烟全部通过，`STABLE_MODEL` 绑定不变、`TEMP_MODEL` 观察门槛/失败重置、401/402 单确认与 429/503 双连续、volume 禁付费兜底均保留。

## 验证（合入冲突解决后的工作树，与提交 `31c3ed1` 内容一致）

### Go 构建与测试

命令与逐字结果：

```bash
cd /tmp/lane-chbeta-0303
go build -o /tmp/lane-chbeta-0303/build/bridge ./cmd/bridge
go build -o /tmp/lane-chbeta-0303/build/acp-remote ./cmd/acp-remote
go test -count=1 ./internal/channelhealth
go test -timeout 240s -count=1 ./cmd/acp-remote
go test -count=1 ./cmd/bridge
```

```text
ok  	github.com/stickland1101/bridge/internal/channelhealth	0.961s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	93.029s
ok  	github.com/stickland1101/bridge/cmd/bridge	43.418s
```

（`/tmp/lane-chbeta-0303/build/bridge`、`acp-remote` 两个真实二进制均构建成功；未跑全仓 `go test ./...`。）

### 冒烟 1：channel-health failover 假上游（双变量/转移阈值/half-open）

模块：`cmd/bridge` channel-health CLI + `internal/channelhealth` + 本地 `127.0.0.1` 假上游（`test/channel_health_fake_upstream.py`，无真实上游/无真实密钥）。

确切命令：

```bash
cd /tmp/lane-chbeta-0303
bash test/channel_health_smoke.sh /tmp/lane-chbeta-0303/build/bridge > /tmp/lane-chbeta-artifacts-0303/smoke-channel.log 2>&1
echo $?
```

逐字结果（stdout 断言摘要，完整输出已脱敏仅保留断言行；exit code `0`）：

```text
SMOKE ASSERT OK: missing state no_data + usage policy
SMOKE ASSERT OK: probe ok chat+tool observed PASS
SMOKE ASSERT OK: decide finalized primary + chain + usage
SMOKE ASSERT OK: first probe: 401/402 open 6h; single 429/503 counts only
SMOKE ASSERT OK: second probe: 429/503 open at failures=2 with exponential 10s cooldown
SMOKE ASSERT OK: open transition events recorded
SMOKE ASSERT OK: P0 subq open/TEMP unobserved/openrouter open => gemini-lite degraded alert
SMOKE ASSERT OK: timeout classification + count only
SMOKE ASSERT OK: second timeout opens
SMOKE ASSERT OK: inside cooldown skipped zero requests
SMOKE ASSERT OK: half-open recovers only after chat+tool double-200
SMOKE ASSERT OK: half-open transition events include open->half_open->closed probe_ok
SMOKE ASSERT OK: TEMP failure resets observation quota while counting
SMOKE ASSERT OK: TEMP failed => normal falls back to subq
SMOKE ASSERT OK: TEMP unresolved no_data, subq open, STABLE observed
SMOKE ASSERT OK: fallback STABLE_MODEL binding unchanged; volume suppresses paid
SMOKE ASSERT OK: forbidden deepseek-v4.1-flash-1214 rejected
SMOKE ASSERT OK: forbidden gpt rejected
SMOKE ASSERT OK: forbidden apimoor rejected
SMOKE ASSERT OK: status JSON freshness + usage
SMOKE ASSERT OK: no secret or raw body leaked; all v2 smoke checks passed
```

验证模块：双变量 failover 语义、配置校验、事件、状态 JSON、密钥/原文不落盘；最终 `rc=0`。

### 冒烟 2：`acp-remote` 真实二进制关键启动/预检路径

模块：`cmd/acp-remote`（真实构建的二进制 `/tmp/lane-chbeta-0303/build/acp-remote`，非单测进程内函数）。

确切命令（临时目录 `$T` 内执行；trace/临时路径为本地假数据，无真实 token）：

```bash
B=/tmp/lane-chbeta-0303/build/acp-remote
T=$(mktemp -d /tmp/lane-chbeta-0303/acpbin.XXXXXX)
mkdir -p "$T/home" "$T/work"; printf '{"backends":[]}\n' > "$T/backends.json"

# 1) 配置加载失败
HOME="$T/home" BRIDGE_SESSIONS_FILE=0 "$B" -config "$T/missing.json" -adapter /bin/true \
  -cwd "$T/work" -tasks "$T/tasks1.jsonl" -settings '' -env-from '' -env '' \
  -sync none -mcp-tunnel=false -ensure=false -no-local-fallback </dev/null

# 2) capability-only 环境非法
HOME="$T/home" BRIDGE_SESSIONS_FILE=0 BRIDGE_CRED_CAPABILITY_ONLY=bad "$B" \
  -config "$T/backends.json" -adapter /bin/true -cwd "$T/work" \
  -tasks "$T/tasks3.jsonl" -settings '' -env-from '' -env '' \
  -sync none -mcp-tunnel=false -ensure=false -no-local-fallback </dev/null

# 3) 空后端配置、关闭延迟绑定、明确 wait=0：无可用后端终局并落任务账本
HOME="$T/home" BRIDGE_SESSIONS_FILE=0 BRIDGE_DISPATCH_DEFER=off "$B" \
  -config "$T/backends.json" -adapter /bin/true -cwd "$T/work" \
  -tasks "$T/tasks2b.jsonl" -settings '' -env-from '' -env '' \
  -sync none -mcp-tunnel=false -ensure=false -no-local-fallback -wait 0 </dev/null
```

逐字结果（stderr/stdout 合并；临时路径已替换为 `$T`，其余原文）：

```text
# case1 exit=1
[dispatch-decision] 2026-12-18T19:29:36Z trace=0440f9b7 stage=spawn outcome=fail error_code=config_load_failed backend=spawn exit=1 err=加载配置 $T/missing.json: open $T/missing.json: no such file or directory
[acp-remote] SPAWN-GATE-FAIL trace=0440f9b7 error_code=config_load_failed exit=1 err=加载配置 $T/missing.json: open $T/missing.json: no such file or directory
acp-remote: 加载配置 $T/missing.json: open $T/missing.json: no such file or directory

# case3 exit=1
[dispatch-decision] 2026-12-18T19:29:51Z trace=86c6927f stage=spawn outcome=fail error_code=capability_only_invalid backend=spawn exit=1 err=BRIDGE_CRED_CAPABILITY_ONLY: want on/off (got "bad")
[acp-remote] SPAWN-GATE-FAIL trace=86c6927f error_code=capability_only_invalid exit=1 err=BRIDGE_CRED_CAPABILITY_ONLY: want on/off (got "bad")
acp-remote: BRIDGE_CRED_CAPABILITY_ONLY: want on/off (got "bad")

# case2(no backend) exit=1
[acp-remote] DISPATCH-DECISION trace=8c107848 decision=no_candidate backend=- tier=- reason="no_admissible_candidate" rejected="" overflow_state=none overflow_failures=0/2 overflow_evidence=-
[turn-retry] 2026-12-18T19:30:01Z trace=8c107848 TURN-RETRY-CONFIG attempts=3 base=2m0s max=8m0s
[dispatch-decision] 2026-12-18T19:30:01Z trace=8c107848 stage=spawn outcome=fail error_code=no_available_backend reason=
[acp-remote] trace=8c107848 SESSION-END error_code=no_available_backend exit=1 stderr=
acp-remote: 无可用远端后端：（trace=8c107848）
```

落盘核对原文（截取）：

```text
$ wc -l "$T/tasks1.jsonl" "$T/tasks2b.jsonl" "$T/tasks3.jsonl"
   1 $T/tasks1.jsonl
   2 $T/tasks2b.jsonl
   1 $T/tasks3.jsonl
```

```json
{"phase":"end","trace":"8c107848","kind":"acp","agent":"pi","cwd":"$T/work","adapter":"true","est_mb":200,"started_at":1797622201631,"ended_at":1797622201632,"exit_code":1,"error":"无可用远端后端：（trace=8c107848）","error_code":"no_available_backend"}
```

说明：迁移/preserve 细路径（isolation 发现、ISO base64 事件、no-alt 挂起/心跳、cooldown 等）由 `go test -count=1 ./cmd/acp-remote` 的真实协议测试覆盖；上述二进制冒烟覆盖配置加载、capability 校验、dispatch 预检、结构化 decision/END 与任务账本落盘。未连接真实远端，未消费真实额度。

## 新问题 section

无未解决阻塞。以下为本任务明确要求记录的两项旁路核查与观察：

1. **`d0f0321` 与任务簿 `6141fcf` 不一致（已核查，report-only，不合并）**：
   - 拉全所有远端分支后两对象均可解析；`git ls-remote` 原文：

     ```text
     d0f032158c15bbd77d0ae9bdceec2e5a6fa88b08	refs/heads/fix/cred-install-rewrite-20261218
     6141fcfe9ceecf8d6e52dd627101a47bc05319e2	refs/heads/fix/cred-install-rewrite-rebase2-20261218
     ```

   - `git merge-base --is-ancestor d0f0321 origin/beta` → `rc=1`（**不是** beta 祖先）。
   - `git merge-base --is-ancestor 6141fcf origin/beta` → `rc=0`（是 beta 祖先）。
   - 二者互不为祖先（双向 `merge-base --is-ancestor` 均 `rc=1`），共同祖先 `4ec3e6c6664f16a31b03c3b2249497ad9ffeaed8`；`patch-id` 不同（`7747595c...` vs `e85379d6...`）。
   - 两者都是 docs-only 提交：`d0f0321` 新增 `reports/cred-install-rewrite-20261218.md`（+151）；`6141fcf` 新增 `reports/cred-install-rewrite-rebase2-20261218.md`（+132），主体为 `docs(cred): settle semantic rebase2 onto beta fresh head 20261218`。
   - 结论：任务簿记录的 `d0f0321` 与实际进入 beta 的 `6141fcf` 不是同一提交/同一分支；beta 实际含 `6141fcf`、不含 `d0f0321`（rebase2 替换关系），仅报告不改动。

2. **删除源分支 `channel-health` 尝试记录（不重试/不绕过）**：
   - 尝试命令：`git push origin --delete channel-health`
   - `rc=1`，原文：

     ```text
     error: unable to delete 'channel-health': remote ref does not exist
     error: failed to push some refs to 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git'
     ```

   - 结论：远端不存在 `refs/heads/channel-health`（非 403 权限拒绝）；未重试。

3. **旁路观察**：任务期间远端 `refs/heads/main` 已由 `3300bdce...` 前进到 `7d80b3e0...`（`Merge pull request #38 ...`），本任务未触碰 main/beta；目标只推本集成分支（及按任务验证后的 beta），不推 main。

## 交付与推送核验

- 本分支：`fix/channel-health-beta-integrate-20261219`，包含合并提交 `31c3ed1` 与本报告提交。
- 推送后 `git ls-remote` 新 head 及 beta 指向见本 lane 最终结算消息中的逐字输出；不修改 main，不部署、不重启服务。

CHANNEL-HEALTH-BETA-INTEGRATE-DONE
