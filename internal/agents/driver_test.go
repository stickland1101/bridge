package agents

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestAntigravityDriverRegistered(t *testing.T) {
	d, ok := Get("antigravity-remote")
	if !ok {
		t.Fatal("antigravity-remote 驱动未登记")
	}
	if d.ACPKind != ACPKindNative {
		t.Errorf("ACPKind = %q，应为 native", d.ACPKind)
	}
	if !strings.HasPrefix(d.AdapterPath, "/work/") {
		t.Errorf("AdapterPath = %q，必须落在 /work 下", d.AdapterPath)
	}
	if strings.Contains(d.AdapterPath, "/opt/bridge") {
		t.Errorf("AdapterPath = %q，不能用 /opt/bridge（Colab 越界 403）", d.AdapterPath)
	}
	if d.Install.Kind != InstallRelease {
		t.Errorf("Install.Kind = %q，应为 release", d.Install.Kind)
	}
	if d.Install.Pin != "1.5.2" {
		t.Errorf("Install.Pin = %q，应为 1.5.2", d.Install.Pin)
	}
	if !strings.Contains(d.Install.URL, "agy-acp-server-1.5.2-linux-x86_64.zip") {
		t.Errorf("Install.URL = %q，应为 1.5.2 发布包", d.Install.URL)
	}
	if ok, _ := regexp.MatchString(`^[0-9a-f]{64}$`, d.Install.SHA256); !ok {
		t.Errorf("Install.SHA256 = %q，应为 64 位 hex", d.Install.SHA256)
	}
	foundUID := false
	for _, a := range d.ACPArgs {
		if a == "--uid=" {
			foundUID = true
		}
	}
	if !foundUID {
		t.Errorf("ACPArgs = %v，缺少 --uid=（无 nobody 组主机会 SIGABRT）", d.ACPArgs)
	}
	if d.ModelConfig.Model != "gemini-3.5-flash-lite" {
		t.Errorf("ModelConfig.Model = %q，应为 gemini-3.5-flash-lite", d.ModelConfig.Model)
	}
	if d.Auth.Kind != AuthGatewayKey {
		t.Errorf("Auth.Kind = %q，应为 gateway-key", d.Auth.Kind)
	}
	if d.Auth.EnvKey != "AGY_LLM_GATEWAY_API_KEY" {
		t.Errorf("Auth.EnvKey = %q", d.Auth.EnvKey)
	}
	if d.MCPMode != MCPWrapper {
		t.Errorf("MCPMode = %q，应为 wrapper", d.MCPMode)
	}
	if d.Resident {
		t.Errorf("Resident 应为 false（按需）")
	}
	// Env 里只能有非密钥配置，密钥名绝不能以 -set 形式出现。
	for k := range d.Env {
		if k == "AGY_LLM_GATEWAY_API_KEY" {
			t.Errorf("Env 里不应有密钥 %q", k)
		}
	}
}

