# MCP 隧道首派发 fail-open 修复（v2）— 20261216

Lane: `lane-mcpfailopen0633` · Branch: `fix/mcp-tunnel-failopen-v2-20261216`
Marker: `MCP-FAILOPEN-V2-0633-DONE`
Baseline: `beta` @ `3fe85af`；已前向合入当前 `beta` @ `ad49480`
工作区: `/work/mcpfailopen0633-87fcbc49/repo`（独立完整克隆，不使用共享 checkout）

## 结论

原支 `fix/mcp-tunnel-failopen-20261215@561f174` 的 fail-open 修复已按增量方式移植到当前 beta，
保留 beta 已有的 features lane、`session/load` 改写和迁移接管逻辑。相关包测试 PASS。
**本分支尚未部署，不能宣称线上已修复；部署后线上复验项见文末。**

## 背景与分叉事实

- 原支 `561f174` 基于旧 beta `6e3c366`，且不在当前 `origin/beta` 祖先链内。
- 当前 beta 已含另一版 fail-closed 修复 `75057b1`
  (`MCP-TUNNEL-FAILOPEN-2128`)，经 `26d2a95` (`MERGE-BRIDGE-BETA-2148`) 合入；
  `75057b1` 是 `3fe85af` 的祖先。
- 因此不能整树 cherry-pick `561f174`：那会回退 beta 已新增的
  `--features` lane 注入、`session/load` 改写、`rewriteMCPServerList` /
  `takeoverMCP` 迁移接管，以及 beta 侧回归测试。
- 本次只移植 beta 尚缺的严格化部分，并在冲突处保留 beta 新逻辑。

## 代码改动

### 1. wrapper 就绪门做真实 initialize 握手

`cmd/acp-remote/mcp_ready.go`

- 保留 `probeBridgeWrapper` 的存在性/可执行检查。
- 新增 `waitMCPWrapperReady` / `probeMCPWrapperInitialize` /
  `mcpWrapperProbeExecReq` / 通用 `waitMCPReadyWith`。
- wrapper 不再只做 `test -x`：通过 `/bin/sh -c` 管道先写 initialize，
  再 `sleep` 压住上游，保持 stdin 打开后做一次真实 MCP initialize 握手；
  成功立即取消 exec，失败按既有 2s/4s 节拍重试，第三次仍失败返回明确错误。
- `BRIDGE_MCP_READY_GATE=off|0|false|no` 仍是运维逃生口；
  `-mcp-tunnel=false` 显式跳过 wrapper 探活并记录 `MCP-WRAPPER-SKIP`；
  请求了 wrapper 但 `mcpWrapperEffective` 为空时直接 fail-closed。
- 原生 server 继续走一次性 stdin initialize 探活。

### 2. 延迟绑定路径补改写与就绪门

`cmd/acp-remote/deferred.go`

- 延迟绑定绕过 `setupIO` 的 `session/new` Transform，原实现会漏掉
  MCP 路径/wrapper 改写和就绪门。
- 现在先按 `mcpPathMap` / `mcpCanonical` / `mcpWrapperEffective` 改写
  `in.mcpServers`，再用 `sessionNewLineWithMCPServers` 复用 `mcpReadyGate`。
- 门失败返回 `Code: 255, ErrorCode: "mcp_tunnel_unavailable"`，日志
  `DISPATCH-DEFER-MCP-FAIL`，明确拒绝降级绑定。

### 3. 首派发失败信号

`cmd/acp-remote/main.go`

- `ensureMCPTunnel` 遇到未配置 secret 时保留旧行为 `("", nil)`，但 verbose
  模式记录 `MCP-TUNNEL-SKIP reason=secret-missing`。
- `runTargets` 的隧道失败分支记录 `MCP-TUNNEL-FAIL`，再交 `mcpTunnelStep`
  处理：可换下一个租约，最后一个远端直接致命，不回退本地 adapter。

### 4. 延迟绑定复用改写

`cmd/acp-remote/mcp_rewrite.go`

- 新增 `sessionNewLineWithMCPServers`：把裸 `mcpServers` 包成最小
  `session/new` 行。
- 新增 `rewriteMCPServersValue`：对裸值复用 `rewriteMCPServers`，
  无改动时原字节返回。
- 保留 beta 原有 `rewriteMCPServers`、`rewriteMCPServerList`、
  `isSessionStartMethod`、features lane 注入和迁移 `takeoverMCP`。

### 5. 回归测试

- `cmd/acp-remote/mcp_ready_test.go`：wrapper 握手保持 stdin、重试、
  显式错误、gate fail-closed/逃生口。
