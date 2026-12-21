# 远端 ACP adapter / mux 试点（2026-11-22）

状态：已跑通。codeg 自定义 agent `custom:claude-remote`、`custom:pi-remote` 可用；
**生产内置 `claude_code` / `pi` 未切换**，现有会话不受影响。

## 1. 架构

```text
codeg server
  └─ custom agent (binary distribution)
       └─ ~/.local/share/codeg/acp-binaries/<id>/0.1.0/linux-x86_64/acp-remote   # Go shim, ~6–7MB RSS
            └─ bridge session (WebSocket) ──► colab 执行端
                 ├─ claude: /work/acp-bun/claude-agent-acp + /work/acp-bun/claude
                 └─ pi:     /work/pi-acpinator + /usr/local/bin/pi
```

- 本地只留 Go shim（6–7MB）和 WS 连接；
- adapter 和 CLI 都在 colab（11GB 内存）；
- 路径映射：`/home/collin` → `/work`；ACP 消息里的 `/home/collin/bridge`
  由 colab 上的符号链接 `/home/collin/bridge -> /work/bridge` 接住。

## 2. Colab 准备

已验证 colab：glibc 2.39、107GB 磁盘、11GB 内存、pi 1.5.2、node v22、Go、curl。
与本地 glibc 不同，`pi-acpinator` 的预编译包**只能在这里跑**。

推荐用声明式清单安装（幂等、sha256 校验、内容寻址缓存）：

```bash
bridge artifacts ensure -backend colab -v
bridge artifacts list
```

等价于：claude-agent-acp v0.109.1（tar，sha256
`e6928844daee05acadb941e2601fe6dcef11b63e0b2db6a4a60268b176b6ac70`）、
pi-acpinator v0.1.0（sha256
`766cba2aa9fc7c08075b0fcf78a14c5a3ea3f7ca5987b2c1c486ca6e5575f310`）、
`/home/collin/bridge -> /home/collin/bridge` 符号链接。清单见
`internal/artifact/colab.json`，覆盖方式见 [docs/artifacts.md](artifacts.md)。

`acp-remote -ensure`（默认开启）会在会话启动前自动做同一件事；手工
`curl`/`tar` 不再是必需步骤。

## 3. 本地 shim：`cmd/acp-remote`

- 通过 bridge `internal/sessionclient` 把本地 stdin/stdout 代理到远端 session；
- `-backend` 强制远端；`-cwd` 走 `path_map`；`-adapter` 是远端可执行文件；
- `-env` 白名单转发环境变量，`-set KEY=VALUE` 覆盖；
- `-ensure`（默认开）启动前按 adapter 路径检查，缺失时用 `bridge artifacts` 清单自动安装；
- `-fallback` 在指定远端不可用时改选其它远端；`-local-adapter` 在远端安全失败时回退本地；
- 敏感 env 写远端 `0600` 文件，`BRIDGE_TRACE_ID`/`BRIDGE_TASK_ID` 随会话下发；
- `-env-from` 默认读 `~/.config/bridge/acp-remote.env`（0600），文件值优先于
  进程环境，换文件即可轮换密钥；
- `-path-rewrite`（默认开）按 `path_map` 双向改写 ACP 消息里的已知路径字段；
- `-mcp-tunnel`（默认开）安装 `/usr/local/bin/codeg-mcp` WebSocket 客户端并
  下发 secret/URL；公网入口见 [docs/mcp-tunnel.md](mcp-tunnel.md)；
- 远端 Meta 帧会带完整 argv（含 token），shim 的 `-log` 已对
  `*TOKEN*/*KEY*/*SECRET*/*PASSWORD*/*AUTH*` 做脱敏；
- 本地 RSS 6.1–6.8MB（实测），远端 adapter/CLI 不占本地 cgroup。

构建/分发：

```bash
cd /home/collin/bridge
go build -o ~/.local/bin/acp-remote ./cmd/acp-remote
mkdir -p /tmp/acp-remote-dist
cp ~/.local/bin/acp-remote /tmp/acp-remote-dist/
tar czf /tmp/acp-remote-dist/acp-remote.tar.gz -C /tmp/acp-remote-dist acp-remote
sha256sum /tmp/acp-remote-dist/acp-remote.tar.gz
python3 -m http.server 18766 --bind 127.0.0.1 --directory /tmp/acp-remote-dist
# 安装/更新后即可停掉 HTTP 服务
```

## 4. codeg 自定义 agent

通过 codeg 官方 API 创建 binary 自定义 agent（服务 token 从
`/etc/systemd/system/codeg.service` 的 `CODEG_TOKEN` 读取）：

