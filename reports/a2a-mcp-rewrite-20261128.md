# A2A mcp-rewrite 包收尾报告（2026-11-28）

## 分支与基线

- 分支：`a2a-mcp-rewrite-20261128`
- 基线：远端 `main` = `ef8296d693da2e34d76a1189874f014960b4ee38`（`git ls-remote origin main` 核对）
- 分支起点：`ef8296d`（`git rev-parse HEAD` 核对）
- 远端分支头：以最后一次 `git ls-remote origin refs/heads/a2a-mcp-rewrite-20261128` 为准（见提交记录）
- 未合 main、未部署、未重启服务、未重建 dist。

## 实际落点（后端）

- **remote / 执行器**：`/tmp/a2a-mcp-rewrite-20261128`
  （控制面 `/home/collin/bridge` 在该会话中只有 `deploy/`，MCP `workspace_bash` 的
  sync 二进制缺失而不可用；因此全部 clone/build/test/git 操作都在执行器本地完成，
  报告落点即执行器。）
- Go 工具链：`/tmp/goroot`（go1.27.4 linux/amd64，每会话临时安装）
- 构建缓存：`/tmp/gocache`、`/tmp/gopath`
- 未在任何无 `.git` 的副本里改动代码；未 force push。

## 设计文档核对

任务卡指定的 `a2a-bridge-cross-runtime-design-20261128.md` §3.5/§2.2 与
`research_notes/a2a-protocol-bridge-compat-20261128-0638/report.md` §4c 在本会话的
控制面与执行器工作区中均未找到（`find` 全盘无结果）。本实现按任务卡中已列明的
§3.5/§2.2 要点执行：mcp.json 全量路径改写 + initialize 就绪门（2s/4s、6s 重试周期）。

## 改动清单

| 文件 | 说明 |
| --- | --- |
| `cmd/acp-remote/mcp_rewrite.go` | 新文件：`rewriteMCPServers` 全量路径改写、`parseMCPServers`、日志与脱敏 |
| `cmd/acp-remote/mcp_rewrite_test.go` | 新文件：全字段改写/相对路径不动/对象形态/兼容旧语义/日志脱敏 |
| `cmd/acp-remote/mcp_ready.go` | 新文件：`waitMCPReady`、`probeMCPInitialize`、`mcpReadyGate`、错误响应 |
| `cmd/acp-remote/mcp_ready_test.go` | 新文件：第三次就绪、6s 失败、握手成功/错误/超时/启动失败、wrapper 跳过 |
| `cmd/acp-remote/main.go` | 仅接线（见下），`rewriteMCPCommand` 收成薄 wrapper |

`main.go` 改动行（commit `6ad1e8e` 之后的最终版）：

- `cmd/acp-remote/main.go:1041` `rewriteMCPCommand` 改为
  `rewriteMCPServers(raw, nil, from, to, nil)` 薄 wrapper（旧语义不变）。
- `cmd/acp-remote/main.go:1446` `acpRunner` 新增 `mcpPathMap` 字段。
- `cmd/acp-remote/main.go:1584` `newAcpRunner` 从 `cfg.rt.Config().PathMap` 取映射。
- `cmd/acp-remote/main.go:1616-1637` `OnRawLine` 增加“按原始行预览改写日志”。
- `cmd/acp-remote/main.go:1641-1666` `Transform`：先全量路径改写，再在 session/new
  放行前调用 `mcpReadyGate`；失败回 JSON-RPC 错误并丢弃该行。

未触碰：colab-lab rotation 系列、`cmd/bridge/shim.go`、`cmd/bridge/mcpbridge.go`、
`internal/piauth`、presync-manifest、`internal/pathmap`（只读复用）、其它 A2A 包文件。

## 改写规则表（mcp.json / session/new.mcpServers）

支持两种 `mcpServers` 形态：codeg 数组 `[{name,command,args,cwd,env}]` 与
mcp.json 对象 `{"name":{command,args,cwd,env}}`。只处理 `method=="session/new"`；
无改动时返回原字节。

| 字段 | 改写规则 |
| --- | --- |
| `command` | 以 `/` 开头的绝对路径经 `internal/pathmap.Map` 改写；随后保留旧 `rewriteMCPCommand` 语义：basename 命中 `codeg-mcp` 时替换为实际 wrapper 路径（含相对 basename） |
| `args[i]` | 整参为绝对路径 → 按 path_map 改写；`--flag=/abs` → 改写 `=` 右侧；其它参数（`--root`、相对路径、嵌入文本）不动 |
| `cwd` | 绝对路径按 path_map 改写 |
| `env[k]` | 值本身是绝对路径 → 改写；`VAR=/abs` → 改写右侧；`:` 分隔且每段都是绝对路径的列表 → 逐段改写；其它值不动 |
| 其它字段 | 值不改动；无可改写项时整行原字节返回 |

可观测日志（`r.logf`，verbose 下输出）：

- `MCP-REWRITE-BEGIN servers=N rules=M swap=bool`
- 每个改动：`MCP-REWRITE server="<name>" field=<command|args[i]|cwd|env.K> old="..." new="..."`
- `MCP-REWRITE-END servers=N changes=K`
- 密钥类 env 名（含 TOKEN/KEY/SECRET/PASSWORD/AUTH/CREDENTIAL）的旧/新值输出 `<redacted>`。