func specArgs(t *testing.T, registryID string) []string {
	t.Helper()
	raw, err := RenderAntigravitySpec(registryID)
	if err != nil {
		t.Fatalf("RenderAntigravitySpec(%q) 失败：%v", registryID, err)
	}
	var doc struct {
		RegistryID string `json:"registryId"`
		Spec       struct {
			Binary map[string]struct {
				Args   []string          `json:"args"`
				Env    map[string]string `json:"env"`
				SHA256 string            `json:"sha256"`
			} `json:"binary"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("渲染的 spec 解析失败：%v", err)
	}
	if doc.RegistryID != registryID {
		t.Errorf("registryId = %q，应为 %q", doc.RegistryID, registryID)
	}
	bin, ok := doc.Spec.Binary["linux-x86_64"]
	if !ok {
		t.Fatalf("spec 缺少 linux-x86_64 平台")
	}
	if bin.SHA256 != antigravityACPRemoteSHA256 {
		t.Errorf("sha256 = %q", bin.SHA256)
	}
	return bin.Args
}

func hasArg(args []string, want ...string) bool {
	for i := 0; i+len(want) <= len(args); i++ {
		match := true
		for j, w := range want {
			if args[i+j] != w {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func TestRenderAntigravitySpec(t *testing.T) {
	args := specArgs(t, "antigravity-remote")
	if !hasArg(args, "-adapter", "/work/antigravity/agy_acp_server.par") {
		t.Errorf("args 缺少 -adapter 落点：%v", args)
	}
	envKeys := ""
	for i, a := range args {
		if a == "-env" && i+1 < len(args) {
			envKeys = args[i+1]
		}
	}
	for _, want := range []string{"AGY_LLM_GATEWAY_API_KEY", "BRIDGE_LANE", "BRIDGE_EST_MB"} {
		if !strings.Contains(","+envKeys+",", ","+want+",") {
			t.Errorf("args -env 缺少 %s：%q", want, envKeys)
		}
	}
	for _, a := range args {
		if strings.HasPrefix(a, "AGY_LLM_GATEWAY_API_KEY=") {
			t.Errorf("args 里绝不能出现带值的密钥 -set：%q", a)
		}
	}
	if !hasArg(args, "-set", "AGY_ACP_ENABLE_GATEWAY_AUTH=1") {
		t.Errorf("args 缺少网关 rollout 门：%v", args)
	}
	if !hasArg(args, "-set", "AGY_LLM_GATEWAY_URL=https://gptload.stickland.top") {
		t.Errorf("args 缺少网关 URL：%v", args)
	}
	if !hasArg(args, "-mcp-wrapper", "/work/.bridge/bin/codeg-mcp") {
		t.Errorf("args 缺少 -mcp-wrapper：%v", args)
	}
	// -mcp-url 绝不能是控制面回环地址：远端 wrapper 拨不通会让
	// Antigravity 的 turn 在 MCP 上卡 5 分钟后失败；留空走
	// acp-remote 默认的公网 relay wss://colab.uglycat.cc/v1/mcp。
	for i, a := range args {
		if a == "-mcp-url" {
			t.Errorf("args 不应覆盖 -mcp-url（第 %d 个参数后是 %q）：%v", i, args[i+1], args)
		}
	}
	if !hasArg(args, "-fallback") {
		t.Errorf("args 缺少 -fallback")
	}
	// -- 之后必须是 adapter 参数，且以 --uid= 收尾。
	sep := -1
	for i, a := range args {
		if a == "--" {
			sep = i
		}
	}
	if sep < 0 || sep+1 >= len(args) || args[sep+1] != "--uid=" {
		t.Errorf("args 里 -- 之后应为 --uid=：%v", args)
	}
}

func TestRenderAntigravitySpecTestID(t *testing.T) {
	raw, err := RenderAntigravitySpec("test-antigravity-20261126")
	if err != nil {
		t.Fatalf("渲染失败：%v", err)
	}
	var doc struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Spec        struct {
			Binary map[string]struct {
				Env map[string]string `json:"env"`
			} `json:"binary"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if !strings.Contains(doc.Name, "test") {
		t.Errorf("验证注册的 name 应带 test 标记：%q", doc.Name)
	}
	if got := doc.Spec.Binary["linux-x86_64"].Env["BRIDGE_MARK"]; !strings.Contains(got, "test-antigravity-20261126") {
		t.Errorf("验证注册的 BRIDGE_MARK 应独立：%q", got)
	}
}

func TestCheckAntigravityAuth(t *testing.T) {
	if err := CheckAntigravityAuth(map[string]string{}); err == nil {
		t.Errorf("缺 key 时应干净失败")
	} else if !strings.Contains(err.Error(), "AGY_LLM_GATEWAY_API_KEY") {
		t.Errorf("失败信息应指明缺哪个变量：%v", err)
	}
	if err := CheckAntigravityAuth(map[string]string{"AGY_LLM_GATEWAY_API_KEY": "placeholder"}); err != nil {
		t.Errorf("有 key 时不应失败：%v", err)
	}
}

func TestRemoteInstallScript(t *testing.T) {
	s := RemoteInstallScript()
	for _, want := range []string{
		antigravityReleaseURL,
		antigravityReleaseSHA256,
		"/work/antigravity",
		`{"auth": {"type": "gateway"}}`,
		"agy_acp_server.par",
		"localharness_external",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("安装脚本缺少 %q", want)
		}
	}
	if strings.Contains(s, "AGY_LLM_GATEWAY_API_KEY") || strings.Contains(s, "ANTHROPIC_AUTH_TOKEN") {
		t.Errorf("安装脚本里绝不能出现密钥变量名")
	}
}
func TestCommandCodeDriverRegistered(t *testing.T) {
	d, ok := Get("command-code-remote")
	if !ok {
		t.Fatal("command-code-remote 驱动未登记")
	}
	if d.Install.Kind != InstallNPM {
		t.Errorf("安装来源 = %q, 期望 npm", d.Install.Kind)
	}
	if d.Install.Pin != commandCodePin {
		t.Errorf("pin = %q, 期望 %q", d.Install.Pin, commandCodePin)
	}
	if d.AdapterPath != "/work/commandcode/node_modules/.bin/command-code" {
		t.Errorf("adapter = %q", d.AdapterPath)
	}
	if d.Auth.Kind != AuthGatewayKey {
		t.Errorf("auth = %q, 期望 gateway-key（认证调查结论 b）", d.Auth.Kind)
	}
	if d.Auth.EnvKey != "COMMAND_CODE_API_KEY" {
		t.Errorf("auth env = %q", d.Auth.EnvKey)
	}
	if d.ModelConfig.Model != commandCodeModel {
		t.Errorf("model = %q, 期望 %q", d.ModelConfig.Model, commandCodeModel)
	}
	if d.ModelConfig.Kind != ModelConfig {
		t.Errorf("model kind = %q, 期望 config", d.ModelConfig.Kind)
	}
	if d.Resident {
		t.Error("create 默认应按需（resident=false）")
	}
	// ACP 参数只有子命令 acp；模型与认证走远端配置文件，不走 adapter 参数。
	if got := strings.Join(d.ACPArgs, " "); got != "acp" {
		t.Errorf("ACPArgs = %q, 期望 acp", got)
	}
}

func TestAllDriversHaveRequiredFields(t *testing.T) {
	for _, d := range All() {
		if d.RegistryID == "" {
			t.Error("有驱动缺 RegistryID")
		}
		if d.Install.Package == "" && d.Install.Kind != InstallExternal && d.Install.Kind != InstallRelease {
			t.Errorf("%s 缺安装包名", d.RegistryID)
		}
		if d.ACPArgs == nil {
			t.Errorf("%s 的 ACPArgs 为 nil", d.RegistryID)
		}
	}
}

func TestCodebuddyDriverRegistered(t *testing.T) {
	d, ok := Get("codebuddy-remote")
	if !ok {
		t.Fatal("codebuddy-remote 驱动未登记")
	}
	if d.Install.Kind != InstallNPM {
		t.Errorf("安装来源 = %q, 期望 npm", d.Install.Kind)
	}
	if d.Install.Pin != codebuddyPin {
		t.Errorf("pin = %q, 期望 %q", d.Install.Pin, codebuddyPin)
	}
	if d.AdapterPath != "/work/codebuddy/node_modules/.bin/codebuddy" {
		t.Errorf("adapter = %q", d.AdapterPath)
	}
	if d.Auth.Kind != AuthGatewayKey {
		t.Errorf("auth = %q, 期望 gateway-key（认证调查结论 a）", d.Auth.Kind)
	}
	if d.Auth.EnvKey != "CODEBUDDY_API_KEY" {
		t.Errorf("auth env = %q", d.Auth.EnvKey)
	}
	if d.Auth.BaseURLEnv != "CODEBUDDY_BASE_URL" {
		t.Errorf("base url env = %q", d.Auth.BaseURLEnv)
	}
	if d.Resident {
		t.Error("create 默认应按需（resident=false）")
	}
	// ACP 参数必须以 --acp 开头且含模型/权限。
	joined := strings.Join(d.ACPArgs, " ")
	if !strings.Contains(joined, "--acp") {
		t.Errorf("ACPArgs 缺 --acp: %v", d.ACPArgs)
	}
	if !strings.Contains(joined, codebuddyModel) {
		t.Errorf("ACPArgs 缺模型 %q: %v", codebuddyModel, d.ACPArgs)
	}
	if !strings.Contains(joined, "bypassPermissions") {
		t.Errorf("ACPArgs 缺 bypassPermissions: %v", d.ACPArgs)
	}
}

func TestNodeSatisfies(t *testing.T) {
	cases := []struct {
		ver, con string
		want     bool
	}{
		{"v24.22.3", ">=18.20.0", true},
		{"v18.20.0", ">=18.20.0", true},
		{"v18.19.9", ">=18.20.0", false},
		{"v20.3.0", ">=20.3", true},
		{"v20.2.0", ">=20.3", false},
		{"v1.2.3", "", true},
	}
	for _, c := range cases {
		if got := nodeSatisfies(c.ver, c.con); got != c.want {
			t.Errorf("nodeSatisfies(%q,%q) = %v, 期望 %v", c.ver, c.con, got, c.want)
		}
	}
}

func TestReadEnvFileVar(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/acp-remote.env"
	content := "# comment\nexport ANTHROPIC_AUTH_TOKEN=sk-test-123\nFOO=bar\n"
	if err := writeFileForTest(p, content); err != nil {
		t.Fatal(err)
	}
	if got := readEnvFileVar(p, "ANTHROPIC_AUTH_TOKEN"); got != "sk-test-123" {
		t.Errorf("读到 %q，期望 sk-test-123", got)
	}
	if got := readEnvFileVar(p, "FOO"); got != "bar" {
		t.Errorf("FOO = %q", got)
	}
	if got := readEnvFileVar(p, "MISSING"); got != "" {
		t.Errorf("缺失键应返回空，得到 %q", got)
	}
	if got := readEnvFileVar(dir+"/nope.env", "X"); got != "" {
		t.Errorf("文件不存在应返回空，得到 %q", got)
	}
}

func TestGatewayKeyRequiresKey(t *testing.T) {
	d, _ := Get("codebuddy-remote")
	// 清掉环境变量，指向不存在的 env 文件，必须报错（绝不返回空 key 当通过）。
	t.Setenv(d.Auth.EnvKey, "")
	saved := d.Auth.GatewayEnvFile
	d.Auth.GatewayEnvFile = "/nonexistent/path/acp-remote.env"
	defer func() { d.Auth.GatewayEnvFile = saved }()

	key, _, err := GatewayKey(d)
	if err == nil {
		t.Fatalf("没有 key 时 GatewayKey 应报错，却返回 key=%q", key)
	}
	if !strings.Contains(err.Error(), "CODEBUDDY_API_KEY") && !strings.Contains(err.Error(), "认证") {
		t.Errorf("错误应说明需要什么认证: %v", err)
	}
}

func TestGatewayKeyFromEnv(t *testing.T) {
	d, _ := Get("codebuddy-remote")
	t.Setenv(d.Auth.EnvKey, "sk-explicit")
	key, base, err := GatewayKey(d)
	if err != nil {
		t.Fatalf("环境变量给了 key 却报错: %v", err)
	}
	if key != "sk-explicit" {
		t.Errorf("key = %q", key)
	}
	if base != d.Auth.BaseURL {
		t.Errorf("base = %q", base)
	}
}

func TestGatewayKeyFromFile(t *testing.T) {
	d, _ := Get("codebuddy-remote")
	t.Setenv(d.Auth.EnvKey, "")
	dir := t.TempDir()
	p := dir + "/acp-remote.env"
	if err := writeFileForTest(p, "export ANTHROPIC_AUTH_TOKEN=sk-from-file\n"); err != nil {
		t.Fatal(err)
	}
	d.Auth.GatewayEnvFile = p
	key, _, err := GatewayKey(d)
	if err != nil {
		t.Fatalf("env 文件有 key 却报错: %v", err)
	}
	if key != "sk-from-file" {
		t.Errorf("key = %q", key)
	}
}

func writeFileForTest(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}
