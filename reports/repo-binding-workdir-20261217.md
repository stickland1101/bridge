# repo binding workdir 派发链修复 — 2026-12-17

- Lane: `lane-repobind` / 分支 `fix/repo-binding-workdir-20261217`
- Marker: `REPO-BINDING-WORKDIR-DONE`
- Baseline: `main` @ `b782b81`（`origin/main`，PR #23）
- 本 lane 提交：`b150712`（修复 + 测试）、`8baaa9e`（env 模板路径说明）
- 隔离工作区：`/tmp/lane-repobind-11368/bridge`（会话专属；未改共享 `/work/bridge`）
- 状态：**只推分支；未合 main、未部署、未重启、未改生产配置**

## Gate0

- `hostname` = `96224a5a7b5f`（非 `hcss-ecs-47d5`）
- `/work` 存在且可写；`df -h /work` 总量 108G、可用 107G（≥20G）
- 隔离克隆核对：`main` = `b782b813ef0a49a878ab13d00e982efe23ec1eec`，已建分支并推送
  `fix/repo-binding-workdir-20261217`

## 现场与根因

生产错误（canary 5785，19s 后 `cancelled`，`tasks.jsonl capability_unavailable`，
trace `baef9a60`，backend `colab-h`）：

```
capability-only: repo binding failed: cannot resolve task target repository
(session cwd "", process cwd "/tmp"); refusing to fall back to declaration
"stickland1101/bridge.git" in a multi-repo deployment … refusing static-PAT fallback
```

### 每一跳结论

| 跳 | 结论 |
|---|---|
| 1. dispatch 参数 | 派发传入 `workdir`/folder（例如 `/work/bridge`、folder74）；这些值进入 codeg 的任务 workspace/folder，**不是** acp-remote 的 CLI flag。`cmd/acp-remote/main.go` 的 `acpFlags` 没有 `--workdir` / `--folder-id`。 |
| 2. codeg agent spec | codeg 启动 acp-remote 时进程 `-cwd` 恒为 `/tmp` 占位符；派发 `workdir`/folder 不会出现在 acp-remote 的 argv/env，只会在 ACP 会话建立时通过 `session/new.params.cwd`（或 `session/load`）到达。 |
| 3. acp-remote flags | 进程 cwd 为 `/tmp`，`selectDispatchRepo` 无法从 `/tmp` 的 git origin 或 folder map 解析任务仓；真实 cwd 此时仍为空。 |
| 4. ACP session cwd 何时已知 | codeg 先发 `initialize`，收到应答后才发 `session/new`；真实 workspace 在 `session/new.params.cwd` 中。旧流程在 `runTargets` 一开始就签发 capability 并启动 adapter，而 `runTargets` 又阻塞到签发完成/失败，尚未答复 `initialize`，因此 codeg 不会发 `session/new` → `session cwd ""`。 |
| 5. capability 签发/仓绑定 | `issueDispatchCredentialHandle` 在 `runTargets` 内、adapter 启动前执行。多仓部署下 `selectDispatchRepo(sessionCwd="", localCwd="/tmp", …)` 按设计拒绝回退 declaration `bridge.git`，导致 `capability_unavailable` 与 19s 后取消。 |
| 6. 修复后的时序 | 多仓 + 进程 cwd 无法解析任务仓 + session cwd 仍空时，`dispatchCwdGate` 启用：本地用缓存 profile 应答 `initialize`，让 codeg 继续发 `session/new`；从原始 stdin 行捕获 `params.cwd` 后唤醒 `awaitDispatchCwd()`（30s 预算），再签发精确 repo capability、启动 adapter；adapter 的重复 initialize 应答按 JSON-RPC id 丢弃，`session/new` 应答原样转发。 |

### 选择的最小方案

采用「延迟签发到 session cwd 已知」的 runner 侧门（`dispatchCwdGate`），不新增
`--workdir/--folder-id`，不改 codeg agent spec 的 `cmd/args/env`，也不改仓外
控制面脚本。`codeg_sessions.py` 在本仓及全盘未找到，属于仓外控制面归属；本修
复**无需改动它**。单仓部署或进程 cwd 本身可解析任务仓时，门不启用，行为保持
不变。

硬约束落实：

- 不回退 declaration `bridge.git`；多仓下无法解析的真实 workspace 仍明确拒绝并
  记录 `CRED-DISPATCH-BINDING-ERR`/`CRED-DISPATCH-REPO-ERR`。
- 精确仓：解析结果始终经 `credbroker.NormalizeRepoBinding`，任何路径都不产生
  wildcard。
