# OKX spawn probe 根因与修复（20261221）：重复 watcher 抢占 env/token 导致租约 token 被撤销

- 结论标记：`OKX-SPAWN-PROBE-DONE`
- 状态：`settled-pending-merge`（实现分支已推送；生产 E2E `UNKNOWN`，未部署前不能宣称修复验收完成）
- 任务分支：`fix/okx-spawn-probe-20261221`
- 代码提交：`17b0ebd18004a51bbeee9e54c344ad2d28e1049c`（修复）
- 验收脚本提交：`defff9cd2c7765804c8d1f536b0363b2c2973a61`（smoke fail-first 加固；分支当前头见 `git ls-remote origin refs/heads/fix/okx-spawn-probe-20261221`）
- 基线：`main=d7847e4 Merge pull request #48 from stickland1101/beta`
- 隔离工作区：`/work/bridge-okxspawn-0150`；基线对照 worktree：`/tmp/lane-okxspawn/baseline`（detached `d7847e4`）
- 会话临时目录：`/tmp/lane-okxspawn/`
- 未修改共享 `/work/bridge`，未直推 `main`/`beta`/`crawl`；只推送 `fix/okx-spawn-probe-20261221`。

## 1. 结论

okx lane 派发失败有**两个并存机制**；本支只修复了其中直接解释 `capability_unavailable`/cancelled 的单一机制，另一个 checkout provisioning 缺口保留为新问题：

1. **已修复的 okx 专属直接原因：cred-lease 重复 watcher 在 claim broker watcher 槽位之前就删除/改写了共享 env/token 文件。**
   - 生产 broker audit 在 `2026-12-20T17:31:03.831886952Z` 记录 okx capability 被撤销：
     `event=cap.revoke`、`reason=duplicate-watcher`、`token_id=8a9d52e74b6b`、`lane=lane-cred-okx`、`lease=lease-cred-okx-20261216`、`repo=stickland1101/okx.git`；同时段 colab-lab 也有同类 `duplicate-watcher` 撤销。
   - `lane-okx.env` 保留的 `BRIDGE_CRED_ID=8a9d52e74b6b`（token 值未读取/未回显），`BRIDGE_CRED_EXPIRES=2026-12-20T18:31:03Z`；该文件 mtime 停在 17:31，未像 newapi/one-agent 的 lane 文件在 18:11 刷新，说明存活下来的 env/token 指向已被撤销的 token。
   - 同一时段 okx 派发 trace（`9e4f9407`、`a6556468`、`136ad617`、`20835d8f`，17:39-17:46Z）在 capability 阶段均失败：
     `status=401 code=token-revoked hint=capability was revoked` → `capability_unavailable` → `next`/`fatal`，没有拿到 external session / 无 transcript 增长；同期非 okx capability 正常 `outcome=ok`（如 `a06a199d` 17:41:05Z、`a81270ad` 17:47:34Z、`c1a7ee82` 17:48:32Z）。
   - 代码机制（`main`）：`internal/credtools/lease.go` 的 `watch` 路径在 bootstrap 成功后、进入 `KeepAliveWithRenew` 之前就写 env/token；而 broker watcher 槽位 claim 在 `KeepAliveWithRenew` 内部才发生。跨 host/container 的重复 watcher（不共享进程内槽位/宿主 flock，或 spec 路径不同而输出落点相同）会先删除并覆盖 owner 的 env/token 写成自己的 rival 凭据，随后才发现 broker 槽位已被占用，走 duplicate 分支只撤销自己的 token 并退出，留下指向已撤销 token 的 env/token；下一路 okx 派发用该 lane env/token 解析 parent lease binding 即得到 `401 token-revoked`，连续无 external、被取消。
