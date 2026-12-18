# cred / relay 冲突语义 rebase 到 beta — 结算报告（2026-12-18）

- 任务分支：`fix/cred-relay-rebase-beta-20261218`（兼作合并结果 + 本报告注记分支）
- 目标标记：`CRED-RELAY-REBASE-BETA-DONE`
- 最终基线：`origin/beta = ac03908aaf0c8315964d61d71a2e065d75c83a78`（执行期间 beta 两次前进：任务书 `389ddac` → 实测 `90487ab` → `ac03908`；最终两支均已再次 rebase 到 `ac03908`）
- 源分支（远端原头保持不变，见 §2）：
  - `fix/cred-install-rewrite-20261218 @ d0f032158c15bbd77d0ae9bdceec2e5a6fa88b08`
  - `fix/relay-entrypoint-perm-test-20261218 @ 1849a41c79efbf044290d749ae122c7a3d438933`

## 1. Gate0 / 隔离与环境

- hostname `f7bde5955077`，`/work/bridge` 正面核对为完整 git checkout（非仅凭 12 位 hex 主机名判断）；`/work` 存在；`df -h` 可用约 107G。
- 隔离目录：`/work/bridge-lane-credrelay-d108`；临时产物 `/tmp/lane-credrelay-d108`；未使用共享 checkout。
- 克隆前已核对 `git config --get-regexp insteadof|credential.helper`，远端经 capability broker rewrite（不记录凭据值）；未匿名克隆私仓；未使用 `--no-filter/--unshallow/--find-object`；仅 `--filter=blob:none --depth=80`。

## 2. 推送结果（原分支不可 force，按“本分支注记”落新分支）

broker 明确禁止 non-fast-forward/强推（见 `docs/cred-broker-stage5-20261214.md`、`internal/credbroker/refallow_feat_test.go`）。实测对原分支 `--force-with-lease` 返回 `HTTP 403`，因此**未改写远端原分支头**，改为推送 rebased 新分支与任务集成分支（均为新建 ref，普通 push 成功）：

| 远端分支 | 头 commit | 说明 |
|---|---|---|
| `fix/cred-install-rewrite-20261218-rebased-beta` | `63ce06c1d0ad9c8840d0f237233ed4bbaea205a5` | cred 支 rebase 到 `ac03908` |
| `fix/relay-entrypoint-perm-test-20261218-rebased-beta` | `5287380ac7f8b1e2c51e4110edbe1f84b3b7c993` | relay 支 rebase 到 `ac03908` |
| `fix/cred-relay-rebase-beta-20261218` | `ad523d042ce41f21c5f8e3433c9da197b40b63c3`（报告提交前；随后快进追加本报告） | 两支结果集成 + 报告注记 |
| `fix/cred-install-rewrite-20261218`（原） | `d0f03215…`（未动） | broker 拒绝强推，保留原头 |
| `fix/relay-entrypoint-perm-test-20261218`（原） | `1849a41c…`（未动） | broker 拒绝强推，保留原头 |

两支新分支均满足 `git merge-base --is-ancestor origin/beta HEAD`（以 `ac03908` 为祖先）。未推 `main`/`beta`。

### Commit 映射

- cred 支（`fix/cred-install-rewrite-20261218`）：
  - `688dd266` `fix(sched): expire stale checkout quarantine with read-only reprobe` → `2bf877c`
  - `4bd8e33d` `fix(acp-remote): wait for no-alt migration and surface structured blocked` → `ab529c4`
  - `2d66905e` `fix(cred): install broker insteadOf rewrite without BRIDGE_CRED_URL` → `e5d7c4b`
  - `d0f03215` `docs(cred): settlement report` → `63ce06c`
- relay 支（`fix/relay-entrypoint-perm-test-20261218`）：
  - 公共两提交重放为 `52c7304`（sched 复探）与 `bb7221e`（acp-remote no-alt/blocked）
  - `1849a41c` `test(relay): make foreign-uid permission checks independent of TMPDIR` → `5287380`
