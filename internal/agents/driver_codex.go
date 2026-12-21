package agents

// Codex 驱动（P1）。
//
// 与 CodeBuddy 驱动同一条 create 流水线，差异收敛在这里：安装来源、adapter 落点、
// 认证、模型、ACP authenticate 与冒烟环境。
//
// 路由要点（主会话已实测，见 .codex-landing 探针与 reports/p1-codex-gptload-implementation.md）：
//   - codex-acp 是 ACP 适配器包 @agentclientprotocol/codex-acp，pin 2.12.0；它本身不是
//     agent，而是把 @openai/codex 包成 ACP。dist/index.js 带 #!/usr/bin/env node 且可执行，
//     因此远端 acp-remote 直接把它当 adapter 执行即可（等价于 node dist/index.js）。
//   - 模型/路由走 CODEX_HOME/config.toml：model_provider=gptload、model=deepseek-v4.1-flash，
//     base_url=https://gptload.stickland.top/v1、wire_api=responses、
//     env_key=CODEX_GPTLOAD_API_KEY，http_headers 必须同时有 x-opencode-session 与
//     User-Agent: pi/1.0（缺一个网关就拒绝路由）。该 config.toml 由部署步骤写到
//     /work/.codex，不属于 spec 的密钥范围。
//   - 认证走 gateway-key：CODEX_GPTLOAD_API_KEY（config.toml 的 env_key）与
//     CODEX_API_KEY（ACP authenticate methodId=api-key）写同一个网关 key。
//   - 已知现象：session/new 列出的模型仍是内置目录（gpt-6.2-sol 各档），实际跑的是
//     config.toml 的 deepseek-v4.1-flash；警告 Model metadata for deepseek-v4.1-flash not found
//     属于 fallback 元数据，不阻塞。
//
// 认证拿不到网关 key 时，create 的 auth 步干净失败，不注册半成品。
const (
	codexPackage = "@agentclientprotocol/codex-acp"
	// codexPin 是实测可用的固定版本。升级须重走 create 的 2–6 步验证。
	codexPin = "2.12.0"
	// codexModel 是未设置 BRIDGE_CODEX_MODEL 时的默认模型（config.toml 的 model）。
	codexModel = gatewayFlashModel
	// codexAdapterRel 是 dist/index.js 相对安装前缀的路径。
	codexAdapterRel = "node_modules/@agentclientprotocol/codex-acp/dist/index.js"
)

func init() {
	Register(Driver{
		RegistryID:  "codex-remote",
		DisplayName: "Codex Remote (bridge)",
		Description: "ACP adapter proxied to execution node via bridge acp-remote (codex-acp native ACP, gptload wire_api=responses)",
		ACPKind:     ACPKindAdapter,
		Install: InstallSpec{
			Kind:    InstallNPM,
			Package: codexPackage,
			Pin:     codexPin,
			Bin:     codexAdapterRel,
		},
		NeedsNode: ">=18.20.0",
		// 远端落点：与部署步骤一致（/work/codexacp 隔离前缀）。
		AdapterPath: "/work/codexacp/" + codexAdapterRel,
		// codex-acp 默认就走 ACP stdio，无额外位置参数。
		ACPArgs: []string{},
		Env: map[string]string{
			// codex 从 CODEX_HOME 读 config.toml（模型/路由/信任项目）。
			"CODEX_HOME": "/work/.codex",
		},
		ModelConfig: ModelSpec{
			Kind:  ModelConfig,
			Model: codexModel,
			Note:  "模型与路由写在 CODEX_HOME/config.toml（model_provider=gptload, model 默认取当前网关模型，可用 BRIDGE_CODEX_MODEL 覆盖）；不是 ACP set_model。",
		},
		Auth: AuthSpec{
			Kind:         AuthGatewayKey,
			EnvKey:       "CODEX_GPTLOAD_API_KEY",
			ExtraKeyEnvs: []string{"CODEX_API_KEY"},
			// codex 的 base_url 在 config.toml，不在环境变量里；故不设 BaseURLEnv。
			GatewayEnvFile: "~/.config/bridge/acp-remote.env",
			GatewayKeyVar:  "ANTHROPIC_AUTH_TOKEN",
			Note: "需要网关 API key：在 ~/.config/bridge/acp-remote.env 设 ANTHROPIC_AUTH_TOKEN，" +
				"或显式提供 CODEX_GPTLOAD_API_KEY。codex-acp 同时用 CODEX_API_KEY 做 ACP authenticate(api-key)。" +
				"若只能走厂商 OAuth（ChatGPT 登录），该 agent 无法 headless 自动创建，需先交互登录。",
		},
		BypassProbe: "codex-acp 的权限/审批策略由 config.toml 与 ACP session 配置决定；冒烟只看 tool_call 是否发生，不依赖权限模式。",
		MCPMode:     MCPWrapper,
		Configs: []ConfigFile{
			{
				// codex 从 CODEX_HOME 读 config.toml；驱动 Env 把 CODEX_HOME
				// 指到 /work/.codex，因此远端路径固定。
				RemotePath: "/work/.codex/config.toml",
				LocalName:  "config.toml",
				Format:     "toml",
				Render:     renderCodexConfig,
				Validate:   validateCodexConfig,
			},
		},
		// codex-acp 没有只读的 --list-models；模型是否生效只能靠
		// session/new + config.toml schema 校验，故 Argv 留空。
		Probe: Probe{},
		// 本地冒烟在 initialize 后先 authenticate(api-key)，再 session/new。
		SmokeAuth: "api-key",
		// 本地冒烟把远端 CODEX_HOME 指到控制面可用目录（内含同一份 config.toml）。
		SmokeEnv: map[string]string{
			"CODEX_HOME": "~/.local/state/bridge/codex-smoke-home",
		},
		HistoryDir: "~/.codex/sessions/",
		SmokeTest:  "读工作目录下 bridge-smoke.txt 并回报其中的 token；transcript 需见 tool_call + 正常 prompt 结束。",
		Resident:   false,
	})
}