2. **仍未关闭的独立阻塞（新问题 N1）：`/work/okx` checkout provisioning 缺失。**
   - 生产控制面 dispatch 对 okx 同时记录 `checkout outcome=not_ready error_code=checkout_not_ready path=/work/okx reason=工作区目录不存在`、`allow_skip reason=sync-source-skipped`，以及 `allow_unknown ... origin 不可达（缺凭据）: fatal: could not read Username for 'https://code.stickland.top': terminal prompts disabled`；`allow_unknown` 也在非 okx 仓出现，因此不能单独当作 okx 专属根因。
   - 本执行器 `/work/okx` 和 `/work/.okx-lanes` 均不存在；`/work/.colab-lab/workspace-provision.json` 的 okx 状态为 `failed reason=auth_or_403`（`complete=false degraded=true existing=['bridge','newapi','one-agent'] failed=['colab-lab','okx']`），脱敏 clone 错误：
     `Cloning into '/work/.colab-lab/provision-tmp/.okx.cmz1_w4f/checkout'... fatal: Authentication failed for 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/okx.git/'`。
   - 既有报告 `reports/executor-checkout-missing-verify-20261219.md` 已说明 okx 被四仓 bootstrap 有意排除，受支持路径是 `okx_hygiene.clone_lane()` 到 `/work/.okx-lanes/okx-<lane>`；bridge 无 `git clone`，同步恒排除 `.git`，且存在 `ALLOW-EMPTY` 降级与缺 `.git` 隔离续期放大。该问题属 colab-lab/派发 owner，本支按“单一机制”原则不改，列入 §7。

## 2. 生产原文证据（已脱敏，无 token 值）

| 项 | 原文 / 证据 |
| --- | --- |
| okx token 被 duplicate-watcher 撤销 | `{"ts":"2026-12-20T17:31:03.831886952Z","actor":"admin","event":"cap.revoke","kind":"git","token_id":"8a9d52e74b6b","trace":"tr-cred-okx-20261216","session":"sess-cred-okx","lane":"lane-cred-okx","lease":"lease-cred-okx-20261216","decision":"allow","result":"ok","detail":"reason=duplicate-watcher","repo":"stickland1101/okx.git"}` |
| 并行 colab-lab 同类撤销 | 同一 audit 文件存在 `reason=duplicate-watcher` 且 `repo=stickland1101/colab-lab.git` 的 `cap.revoke` 行 |
| okx lane env 指向该已撤销 id | `lane-okx.env` 非密键：`BRIDGE_CRED_ID=8a9d52e74b6b`、`BRIDGE_CRED_LANE=lane-cred-okx`、`BRIDGE_CRED_LEASE=lease-cred-okx-20261216`、`BRIDGE_CRED_EXPIRES=2026-12-20T18:31:03Z`；token 值已重定向未记录 |
| okx capability 失败 | `stage=capability outcome=refresh_ok error_code=- backend=colab lease=025eae62ba94` 紧接着 `outcome=refuse error_code=capability_unavailable ... err=capability-only: capability issuance failed: cred-dispatch: resolve parent lease binding: cred-lease: broker refused status=401 code=token-revoked hint=capability was revoked`，随后 `outcome=next ... step=capability 下发失败`；多 backend/lease（`5e83966bd8f3`、`089eca93cce4`、`c7c3c885fea9`、`b185a2e6d7d6`、`aaaaff3a0b0e`、`025eae62ba94`）同样拒绝 |
| okx checkout 缺失并行出现 | 同 trace：`stage=checkout outcome=not_ready error_code=checkout_not_ready path=/work/okx reason=工作区目录不存在`；`stage=sync outcome=skip ... stage=checkout-repair reason=remote-spelled-non-authoritative raw=/work/okx local=/home/collin/okx remote=/work/okx declared_remote=true`；`stage=checkout outcome=allow_skip ... reason=sync-source-skipped` |
| 对照：非 okx 能力正常 | 同时段 `trace=a06a199d 17:41:05Z lease=025eae62ba94 outcome=ok`、`trace=a81270ad 17:47:34Z lease=2b52473e452f outcome=ok`、`trace=c1a7ee82 17:48:32Z lease=c7c3c885fea9 outcome=ok` 等 |
| 本执行器 provisioning 失败 | `workspace-provision.json` okx `failed reason=auth_or_403`；clone 错误 `fatal: Authentication failed for 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/okx.git/'`（完整临时路径见 §1，已保留可读结构、无凭据） |
| 重复 watcher 审计现场 | broker 状态目录存在 `lease-okx.token`/`lane-okx.env`/`*.watch.lock`；重复 watcher 的 peer/pid/owner 未写入 audit `detail`（仅有 `reason=duplicate-watcher`），具体第二 watcher 身份仍为 `UNKNOWN[原因=审计未记录 peer/owner]` |

