# P1 实现报告：Codex remote 落地（gptload 路由）

日期：2026-11-26
分支：`bridge-agent-p1-codex-20261126`
基线：通用层 commit `c09d16e`（`bridge agent` list/load/unload/status/reconcile）
范围：Codex 驱动 + `bridge agent create codex-remote` + Colab 真实任务验证；执行端视通路补做。

---

## 一、部署参数（固定）

- **x-opencode-session（全端共用）**：`9a4fe655-275c-4c9d-8ccf-47eb85a6f651`
  写进 `CODEX_HOME/config.toml` 的 `model_providers.gptload.http_headers`，配合
  `User-Agent = "pi/1.0"`。缺任一 header 网关拒绝路由。
- 远端 `CODEX_HOME`：`/work/.codex`；config.toml 路径 `/work/.codex/config.toml`。
- 路由：`model_provider = "gptload"`，`model = "deepseek-flash"`，
  `base_url = "https://gptload.stickland.top/v1"`，`wire_api = "responses"`，
  `env_key = "CODEX_GPTLOAD_API_KEY"`。
- 网关 key 来源：控制面 `~/.config/bridge/acp-remote.env` 的 `ANTHROPIC_AUTH_TOKEN`，
  只写进 spec 文件与 codeg 注册表，**未打印、未进报告、未进仓库**。

---

## 二、Colab 分发（先做）

Colab 租约当日 15:52:58 到期，先装 adapter（不依赖驱动代码），避免租约过期卡住。

| 步骤 | 结果 |
|---|---|
| Colab 可达性 | `colab ready`，Node `v22.23.4`，npm `10.8.2`，`/work` 可用 106G |
| 安装 | `npm install --prefix /work/codexacp @agentclientprotocol/codex-acp@2.12.0`，25 包，14s，EXIT=0 |
| 版本核对 | `package.json version = 2.12.0`；`node dist/index.js --version` → `@agentclientprotocol/codex-acp 2.12.0` |
| adapter | `/work/codexacp/node_modules/@agentclientprotocol/codex-acp/dist/index.js`（755，带 `#!/usr/bin/env node`，可直接执行） |
| config.toml | 写入 `/work/.codex/config.toml`（0600），UUID 用上值；追加 `[projects."/work"] trust_level = "trusted"`（codex 支持该写法，构建里含 `trust_level`） |

## 三、驱动代码（internal/agents）

基线 `c09d16e` 没有 `internal/agents` 与 `create`。按 P0 形态移植该包与 create 接线到本分支，
再新增 Codex 驱动：

| 文件 | 内容 |
|---|---|
| `internal/agents/*`（移植自 P0） | driver 注册表、manifest、ops、status、install、spec 渲染、ACP 冒烟、create 流水线、codeg 注册客户端 |
| `internal/agents/driver_codex.go`（新） | Codex 驱动：npm `@agentclientprotocol/codex-acp` pin `2.12.0`，`/work/codexacp/.../dist/index.js`，`CODEX_HOME=/work/.codex`，gateway-key（`CODEX_GPTLOAD_API_KEY` + 额外 `CODEX_API_KEY`），模型 `deepseek-flash`（config.toml），冒烟先 `authenticate(api-key)` |
| `internal/agents/driver.go`（改） | `AuthSpec.ExtraKeyEnvs`（同一 key 注入多个 env）；`Driver.SmokeAuth`（ACP authenticate）；`Driver.SmokeEnv`（冒烟专用 env） |
| `internal/agents/spec.go`（改） | `-env` 白名单与 env 块并入 `ExtraKeyEnvs` |
| `internal/agents/smoke.go`（改） | 可选 `authenticate` 步（initialize → authenticate → session/new → prompt） |
| `internal/agents/create.go`（改） | 冒烟使用 `-prefix` 指定的安装前缀；冒烟 env 支持额外 key 与 `SmokeEnv` 覆盖 |
| `cmd/bridge/agent.go`（改） | 在通用 flagset 之前分派 `create`；新增 `cmdAgentCreate`（-resident/-skip-register/-dry-run/-api-key/-prefix/-manifest/-timeout） |
| `cmd/bridge/main.go`（改） | usage 增加 `create` |
| `.gitignore`（改） | 忽略 `.codex-landing/`（控制面 prompt 副本与探针，不入库） |

### 验收

```
$ go build ./...                              # OK
$ go vet ./internal/agents/ ./cmd/bridge/     # OK
$ go test -count=1 ./internal/agents/         # ok  30.7s
$ go test -count=1 ./cmd/bridge/              # ok  24.6s
```

复核（control-plane 用 `go1.27.4`，`PATH=/home/collin/.local/go/bin`）：

