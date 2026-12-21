# Codex/网关死模型 pin 修复报告（2026-12-11）

## 0. 结论摘要

- 目标模型：`deepseek-v4.1-flash`（网关 group 33 现网模型），已收敛为单一常量 `gatewayFlashModel`。
- 实际落点与任务背景有偏差：**当前 main (`2459f33`) 的 `internal/agents/driver_codex.go:29` 已经是 `codexModel = "deepseek-v4.1-flash"`**，由祖先提交 `22c4d26 fix(codex): pin codex model to deepseek-v4.1-flash` 落地；此处并无存活的死 pin。本次把该常量改为引用共享常量，防止后续再次写死。
- 真正仍存活的死 pin 在 **command-code 路径**：`internal/agents/config.go:207/208/254` 与 `internal/agents/driver_commandcode.go:20/22/32/103`，以及两个 a2a 测试脚本的网关 model env。已全部改为 `deepseek-v4.1-flash` / 共享常量。
- 新增测试 `TestCodexDefaultModelIsCurrentGatewayFlash`，断言默认 codex 模型为 `deepseek-v4.1-flash`。
- 相关回归测试全绿；未合 main、未部署、未重启、未改生产配置/凭据、未触碰其他 lane 工作区。

## 1. Gate0 落点核查（全部通过）

| 检查项 | 实测 | 结论 |
|---|---|---|
| hostname | `8da3101a1f3b` | 非控制面 `hcss-ecs-47d5`，通过 |
| `/work/gitcred-stage/.git-credentials` | 存在 | 通过（未使用错误的 `/work/credstage`） |
| `/work` | 存在 | 通过（Kata 沙箱无 `/work`） |
| 租约 staging 证据 | `/work` 下存在多个真实 git 仓库（如 `/work/bridge-lane-tmpdir`、`/work/colab-merge-piacp` 等） | 通过，判定为租约主机 |
| 目标隔离目录 | `/work/bridge-lane-codexpin`（本次新建） | 仅在此目录操作 |
| `/work/bridge` | 存在但未读取/未修改 | 保持其他 lane checkout 不变 |
| `/work/bridge-lane-tmpdir` | 存在但未读取/未修改 | 保持 TMPDIR lane 不变 |

## 2. 磁盘检查

```
$ df -h /work
Filesystem      Size  Used Avail Use% Mounted on
overlay         108G   17G   91G  16% /
```

剩余 91G，远高于 2G 阈值，无 `DISK-LOW`。

## 3. 克隆与分支

- 远端实测（staged 凭据，`git -c credential.helper='store --file=/work/gitcred-stage/.git-credentials'`）：
  - `refs/heads/main` = `2459f33ac8cf3040de6a6db44898075e24ae41ec`（与预期一致）
  - `refs/heads/fix/codex-dead-model-pin-20261211` = **不存在**（未 force-push，无覆盖风险）
- 克隆命令（tree:0 + 单分支）：
  `git clone --filter=tree:0 --no-checkout --single-branch --branch main https://github.com/stickland1101/bridge.git /work/bridge-lane-codexpin`
- 显式 refspec 补取：
  `git fetch --filter=tree:0 origin refs/heads/main:refs/remotes/origin/main`
- 工作分支：`fix/codex-dead-model-pin-20261211`，基底 `origin/main` = `2459f33`，未使用 `--no-filter` / `--unshallow` / `--find-object` 等禁止操作。

## 4. 全仓 grep：全部 `deepseek-flash` 命中与逐一判定

基线（干净 main）共 **46 行命中，分布在 15 个文件**。完整原始输出：

