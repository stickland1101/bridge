package agents

// Antigravity 驱动（P2）。
//
// 勘察结论（2026-11-26，实测，见报告 bridge-agent-p2-antigravity-20261126.md）：
//
//	(1) 安装形态：发布包整树下载。zip 内只有两个文件：agy_acp_server.par
//	    （714MB，Python PAR，可直接执行的 ELF）与 localharness_external
//	    （139MB，静态 Go harness，必须与 .par 同目录，main.py 按 argv[0]
//	    所在目录自动找它，或认 ANTIGRAVITY_HARNESS_PATH）。
//	    入口是 ./agy_acp_server.par，无参数即走 stdio ACP。
//	(2) 启动前置：在控制面这类没有 nobody 组的机器上，.par 的 InitGoogle
//	    会因 LookupGIDByGroupName("nobody") 失败而 SIGABRT；必须传 C++ flag
//	    --uid=（空串 = 不切换用户）才能启动。Colab（Ubuntu）与执行端一般
//	    自带 nobody 组，但 --uid= 在所有主机上都无害，因此写进 ACPArgs。
//	    启动延迟实测：initialize 约 3.4 秒。
//	(3) 认证：唯一 headless 通路是网关法。settings.json 须写
//	    {"auth": {"type": "gateway"}}（$GEMINI_HOME/antigravity-acp/
//	    settings.json，未设 GEMINI_HOME 时走 ~/.gemini），再配
//	    AGY_ACP_ENABLE_GATEWAY_AUTH=1（rollout 门）与 AGY_LLM_GATEWAY_*
//	    环境变量（URL + API key + 模型 allowlist）。该组合不需要任何
//	    authenticate 调用、不需要浏览器、不需要 Gemini API key。
//	    反证：裸 GEMINI_API_KEY 在 1.5.2 里已不再选中认证方法（源码注释
//	    "Environment-based auth selection has been removed"），且
//	    gemini-api-key 路径固定调 Google 端点、AGY_BASE_URL 在服务端源码
//	    里根本不存在，所以“API key 法 + AGY_BASE_URL 指 gptload”走不通。
//	(4) 模型：网关法经 genai SDK 走 Gemini API 协议（/v1beta/models/*
//	    :generateContent）。网关 key 的 deepseek-flash 在该协议下回
//	    no_available_candidate；真 Gemini 模型（gemini-3.5-flash-lite、
//	    gemini-2.5-flash-lite）实测 200。因此默认模型 pin
//	    gemini-3.5-flash-lite（与 CodeBuddy 的结论一致：网关侧支持
//	    tools/tool_choice 的模型）。AGY_LLM_GATEWAY_MODELS allowlist
//	    只放该模型，session/new 只会列出它。
//	(5) 权限：session/new 的 available_modes 是 default / auto_edit /
//	    yolo；yolo 即 bypass（auto-approve all tools），冒烟与派发用它。
//	(6) 工具：读文件走 client_view_file，委托 ACP 客户端的 fs/read_text_file
//	    实现；客户端必须应答该请求，否则工具调用会一直挂起。codeg 作为
//	    客户端会实现 fs，本地探针须自己回包（已验证）。
//
// 认证走不通时（拿不到网关 key）：配认证步必须干净失败，报清需要往
// ~/.config/bridge/acp-remote.env 里加 AGY_LLM_GATEWAY_API_KEY（与
// ANTHROPIC_AUTH_TOKEN 同值），非零退出，不注册半成品。绝不伪造通过。
// 密钥绝不进 spec：spec 只用 -env 转发变量名，值只活在 acp-remote.env 里。
const (
	antigravityVersion = "1.5.2"
	// antigravityReleaseURL 是 codeg 内嵌的官方下载地址（codeg-server
	// 二进制字符串与实测下载一致）。
	antigravityReleaseURL = "https://dl.google.com/agy-extensions/releases/linux/agy-acp-server-1.5.2-linux-x86_64.zip"
	// antigravityReleaseSHA256 是 2026-11-26 实测下载的 zip 的 sha256。
	antigravityReleaseSHA256 = "99dd8612450805011619d7b8447ce374c289e00549d8557f36790e1dd6256852"
	// 解压后的两个文件（同上，实测 sha256，供安装校验备注）。
	antigravityParSHA256     = "f472860b79c4816a32817e589afdb01cec0ca731e5fa428eae873b14be12387f"
	antigravityHarnessSHA256 = "072fc497e7814b0e25a7d80109bceddacd815eb351d2e48ce579a05510e0cfdf"
	// antigravityGatewayURL 是网关 Gemini API 协议入口（不带 /v1：发现端点
	// 与 generateContent 都由 SDK 在 base 后面补 /v1beta/...）。
	antigravityGatewayURL = "https://gptload.stickland.top"
	// antigravityModel 是网关侧实测支持 tools 的模型（见上方第 4 条）。
	antigravityModel = "gemini-3.5-flash-lite"
	// antigravityACPRemoteSHA256 是 acp-remote tarball 的 sha，与现有四个
	// spec 一致，随每次 acp-remote 发布整体更新（0.1.28 发布：GH run
	// 47814215725 artifact acp-remote-dd8335e… 的 tarball sha256）。
	antigravityACPRemoteSHA256 = "1920ff57d523565f080fccb4a9a8db2d897c11e007d62dc4247276f6d6eda655"
)