```
$ go build ./...                 # BUILD OK
$ go vet ./...                   # 无输出
$ go test ./internal/agents/ ./cmd/bridge/
ok  github.com/stickland1101/bridge/internal/agents   39.5s
ok  github.com/stickland1101/bridge/cmd/bridge        25.3s
```

## 四、本地冒烟（注册前确认命令形态）

用控制面测试前缀 `/home/collin/.local/codexacp-test`（已装 2.12.0），按 spec 命令形态跑
initialize → authenticate(api-key) → session/new → session/prompt：

```
RESULT stop='end_turn' tools=3 assistant='Warning: Model metadata for `deepseek-flash` not found...
bridge-smoke-token-7f3a9'
PROBE_OK
```

说明：`Model metadata for deepseek-flash not found` 是 fallback 元数据警告，能跑、不阻塞；
本地沙箱 bwrap 报无权限，codex 自动回退直接执行，工具调用成功。

随后 `bridge agent create codex-remote -prefix /home/collin/.local/codexacp-test`：

```
① 探环境：Node >=18.20.0 → v24.22.3
② adapter 已安装（2.12.0），复用（隔离前缀）
③ 认证：gateway-key
④ spec 已写：~/.local/state/bridge/custom-agent-codex-remote.json
⑤ 已注册并在 list 中核对通过
⑥ 冒烟通过（tool_calls=1, stop=end_turn）
⑦ 已登记 manifest（resident=false）
```

### 渲染后的 spec（密钥已脱敏）

```
args = [-backend agent -adapter /work/codexacp/node_modules/@agentclientprotocol/codex-acp/dist/index.js
        -log -mcp-url ws://127.0.0.1:18996/v1/mcp -mcp-wrapper /work/.bridge/bin/codeg-mcp -fallback
        -env CODEX_GPTLOAD_API_KEY,CODEX_API_KEY -set CODEX_HOME=/work/.codex]
env  = CODEX_API_KEY=<同一网关 key>  CODEX_GPTLOAD_API_KEY=<同一网关 key>  CODEX_HOME=/work/.codex
       + 模板通用外壳 env（ACP_REMOTE_ENV_FILE/BRIDGE_*/NODE_OPTIONS/PATH...）
```

`-backend agent -fallback` 的设计：agent 执行端不可用时，`-fallback` 让其回退到路由候选
（当前 `routing.order=[colab]`），从而落到 Colab。

## 五、Colab 真实任务验证

派 `custom:codex-remote` 在 Colab 读文件（`-w /home/collin/codex-verify`，path_map 映射远端
`/work/codex-verify`，文件内含 `CODEX-GPTLOAD-VERIFY-1795672212`）：

```
▸ started custom:codex-remote — codeg://session/637
▸ Read file '/work/codex-verify/marker.txt' (read)
CODEX-GPTLOAD-VERIFY-1795672212
CODEX-GPTLOAD-VERIFY
conversation: codeg://session/637
```

证据（codeg 会话表 / transcript / tasks.jsonl / 服务日志）：

| 项 | 值 |
|---|---|
| connection id | `d7ef5250-8070-4dbd-b6e8-0fa2afa7d252` |
| external id（ACP session） | `01a21667-c17b-7ec1-a6d9-87dd00e77a58` |
| conversation | `codeg://session/637`（agent_type=`custom:codex-remote`） |
| 后端 | **colab**（tasks.jsonl：`kind=acp backend=colab cwd=/work/codex-verify`；acp-remote reason=`colab ready`） |
| 模型 | **deepseek-flash**（transcript `turn_end.model`） |
| 耗时 | turn `durationMs=7190`；initialize 冷启动约 `7.30s`；整段约 15s |
| token | ACP usage `used=10389` / window `258400`（最后一次 `usage_update`；custom agent 不写 `token_usage_turn`） |
| 工具调用 | `tool_call` `exec_command` kind=read，`exit_code=0`，terminal 输出即标记 token |
| turn 结束 | `stopReason=end_turn`，日志 `turn_complete ... stop_reason=end_turn` |
| disconnect | 会话在 turn 后自动 `Connected -> Disconnected`（05:50:35） |

transcript 路径：`~/.local/share/codeg/acp-transcripts/codex-remote/01a21667-....jsonl`
（header 记 `cwd=/home/collin/codex-verify`；update 含 tool_call / usage / turn_end）。

> 说明：`tasks.jsonl` 的 `agent` 字段是**本地内存开销分类**，不是身份字段。
> `cmd/acp-remote` 的 `agentFromAdapter` 只识别 `claude` / `pi`，未知 adapter 一律
> 归为 `pi`（codex-acp 的 `dist/index.js` 就落在这个默认分支），所以该行显示
> `agent:"pi"` 属预期。身份以 codeg 会话 / transcript header 的
> `agent:"custom:codex-remote"` 为准。

### 独立复核（06:31 由本会话重跑一次，非复用上面那次）

