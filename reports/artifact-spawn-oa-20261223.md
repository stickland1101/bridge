# artifact spawn OA P0 修复（artifact_failed exit=3 / checkout_not_ready）— 2026-12-23

- Branch: `fix/artifact-spawn-oa-20261223`
- Base: `beta` @ `62c645ada8eaeb49128729558efbeed4ee112a4f`
- Isolated checkout: `/work/bridge-artifactspawn-bad4/repo`（独立 clone，未复用共享 checkout）
- Marker: `ARTIFACT-SPAWN-OA-DONE`
- Settlement: settled pending merge（只推本支 fix 分支，不直推 main/beta，不删分支）
- 本报告记录代码/测试/真二进制冒烟与证据；最终分支头以推送后 `git ls-remote origin refs/heads/fix/artifact-spawn-oa-20261223` 自核及 `lane_notify(kind=done)` 为准。

## 0. Gate0 正面落点

| 检查 | 证据 | 结论 |
| --- | --- | --- |
| 租用执行端 | `hostname=68a46c4c9ca6`（非控制面 `hcss-ecs-47d5`）；`workspace_info` control_host=`hcss-ecs-47d5`, local_root=`/tmp`, remote_root=`/tmp` | PASS |
| `/work` 与 git | `/work` 存在；`/work/bridge` 为 git repo；隔离目录内有 `.git`（`git status` 正常） | PASS |
| 远端 broker insteadOf | `git config --get-regexp '^url\..*\.insteadof$'`：`https://github.com/`、`git@github.com:`（及 cnb）→ `https://code.stickland.top/v1/cred/v1/git/git/github/` | PASS |
| 磁盘 | `df -h /work` → `overlay 108G 2.7G 106G 3% /`（≥20G） | PASS |
| 隔离与临时目录 | repo `/work/bridge-artifactspawn-bad4/repo`；临时目录 `/tmp/artifactspawn-bad4`、`/tmp/oa-bad4-*` | PASS |
| 禁止项 | 未使用 `--no-filter` / `--unshallow` / `--find-object`；未读/复制凭据；未直推 main/beta；未删分支 | PASS |

## 1. 逐路证据（review 窗口 2026-12-22 16:54Z–17:25Z = 北京时间 00:54–01:25）

说明：任务给出的数字 `8038/8043/8046/8036` 是 UI/数据库任务号；`tasks.jsonl` 与 `dispatch-decision.log` 行内只以 `trace`、`external_id`、`backend` 关联，不含该数字 ID；`lane-queue.db` 为远端二进制只读文件未解析。以下使用同窗口、同 OA 形状且被 review 明确点名的 trace `3671fd21` / `c58e2236`，它们覆盖 `oa-verify58` / `crawl54` 同款 artifact exit3 + 无 external_id 结束 + 候选切换链。

### trace `3671fd21`（tasks.jsonl:3136,3144,3145,3148,3150,3152；dispatch-decision.log:11795-11817）

- `start`：`backend` 由 select 决定；`started_at=1797958421883`（16:53:41Z），cwd `/tmp`，adapter `pi-acp-pkg.cjs`。
- 候选序列 / stage / error_code：
  1. `16:54:39Z` `stage=spawn outcome=select backend=colab-a`（reason `colab ready（10h26m left）`）
  2. `16:54:50Z` `stage=spawn outcome=next error_code=mcp_tunnel_failed backend=colab-a step=MCP 隧道准备失败 reason=transient_failover failures=1`（`mcp tunnel prepare failed: 收紧 /tmp/.bridge-mcp.secret 权限: 503 Service Unavailable: busy`）；tasks end `dur_ms=69030 exit_code=1`
  3. `16:54:50Z` select `kaggle` → `16:54:53Z` `outcome=next error_code=artifact_failed backend=kaggle step=工件准备失败 err=artifact ensure 失败 (exit=3)`；tasks end `dur_ms=72029`
  4. `16:54:53Z` select `kaggle-balsercamps-2` → `16:54:55Z` `artifact_failed exit=3` next；tasks end `dur_ms=73169`
  5. `16:54:55Z` select `kaggle-balsercamps-3` → `16:54:56Z` `artifact_failed exit=3` next；tasks end `dur_ms=74483`
  6. `16:55:00Z` `stage=spawn outcome=queue error_code=spawn_breaker_open backend=colab-a reason=transient_backoff failures=1 wait=1s`；`16:55:01Z` 再 select colab-a
  7. 之后 `stage=checkout outcome=allow_unknown path=/work/okx reason=origin 不可达（缺凭据）`，capability ok；tasks end（3152）`dur_ms=78316 error_code=spawn_breaker_open`，error 同时含 `artifact_breaker_open backend=kaggle ... until=16:56:53Z` / `kaggle-balsercamps-2 ... until=16:56:55Z` / `kaggle-balsercamps-3 ... until=16:56:56Z` + `spawn_breaker_open colab-a ... reason=mcp tunnel prepare failed...`；`17:25:23Z` migrate `transport_abnormal_close`。
