# Postmortem: 2026-11-22 执行端 `start_failed` 导致 ACP 全线 `Internal error`

## 现象

codeg 侧所有 claude 会话立刻失败，UI 只显示：

```
Internal error: { "details": "Claude Code process exited with code 1" }
```

错误文案来自 `@agentclientprotocol/claude-agent-acp`（`acp-agent.js` 的
`failAllTurns(..., "process exited with code 1")`），本身不含任何原因。

## 时间线（本地时区）

| 时间 | 事件 |
| --- | --- |
| 01:38:32 | `bridge-runner.service`（宿主执行端）被 stop |
| 01:38:58 | 手工 `docker run bridge-executor`（镜像 `bridge-executor:2.0.0-colab-sched`） |
| 01:39+ | 所有 session 路由到该容器，`docker logs` 出现 `fork/exec /opt/bridge/bin/claude: no such file or directory`、`exec: "pi": executable not found in $PATH` |
| 01:49:54 | stop+rm 容器，`systemctl enable --now bridge-runner`，隧道重新挂载 |
| 01:54 | 远端 claude 直连复测通过（`-p` 会话返回真实输出） |

## 根因

`bridge-executor` 镜像只有 bridge 守护进程和最小工具集，compose 只挂 `/work`：

- 镜像内没有 `claude` / `claude-real`（`/opt/bridge/bin` 未挂载）；
- 镜像内没有 node → 没有 `pi`；
- 但 `serve` 照常挂上隧道，`/v1/health` 返回正常。

于是执行端是「**健康但不可用**」：relay 认为 `agent` 后端在线，调度器
（`local full, spill remote`）把新会话送过去，执行端在 `startSession` 里 fork 失败 →
`session start failed ... no such file or directory` → `reject("start_failed")` →
shim 拿到的 `Welcome{resync, reason: "start_failed"}` 是致命错误 → 退出码 255 →
claude 进程 exit 1 → ACP `Internal error`。

放大因素：

1. 透明模式下 agentwrap 把 `BRIDGE_FALLBACK` 强制置 `0`（因为 argv 里的 MCP 已被
   改写成执行端 relay，本地重跑会去 exec 不存在的路径），所以**一处远端故障 = 整条会话死亡**；
2. 8 条 `start_failed` 留下的远端租约（PID 已死）继续占着 `est_remote_mb`，
   加上多个 `pi --mode rpc` 会话各自的 3 个 MCP 子进程（≈160MB/个），把 cgroup
   余量压到 headroom≈105MB，进一步把后续会话都推向远端。

## 修复

1. **止血**：停掉坏容器，恢复 `bridge-runner.service`（`enable` + `Restart=always`）。
2. **执行端启动预检**（`cmd/bridge/serve.go`）：新增 `BRIDGE_PREFLIGHT_BINS`，
   声明的运行时缺一个就 `PREFLIGHT-FAIL` 并退出，绝不挂载。`/opt/bridge/bridge.env`
   已设 `pi,/opt/bridge/bin/claude`。
3. **控制面 fail-open**（`cmd/bridge/agentwrap.go` + `cmd/bridge/shim.go`）：
   透明模式不再禁止回落——agentwrap 把**原始 argv** 以 `BRIDGE_FALLBACK_ARGS`（JSON）
   传给 shim，远端在起进程阶段失败时用原始 argv 本地重跑。
4. **文档**：`docs/docker-deploy.md` §6 重写为「执行端必须自带 agent 运行时」，
   并写明 alpine/musl 与 glibc 二进制（`claude-real`、Node SEA）不兼容。

## 验证

- 单测：`TestMissingBins` / `TestSplitComma` / `TestParseArgvJSON`；`go test ./...` 全绿。
- 故障复现（隔离端口，真实 relay+serve，远端二进制故意写错）：
  `SHIM-OUT code=255 fallback=true` → `FALLBACK-ARGS 使用原始 argv（6 项）` →
  `FALLBACK-LOCAL` → 本地拿到**原始** `--mcp-config`，rc=0。
  修复前这条路径是 `fallback=0` → 退出 1 → `Internal error`。
- 生产链路：`claude-sched → agentwrap → shim → relay → 执行端 claude` 返回
  `AGENTWRAP-OK`，`SHIM-OUT code=0`。
- 执行端重启后日志：`preflight ok: session runtimes [pi /opt/bridge/bin/claude]`
  + `reverse: connected name=agent ... mux=v2`。

## 仍需注意

- Docker 化执行端**尚未可用**：`deploy/docker/Dockerfile` 的 alpine 基底跑不了
  glibc 的 `claude-real`。要走容器路线，按 `docs/docker-deploy.md` §6 换 glibc 基底
  （或装 gcompat）并挂载工具链；在此之前保持 systemd 执行端。
- 任何执行端改动后，先确认三件事再放任流量：`preflight ok`、`reverse: connected`、
  以及一次真实 `-p` 会话（而不只是 `/v1/health`）。