## 3. 失败链与修复设计

修复前（`main=d7847e4`）`cmd/cred-lease` 的 `watch` 路径：

1. 只按本机 spec 路径拿宿主 `flock`（跨 host/container 不共享，或 spec/输出路径不同时不拦住）。
2. bootstrap 成功后立刻 `RemoveSecretFile(envOut)`/`RemoveSecretFile(tokenOut)` 并写出自己 env/token。
3. 进入 `LeaseSession.KeepAliveWithRenew` 才 claim 进程内 watcher 槽位和 broker `/v1/lease/watch` 槽位。
4. 若 broker 返回 `duplicate-watcher`，只撤销自己的 rival token 并返回错误，**之前写下的 env/token 仍留在共享落点**；下一路派发读到已撤销 token，得到 `401 token-revoked`。

本支修复（单一机制：**先 claim watcher 所有权，再触碰 env/token 文件**）：

- `internal/credbroker/leasebootstrap_client.go`：新增 `KeepAliveWithRenewAfterClaim(ctx, interval, logf, onRenew, onClaimed)`；只有进程内槽位和 broker watcher 槽位都 claim 成功后才执行 `onClaimed`。broker duplicate 在 `onClaimed` 之前返回 `ErrDuplicateLeaseWatcher`（`RevokeToken` 仍只撤销本次 rival token，不调用 lease-wide `EndLease`）。
- `internal/credtools/lease.go`：watch 路径保留宿主 flock；移除启动时的无条件删除/写文件，抽出 `writeOutputs` 并在 `onClaimed` 执行。两条 duplicate 返回路径（进程内 + broker）设置 `preserveWatcherFiles=true`，不改 owner 文件，仅 `client.RevokeToken(ctx, sess.Token, "duplicate-watcher")` 并退出 1；非 duplicate 的任何失败/正常退出由 defer 清理 env/token 保持 fail-closed。`onClaimed` 写文件失败时 `sess.End(..., "bootstrap-abort")` 并清理。
- 测试：
  - `cmd/cred-lease/main_test.go` 新增 `TestRunWatchBrokerDuplicateLeavesOwnerFilesAlone`：外部 owner 先占 broker 槽位并预置 owner env/token sentinel，rival 实际执行 `run(watch)`，断言 rc=1、stderr 声明 duplicate watcher、owner 文件逐字节不变、rival token 被撤销而 owner capability 仍 active（`active/revoked=1/1`）。
  - `internal/credbroker/lease_watch_test.go` 新增 `TestKeepAliveAfterClaimHookNotRunOnBrokerDuplicate`：broker 模拟 429 `code=duplicate-watcher`，断言 `errors.Is(err, ErrDuplicateLeaseWatcher)`、`onClaimed` 未执行、`ends==0`（未做 lease-wide 撤销）。

## 4. 验收（fail-first：基线 FAIL，修复 PASS）

验收脚本：`scripts/acceptance-okx-spawn-probe-20261221.sh`（私有 `mktemp -d`，仅 loopback broker/admin unix socket，0600 文件，`sanitize()` 脱敏；无真实凭据）。