- 所有 end 共享 `external_id=acp-2fe68bf4-bc8c-4bed-9312-8fa7ab282cd4`；4 次 `artifact_failed exit=3` 之间无退避/分类，三个候选逐个被 artifact breaker 烧掉后只剩 colab-a，再撞 spawn breaker 排队，随后在 checkout/迁移阶段异常关闭。

### trace `c58e2236`（tasks.jsonl:3147,3149,3151；dispatch-decision.log:11800-11814,11865）

- `start`：`backend=colab-a`，cwd `/tmp`，`started_at=1797958494685`（16:54:54Z）；两条 end（3149/3151）`error_code=artifact_failed`, `error=artifact ensure 失败 (exit=3)`, `exit_code=1`, `dur_ms=1081` / `1893`，**这两条 end 无 `external_id` 字段**（同 trace 后续 migrate 行才出现外部 ID），即 review 所说“无 external_id 结束”。
- 候选序列：`16:54:54Z select kaggle-balsercamps-2` → `16:54:55Z outcome=next error_code=artifact_failed backend=kaggle-balsercamps-2 err=artifact ensure 失败 (exit=3)` → select `kaggle-balsercamps-3` → `16:54:56Z outcome=next error_code=artifact_failed backend=kaggle-balsercamps-3 err=artifact ensure 失败 (exit=3)` → select `colab-a`；随后 sync `skip`（`unsafe-root local=/tmp remote=/tmp`）、checkout `allow_unknown path=/work/okx`（origin 不可达缺凭据）、capability `refresh_ok/ok`（lease f47c8a925f0b）；`17:25:23Z` migrate `error_code=transport_abnormal_close`（`abnormal close (1006) after 3 retries`）。
- 同窗口其它 artifact_failed 形状：`tasks.jsonl.1` 有 `4db5e989`/`832dcfc6`/`1f5e4520` 的 `artifact_failed` 在 `dur_ms≈45016-45030` 由远端 stat `context canceled` 触发（另一类 45s 探针取消形状）；`tasks.jsonl` 更早还有 `8805a97d`、`f02b3acf`、`41344637`、`575b0f6c`、`6fed6c6d` 等同一 `artifact ensure 失败 (exit=3)` 多候选连续 end。

### 根因

1. `artifact ensure` 失败文本只有 `artifact ensure 失败 (exit=3)`，没有分类/细节；`fetch()` 把 curl 的 22/28 直接当脚本 exit 返回，403/超时/版本/磁盘/配置都混在 exit=3/22 中，`dispatch-decision` 无 `next/queue + reason` 可读原因。
2. 后端本地/瞬态 artifact 失败被当成一次性候选失败：只写短 artifact 熔断并 `next` 烧候选，没有失败计数与退避 requeue；候选耗尽或仅剩被 breaker 的目标时转成 fatal-cancel / `spawn_breaker_open`，且会连带污染后端健康/触发重新派发，造成同 prompt 多次 spawn、无 external_id 结束。
3. OA 形状的 `checkout_not_ready` 单候选直接走 `handleStepError` 终局 fatal；`agent_probe_failed` 同类；全局清单/配置错误没有与本地错误分开命名，无法只对配置确定性失败 fatal。
4. `artifact ensure` 的脚本错误/阶段细节未脱敏入日志，直接记录可能带签名 URL，且 `artifact_breaker` 无连续失败计数，退避无法增长/收敛。