- 非 git workspace（folder30/newapi）走操作员显式 `BRIDGE_CRED_FOLDER_REPO_MAP`
  精确路径→仓映射；git workspace（74/91/31/62）从真实 cwd 的 `remote.origin.url`
  解析精确 `owner/repo.git`；无映射的未知 workspace/folder 明确拒绝，不猜测。
- 每仓使用自己的父 lease token：`BRIDGE_CRED_LEASE_TOKEN_MAP` 仅接受精确
  `owner/repo.git` key，文件必须 0600、绝对路径、非 symlink。

## 改动文件

- `cmd/acp-remote/dispatch_cwd_gate.go`（新）：`dispatchCwdGate`、`preBind` 门
  启用条件、`observeClientLine` 本地 initialize 应答、`keepAdapterLine` 重复应答
  丢弃、`awaitDispatchCwd`（30s）、`dispatchCwdWriter`；日志
  `DISPATCH-CWD-GATE-ON` / `-INIT-LOCAL` / `-INIT-DROP` / `-WAIT` / `-READY` /
  `-TIMEOUT` / `-CANCELLED`。
- `cmd/acp-remote/dispatch_cwd_gate_test.go`（新）：真实 stdin/stdout + stage7
  broker 端到端回归（folder74 bridge / folder91 colab-lab / folder30 newapi 非
  git），以及未知 workspace 拒绝且不回退 declaration 用例。
- `cmd/acp-remote/main.go`：`acpRunner.preBind`；`setupIO` 启用门；stdin 观察
  `session/new|load` cwd 并调用门；输出链加入 `dispatchCwdWriter` 与 flush；
  `runTargets` 在签发前 `awaitDispatchCwd`。
- `cmd/acp-remote/coldstart.go`：`markLocalInitAnswered`，避免冷启动看门狗对已
  本地应答的 initialize id 重复应答，并保持重复响应丢弃。
- `cmd/acp-remote/cred_repo_binding.go`：`noteSessionCwd` 唤醒门等待；
  `selectDispatchRepo` 保持「session cwd 优先、多仓拒绝 declaration 回退」语义。
- `cmd/acp-remote/cred_repo_binding_test.go`：五仓 folder 用例表
  （74→bridge、91→colab-lab、30→newapi、31→one-agent、62→okx），断言精确 repo、
  source（folder vs folder-map）、无 wildcard；保留多仓拒绝回退与 legacy 单仓
  用例。
- `deploy/acp-remote.env.example`：补全五仓 folder/workdir→repo 说明、控制面
  `/home/collin/<项目>` 与执行端 `/work/<项目>` 两种路径拼写的精确 folder map
  示例、派发链时序与不回退/wildcard 约束。

未动 checkout 门、迁移、sync 相关代码。

## 测试结果

均在隔离工作区 `/tmp/lane-repobind-11368/bridge` 执行：

| 命令 | 结果 |
|---|---|
| `go test -race ./cmd/acp-remote -run '^TestDispatchWaitsForSessionCwdBeforeRepoBinding$' -count=1 -timeout 240s` | `ok cmd/acp-remote 1.638s` |
| `go test ./cmd/acp-remote ./internal/credbroker -count=1 -timeout 15m` | `ok cmd/acp-remote 88.951s`、`ok internal/credbroker 89.273s` |
| `go build ./...` | exit 0 |
| `for t in deploy/test_*.py; do python3 "$t"; done` | 22 个脚本全部 OK（含 `test_cred_ingress_config.py` 6 tests、`test_dockerfile_control_cred_image.py` 8 tests） |

覆盖对应：

- (i) session cwd 空 + process cwd `/tmp` + 派发指定 workdir → 本地 initialize
  后等 `session/new`，绑定正确仓、不拒绝，initialize 应答只到达 codeg 一次
  （`TestDispatchWaitsForSessionCwdBeforeRepoBinding`）。
- (ii) 五仓各 folder/workdir 绑定各自仓（`TestSelectDispatchRepoPerTaskTargets`
  五仓 + 子目录；门端到端覆盖 74/91/30）。
- (iii) 未知 workspace 明确拒绝且记录日志（`TestDispatchUnknownWorkspaceRefusedNoFallback`）。
- (iv) 多仓不回退 declaration（`TestSelectDispatchRepoMultiRepoRefusesDeclarationFallback`
  及上述拒绝用例）。

## 主会话部署同步清单（合并后执行，本 lane 未执行）

> 发布/回滚细节见 `docs/acp-remote-control-image-20261214.md`；以下为本次所需
> 的确切文件与动作，不包含任何真实 token 值。