- 任务集成支 `fix/cred-relay-rebase-beta-20261218`：`2bf877c → ab529c4 → e5d7c4b → 63ce06c → ad523d0`（relay 测试补丁）→ 本报告提交。

## 3. 冲突裁决（语义 rebase）

首次 rebase 到 `90487ab` 时四处文件冲突，均按语义融合；随后 beta 前进到 `ac03908`（仅 dash 文件变化），二次 rebase 零冲突。

1. `internal/sched/colab.go`
   - `DefaultCheckoutQuarantineTTL = CheckoutQuarantineTTL`（30m，与 beta 新语义一致）。
   - `ColabHealth`/`CheckoutQuarantineRecord` 顶层镜像保留 `CheckedAt` / `CheckoutCheckedAt` 与 legacy alias；写入/清除同步维护 per-(instance,repo) 列表与顶层镜像。
2. `internal/sched/checkout.go`
   - 新增 `quarantineRecordExpiresAt`、`CheckoutQuarantineExpired`、`ExpiredCheckoutQuarantineFor`。
   - `ActiveCheckoutQuarantine` 对已过 TTL 的记录 `continue`，不再永久阻断准入；未到期仍按 instance+repo 隔离。
   - 新增 `RenewCheckoutQuarantine[For]`：只滚动 `ExpiresAt`/`CheckedAt`，保留 reason/path/since，绝不触碰 cooldown/连续失败计数。
3. `cmd/acp-remote/main.go`
   - `ensureCheckoutReadyFor` 保留 beta 的 instance-scoped 阻断，并接入 `expiredReprobe`（`ExpiredCheckoutQuarantineFor`）。
   - 放置门只读复探：origin 可达时 `clearCheckoutQuarantineFor` 并打 `DISPATCH-CHECKOUT-REPROBE-CLEARED`；仍不可达时只读续期并打 `DISPATCH-CHECKOUT-REPROBE-RENEWED`/`-ERR`，返回 `errCheckoutQuarantined`，不重推。
4. `cmd/acp-remote/migrate.go`
   - 预算耗尽收尾融合为：保留 beta 的 `r.decisionf(...)` + `finalCode` 入口语义，同时采用传入侧的 `surfaceFatalExhausted(...)` 与 `noteMigrationBlocked(...)`（仅 `!recoverable` 时写结构化 blocked），再 `endTaskWithCode(1, msg, finalCode)`。
   - `deferred.go`/`fatal.go`/`migrate_switch_test.go` 自动合入；新增 `migrate_inbox.go`、`migrate_noalt_recovery_test.go`。

## 4. 测试节（均在最终 `ac03908` 基线上实跑）

cred 支（`63ce06c`）：

```
cd /work/bridge-lane-credrelay-d108
go test ./internal/sched ./internal/credgate ./internal/credtools ./cmd/bridge ./cmd/acp-remote -count=1
ok  github.com/stickland1101/bridge/internal/sched       4.471s
ok  github.com/stickland1101/bridge/internal/credgate    0.246s
ok  github.com/stickland1101/bridge/internal/credtools  26.737s
ok  github.com/stickland1101/bridge/cmd/bridge          38.314s
ok  github.com/stickland1101/bridge/cmd/acp-remote      82.119s
```

relay 支（`5287380`）：

```
go test ./internal/sched ./cmd/bridge ./cmd/acp-remote -count=1
ok  github.com/stickland1101/bridge/internal/sched   4.998s
ok  github.com/stickland1101/bridge/cmd/bridge      42.333s
ok  github.com/stickland1101/bridge/cmd/acp-remote  82.555s
```

集成支（`ad523d0`）关键路径定向复跑：