基线命令（detached worktree `d7847e4` 复制同一脚本）：

```text
cd /tmp/lane-okxspawn/baseline
TMPDIR=/tmp/lane-okxspawn/smoke GOCACHE=/tmp/.cache/go-build GOMODCACHE=/tmp/go/pkg/mod \
  ./scripts/acceptance-okx-spawn-probe-20261221.sh
```

结果：`rc=1`，关键原文（脱敏）：

```text
== start real owner: cred-lease watch ==
owner ready pid=44919 env_mode=600 token_mode=600
== start cross-host duplicate: cred-lease watch with copied spec and pre-seeded shared output paths ==
  rival: cred-lease: duplicate watcher for lease=lease-okx-smoke lane=lane-okx-smoke already owns it on broker; retry_after=0s (lease kept, MaxRenews protected)
  rival: cred-lease: duplicate watcher for lease=lease-okx-smoke lane=lane-okx-smoke already running in this process; exiting without removing its env/token files
FAIL rival overwrote the pre-seeded env file
BASELINE_RC=1
```

修复分支命令：

```text
cd /work/bridge-okxspawn-0150
TMPDIR=/tmp/lane-okxspawn/smoke GOCACHE=/tmp/.cache/go-build GOMODCACHE=/tmp/go/pkg/mod \
  ./scripts/acceptance-okx-spawn-probe-20261221.sh
```

结果：`rc=0`，关键原文（脱敏，无 token 值）：

```text
== build modified binaries (cmd/cred-broker, cmd/cred-lease) ==
build rc=0
broker socket ready mode=600
owner ready pid=44521 env_mode=600 token_mode=600
== start cross-host duplicate: cred-lease watch with copied spec and pre-seeded shared output paths ==
  rival: cred-lease: duplicate watcher for lease=lease-okx-smoke lane=lane-okx-smoke already owns it on broker; retry_after=0s (lease kept, MaxRenews protected)
  rival: cred-lease: duplicate watcher for lease=lease-okx-smoke lane=lane-okx-smoke already owns this lease/lane; exiting without touching its env/token files
pre-seeded owner destination files preserved byte-for-byte (env=9597fce8a3b0cc0c78668783f675da4c210e3ab66eaf304f4070be5da8288f53 token=584dfec64d56e9b9f0f78cedf3c64a55961adaa834271d0bb213f28485807a89)
owner files preserved byte-for-byte (env sha256=795808ae4e84148c92900d85c9038fb52fa83f4782b3d3cd45e90263d58f59b6 token sha256=24a8f57b2354df6775ba3b2fa0e32eeed251d5df2e35a4777577c19ebf7826bf)
PASS audit: cap.bootstrap=2 cap.revoke(duplicate-watcher)=1 token_id=0e0d211c4d2c cap.end=0
owner exit rc=0
PASS acceptance-okx-spawn-probe-20261221: duplicate watcher preserved live owner files, revoked only rival token, owner clean shutdown
```

说明：real owner 与 rival 在同一执行器用不同 spec 路径绕过宿主 flock，并预置 rival 目标 env/token 为 owner sentinel 来模拟跨 host 共享输出卷；修复前 rival 在 broker claim 前删除/覆盖 sentinel，修复后逐字节保留且只撤销 rival token；owner SIGTERM 干净退出并清理自己的文件。

## 5. 模块单测与 PASS_TO_PASS