1. **合入并构建包含新 `cmd/acp-remote` 的控制面镜像**（`hcss-ecs-47d5`，仓库
   checkout 已含本分支/`8baaa9e`）：
   ```bash
   cd ~/bridge
   git log --oneline -1   # 应含 8baaa9e（及 b150712）
   docker build --target control -t bridge-control:local -f deploy/docker/Dockerfile .
   CONTROL_IMAGE=bridge-control:local bash deploy/docker/smoke-test-control-cred.sh
   ```
2. **提取新 acp-remote 并替换 codeg 分发 tarball + 更新 `pi-remote` spec**
   （热发布，不重启 codeg）：按 `docs/acp-remote-control-image-20261214.md` §4–5
   执行：从新 control 镜像提取 `/usr/local/bin/acp-remote` → 打包
   `~/.local/share/bridge/acp-remote-dist/acp-remote.tar.gz`（保留版本化备份）→
   通过 `:3080` API `acp_save_custom_agent` 更新 `pi-remote` 的 `version`（必须
   bump，缓存路径含版本号）与 `sha256`（tarball 的 sha256）→
   `acp_download_agent_binary` 预取到 codeg 缓存。
   核对提取物/缓存二进制含 `BRIDGE_CRED_DISPATCH` 与 `DISPATCH-CWD-GATE-ON`，
   且 `--help` 可执行；`args`/`cmd`/`env` 保持原样，无需加 `--workdir` 等参数。
3. **更新控制面 `~/.config/bridge/acp-remote.env`（0600）**：
   - 保持 `BRIDGE_CRED_DISPATCH=on`、`BRIDGE_CRED_DISPATCH_MODE=lease`、
     `BRIDGE_CRED_CAPABILITY_ONLY=on` 及现有 broker/socket/declaration 配置；
   - 确认 `BRIDGE_CRED_LEASE_TOKEN_MAP` 指向 0600 映射文件，至少逐仓精确列出：
     `stickland1101/bridge.git`、`stickland1101/colab-lab.git`、
     `stickland1101/newapi.git`、`stickland1101/one-agent.git`、
     `stickland1101/okx.git` → 各自父 lease token 绝对路径（禁止 wildcard key）；
   - 确认 `BRIDGE_CRED_FOLDER_REPO_MAP` 为精确 folder→repo JSON，覆盖五仓；
     **非 git 的 newapi 必须命中实际 session cwd 拼写**：控制面一般为
     `/home/collin/newapi`，执行端等价 `/work/newapi`；模板已同时列出
     `/home/collin/{bridge,colab-lab,newapi,one-agent,okx}` 与
     `/work/{...}` 两组精确映射，按实际部署选配，未知路径仍拒绝。
   - 本文件只在 acp-remote 进程启动时读取；更新后新派发的任务生效。
4. **无需同步的文件**：`codeg_sessions.py`（仓外控制面脚本，本修复不依赖/不修改）、
   codeg remote spec 的 `cmd/args/env`、checkout 门/迁移/sync 配置。新增的只是
   本分支的 `cmd/acp-remote/*.go` 二进制与 `deploy/acp-remote.env.example` 中的
   操作员配置示例。
5. **部署后最小验证**：
   - 分别新派发一个 folder74/bridge 与 folder30/newapi（或 folder91）lane，
     确认不再出现 `capability_unavailable`/19s cancelled；
   - 控制面日志应出现顺序：
     `DISPATCH-CWD-GATE-ON` → `DISPATCH-CWD-INIT-LOCAL` →
     `DISPATCH-CWD-WAIT` → `DISPATCH-CWD-READY session_cwd=<真实路径>` →
     `CRED-DISPATCH-REPO … selected=<精确 owner/repo.git>` →
     `CRED-DISPATCH-LEASE … repo=<精确 owner/repo.git>`；不得出现 wildcard；
   - lane 内只看键名确认 `BRIDGE_CRED_*` 七值存在（不打印值）；
   - 未知 workspace 测试应看到 `CRED-DISPATCH-BINDING-ERR` 且无 capability
     签发 / 无 declaration 回退。

## 新问题 / 注意

- **部署配置路径拼写风险（非代码缺陷）**：`folder30/newapi` 非 git，必须由
  `BRIDGE_CRED_FOLDER_REPO_MAP` 覆盖实际 `session/new.params.cwd` 拼写；控制面
  历史配置为 `/home/collin/newapi`，本任务描述用 `/work/<项目>` 口径。模板已同
  时给出两组精确映射，部署时若只配其中一组，请按实际 cwd 补齐另一组，否则
  newapi 会按硬约束明确拒绝（不会静默猜仓或回退 declaration）。
- 仓内无 `codeg_sessions.py`；若控制面还有历史 `folder id` 硬编码脚本，本次
  不需要修改，因为 acp-remote 现在从真实 session cwd（git origin 或精确 folder
  map）解析精确 repo。
- 无其他阻塞/新缺陷。