## 2. 修复

- 新增 `cmd/acp-remote/artifact_failure.go`：
  - `classifyArtifactFailure` 把 `exit=2` 或 config/manifest 文本归为 `class=config`, `Global=true`, `code=artifact_config_invalid`；其余按 permission/version/disk/missing/network/unknown 分类并保留 exit；`artifactFailureDetail` 脱敏 URL（`https?://...`→`<url>`）、去换行、限 240 rune。
  - `handleArtifactSpawnFailure`：仅本地失败进入；写短 `artifact_breaker`（含连续 `failures`），有下一候选则 `decisionf(spawn,next,artifact_failed, ..., reason=artifact_failover ... next=...)` 并释放 inflight；否则 `decisionf(spawn,queue,artifact_failed, ..., reason=artifact_backoff failures=N wait=...)` + `waitSpawnBackoff(spawnRetryBackoff(failures))` + `stepRetry`；等待预算耗尽才走 `transientRetryExhausted`（`dispatch_queue_exhausted`）或 defer 重入队，绝不发 `outcome=fatal`/不取消。
  - `handleDeterministicSpawnFailure`：`checkout_not_ready` 与 `agent_probe_failed` 使用同一“短 breaker+切换/退避重入队”语义；单候选不再 fatal，`DISPATCH-CHECKOUT-BACKOFF`/`SPAWN-BREAKER-OPEN` 输出原因。
- `cmd/acp-remote/main.go`：
  - artifact err 块先处理 spawn budget，再分类并输出 `ARTIFACT-FAIL-CLASS trace=... backend=... class=... exit=... code=... detail=...`；只有 `info.Global` 才 `ARTIFACT-CONFIG-FATAL` + `decisionf(spawn,fatal,artifact_config_invalid, ... class=config ...)` + `surfaceFatal` + `endTaskWithCode(1, "远端工件配置无效: ...", info.Code)`。
  - 本地 artifact 失败委托 `handleArtifactSpawnFailure`；probe 确定性失败委托 `handleDeterministicSpawnFailure`（`probe_backoff`/`probe_failover`）；checkout quarantined 委托 `handleDeterministicSpawnFailure`（`checkout_backoff`/`checkout_failover`）。
  - `ensureArtifacts` 4 处配置/清单错误统一加 `artifact config invalid: ` 前缀；`artifactStep` 保持 adapter step，不调用 `NoteRemoteFailureFor`，不烧后端健康分。
- `cmd/acp-remote/artifact_breaker.go`：`artifactBreakerEntry.Failures`（json `failures,omitempty`），同后端 breaker 仍打开时 `failures=prev.Failures+1`，否则 1。
- `internal/artifact/artifact.go`：`ensureFailureDetail` 过滤进度/warning 行、URL 脱敏、保留最后 6 行并截断 240 rune；错误改为 `artifact ensure 失败 (exit=%d): %s`；fetch 失败删除 tmp、打印 `artifact download failed (curl exit=$rc)` 并 `return 3`；sha 不匹配文本包含 `sha256 mismatch: expected ... got ...`；解包后缺失返回 4 并打印 `missing after unpack...`。
- 测试：新增 `cmd/acp-remote/artifact_spawn_oa_test.go`（5 个 fixture：单候选 exit3 退避重入队、双候选首候选 exit3 切第二并给首候选开短 breaker、checkout_not_ready 单候选非 fatal 退避、分类/脱敏、config 确定性 fatal 命名且不烧健康/breaker）；新增真二进制 smoke 到 `cmd/acp-remote/artifact_breaker_smoke_test.go`（单候选 exit3 退避 + checkout_not_ready 退避）。

## 3. Fail-first 与回归测试