// antigravitySettingsJSON 是部署到各后端 $HOME/.gemini/antigravity-acp/
// settings.json 的内容：只声明认证方法，不含任何密钥。
const antigravitySettingsJSON = `{"auth": {"type": "gateway"}}`

func init() {
	Register(Driver{
		RegistryID:  "antigravity-remote",
		DisplayName: "Antigravity Remote (bridge)",
		Description: "ACP adapter proxied to execution node via bridge acp-remote (Google Antigravity 1.5.2 native ACP, gateway models)",
		ACPKind:     ACPKindNative,
		Install: InstallSpec{
			Kind:   InstallRelease,
			Pin:    antigravityVersion,
			URL:    antigravityReleaseURL,
			SHA256: antigravityReleaseSHA256,
			Note: "发布包整树下载：zip 内 agy_acp_server.par（714MB）+" +
				" localharness_external（139MB），须同目录落到 /work/antigravity；" +
				".par sha256 " + antigravityParSHA256[:16] + "…，" +
				"harness sha256 " + antigravityHarnessSHA256[:16] + "…。" +
				"远端须有 unzip 或 python3 解压；执行端磁盘紧张时先确认空间。",
		},
		// Python PAR 自带运行时 + Go harness 静态链接，不需要 Node。
		NeedsNode:   "",
		AdapterPath: "/work/antigravity/agy_acp_server.par",
		// --uid=：绕过 InitGoogle 在无 nobody 组机器上的 SIGABRT（见文件头
		// 第 2 条）。acp-remote 的 flag 解析遇首个非 flag 即停，-- 后的
		// 全部当 adapter 参数（opencode 已踩过同样的坑）。
		ACPArgs: []string{"--uid="},
		Env: map[string]string{
			// 非密钥的网关配置，走 spec 的 -set 下发到远端 adapter。
			// 密钥 AGY_LLM_GATEWAY_API_KEY 不在这里，用 -env 转发变量名。
			"AGY_ACP_ENABLE_GATEWAY_AUTH": "1",
			"AGY_LLM_GATEWAY_URL":         antigravityGatewayURL,
			"AGY_LLM_GATEWAY_MODELS":      antigravityModel,
			"AGY_ACP_DEFAULT_MODEL":       antigravityModel,
		},
		ModelConfig: ModelSpec{
			Kind:   ModelEnv,
			Model:  antigravityModel,
			EnvKey: "AGY_ACP_DEFAULT_MODEL",
			Note: "网关法经 Gemini API 协议调模型，deepseek-flash 在该协议下" +
				"无可用上游（no_available_candidate）；pin 实测可用的" +
				" gemini-3.5-flash-lite。",
		},
		Auth: AuthSpec{
			Kind:           AuthGatewayKey,
			EnvKey:         "AGY_LLM_GATEWAY_API_KEY",
			BaseURLEnv:     "AGY_LLM_GATEWAY_URL",
			BaseURL:        antigravityGatewayURL,
			GatewayEnvFile: "~/.config/bridge/acp-remote.env",
			GatewayKeyVar:  "ANTHROPIC_AUTH_TOKEN",
			Note: "网关法 headless：settings.json 写 auth.type=gateway，" +
				"AGY_LLM_GATEWAY_API_KEY 取网关 key。acp-remote.env 里须另起一行 " +
				"AGY_LLM_GATEWAY_API_KEY=<与 ANTHROPIC_AUTH_TOKEN 相同的值>，" +
				"spec 只转发变量名、不写值。若只能走 Google 浏览器登录或 Gemini " +
				"API key，该 agent 无法 headless 自动创建，需用户提供登录态或 key。",
		},
		BypassProbe: "读 ACP session/new 的 modes.available_modes，选 yolo " +
			"（Auto-approve all tools）；default/auto_edit 需人工确认工具，不设。",
		MCPMode: MCPWrapper,
		Configs: []ConfigFile{
			{
				RemotePath: "~/.gemini/antigravity-acp/settings.json",
				LocalName:  "settings.json",
				Format:     "json",
				Template:   antigravitySettingsJSON,
				Validate:   validateAntigravitySettings,
			},
		},
		// antigravity 没有只读的模型列举命令；auth.type 由 settings.json
		// schema 校验，模型列表只能靠 ACP session/new，故 Argv 留空。
		Probe:      Probe{},
		HistoryDir: "~/.gemini/antigravity-acp/conversations/",
		SmokeTest:  "读一个已知内容的临时文件并回报其中的 token；transcript 需见 tool_call + 正常 turn_end。",
		Resident:   false,
	})
}