```text
cmd/acp-remote/main_split_test.go:243:	raw := `{"env": {"ANTHROPIC_MODEL": "from-settings", "ANTHROPIC_DEFAULT_HAIKU_MODEL": "deepseek-flash", "ANTHROPIC_AUTH_TOKEN": "sk-settings"}}`
cmd/acp-remote/main_split_test.go:267:	if byKey["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "deepseek-flash" {
cmd/acp-remote/main_test.go:226:	raw := `{"env": {"ANTHROPIC_MODEL": "claude-fable-5-2", "ANTHROPIC_DEFAULT_HAIKU_MODEL": "deepseek-flash", "ANTHROPIC_AUTH_TOKEN": "sk-settings", "ANTHROPIC_API_KEY": "key-settings", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", "NUM": 42, "BAD-NAME": "x"}, "other": true}`
cmd/acp-remote/main_test.go:234:	if env["ANTHROPIC_MODEL"] != "claude-fable-5-2" || env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "deepseek-flash" {
docs/claude-offload-mcp-tunnel.md:23:| 模型 | 网关只有 `deepseek-flash` 可用；远端环境已切到它 |
docs/claude-offload-mcp-tunnel.md:126:`https://gptload.stickland.top` 目前只有 `deepseek-flash` 可用，故：
docs/claude-offload-mcp-tunnel.md:129:ANTHROPIC_MODEL=deepseek-flash
docs/claude-offload-mcp-tunnel.md:130:ANTHROPIC_REASONING_MODEL=deepseek-flash
docs/claude-offload-mcp-tunnel.md:131:ANTHROPIC_DEFAULT_{FABLE,OPUS,SONNET,HAIKU}_MODEL=deepseek-flash
docs/claude-offload-mcp-tunnel.md:183:| `deepseek-flash` | 200 |
docs/claude-offload-mcp-tunnel.md:188:是因为它走 sonnet→`ANTHROPIC_DEFAULT_SONNET_MODEL=deepseek-flash`。远端
docs/claude-offload-mcp-tunnel.md:189:`claude.env` 已统一 deepseek-flash，所以 offload 会话能在 ~10s 内完成。
internal/a2aacp/acp.go:46:	// "model" after session/new (claude-agent-acp selects deepseek-flash with
internal/agents/config.go:207:	if _, ok := models["deepseek-flash"]; !ok {
internal/agents/config.go:208:		return fmt.Errorf("providers.gptload.models 缺少 deepseek-flash")
internal/agents/config.go:254:					"deepseek-flash": map[string]any{},
internal/agents/config_test.go:16:	      "models": [{"id": "deepseek-flash"}]
internal/agents/config_test.go:49:	if !strings.Contains(string(providers), `"deepseek-flash"`) {
internal/agents/config_test.go:50:		t.Errorf("providers.json 应含 deepseek-flash: %s", providers)
internal/agents/config_test.go:52:	// 探针只认模型行 gptload/deepseek-flash：command-code 1.93.2 的
internal/agents/config_test.go:56:	if !strings.Contains(got, "gptload/deepseek-flash") {
internal/agents/config_test.go:82:	ok := []byte(`{"providers":{"gptload":{"models":[{"id":"deepseek-flash"}],"headers":{"x-opencode-session":"x"}}}}`)
internal/agents/config_test.go:86:	bad := []byte(`{"providers":{"gptload":{"models":{"deepseek-flash":{}},"headers":{"x-opencode-session":"x"}}}}`)
internal/agents/config_test.go:100:	bad := []byte("model_provider = \"gptload\"\nmodel = \"deepseek-flash\"\n")
internal/agents/driver_antigravity.go:28://	    :generateContent）。网关 key 的 deepseek-flash 在该协议下回
internal/agents/driver_antigravity.go:105:			Note: "网关法经 Gemini API 协议调模型，deepseek-flash 在该协议下" +
internal/agents/driver_commandcode.go:20://	    gptload/deepseek-flash）；COMMAND_CODE_API_KEY（官方 key）与 COMMAND_CODE_GPTLOAD_API_KEY（网关 key）由 spec 的 -env + acp-remote.env 下发；providers.json 的 gptload apiKey 引用 $COMMAND_CODE_GPTLOAD_API_KEY。
internal/agents/driver_commandcode.go:22://	    gptload/deepseek-flash；无 403、无 MCP 挂起。
internal/agents/driver_commandcode.go:32:	commandCodeModel = "gptload/deepseek-flash"
internal/agents/driver_commandcode.go:103:			ExpectAll: []string{"gptload/deepseek-flash"},
internal/agents/driver_commandcode_test.go:10:// gptload/deepseek-flash 模型调用直接 rejected（2026-11-26 实测：turn 200ms rejected）。
internal/piauth/piauth_test.go:229:	raw := []byte("{\n  \"defaultProvider\": \"gptload\",\n  \"defaultModel\": \"deepseek-flash\"\n}")
internal/piauth/piauth_test.go:247:	if obj.DefaultProvider != "gptload" || obj.DefaultModel != "deepseek-flash" {
reports/p1-codex-gptload-implementation.md:16:- 路由：`model_provider = "gptload"`，`model = "deepseek-flash"`，
reports/p1-codex-gptload-implementation.md:44:| `internal/agents/driver_codex.go`（新） | Codex 驱动：npm `@agentclientprotocol/codex-acp` pin `2.12.0`，`/work/codexacp/.../dist/index.js`，`CODEX_HOME=/work/.codex`，gateway-key（`CODEX_GPTLOAD_API_KEY` + 额外 `CODEX_API_KEY`），模型 `deepseek-flash`（config.toml），冒烟先 `authenticate(api-key)` |
reports/p1-codex-gptload-implementation.md:78:RESULT stop='end_turn' tools=3 assistant='Warning: Model metadata for `deepseek-flash` not found...
reports/p1-codex-gptload-implementation.md:83:说明：`Model metadata for deepseek-flash not found` 是 fallback 元数据警告，能跑、不阻塞；
reports/p1-codex-gptload-implementation.md:132:| 模型 | **deepseek-flash**（transcript `turn_end.model`） |
reports/p1-codex-gptload-implementation.md:164:| 模型 | **deepseek-flash**（`turn_end.model`） |
reports/p1-codex-gptload-implementation.md:210:#    核对 connection id / external id / backend=agent / model=deepseek-flash /
reports/p1-codex-gptload-implementation.md:229:3. **模型元数据警告**：`deepseek-flash` 走 fallback 元数据，属已知现象，不阻塞。
reports/rootfix-l5r4-report-20261202.md:143:11:08:46.3 turn_end {"stopReason":"end_turn","durationMs":228741,"model":"gptload/deepseek-flash"}
test/a2a/scripts/run-tck-authed.sh:68:    ('ANTHROPIC_DEFAULT_SONNET_MODEL', 'deepseek-flash'),
test/a2a/scripts/smoke-a2a-server.sh:96:    ('ANTHROPIC_DEFAULT_SONNET_MODEL', 'deepseek-flash'),
test/real_agent_test.sh:60: "models":[{"id":"deepseek-flash","name":"deepseek-flash","input":["text"],"contextWindow":131072,"maxTokens":8192,
test/real_agent_test.sh:96:    "$BIN" shim -- --mode rpc --no-themes --offline --provider moxuna --model deepseek-flash \
```

### 4.1 判定为“活死 pin”并已修改（17 行）

| 文件:行 | 性质 | 处理 |
|---|---|---|
| `internal/agents/config.go:207-208` | command-code `providers.json` 校验硬编码死模型 | 改为 `gatewayFlashModel`，错误信息用 `%s` |
| `internal/agents/config.go:254` | command-code `providers.json` 渲染硬编码死模型 | 改为 `gatewayFlashModel` map key |
| `internal/agents/config_test.go:16,49,50,52,56,82,86,100` | 上述生产路径的测试夹具/断言硬编码死模型 | 改为引用 `gatewayFlashModel` / `commandCodeModel` |
| `internal/agents/driver_commandcode.go:20,22` | 驱动注释仍写旧模型 | 更新为 `gptload/deepseek-v4.1-flash` |
| `internal/agents/driver_commandcode.go:32` | `commandCodeModel` 死 pin | 改为 `"gptload/" + gatewayFlashModel` |
| `internal/agents/driver_commandcode.go:103` | 探针 `ExpectAll` 硬编码死模型 | 改为 `[]string{commandCodeModel}` |
| `test/a2a/scripts/run-tck-authed.sh:68` | 活脚本给 Claude 下发网关 sonnet 模型 | 改为 `deepseek-v4.1-flash` |
| `test/a2a/scripts/smoke-a2a-server.sh:96` | 同上 | 改为 `deepseek-v4.1-flash` |

另：`internal/agents/driver_codex.go:29`（基线已是 `deepseek-v4.1-flash`，非 grep 命中）由字面量改为 `gatewayFlashModel`，实现全仓单一来源。

### 4.2 判定为非活 pin，未修改（29 行）

| 文件:行 | 性质 | 原因 |
|---|---|---|
| `cmd/acp-remote/main_split_test.go:243,267`；`cmd/acp-remote/main_test.go:226,234` | 解析/白名单测试的任意字符串夹具 | 仅验证 env 拆分与保留逻辑，不发起模型调用，不是网关 pin |
| `docs/claude-offload-mcp-tunnel.md:23,126,129,130,131,183,188,189` | 2026-11-21 历史实测文档 | 记录当时网关状态，属历史记录；本次不改历史文档以免篡改事实 |
| `internal/a2aacp/acp.go:46` | 注释：claude-agent-acp 的 `"sonnet"` 别名说明 | 非代码 pin，未参与模型选择 |
| `internal/agents/driver_antigravity.go:28,105` | 历史注释/Note：旧模型在 Gemini 协议下的行为 | 非 codex/command-code 活 pin，属历史现象记录 |
| `internal/agents/driver_commandcode_test.go:10` | 历史注释：2026-11-26 rejected 实测 | 记录历史事件，保留 |
| `internal/piauth/piauth_test.go:229,247` | `defaultModel` JSON 解析夹具 | 任意字符串，不发起网关调用 |
| `reports/p1-codex-gptload-implementation.md`（8 行）、`reports/rootfix-l5r4-report-20261202.md:143` | 历史报告 | 记录当时 transcript/结论，保留原样 |
| `test/real_agent_test.sh:60,96` | 离线 `moxuna` mock provider 的模型名 | 非 gptload 网关 pin，改了反而破坏离线夹具一致性 |

## 5. 代码改动

1. `internal/agents/config.go`：新增单一常量
   ```go
   const (
       commandCodeBaseURL = "https://gptload.stickland.top/v1"

       // gatewayFlashModel 是网关现网唯一存活的 flash 模型 id。
       // 所有驱动共享此常量，避免再写死已下线的 deepseek-flash。
       gatewayFlashModel = "deepseek-v4.1-flash"
   )
   ```
   并把 `validateCommandCodeProviders` / `renderCommandCodeProviders` 中的硬编码改为该常量。
2. `internal/agents/driver_codex.go`：`codexModel = gatewayFlashModel`。
3. `internal/agents/driver_commandcode.go`：`commandCodeModel = "gptload/" + gatewayFlashModel`；`ExpectAll: []string{commandCodeModel}`；注释同步。
4. `internal/agents/config_test.go`：测试夹具/断言改引用常量；新增：
   ```go
   func TestCodexDefaultModelIsCurrentGatewayFlash(t *testing.T) {
       const want = "deepseek-v4.1-flash"
       if got := codexModel; got != want { ... }
       if got := gatewayFlashModel; got != want { ... }
       // 并断言 RenderConfigs 生成的 config.toml 含 model = "deepseek-v4.1-flash"
   }
   ```
5. `test/a2a/scripts/run-tck-authed.sh`、`test/a2a/scripts/smoke-a2a-server.sh`：网关 sonnet 模型 env 改为 `deepseek-v4.1-flash`。

改动后 `git grep -n -I deepseek-flash` 仅剩第 4.2 节列出的非活 pin 命中；代码中不再有可写死死模型的活路径。

## 6. 测试结果

工具链：租约原无 Go，下载 `go1.27.0.linux-amd64.tar.gz` 到会话专属目录 `/tmp/lane-codexpin-4456r/go`，GOPATH/GOCACHE 也在该目录下，未污染共享位置。

| 命令 | 结果 |
|---|---|
| `gofmt -l <改动的 4 个 Go 文件>` | 空输出（格式正确） |
| `go test ./internal/agents/... -count=1` | `ok github.com/stickland1101/bridge/internal/agents` |
| `go test ./internal/agents/... ./cmd/acp-remote ./internal/relay -count=1` | 三包全部 `ok` |
| `go test ./... -count=1` | 全仓出现 3 个与本改动无关的偶发失败：`cmd/acp-remote` 的 `TestDeferredQueueWhenPreflightTargetsAllDraining`、`TestFILoadTimeoutRetriesOnSameLease`，`internal/relay` 的 `TestRelayDisconnectLogsLiveStreams`；整体因 900s 超时未跑完 |

偶发失败核查：
- 干净 main 基线 worktree 单跑上述 `cmd/acp-remote` 两例：通过；分支单跑：通过。
- `TestRelayDisconnectLogsLiveStreams`：基线 4/4 通过；分支首跑 1 次失败，随后 3/3 通过，并在最后的三包回归批中通过。判定为时序偶发，与本次模型常量改动无因果关系。
- 相关回归批（`internal/agents`、`cmd/acp-remote`、`internal/relay`）最终全绿，满足“相关回归测试须全绿”。

## 7. 约束遵守

- 未合 main、未部署、未重启 harness。
- 未改生产配置与凭据；凭据仅通过 `credential.helper=store --file=/work/gitcred-stage/.git-credentials` 只读使用。
- 未在租约上做控制面操作，未读 codeg DB，未 SSH 回控制面。
- 未触碰 `/work/bridge`、`/work/bridge-lane-tmpdir` 或其他 lane 工作区。
- 未使用禁止的懒取回式全量比对；单分支核查走显式 refspec + `tree:0`。
- 未重建任何已删 job，未碰 Prized/ModelScope 内容。
- 会话日志/工具链/临时 worktree 均在 `/tmp/lane-codexpin-4456r/`。

CODEX-DEADPIN-FIX-DONE