```text
POST /api/acp_save_custom_agent
{"params":{
  "registryId":"claude-remote",
  "name":"Claude Remote (bridge)",
  "version":"0.1.0",
  "distributionKind":"binary",
  "source":"registry",
  "supportsMcp":true,
  "spec":{"binary":{"linux-x86_64":{
    "archive":"http://127.0.0.1:18766/acp-remote.tar.gz",
    "cmd":"./acp-remote",
    "args":["-backend","colab","-cwd","/home/collin/bridge",
            "-adapter","/work/acp-bun/claude-agent-acp",
            "-set","CLAUDE_CODE_EXECUTABLE=/work/acp-bun/claude",
            "-set","HOME=/tmp","-log"],
    "env":{ ...claude_code 的 agent env... },
    "sha256":"<tarball sha256>"
  }}}}}

POST /api/acp_download_agent_binary
{"agentType":"custom:claude-remote","version":"0.1.0","taskId":"<uuid>"}
```

`pi-remote` 同理，args 换成：

```text
-adapter /work/pi-acpinator
-env PI_ACPINATOR_PI_BIN,PI_ACPINATOR_APPROVAL,PI_ACP_APPROVAL_MODE
-set PI_ACPINATOR_PI_BIN=/usr/local/bin/pi -set HOME=/tmp
```

安装后的二进制缓存：

```text
~/.local/share/codeg/acp-binaries/claude-remote/0.1.0/linux-x86_64/acp-remote
~/.local/share/codeg/acp-binaries/pi-remote/0.1.0/linux-x86_64/acp-remote
```

创建时的完整 spec（含 env 密钥）备份在：

```text
~/.local/state/bridge/custom-agent-claude-remote.json   # 0600
~/.local/state/bridge/custom-agent-pi-remote.json       # 0600
```

使用：

```bash
codeg-cli run -a custom:claude-remote -w /home/collin/bridge -q "Reply with exactly: CUSTOM_REMOTE_OK"
codeg-cli run -a custom:pi-remote     -w /home/collin/bridge -q "Reply with exactly: PI_CODEG_OK"
```

注意：`acp_list_agents` 里这两个自定义 agent 的 `is_acp_adapter=false`
（codeg 只给内置 catalog 的 registryId 标 true）。实测 `codeg-cli run` 仍然
按 ACP 协议工作（initialize/session/prompt 全部正常）；codeg UI 若按该标记
隐藏 ACP 视图，可能只能从 CLI/API 使用。

## 5. 实测结果

### 5.1 本地 initialize A/B（同一 agent env）

| 版本 | adapter 自身 RSS | 子树 RSS | 备注 |
|---|---:|---:|---|
| Node `claude-agent-acp` 0.109.0 | 76.5MB | 91.8MB | 子进程 15.3MB |
| Bun 单文件 0.109.1 | 57.3MB | 122.1MB | 子进程 64.8MB（initialize 阶段差异大） |

initialize 阶段子进程不稳定，**adapter 自身** Bun 比 Node 小约 19MB。

### 5.2 远端真实会话 A/B（colab，同环境）

| 版本 | adapter | CLI | 远端合计 | 本地 shim |
|---|---:|---:|---:|---:|
| Node 0.109.1 | 113.0MB | 196.8MB | **309.8MB** | 6.6MB |
| Bun 0.109.1 | 90.1MB | 205.6MB | **295.7MB** | 6.7MB |

- Bun adapter 自身小约 **23MB**；CLI 因版本/实现差异大 8.8MB；
- 整会话 Bun 低约 **14MB（4.5%）**；
- 真正的收益是**本地 250–390MB → 6–7MB** 的卸载，而不是 Bun 对 Node 的差值；
- 两者 prompt 均 `end_turn`，返回 `CUSTOM_REMOTE_OK` / `BUN_AB_OK`。

### 5.3 pi-acpinator

- client 级：prompt 返回 `PI_RUST_OK`，本地 shim 6.8MB；
- codeg 自定义 agent：`PI_CODEG_OK`，initialize 448ms，`turn_complete end_turn`；
- 远端 pi 在 colab 运行，本地无 pi adapter/CLI；
- 预编译二进制需要 **glibc 2.39**；本机（Debian）跑不了，colab 可以。

### 5.4 mux 前提验证（一条 ACP 连接多 session）

同一 Bun adapter、一条 shim 连接上创建 2 个 session，两个 prompt 都 `end_turn`：

| 项 | 数值 |
|---|---:|
| adapter | 93.9MB |
| 两个 CLI | 206.7MB + 197.6MB |
| 远端合计 | **498.2MB** |
| 本地 shim | 6.3MB |

结论：`claude-agent-acp` 支持 ACP v1 多 session；mux 能省掉**第二个 adapter
的 ~94MB** 和**第二个本地 shim**，但每个 session 的 ~200MB CLI 省不掉。
codeg 目前每个连接 spawn 一个自定义 agent，要真正共享还需要一个 mux daemon
（见第 8 节）。