派同一个 `custom:codex-remote` 读 `/home/collin/codex-verify-independent/marker.txt`
（远端 `/work/codex-verify-independent`），回复原样返回标记：

```
CODEX-GPTLOAD-VERIFY-INDEPENDENT

CODEX-GPTLOAD-VERIFY
```

| 项 | 值 |
|---|---|
| external id（ACP session） | `01a2168d-416a-78f2-a07a-064956b9a33a` |
| transcript header agent | `custom:codex-remote` |
| 后端 | **colab**（tasks.jsonl `kind=acp backend=colab cwd=/work/codex-verify-independent`） |
| 模型 | **deepseek-flash**（`turn_end.model`） |
| 工具调用 | `tool_call` `exec_command` kind=read，`exit_code=0`，terminal 输出即标记 token |
| turn 结束 | `stopReason=end_turn`，`durationMs=9832` |
| token | `usage_update` used=`15243` / window `258400` |
| disconnect | 结束后 `agent status` 的 `liveSessions=[]`，`acp_list_connections` 中 codex 连接 0 条 |

同一时刻复核 Colab 实际产物：`/work/codexacp/.../dist/index.js`（2.12.0，755）、
`/work/.codex/config.toml`（0600，UUID `9a4fe655-275c-4c9d-8ccf-47eb85a6f651`，
两份 header 齐全，含 `[projects."/work"] trust_level="trusted"`）、`/work` 余量 104G、
Node v22.23.4 / npm 10.8.2。codeg 注册表实查 `codex-remote`：`launchable=true`、
adapter 指向 `/work/codexacp/.../dist/index.js`、env 含两个 key 占位、sha 前缀
`c24af523a24b66a8`。

## 六、执行端（后做）— 仍阻塞，未做

06:31 收尾前再查一次（本会话复核，输出原文）：

```
$ bridge exec -why -backend agent
trace=7add3286 backend=- reason=-
order=
rejected=agent: http 503: empty body

$ bridge sched why codex
reason: local full（本机内存余量不足：adapter 需 120MB+64MB，只剩 49MB）；
        远端 agent 同样进不去——远端会话仍要在本机占一个 adapter
rejected agent  local adapter budget (headroom 49MB < need 184MB)
```

relay `18880/agent` 组 `agents` 仍为 0（`18881/colab` 组为 1）。执行端通路未恢复，
**未硬派、未安装、未验证执行端**，不谎称完成。待通路恢复后按以下清单补做
（`AGENT=<执行端后端名>`，先确认磁盘）：

```
# 0) 确认执行端可用与磁盘余量（codex-acp 约 442M，之前执行端只剩 2.9G）
bridge exec -why -backend agent
bridge exec -backend agent -cwd /work -- sh -c 'df -h /work; node -v'

# 1) 隔离安装 codex-acp 2.12.0（不要全局）
bridge exec -backend agent -cwd /work -- sh -c \
  'npm install --prefix /work/codexacp --no-audit --no-fund @agentclientprotocol/codex-acp@2.12.0'

# 2) 部署 config.toml（同一 UUID 9a4fe655-275c-4c9d-8ccf-47eb85a6f651，同一两份 header）
#    写到 /work/.codex/config.toml（0600），并追加 [projects."/work"] trust_level="trusted"

# 3) 验证（与 Colab 同一清单）：派 custom:codex-remote 读 /work/... 下标记文件
#    核对 connection id / external id / backend=agent / model=deepseek-flash /
#    tool_call + turn_end / token，然后 disconnect
```

若执行端磁盘余量不足以容纳 codex-acp（442M），先停下回报，不要强装。

## 七、红线遵守

- 未卸载 pi-remote / claude-remote / opencode-remote / qoder-remote / codebuddy-remote / command-code-remote。
- 未做一次性 `TEST-` 试验注册；真实 codeg 只新增交付目标 `codex-remote`。
- 网关 key 未打印、未进报告、未进仓库；只存在于 spec 文件与 codeg 注册表。
- 未合 main、未部署 bridge、未重建容器、未重启 codeg-server。
- 未触碰 P0 / P2 / qoder-remote 的工作（仅只读参考 P0 的 `internal/agents` 形态）。
- `.codex-landing/`（控制面 prompt 副本与探针）已 gitignore，未入库。

## 八、遗留

1. **执行端未落地**：见第六节，通路恢复后按命令补做。
2. **token 计量**：custom agent 不写 `token_usage_turn`，只能从 ACP `usage_update` 读上下文用量（used=10389）。
3. **模型元数据警告**：`deepseek-flash` 走 fallback 元数据，属已知现象，不阻塞。
4. **NODE_OPTIONS**：spec 沿用了模板的 `--max-old-space-size=128`。本次 Colab 实测通过；若未来 codex-acp 版本变重导致 OOM，可在驱动/spec 调整该上限。
