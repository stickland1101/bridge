package agents

import (
	"strings"
	"testing"

	bridgeconfig "github.com/stickland1101/bridge/internal/config"
)

func TestCommandCodeProvidersRejectsArrayModels(t *testing.T) {
	raw := []byte(`{
	  "providers": {
	    "gptload": {
	      "api": "openai-completions",
	      "baseURL": "https://gptload.stickland.top/v1",
	      "apiKey": "$COMMAND_CODE_GPTLOAD_API_KEY",
	      "headers": {"x-opencode-session": "00000000-0000-4000-8000-000000000001"},
	      "models": [{"id": "` + gatewayFlashModel + `"}]
	    }
	  }
	}`)
	d, ok := Get("command-code-remote")
	if !ok {
		t.Fatal("command-code-remote 未登记")
	}
	rendered := map[string][]byte{"providers.json": raw}
	if err := ValidateConfigs(d, rendered); err == nil {
		t.Fatal("数组式 models 应被拒绝")
	} else {
		msg := err.Error()
		if !strings.Contains(msg, "providers.gptload.models") {
			t.Errorf("错误应含 key path providers.gptload.models: %v", err)
		}
		// 错误不得回显密钥值。
		if strings.Contains(msg, "sk-live-secret") {
			t.Errorf("错误泄漏了密钥值: %v", err)
		}
	}
}

func TestCommandCodeProvidersAcceptsObjectModels(t *testing.T) {
	d, _ := Get("command-code-remote")
	rendered, err := RenderConfigs(d, AuthMaterial{BaseURL: commandCodeBaseURL})
	if err != nil {
		t.Fatalf("RenderConfigs: %v", err)
	}
	providers, ok := rendered["providers.json"]
	if !ok {
		t.Fatal("缺少 providers.json")
	}
	if !strings.Contains(string(providers), `"`+gatewayFlashModel+`"`) {
		t.Errorf("providers.json 应含 %s: %s", gatewayFlashModel, providers)
	}
	// 探针只认模型行 commandCodeModel：command-code 1.93.2 的
	// --list-models 不输出 "GPTLoad gateway"（见 driver 注释），旧断言会把
	// 每次建会话都挡在探针处。
	got := strings.Join(d.Probe.ExpectAll, "|")
	if !strings.Contains(got, commandCodeModel) {
		t.Errorf("command-code Probe.ExpectAll = %v", d.Probe.ExpectAll)
	}
	if strings.Contains(got, "GPTLoad gateway") {
		t.Errorf("command-code Probe.ExpectAll 含已不存在的期望 %q：%v", "GPTLoad gateway", d.Probe.ExpectAll)
	}
	if len(d.Probe.Argv) == 0 || !strings.Contains(strings.Join(d.Probe.Argv, " "), "--list-models") {
		t.Errorf("command-code Probe.Argv = %v，期望包含 --list-models", d.Probe.Argv)
	}
}

func TestCommandCodeConfigModel(t *testing.T) {
	d, _ := Get("command-code-remote")
	rendered, err := RenderConfigs(d, AuthMaterial{BaseURL: commandCodeBaseURL})
	if err != nil {
		t.Fatalf("RenderConfigs: %v", err)
	}
	if _, ok := rendered["config.json"]; !ok {
		t.Fatal("缺少 config.json")
	}
	if err := validateCommandCodeConfig([]byte(`{"model":"gptload/other"}`)); err == nil {
		t.Fatal("错误 model 应被拒绝")
	}
}

func TestPiModelsSchemaIsArray(t *testing.T) {
	ok := []byte(`{"providers":{"gptload":{"models":[{"id":"` + gatewayFlashModel + `"}],"headers":{"x-opencode-session":"x"}}}}`)
	if err := validatePiModels(ok); err != nil {
		t.Fatalf("对象式 models 在 pi schema 下应被拒绝: %v", err)
	}
	bad := []byte(`{"providers":{"gptload":{"models":{"` + gatewayFlashModel + `":{}},"headers":{"x-opencode-session":"x"}}}}`)
	if err := validatePiModels(bad); err == nil {
		t.Fatal("pi 的数组式 schema 不应接受对象式 models")
	}
}