- `cmd/acp-remote/mcp_tunnel_ensure_test.go`（新增）：回退安装、安装后
  验证缺失、双路径失败、secret 上传失败、未配置 secret 旧行为。
- `cmd/acp-remote/mcp_rewrite_test.go`：`rewriteMCPServersValue` 改写与
  无改动原样返回。
- `cmd/acp-remote/main_split_test.go`：MCP 隧道失败即使有本地 adapter
  也不回退。
- `cmd/acp-remote/mcp_tunnel_failopen_test.go`：wrapper 存在时确认仍走
  保持 stdin 的 shell 管道握手，而非一次性 argv 启动。

## 测试证据

- 工具链：Go `go1.27.5 linux/amd64`（会话专属 `/tmp` 目录安装）。
- 相关包：`go test -count=1 ./cmd/acp-remote/...`
  → `ok github.com/stickland1101/bridge/cmd/acp-remote 114.913s`，EXIT=0。
- 定向回归：`go test -count=1 -v -run 'Test(MCP|WaitMCP|Probe|EnsureMCP|Lane0428|RewriteMCPServersValue|HandleStepError)' ./cmd/acp-remote`
  → PASS，EXIT=0；完整输出见
  `reports/mcp-tunnel-failopen-v2-20261216-tests.log`。
- 覆盖点包括：wrapper 缺失/不可执行、effective 为空、wrapper 正常握手、
  原生 server 仍探活、延迟绑定失败、无 secret、安装后验证、无本地回退。

## 新问题

**现象：同一修复存在两套并行实现，原支已漂移。**
beta 已有 `75057b1` 的 fail-closed 修复；原支 `561f174` 基于旧
`6e3c366`，且不是当前 beta 的祖先。两套实现都声称修复同一问题，但能力面
不同。

**证据。**
`git merge-base --is-ancestor 75057b1 3fe85af` 为真；
`git merge-base --is-ancestor 561f174 3fe85af` 为假。
`561f174` 相对 beta 缺少 features lane、`session/load` 改写、
`rewriteMCPServerList`/`takeoverMCP` 等 beta 新逻辑；整树 cherry-pick
会回退这些能力。

**影响。**
若直接整支移植，会把 beta 的工具面/恢复/迁移行为回退；若只依赖 beta
已有的 `75057b1`，又缺少 wrapper 真实握手、延迟绑定 gate 和部分显式信号。
本次采用增量移植并保留 beta 逻辑，但后续仍需避免同一问题再次分叉。

**建议 executor。**
后续合并/清理时以当前 beta 为唯一基线，先做 `ls-remote` + 本地对象核验；
对已合入的旧支只提取缺失 hunk，禁止整树 cherry-pick；在合并报告标记两套
实现的对应关系，避免再次批二冲突跳过。
（已通过 `lane_notify` milestone seq=1 报告本问题，不阻塞本分支。）

## 回测口径

- 本地：上述 `go test` 为目标包回归，覆盖 wrapper/原生 server 探活、
  延迟绑定、无 secret、安装回退、无本地回退；测试用 fake exec，不访问
  真实控制面/执行端。
- 合并：分支已前向合入当前 beta `ad49480`，合并后重新运行
  `go test -count=1 ./cmd/acp-remote/...` PASS。
- 未部署：本报告不把单测 PASS 当作线上已修复。部署后需另做线上复验。

## 部署后线上复验项（未部署）

1. 部署包含本分支的 `acp-remote` 镜像/二进制，核对运行版本 commit。
2. 正常隧道：新建会话应出现 `MCP-READY-WRAPPER-OK`，且 `lane_notify`
   工具可用；会话不应落回只有原生 bash/read/edit/write 的工具面。
3. wrapper 缺失或 `mcpWrapperEffective` 为空：`session/new` 应返回
   JSON-RPC 错误并记录 `MCP-WRAPPER-FAIL`/`MCP-READY-FAIL`，不得静默建立
   降级会话；最后一个远端失败时任务记录为致命且无本地回退。
4. 延迟绑定路径：日志应出现 `DISPATCH-DEFER-MCP-FAIL`，结果为
   `ErrorCode=mcp_tunnel_unavailable`，不得完成降级绑定。
5. 未配置 secret：verbose 日志应出现 `MCP-TUNNEL-SKIP reason=secret-missing`；
   真正请求 wrapper 时仍由就绪门拒绝。
6. 回滚/逃生口：`BRIDGE_MCP_READY_GATE=off|0|false|no` 与
   `-mcp-tunnel=false` 的行为需与文档一致，且日志能区分“显式关闭”和
   “安装失败”。