## 6. 限制与风险

1. **colab 并发上限**：`bridge status` 显示 colab `1/2`，`max_sessions=2`。
   每个 codeg 远端会话占一个 bridge session；超过 2 个并发会排队/失败。
   `agent` 后端当前 6/6 饱和。远端 agent 适合少量重会话，不适合替代全部本地会话。
2. **codeg-mcp 不可用**：远端 Claude 会话提示
   `MCP server "codeg-mcp" failed to start`。ACP 的 host fs/terminal 仍由 codeg
   提供；但 codeg-mcp 的 feedback/sessions/automations/taskboard 工具在 colab 上
   不可用。需要 MCP-over-ACP 或把 codeg-mcp 以远程 MCP 方式接过去。
3. **`is_acp_adapter=false`**：自定义 agent 在 codeg 的 agent 列表里标记为非 ACP；
   `codeg-cli` 实测可用，UI 的 ACP 视图可能受限。
4. **密钥在远端 argv**：远端 adapter 的 `/usr/bin/env KEY=VALUE` 会出现在 colab
   的进程参数里（本机 codeg-mcp 也有类似 argv token）。shim 的日志已脱敏；
   spec 备份 0600；colab 视作可信执行端。
5. **glibc**：`pi-acpinator` 预编译需 2.39；本机不满足，只能跑在 colab。
   如需本地 pi Rust 试点，需要 musl/旧 glibc 构建或 Docker。
6. **更新包**：修改 shim 后要重新打 tar、起 HTTP 服务、`acp_clear_binary_cache`
   或删掉对应 `acp-binaries/<id>/<version>` 再 `acp_download_agent_binary`。
7. **路径**：依赖 colab 的 `/home/collin/bridge -> /work/bridge` 符号链接；
   ACP 消息里的绝对路径不会经过 bridge 的 path_map。
8. **生产未切换**：内置 `claude_code`/`pi` 仍是 npx 本地 adapter；自定义
   `custom:claude-remote`/`custom:pi-remote` 是 opt-in。这样远端容量不足时
   不会影响普通本地会话。

## 7. 回滚 / 清理

```text
POST /api/acp_delete_custom_agent {"registryId":"claude-remote","deleteTranscripts":false}
POST /api/acp_delete_custom_agent {"registryId":"pi-remote","deleteTranscripts":false}
```

- 删除二进制缓存：`~/.local/share/codeg/acp-binaries/{claude-remote,pi-remote}/`
- 删除 spec 备份：`~/.local/state/bridge/custom-agent-{claude-remote,pi-remote}.json`
- 停 HTTP 包服务：`pkill -f '^python3 -m http.server 18766'`
- colab 清理（按需）：`/work/acp-bun*`、`/work/pi-acpinator`、npm 全局
  `@agentclientprotocol/claude-agent-acp`、`/home/collin/bridge` 符号链接
- 本机临时目录：`/tmp/acp-remote-dist`、`/tmp/acp-bun-0.109.1`、`/tmp/bridge-acp-remote`
- 不影响内置 `claude_code`/`pi`；不需要重启 codeg。

## 8. 下一步

1. **mux daemon**：在 colab 常驻一个 adapter，多个 codeg 自定义 agent 通过一个
   小的 session 路由接上去；ACP v1 多 session 已验证可行。预计每个额外会话省
   ~94MB adapter + 本地 shim，但 CLI 仍按会话计。参考
   <https://github.com/agentprism/agentprism-workflows/commit/a1a0f2350d48f74faed45e73fb09461b616f43f7>、
   <https://www.npmjs.com/package/@bytespell/amux>。
2. **MCP-over-ACP / 远程 codeg-mcp**：让远端 adapter 能使用 codeg-mcp 的工具。
3. **自动回落**：远端无槽位时，shim 回落到原 npm adapter（本地），避免新会话失败。
4. **容量**：增加执行端 / 提高 colab `max_sessions` / 让 `agent` 后端接 claude。
5. **UI 支持**：推动 codeg 给自定义 ACP agent 正确的 `is_acp_adapter` 标记。

## 9. 参考

- <https://github.com/agentclientprotocol/claude-agent-acp>
- <https://github.com/ahmadaccino/pi-acpinator>
- <https://github.com/moabualruz/claude-code-cli-acp>
- <https://raw.githubusercontent.com/nodejs/node/v26.x/doc/api/cli.md>
- <https://github.com/anthropics/claude-code/issues/102559>
- <https://github.com/agentclientprotocol/claude-agent-acp/issues/1454>
- ACP 多 session 设计参考：
  <https://raw.githubusercontent.com/deepseek-ai/deepseek-harness/refs/heads/master/.agents/notes/archived/feature/2026-06-14-acp-multi-session.md>