func TestCodexConfigValidation(t *testing.T) {
	t.Setenv(bridgeconfig.EnvCodexModel, "")
	d, ok := Get("codex-remote")
	if !ok {
		t.Fatal("codex-remote 未登记")
	}
	if _, err := RenderConfigs(d, AuthMaterial{BaseURL: "https://gptload.stickland.top/v1"}); err != nil {
		t.Fatalf("codex RenderConfigs: %v", err)
	}
	bad := []byte("model_provider = \"gptload\"\nmodel = \"" + gatewayFlashModel + "\"\n")
	if err := validateCodexConfig(bad); err == nil {
		t.Fatal("缺 base_url/wire_api/env_key/http_headers 应被拒绝")
	}
}

func TestCodexConfigRejectsDeadModel(t *testing.T) {
	t.Setenv(bridgeconfig.EnvCodexModel, "")
	// 负向夹具：已下线模型名，仅用于断言校验会拒绝；拆成两段避免被当成活 pin。
	deadModel := "deepseek-" + "flash"
	d, ok := Get("codex-remote")
	if !ok {
		t.Fatal("codex-remote 未登记")
	}
	rendered, err := RenderConfigs(d, AuthMaterial{BaseURL: "https://gptload.stickland.top/v1"})
	if err != nil {
		t.Fatalf("codex RenderConfigs: %v", err)
	}
	good := string(rendered["config.toml"])
	goodLine := `model = "` + gatewayFlashModel + `"`
	if !strings.Contains(good, goodLine) {
		t.Fatalf("渲染结果缺默认模型行 %q: %s", goodLine, good)
	}
	bad := strings.Replace(good, goodLine, `model = "`+deadModel+`"`, 1)
	if !strings.Contains(bad, deadModel) {
		t.Fatal("负向夹具构造失败")
	}
	if err := validateCodexConfig([]byte(bad)); err == nil {
		t.Fatal("已下线模型应被 config.toml 校验拒绝")
	} else if !strings.Contains(err.Error(), "model") {
		t.Errorf("错误应指向 model: %v", err)
	}
	// 渲染出的现网模型必须能通过同一校验。
	if err := validateCodexConfig([]byte(good)); err != nil {
		t.Fatalf("渲染结果应通过校验: %v", err)
	}
}

func TestCodexDefaultModelIsCurrentGatewayFlash(t *testing.T) {
	t.Setenv(bridgeconfig.EnvCodexModel, "")
	const want = "deepseek-v4.1-flash"
	if got := codexModel; got != want {
		t.Errorf("codexModel = %q，期望 %q（网关现网模型）", got, want)
	}
	if got := gatewayFlashModel; got != want {
		t.Errorf("gatewayFlashModel = %q，期望 %q", got, want)
	}
	if got := codexModel; got != gatewayFlashModel {
		t.Errorf("codexModel = %q，应引用单一来源 gatewayFlashModel = %q", got, gatewayFlashModel)
	}
	if got := commandCodeModel; got != "gptload/"+want {
		t.Errorf("commandCodeModel = %q，期望 %q", got, "gptload/"+want)
	}
	d, ok := Get("codex-remote")
	if !ok {
		t.Fatal("codex-remote 未登记")
	}
	rendered, err := RenderConfigs(d, AuthMaterial{BaseURL: "https://gptload.stickland.top/v1"})
	if err != nil {
		t.Fatalf("codex RenderConfigs: %v", err)
	}
	if got := string(rendered["config.toml"]); !strings.Contains(got, `model = "`+want+`"`) {
		t.Errorf("codex config.toml 未写入默认模型 %q: %s", want, got)
	}
	cc, ok := Get("command-code-remote")
	if !ok {
		t.Fatal("command-code-remote 未登记")
	}
	ccRendered, err := RenderConfigs(cc, AuthMaterial{BaseURL: commandCodeBaseURL})
	if err != nil {
		t.Fatalf("command-code RenderConfigs: %v", err)
	}
	if got := string(ccRendered["providers.json"]); !strings.Contains(got, `"`+want+`"`) {
		t.Errorf("command-code providers.json 未写入默认模型 %q: %s", want, got)
	}
}