生产接线时 `OnRawLine` 会按**原始行**先算一遍用于留日志，`Transform` 再对
pathrewrite 之后的行走一次幂等改写（`logf=nil`），因此 pathrewrite 先改掉
command/args/cwd 时日志仍能看到原始值。

## initialize 就绪门

- 位置：`session/new` 转发前（`setupIO` 的 `Transform`，同步阻塞，放行后才转发）。
- 探活：对每个待探 server 在**执行端**发起一次性 `exec`：
  `argv=command+args`，`stdin=initialize 请求`（协议版本 `2024-11-05`，id=1），
  读取 stdout 中 id=1 的 JSON-RPC 响应；`result` → 就绪，`error` → 失败。
- 清理：握手成功立即取消 exec（执行端按请求断开杀进程组）；失败/超时由
  `TimeoutS=3` 兜底杀进程组（`internal/server/proc.go` 已 `Setpgid`），不留僵尸。
- 重试：首次失败后等 2s、再等 4s（共 6s 重试周期，最多 3 次尝试）。
- 失败：返回 `MCP server "<name>" initialize failed at step=<config|start|response|initialize>: ...`，
  写回一条 JSON-RPC `-32603` 错误（沿用原请求 id）并丢弃该行；stderr 必出
  `MCP-READY-FAIL`。**不静默退回 bash**，也不切换后端。
- 逃生口：`BRIDGE_MCP_READY_GATE=off|0|false|no` 可临时关闭。

### 有意排除：codeg-mcp 隧道 wrapper（重要偏差说明）

`codeg-mcp` wrapper（`internal/mcpbridge/client.py`）在 stdin EOF 后 **0.2s** 就主动
关闭 WS，而 initialize 要 1.6–2.2s；用一次性 exec 探活该 wrapper 必然误报失败，
会阻断所有会话。且它属于 bridge 自身隧道，安装/secret 下发已由
`ensureMCPTunnel` 负责；在控制面额外起 codeg-mcp 探活进程还会加重
2 CPU / 1.8 GiB 控制面负担。

因此就绪门**只探原生 MCP server**（如 `/home/collin/.local/bin/linuxdo-mcp` →
`/work/.local/bin/linuxdo-mcp`），对 basename 为 `codeg-mcp` 或等于
canonical/effective wrapper 路径的条目记
`MCP-READY-SKIP server=... reason=bridge-wrapper` 后跳过。
若后续要覆盖 wrapper，建议在 `ensureMCPTunnel` 内用保持 stdin 打开的方式做
端到端握手，而不是复用本门的一次性 exec。

## 测试

命令（执行器，Go 1.27.4）：

```
go build ./...                       # OK
go vet ./cmd/acp-remote/...          # OK
go test ./cmd/acp-remote/...         # ok, 65 个用例通过
go test -race -run '<新增用例>' ...    # ok
```

新增/相关用例 **20 个全部 PASS**（含既有 `TestRewriteMCPCommand`、
`TestRewriteMCPCommandBasename` 继续通过）：

- 验收：`TestRewriteMCPServersAllFields`（command/args/cwd/env 全量改写）、
  `TestRewriteMCPServersNoChangesByteIdentical`（相对路径不动、原字节返回）
- 验收：`TestWaitMCPReadyThirdAttempt`（第三次才就绪仍通过，节拍 2s/4s）、
  `TestWaitMCPReadyTimeoutError`（6s 未就绪报错，含 server 名与 `step=initialize`）
- `TestRewriteMCPServersObjectShape`、`TestRewriteMCPServersCodegSwapCompat`、
  `TestRewriteMCPServersLogging`、`TestParseMCPServersBothShapes`
- `TestProbeInitializeHandshake`、`TestProbeInitializeCwdFallback`、
  `TestProbeInitializeErrorResponse`、`TestProbeInitializeNoResponse`、
  `TestProbeInitializeStartError`、`TestProbeEmptyCommand`
- `TestProbeableMCPServersSkipsBridgeWrapper`、`TestWaitMCPReadyNoServers`、
  `TestMCPReadyGateDisabledAndNoClient`、`TestRejectSessionNewErrorResponse`

## 未完成项 / 已知限制

1. 设计文档 §3.5/§2.2 与深研报告 §4c 在本会话工作区缺失，未能逐条对照原文；
   实现依据任务卡摘要，建议合入前由主控按文档复核一次。
2. 就绪门未覆盖 codeg-mcp wrapper（原因见上）；如需覆盖需改探活方式。
3. 探活按 server 串行执行；配置很多原生 server 时，首次失败的最坏耗时为
   `N×3s + 6s`。如需压缩可后续并行化。
4. 探活只透传 server 自身的 env + 后端声明 env，不含会话级 `-env` 白名单变量；
   依赖会话级变量的 server 可能探活失败而实际启动成功。
5. 尚未在真实 codeg/Pi 会话里做端到端联调（本包要求不部署、不重启）。

## 提交

- 实现初版：`6ad1e8e`（feat: mcp.json full path rewrite + initialize readiness gate）
- 本提交：wrapper 过滤修正 + 本报告（分支头以 `git ls-remote` 为准）