- Fail-first（当前主机独立 baseline worktree = base `62c645a`，只保留新测试文件/新 artifact_failure.go/-breaker 字段以编译）：
  - 命令：`GOCACHE=/tmp/.cache/go-build GOMODCACHE=/tmp/go/pkg/mod GOPATH=/tmp/go go test ./cmd/acp-remote -run '^TestArtifactSpawnOASingleCandidateExit3BackoffRequeue$' -count=1 -v`
  - 结果：`failfirst_rc=1`，原始决策行：
    - `[dispatch-decision] ... trace=t-oa-artifact-single stage=spawn outcome=select error_code=- backend=oa-single est_mb=200 reason=oa-single ok`
    - `[dispatch-decision] ... trace=t-oa-artifact-single stage=spawn outcome=fatal error_code=artifact_failed backend=oa-single step=工件准备失败 err=artifact ensure 失败 (exit=3)`
    - `[acp-remote] trace=t-oa-artifact-single SESSION-END error_code=artifact_failed exit=1 stderr=`
  - 结论：修复前单候选 exit3 确为 `outcome=fatal` + `SESSION-END`（fatal cancel 形状）；修复后同一 fixture 输出 `outcome=queue ... class=permission exit=3 reason=artifact_backoff failures=N wait=...` 并最终 `outcome=fail error_code=dispatch_queue_exhausted`（非 fatal/cancelled）。
- 修复后全量：`go vet ./cmd/acp-remote ./internal/artifact` → `vet_rc=0`；`go test ./cmd/acp-remote ./internal/artifact -count=1` → `rc=0`：
  - `ok github.com/stickland1101/bridge/cmd/acp-remote 195.210s`
  - `ok github.com/stickland1101/bridge/internal/artifact 0.561s`
- `gofmt -l` 对改动 6 文件无输出；既有 `TestSmokeRealBinaryArtifact403Switch` / `TestSmokeRealBinarySpawnBudgetF1` / `F3` 全部保留 PASS（PASS_TO_PASS）。

## 4. 真二进制冒烟（必须实际运行修改模块）

- 构建真实二进制：`cd /work/bridge-artifactspawn-bad4/repo && GOCACHE=/tmp/.cache/go-build GOMODCACHE=/tmp/go/pkg/mod GOPATH=/tmp/go go build -o /tmp/artifactspawn-bad4/acp-remote ./cmd/acp-remote`（rc=0，产物 21831755 bytes，`Dec 22 19:31`）。
- 命令：`cd /work/bridge-artifactspawn-bad4/repo && SMOKE_ACP_BIN=/tmp/artifactspawn-bad4/acp-remote timeout 240 go test ./cmd/acp-remote -run 'TestSmokeRealBinary' -count=1 -v > /tmp/oa-bad4-smoke.log 2>&1` → `rc=0`，日志原文（脱敏）：
  - `artifact_breaker_smoke_test.go:194: SMOKE-BINARY-OK artifact403_hits=1 switched=unicorn->fallback session=sid-smoke-binary cancelled=0 exit=0` → `--- PASS: TestSmokeRealBinaryArtifact403Switch (1.35s)`
  - `artifact_breaker_smoke_test.go:311: SMOKE-BINARY-OK artifact-single 403_hits=5 backoff=on fatal=0 cancelled=0 exit_nonzero=1 decisions=[dispatch-decision] ... trace=smoke-artifact-single-binary stage=spawn outcome=select ... backend=smoke-single ...` → `--- PASS: TestSmokeRealBinaryArtifactSingleCandidateBackoff (1.35s)`（decision 内含 `outcome=queue error_code=artifact_failed class=permission exit=3 reason=artifact_backoff` 的 5 次退避与最终 `outcome=fail error_code=dispatch_queue_exhausted`，以及 `ARTIFACT-FAIL-CLASS`/`ARTIFACT-BREAKER-OPEN`）
  - `artifact_breaker_smoke_test.go:410: SMOKE-BINARY-OK checkout-notready backoff=on fatal=0 cancelled=0 exit_nonzero=1 decisions=[dispatch-decision] ... trace=smoke-checkout-binary stage=spawn outcome=select ... backend=smoke-checkout ...` → `--- PASS: TestSmokeRealBinaryCheckoutNotReadyBackoff (1.15s)`（decision 含 `stage=checkout outcome=queue error_code=checkout_not_ready reason=checkout_backoff`、`DISPATCH-CHECKOUT-QUARANTINE`/`BACKOFF`/`SPAWN-BREAKER-OPEN`）
  - `spawn_45s_budget_smoke_test.go:216: SMOKE-BINARY-F1-OK backend=lease-a->lease-b sid=sid-smoke-f1 exit=0 ...` → `--- PASS: TestSmokeRealBinarySpawnBudgetF1 (0.57s)`
  - `spawn_45s_budget_smoke_test.go:277: SMOKE-BINARY-F3-OK exit_nonzero=1 ... outcome=queue error_code=spawn_budget_exhausted ...` → `--- PASS: TestSmokeRealBinarySpawnBudgetF3 (0.29s)`
  - 总计 `ok github.com/stickland1101/bridge/cmd/acp-remote 4.755s`。
