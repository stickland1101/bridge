package agents

// CodeBuddy 驱动（P0）。
//
// 认证调查结论（2026-11-26，实测，见 reports/p0-codebuddy-implementation.md）：
//
//	(a) 自定义 endpoint 可用 —— 结论走 gateway-key 路径。
//
// 依据：
//   - @tencent-ai/codebuddy-code@2.187.0 读取 CODEBUDDY_API_KEY（不走 OAuth 也能认证）
//     与 CODEBUDDY_BASE_URL（覆盖模型请求 endpoint）。
//   - 请求 URL = <CODEBUDDY_BASE_URL>/chat/completions（内部 normalizeChatCompletionsUrl
//     只补 /chat/completions，不额外加 /v2），所以 base 要写成网关的 .../v1。
//   - 实测 codebuddy --print --model gemini-3.5-flash-lite 经网关返回 "pong"；
//     ACP `--acp` 的 initialize / session/new / session/prompt 全通，且一次真实
//     读文件任务能在 transcript 里看到 tool_call(Read) 且 prompt 请求正常结束。
//   - 注意：网关上的 flash / hy-4-flash 等上游对 `tools + tool_choice:auto` 会 400
//     （vLLM 未开 --enable-auto-tool-choice/--tool-call-parser）。因此 pin 一个网关
//     侧确实支持 tool_choice 的模型（实测 gemini-3.5-flash-lite 可用），否则冒烟会
//     在“模型不支持工具”这一步失败——那是网关侧模型问题，不是驱动问题。
//
// 认证走不通时（拿不到网关 key）：driver 的配认证步必须干净失败，报清需要用户
// 提供 CODEBUDDY_API_KEY 或交互登录，非零退出，不注册半成品。绝不伪造通过。
const (
	codebuddyPackage = "@tencent-ai/codebuddy-code"
	// codebuddyPin 是实测可用的固定版本。升级须重走 create 的 2–6 步验证。
	codebuddyPin = "2.187.0"
	// codebuddyModel 是网关侧实测支持 tools/tool_choice 的模型（见上方注释）。
	codebuddyModel = "gemini-3.5-flash-lite"
)

func init() {
	Register(Driver{
		RegistryID:  "codebuddy-remote",
		DisplayName: "CodeBuddy Remote (bridge)",
		Description: "ACP adapter proxied to execution node via bridge acp-remote (CodeBuddy CLI native ACP, gateway models)",
		ACPKind:     ACPKindNative,
		Install: InstallSpec{
			Kind:    InstallNPM,
			Package: codebuddyPackage,
			Pin:     codebuddyPin,
			Bin:     "node_modules/.bin/codebuddy",
		},
		// CodeBuddy 要求 Node ≥ 18.20（package engines 未强制，但运行需要）。
		NeedsNode:   ">=18.20.0",
		AdapterPath: "/work/codebuddy/node_modules/.bin/codebuddy",
		// 位置参数放末尾：acp-remote 用 flag 解析，遇首个非 flag 即停，
		// 之后的都当 adapter 参数（opencode 已踩过同样的坑）。
		ACPArgs: []string{"--acp", "--model", codebuddyModel, "--permission-mode", "bypassPermissions", "--dangerously-skip-permissions"},
		Env: map[string]string{
			// 历史目录随账号/地区变；放在远端可写的稳定目录里。
			"CODEBUDDY_CONFIG_DIR": "/work/codebuddy-config",
		},
		ModelConfig: ModelSpec{
			Kind:   ModelEnv,
			Model:  codebuddyModel,
			EnvKey: "CODEBUDDY_MODEL",
			Note:   "CodeBuddy 用 --model 或 CODEBUDDY_MODEL 指定；pin 一个网关支持 tool_choice 的模型。",
		},
		Auth: AuthSpec{
			Kind:           AuthGatewayKey,
			EnvKey:         "CODEBUDDY_API_KEY",
			BaseURLEnv:     "CODEBUDDY_BASE_URL",
			BaseURL:        "https://gptload.stickland.top/v1",
			GatewayEnvFile: "~/.config/bridge/acp-remote.env",
			GatewayKeyVar:  "ANTHROPIC_AUTH_TOKEN",
			Note: "需要网关 API key：在 ~/.config/bridge/acp-remote.env 设 ANTHROPIC_AUTH_TOKEN，" +
				"或显式提供 CODEBUDDY_API_KEY。若只能走厂商 OAuth（iOA/微信/Google 登录），" +
				"该 agent 无法 headless 自动创建，需先交互登录。",
		},
		BypassProbe: "读 ACP session/new 的 configOptions 里 mode 快照，选 bypassPermissions；CodeBuddy 支持 --permission-mode bypassPermissions。",
		MCPMode:     MCPWrapper,
		HistoryDir:  "~/.codebuddy/projects/",
		SmokeTest:   "读一个已知内容的临时文件并回报其中的 token；transcript 需见 tool_call + 正常 prompt 结束。",
		Resident:    false,
	})
}