```
go test ./cmd/acp-remote -count=1 -v \
  -run 'TestCheckoutGateExpiredReprobe|TestMigrationNoAltWaitsForReplacementAndResumes|TestMigrationNoAltBudgetExhaustedWritesStructuredBlocked'
--- PASS: TestCheckoutGateExpiredReprobeClearsWhenOriginRecovered (0.01s)
--- PASS: TestCheckoutGateExpiredReprobeRenewsWhenOriginStillUnreachable (0.01s)
--- PASS: TestMigrationNoAltWaitsForReplacementAndResumes (0.43s)
--- PASS: TestMigrationNoAltBudgetExhaustedWritesStructuredBlocked (0.18s)
ok  github.com/stickland1101/bridge/cmd/acp-remote 0.660s

go test ./cmd/bridge -count=1 -run 'Relay|Foreign|Perm'
ok  github.com/stickland1101/bridge/cmd/bridge 0.169s
```

## 5. 冒烟节（真实启动 / 关键路径真调用；未部署）

均在集成支 `fix/cred-relay-rebase-beta-20261218` 重新构建的二进制上执行；输出已脱敏（不打印任何凭据/token 值）。

### 5.1 cred install / doctor / gitconfig expand（`internal/credtools`、`internal/credgate`、`cmd/bridge`）

- `bridge cred install -dir $BASE/bin-install`（干净 `env -i HOME=...`，未设置 `BRIDGE_CRED_URL`）：`rc=0`，stdout `CRED-INSTALL-OK dir=... bridge=...`。
- `git config --global --get-all credential.helper`：`!cred-git-helper`（`rc=0`）。
- `git config --global --get-all url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof`：`https://github.com/`、`git@github.com:`（`rc=0`）。
- `git ls-remote --get-url https://github.com/stickland1101/bridge.git`：
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（`rc=0`，无 `BRIDGE_CRED_URL` 时仍走 broker）。
- `bridge cred doctor -capability-only -no-broker`：`rc=0`，`mode=bootstrap (ready=true)`；`helpers/gitconfig/broker-remote/staged-pat/static-token-env` 全部 `[ok]`。

### 5.2 `bridge cred refresh-lane`（`internal/credgate`、`cmd/bridge`）

```
env -i HOME=$BASE/home-refresh PATH=$BASE/bin-install:/usr/bin:/bin \
  bridge cred refresh-lane -json -bridge-path ... -install-dir ... -staged-dir ...
```

- `rc=0`，JSON 原文节选：`"result":"ok"`、`"shims_ok":true`、`"staged_scrubbed":1`、`"staged_clean":true`、`"gitconfig_scrubbed":1`、`"gitconfig_ok":true`、`"git_remote_rewrite":1`、`"git_remote_rewrite_ok":true`、`"git_rewrite_proof":"sha256:b28cec2d4393cd9e686b32252dc7f9c55f1cec9b783caee9c02144f95e269ddd"`。
- 刷新后 `git ls-remote --get-url ...` 仍展开为 broker URL（`rc=0`）。

### 5.3 sched 隔离 TTL / 只读复探 / 续期 / 清除关键路径（`internal/sched`）

在隔离目录内用临时独立程序（`go run ./smoke_sched_tmp`，已删除）写真实 health JSON 并调用 `LoadColabRuntimeStateFrom` + `ActiveCheckoutQuarantine`/`CheckoutQuarantineExpired`/`RenewCheckoutQuarantineFor`/`ClearCheckoutQuarantineFor`：

```
SCHED-SMOKE ok=true activeBefore=false expired=true activeAfterRenew=true expiresAt=1800001800 sincePreserved=true cooldownPreserved=true cleared=true
```

验证：TTL 到期后不再阻断；复探续期保留 reason/since、不动 cooldown/连续失败；清除生效。

### 5.4 `acp-remote` 真实启动 + 握手关键路径（`cmd/acp-remote`）

```
env -i HOME=... PATH=/usr/bin:/bin timeout 18 acp-remote \
  -backend colab -adapter /work/x -config .../backends.json -tasks off \
  -env-from '' -settings '' -trace t-smoke-final5 -sync none -ensure=false \
  -local-adapter .../adapter.sh -cwd /tmp < acp.in
```