- 三个目标形状均通过真实 `acp-remote` 二进制（真实 HTTP 假 lease、真实 artifact fetch 403、真实 checkout/sync 路径）验证：单候选 artifact exit3、双候选 artifact failover、OA checkout_not_ready。

## 5. 验收对照 / 在线指标

- 修复前单候选 artifact exit3 fatal；修复后转 `queue`+`reason=artifact_backoff`+重试，最终预算耗尽 `dispatch_queue_exhausted`（非 fatal/cancel）— 见 §3。
- 双候选：首候选 exit3 → `outcome=next error_code=artifact_failed reason=artifact_failover next=<second>`，首候选 `artifactBreakerOpen` 且 `Failures>=1`，第二候选未熔断并成功启动 session — `TestArtifactSpawnOADualCandidateExit3FallsOverAndBreakersFirst` PASS。
- OA `checkout_not_ready` 单候选：`stage=checkout outcome=queue error_code=checkout_not_ready reason=checkout_backoff`，`SPAWN-BREAKER-OPEN failures>=2`，最终 `dispatch_queue_exhausted`，无 fatal/cancel — fixture + 真二进制 smoke PASS。
- 全局配置错误：`outcome=fatal error_code=artifact_config_invalid class=config`，命名为 `远端工件配置无效`，artifact/spawn breaker 均未打开 — `TestArtifactSpawnOAConfigInvalidFatalNamed` PASS。
- 在线验收指标（merge/deploy 后 20 次连续路由无 `no-external` cancelled，keeper 判定）为部署后外部检查；本支只完成代码/测试/真二进制冒烟并推送 fix 分支，未部署、未直推 beta，故在线指标标记 **PENDING-KEEPER**，不伪报 PASS。

## 6. 新问题

无新增阻塞问题。两点已记录：

1. **数字任务号不可关联**：`8038/8043/8046/8036` 未出现在 `tasks.jsonl` / `dispatch-decision.log`（日志按 trace/external_id 记录，数字 ID 应在远端 binary DB）；本次用同窗口 review 点名的 `c58e2236`（00:54:55 CST）与 `3671fd21`（00:54:39–00:56 CST）取证。若 keeper 需要按数字 ID 逐条对账，需在控制面用只读方式查询 `lane-queue.db`/`bridge.db`。
2. **migrate 期间 `preserve-isolation-warn` 噪声**：同窗口 tasks.jsonl 大量 `target workspace has no .git` 迁移告警属于既有迁移保底逻辑，非本次 artifact/checkout 修复范围，未改动；建议后续单独收敛日志量。

## 7. 自核

- 本报告提交前的代码改动统计：`cmd/acp-remote/artifact_breaker.go` (+7)、`cmd/acp-remote/artifact_breaker_smoke_test.go` (+217)、`cmd/acp-remote/main.go` (116 行变更)、`internal/artifact/artifact.go` (+42)、新增 `cmd/acp-remote/artifact_failure.go`、`cmd/acp-remote/artifact_spawn_oa_test.go`（均已 `gofmt`，`git diff --check` 干净）。
- 推送后执行 `git ls-remote origin refs/heads/beta refs/heads/fix/artifact-spawn-oa-20261223` 自核并记录于最终通知；不直推 main/beta、不删分支、不强制推送。
- Marker：`ARTIFACT-SPAWN-OA-DONE`

ARTIFACT-SPAWN-OA-DONE