// CheckAntigravityAuth 校验网关 key 是否已配好：envFile 是已读入的
// acp-remote.env 键值对（调用方负责读文件，本函数不碰磁盘、不碰密钥值，
// 只判空）。缺 key 时返回干净失败的说明，create 必须停下、不注册。
func CheckAntigravityAuth(envFile map[string]string) error {
	if v := envFile["AGY_LLM_GATEWAY_API_KEY"]; v != "" {
		return nil
	}
	return &AuthMissingError{
		DriverID: "antigravity-remote",
		Detail: "acp-remote.env 里缺少 AGY_LLM_GATEWAY_API_KEY，" +
			"请另起一行写 AGY_LLM_GATEWAY_API_KEY=<与 ANTHROPIC_AUTH_TOKEN 相同的值>，" +
			"不要把 key 写进 spec 或代码。",
	}
}

// AuthMissingError 是认证前置条件缺失的干净失败（不注册、不冒烟）。
type AuthMissingError struct {
	DriverID string
	Detail   string
}

func (e *AuthMissingError) Error() string {
	return "agent " + e.DriverID + " 认证前置条件缺失：" + e.Detail
}

// RemoteInstallScript 返回在后端（执行端/Colab）上安装 adapter 的 shell
// 脚本：下载发布包、sha 校验、解压到 /work/antigravity、写 settings.json。
// 脚本里没有任何密钥；settings.json 也只是 auth.type 声明。
// $HOME 按后端解析（执行端 /work/.home，Colab /tmp），与 opencode.db 的
// 落点规则一致。幂等：文件已在就跳过下载解压。
func RemoteInstallScript() string {
	return `set -e
URL="` + antigravityReleaseURL + `"
SHA="` + antigravityReleaseSHA256 + `"
mkdir -p /work/antigravity "$HOME/.gemini/antigravity-acp"
cd /work/antigravity
if [ ! -f agy_acp_server.par ] || [ ! -f localharness_external ]; then
  curl -fsSL -o /tmp/agy-acp-server-1.5.2-linux-x86_64.zip "$URL"
  echo "$SHA  /tmp/agy-acp-server-1.5.2-linux-x86_64.zip" | sha256sum -c -
  if command -v unzip >/dev/null 2>&1; then
    unzip -o -q /tmp/agy-acp-server-1.5.2-linux-x86_64.zip -d /work/antigravity
  else
    python3 -m zipfile -e /tmp/agy-acp-server-1.5.2-linux-x86_64.zip /work/antigravity
  fi
  rm -f /tmp/agy-acp-server-1.5.2-linux-x86_64.zip
fi
chmod +x /work/antigravity/agy_acp_server.par /work/antigravity/localharness_external
printf '%s' '` + antigravitySettingsJSON + `' > "$HOME/.gemini/antigravity-acp/settings.json"
ls -l /work/antigravity/agy_acp_server.par /work/antigravity/localharness_external "$HOME/.gemini/antigravity-acp/settings.json"
`
}
