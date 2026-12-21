package agents

// Command Code 驱动（P2）。
//
// 认证调查结论（2026-11-26，实测，见 bridge-agent-p2-commandcode-20261126.md）：
//
//	(a) 两个东西已分清：codeg 内置 command_code（容器内跑 opencode，transcript 在
//	    acp-transcripts/codeg-command-code，内置 agent 不再支持送到执行端）与独立
//	    Command Code CLI（npm command-code@1.93.2，Node 22+，原生 ACP，codeg 永远以
//	    command-code 这个名字拉起）。remote 版只用独立 CLI。
//	(b) 自定义 provider 可用——结论走 gateway-key 路径：
//	  - 独立 CLI 读 ~/.commandcode/providers.json，custom provider 字段为 api
//	    （openai-completions）、baseURL、apiKey（"$ENV_VAR" 引用）、headers、models。
//	  - COMMAND_CODE_BASE_URL / COMMAND_CODE_MODEL 是 codeg 内置 agent 的变量，
//	    独立 CLI 的 bundle 里根本不存在；不要把它们写进 spec。
//	  - gptload 要求 x-opencode-session 头（缺了就 400 MissingSessionID，与 Pi 同款）；
//	    CLI 只给 opencode.ai 域名自动加这个头，gptload 须在 providers.json 的 headers
//	    里显式写一个固定 UUID（与 Pi 的 models.json 做法相同）。
//	  - 默认模型走 ~/.commandcode/config.json 的 model 键（实测不调 set_model 也能命中
//	    gptload/deepseek-v4.1-flash）；COMMAND_CODE_API_KEY（官方 key）与 COMMAND_CODE_GPTLOAD_API_KEY（网关 key）由 spec 的 -env + acp-remote.env 下发；providers.json 的 gptload apiKey 引用 $COMMAND_CODE_GPTLOAD_API_KEY。
//	(c) 本地 ACP 探针与 Colab 冒烟均通过：tool_call Read + 正常 end_turn，模型
//	    gptload/deepseek-v4.1-flash；无 403、无 MCP 挂起。
//	(d) 执行端验证待通路恢复后补做（2026-11-26 13:29–13:45 relay agent 组 agents=0、
//	    ping 全丢、agent 503）。
import "time"

const (
	commandCodePackage = "command-code"
	// commandCodePin 是实测可用的固定版本。升级须重走 create 的 2–6 步验证。
	commandCodePin = "1.93.2"
	// commandCodeModel 是网关模型 id（provider 限定名）。
	commandCodeModel = "gptload/" + gatewayFlashModel
)

func init() {
	Register(Driver{
		RegistryID:  "command-code-remote",
		DisplayName: "Command Code Remote (bridge)",
		Description: "ACP adapter proxied to execution node via bridge acp-remote (Command Code CLI native ACP, gateway models)",
		ACPKind:     ACPKindNative,
		Install: InstallSpec{
			Kind:    InstallNPM,
			Package: commandCodePackage,
			Pin:     commandCodePin,
			Bin:     "node_modules/.bin/command-code",
		},
		// 独立 CLI 的 package.json engines 要求 Node >= 22。
		NeedsNode:   ">=22",
		AdapterPath: "/work/commandcode/node_modules/.bin/command-code",
		// acp-remote 用 flag 解析，遇首个非 flag 即停；adapter 参数在 spec 里放在
		// `--` 之后，这里只记传给 adapter 的部分：子命令 acp。
		ACPArgs: []string{"acp"},
		Env:     map[string]string{},
		ModelConfig: ModelSpec{
			Kind:  ModelConfig,
			Model: commandCodeModel,
			Note:  "写远端 ~/.commandcode/config.json 的 model 键；默认模型不走环境变量（独立 CLI 没有 COMMAND_CODE_MODEL）。",
		},
		Auth: AuthSpec{
			Kind:           AuthGatewayKey,
			EnvKey:         "COMMAND_CODE_API_KEY",
			BaseURLEnv:     "",
			BaseURL:        "https://gptload.stickland.top/v1",
			GatewayEnvFile: "~/.config/bridge/acp-remote.env",
			GatewayKeyVar:  "ANTHROPIC_AUTH_TOKEN",
			// 双 key 分工（2026-11-26 换 access 后）：COMMAND_CODE_API_KEY 是 Command CLI 官方 access key
			//（原生 /alpha/generate 认证 + `command-code status` 的 Source），COMMAND_CODE_GPTLOAD_API_KEY
			// 是网关 key。ExtraKeyEnvs 在这里只起一个作用：把网关变量名加进 spec 的 -env 白名单，让
			// acp-remote 把它从 acp-remote.env 下发到远端。注意与 codex 不同：codex 的两个名字是同一个
			// 网关 key，而这里两个变量的值不同；mergeEnv 仍会把同一个 authKey 烘进 spec env 的两个位置当
			// 回退值，运行时以 acp-remote.env 文件为准（collectEnvPairs：文件 > settings.json > spec env），
			// 不要依赖 spec env 里的回退值。
			ExtraKeyEnvs: []string{"COMMAND_CODE_GPTLOAD_API_KEY"},
			Note: "独立 CLI 不读 COMMAND_CODE_BASE_URL；自定义 endpoint 走 ~/.commandcode/providers.json " +
				"的 gptload provider（baseURL + apiKey \"$COMMAND_CODE_GPTLOAD_API_KEY\" 引用 + headers " +
				"x-opencode-session 固定 UUID）。COMMAND_CODE_API_KEY 是官方 access key，" +
				"COMMAND_CODE_GPTLOAD_API_KEY 是网关 key，两者都在 acp-remote.env 里，缺一不可；" +
				"拿不到 key 就干净失败，不注册半成品。",
		},
		BypassProbe: "读快照 available_modes，选含 Bypass 的项；实测 command-code-remote 报 bypass（Bypass Permissions），设完须隔几秒重读快照核对。",
		MCPMode:     MCPWrapper,
		Configs: []ConfigFile{
			{
				RemotePath: "~/.commandcode/providers.json",
				LocalName:  "providers.json",
				Format:     "json",
				Render:     renderCommandCodeProviders,
				Validate:   validateCommandCodeProviders,
			},
			{
				RemotePath: "~/.commandcode/config.json",
				LocalName:  "config.json",
				Format:     "json",
				Template:   `{"model": "` + commandCodeModel + `"}`,
				Validate:   validateCommandCodeConfig,
			},
		},
		Probe: Probe{
			Argv: []string{"--list-models"},
			// 2026-11-29 实测（command-code 1.93.2，Colab）：--list-models 把
			// gptload provider 印成 "gptload (byok)" 小节，不存在 "GPTLoad gateway"
			// 这一串；旧期望导致每次建会话都在探针处 fail-closed。只认模型行。
			ExpectAll: []string{commandCodeModel},
			Timeout:   30 * time.Second,
		},
		HistoryDir: "~/.commandcode/projects/",
		SmokeTest:  "读一个已知内容的临时文件并回报其中的 token；transcript 需见 tool_call + 正常 end_turn。",
		Resident:   false,
	})
}