| 用例 / 模块 | 命令 | 结果（真跑） |
| --- | --- | --- |
| 修改模块单测 | `go test ./cmd/cred-lease ./internal/credtools ./internal/credbroker -count=1` | `ok cmd/cred-lease 1.271s`、`ok internal/credtools 86.051s`、`ok internal/credbroker 144.787s`，rc=0 |
| acp-remote 租约/凭据子集 | `go test ./cmd/acp-remote -run 'TestLeaseEnd\|TestCred\|TestHeartbeat\|TestLaneCred' -count=1` | `ok cmd/acp-remote 0.474s`，rc=0 |
| 其他仓 spawn 无回归（外层） | `TMPDIR=/tmp/lane-okxspawn/p2p GOCACHE=/tmp/.cache/go-build GOMODCACHE=/tmp/go/pkg/mod ./scripts/acceptance-spawn-fatal-failover-all-20261220.sh /work/bridge-okxspawn-0150` | `SUMMARY pass=5 fail=0`，rc=0；含 503 busy 单候选重试、双候选换端、breaker、正常 spawn unit subset 全 PASS |
| 旧 artifact failover 验收（内层） | 同上脚本的 `c_old_artifact_acceptance` | `SUMMARY pass=6 fail=0`，rc=0 |

## 6. 冒烟（真实二进制关键路径）

- 模块：`cmd/cred-lease` + `cmd/cred-broker`（同时通过测试覆盖 `internal/credtools`、`internal/credbroker`）。
- 命令：`cd /work/bridge-okxspawn-0150 && TMPDIR=/tmp/lane-okxspawn/smoke GOCACHE=/tmp/.cache/go-build GOMODCACHE=/tmp/go/pkg/mod ./scripts/acceptance-okx-spawn-probe-20261221.sh`
- 执行内容：从当前 worktree 真实构建 `cred-broker` 与 `cred-lease`；启动私有 loopback broker（admin unix socket 0600、`lease_bootstrap=true`、`keystore=false`、审计 JSONL 开启）；真实运行 `cred-lease watch` owner；再用复制 spec 启动 rival 走完整 bootstrap→broker watcher claim→duplicate 分支；校验 owner/rival 文件字节、audit `cap.bootstrap=2`/`cap.revoke(duplicate-watcher)=1`/`cap.end=0`、owner SIGTERM 清理。
- 结果：修复分支 **PASS**（rc=0，见 §4）；基线 `d7847e4` 同一脚本 **FAIL**（rc=1，`rival overwrote the pre-seeded env file`）。这不是纯单测冒烟，真实二进制跑到了本次修改的 watcher claim/write/revoke 关键路径。
- 日志：`/tmp/lane-okxspawn/smoke/baseline.log`（rc=1）、`/tmp/lane-okxspawn/smoke/fixed.log`（rc=0）；p2p 日志 `/tmp/lane-okxspawn/p2p/fatal.out`。

## 7. okx 新 lane E2E 与判定

- **修复分支生产 E2E 判定：`UNKNOWN`（未完成，不可当作 PASS）**。
  - 原因 1：本支只在隔离 clone 实现、单测与本地真实二进制 smoke 验证，分支 `fix/okx-spawn-probe-20261221` 尚未合入/部署到控制面；生产 broker/cred-lease 仍运行修复前行为（17:39-17:46Z okx 派发仍为 `capability_unavailable` / `401 token-revoked`）。
  - 原因 2：本隔离会话没有控制面派发 RPC/工具可用于创建新的 okx lane 并读取其 external id / transcript 增长 / 分支 clone+push 测试；尝试通过 MCP 读取控制面状态和发送 `lane_notify` 时 `codeg-mcp` 控制通道失败：`MCP server "codeg-mcp" failed to connect: MCP request timed out ... codeg-mcp-ws: connect wss://example.test/v1/mcp: [Errno -2] Name or service not known`。
  - 原因 3：即使部署本修复，N1（okx checkout provisioning `auth_or_403`、`/work/okx` 缺失）仍需先解决/由派发把 okx lane 指向 `okx_hygiene.clone_lane()` 产物，否则新 lane 仍可能落入 checkout 缺失路径。