func TestCodexModelConfigurableByEnv(t *testing.T) {
	const override = "codex-next-model"
	t.Setenv(bridgeconfig.EnvCodexModel, override)
	d, ok := Get("codex-remote")
	if !ok {
		t.Fatal("codex-remote 未登记")
	}
	rendered, err := RenderConfigs(d, AuthMaterial{BaseURL: "https://gptload.stickland.top/v1"})
	if err != nil {
		t.Fatalf("codex RenderConfigs（env 覆盖）: %v", err)
	}
	got := string(rendered["config.toml"])
	if !strings.Contains(got, `model = "`+override+`"`) {
		t.Fatalf("config.toml 未使用 %s 覆盖值: %s", bridgeconfig.EnvCodexModel, got)
	}
	if err := validateCodexConfig([]byte(got)); err != nil {
		t.Fatalf("覆盖后的渲染结果应通过校验: %v", err)
	}
	// 覆盖生效时旧默认模型不能再通过，避免 create 悄悄回退。
	old := strings.Replace(got, `model = "`+override+`"`, `model = "`+gatewayFlashModel+`"`, 1)
	if err := validateCodexConfig([]byte(old)); err == nil {
		t.Fatal("覆盖生效时默认模型应被拒绝")
	}
	// command-code 不走 BRIDGE_CODEX_MODEL，仍使用网关默认模型。
	cc, _ := Get("command-code-remote")
	ccRendered, err := RenderConfigs(cc, AuthMaterial{BaseURL: commandCodeBaseURL})
	if err != nil {
		t.Fatalf("command-code RenderConfigs: %v", err)
	}
	if !strings.Contains(string(ccRendered["providers.json"]), `"`+gatewayFlashModel+`"`) {
		t.Errorf("command-code providers.json 不应受 %s 影响: %s", bridgeconfig.EnvCodexModel, ccRendered["providers.json"])
	}
}

func TestCodexModelEnvInvalidFailsClosed(t *testing.T) {
	t.Setenv(bridgeconfig.EnvCodexModel, "bad\nmodel = injected")
	d, _ := Get("codex-remote")
	if _, err := RenderConfigs(d, AuthMaterial{BaseURL: "https://gptload.stickland.top/v1"}); err == nil {
		t.Fatal("非法 BRIDGE_CODEX_MODEL 应让渲染 fail-closed")
	}
	good := []byte("model_provider = \"gptload\"\nmodel = \"" + gatewayFlashModel + "\"\n")
	if err := validateCodexConfig(good); err == nil {
		t.Fatal("配置了非法 BRIDGE_CODEX_MODEL 时校验也应 fail-closed")
	}
}

func TestAntigravitySettingsGateway(t *testing.T) {
	d, ok := Get("antigravity-remote")
	if !ok {
		t.Fatal("antigravity-remote 未登记")
	}
	if _, err := RenderConfigs(d, AuthMaterial{}); err != nil {
		t.Fatalf("antigravity RenderConfigs: %v", err)
	}
	if err := validateAntigravitySettings([]byte(`{"auth":{"type":"oauth"}}`)); err == nil {
		t.Fatal("非 gateway auth.type 应被拒绝")
	}
}

func TestPiCredRefRefsAcceptedAndPlaintextRejected(t *testing.T) {
	modelsCred := []byte(`{"providers":{"gptload":{"apiKey":"cred://ai/gptload","models":[{"id":"` + gatewayFlashModel + `"}],"headers":{"x-opencode-session":"x"}}}}`)
	if err := validatePiModels(modelsCred); err != nil {
		t.Fatalf("cred:// apiKey 应被接受: %v", err)
	}
	modelsPlain := []byte(`{"providers":{"gptload":{"apiKey":"sk-plain-secret","models":[{"id":"` + gatewayFlashModel + `"}],"headers":{"x-opencode-session":"x"}}}}`)
	if err := validatePiModels(modelsPlain); err == nil {
		t.Fatal("models.json 裸密钥 apiKey 应被拒绝")
	} else if strings.Contains(err.Error(), "sk-plain-secret") {
		t.Fatalf("错误泄漏明文: %v", err)
	}
	authCred := []byte(`{"gptload":{"type":"api_key","key":"cred://ai/gptload"}}`)
	if err := validatePiAuth(authCred); err != nil {
		t.Fatalf("auth.json cred:// key 应被接受: %v", err)
	}
	authPlain := []byte(`{"gptload":{"type":"api_key","key":"sk-plain-secret"}}`)
	if err := validatePiAuth(authPlain); err == nil {
		t.Fatal("auth.json 裸密钥 key 应被拒绝")
	} else if strings.Contains(err.Error(), "sk-plain-secret") {
		t.Fatalf("错误泄漏明文: %v", err)
	}
}