- 进程真实启动，stdout 返回（`rc=124` 为 timeout 等待队列，不是崩溃）：
  `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}}`
  `{"jsonrpc":"2.0","id":2,"result":{"sessionId":"acp-358c9f88-2641-4525-8459-1d40842b5d90"}}`
- stderr 原文节选：
  `DISPATCH-DECISION trace=t-smoke-final5 decision=no_candidate backend=- tier=- reason="no_admissible_candidate" rejected="colab: Get \"http://127.0.0.1:1/v1/health\": dial tcp 127.0.0.1:1: connect: connection refused [code=backend_unhealthy]"`
  以及 `TURN-RETRY-CONFIG/TRACK`、后续 cooldown 拒绝。
- migration/checkout 冒烟另由 5.3 与 §4 定向用例覆盖（真实 health 文件写入/重载 + 结构化 blocked/reprobe 日志）。

### 5.5 relay 入口脚本真实启动与 fail-loud（`deploy/docker/entrypoint-relay.sh`、`healthcheck-relay.sh`、`cmd/bridge` relay 测试）

- 单后端模式实际启动：
  `timeout 2 sh deploy/docker/entrypoint-relay.sh`（`RELAY_TOKEN` 仅用于启动，报告不记值，日志 `token_len=32`）：
  ```
  2026-12-18T09:23:02Z relay-entrypoint: starting listen=127.0.0.1:19092 backends=1 max_conns=default token_len=32
  2026/12/18 09:23:02 relay backend agent -> [::]:19001
  2026/12/18 09:23:02 relay register listening on 127.0.0.1:19092
  2026/12/18 09:23:04 relay shutting down...
  ```
  `rc=124`（timeout 正常收尾）。
- 缺失 policy 目录 fail-loud：`rc=1`，`relay-entrypoint: ERROR: cannot access policy directory: ls: cannot access '.../missing': No such file or directory（policy_dir=... uid=0）；拒绝静默降级为单后端。...`
- `deploy/docker/healthcheck-relay.sh` 同场景：`rc=1`，`relay healthcheck: ERROR: RELAY_POLICY_DIR not a readable directory: .../missing`。

## 6. 新问题节

无阻塞性新问题。以下为非阻塞观察/边界：

1. **原分支无法回推（broker 策略限制）**：broker 拒绝任意 non-fast-forward（含 `--force-with-lease` 返回 HTTP 403）。本次按任务书“或本分支注记”落新建 rebased 分支与集成分支；远端原分支头保持 `d0f03215` / `1849a41c`。若上游要求原分支头必须改写，需要控制面/keeper 侧决定是否接受新分支或处理旧分支。
2. **宿主旧 shim 导致 `refresh-lane` 报 `shim_content_mismatch`（环境噪声）**：在 PATH/默认安装目录命中宿主既有 229–230 字节旧 `cred-git-helper` 时，`refresh-lane` 返回 `rc=1`、`"reason":"shim_content_mismatch"`，且错误未提示“重新 install 或忽略 PATH 旧 shim”。使用本支刚 `cred install` 的 shim 即 `rc=0` 且 rewrite proof 正常；未改代码以避免扩大范围。
3. **`acp-remote` 无可用后端时按设计等待队列**：timeout 冒烟 `rc=124`，stdout 已由本地延迟握手应答 initialize/session/new；属连接期排队行为，非崩溃。

## 7. 验收与核头

- 相关包测试全部真跑通过；每个改动模块均有真实启动/关键路径/脚本调用冒烟（见 §4–§5）。
- 未部署，故不声明已部署/已线上回测。
- 结算消息附 `git ls-remote origin` 对三支新分支及 `beta` 的最终核头输出；报告与 `CRED-RELAY-REBASE-BETA-DONE` 标记均在已推分支上。