- **未部署现网行为判定：`FAIL`**（okx 派发在 capability 阶段 401 拒绝，无 external session / transcript，被 `next`/`fatal` 终止；对照非 okx capability 正常 `outcome=ok`）。
- 待执行 E2E（部署后）：创建 1 路 okx lane，记录 trace/external_id、transcript 增长、通过 broker 凭据 clone 并 push 测试分支到允许 ref（如 `refs/heads/fix/*`），预期不做 `/work/okx` 空目录 Gate0 blocked；把结果回填为 `PASS/FAIL`。

## 8. 新问题（new-issues）

- **N1（高，仍未关闭）：okx checkout provisioning 失败 `auth_or_403`，`/work/okx` 缺失；okx 被四仓 bootstrap 排除且派发未统一指向 `okx_hygiene.clone_lane()`。**
  证据：`/work/.colab-lab/workspace-provision.json` okx `failed reason=auth_or_403`；脱敏 clone 错误 `Authentication failed for '.../stickland1101/okx.git/'`；`harness/workspace_provision.py:36-37`、`docs/PROVISIONING-4REPO-20261217.md:19`；`cmd/acp-remote` 见 `checkout_not_ready`/`allow_skip`/`allow_unknown`（`reports/executor-checkout-missing-verify-20261219.md`）。
  影响：即使 capability token 修复部署，okx lane 仍可能因空/非 git 工作区被 Gate0 挡死或触发 `ALLOW-EMPTY` 放大；本支未跨仓改 colab-lab/派发。
  建议：owner 修复 okx 仓库凭据/ provisioning 403，并把 okx lane workdir 固定到 `okx_hygiene.clone_lane()` 的 `/work/.okx-lanes/okx-<lane>`（或对绑定 repo 的空工作区拒绝 `ALLOW-EMPTY`）。
- **N2（低，观测性）：duplicate-watcher 的 broker audit 未记录 rival 的 peer/owner/spec 标识。**
  现象：`cap.revoke` 行仅有 `detail=reason=duplicate-watcher`，无法从生产审计直接定位第二 watcher 所在 host/container/pid；本次仅能确认 `token_id=8a9d52e74b6b` 被撤销及 lane env 指向它。
  建议：在 audit/broker watcher 冲突日志补充 watcher owner 标识（不含凭据），便于后续定位跨容器重复启动源。
- `lane_notify`：首次调用因上述 `codeg-mcp` 控制通道 DNS/超时失败；控制通道恢复后已重试成功写入 inbox：`seq=1 kind=blocked`（摘要含 N1、生产 E2E `UNKNOWN`、修复分支与本地 smoke PASS）与 `seq=2 kind=done`（marker/分支/报告提交）。

## 9. 结算

- 分支@头：`fix/okx-spawn-probe-20261221`（代码提交 `17b0ebd18004a51bbeee9e54c344ad2d28e1049c`，验收脚本提交 `defff9cd2c7765804c8d1f536b0363b2c2973a61`；报告提交在其后，最终头见 `git ls-remote origin refs/heads/fix/okx-spawn-probe-20261221`）。
- marker：`OKX-SPAWN-PROBE-DONE`
- 改动：`cmd/cred-lease/main_test.go`、`internal/credbroker/lease_watch_test.go`、`internal/credbroker/leasebootstrap_client.go`、`internal/credtools/lease.go`、`scripts/acceptance-okx-spawn-probe-20261221.sh`，以及本报告。
- 测试：§5 全部 PASS（修改模块三包 + acp-remote 租约/凭据子集 + 其他仓 spawn failover 验收 PASS_TO_PASS）。
- 冒烟：§6 真实 `cred-broker`+`cred-lease` 关键路径，修复分支 PASS/基线 FAIL。
- E2E：修复分支 `UNKNOWN`（未部署/控制面 MCP 不可用/无新建 lane 通道）；未部署现网 `FAIL`。
- 新问题：N1（okx checkout provisioning 403）、N2（duplicate-watcher 审计缺 peer 标识）；`lane_notify` 已补发成功（seq=1 blocked、seq=2 done）。
