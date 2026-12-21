package agents

import (
	"strings"
	"testing"
)

func TestCodexDriverRegistered(t *testing.T) {
	d, ok := Get("codex-remote")
	if !ok {
		t.Fatal("codex-remote 驱动未登记")
	}
	if d.Install.Kind != InstallNPM {
		t.Errorf("安装来源 = %q, 期望 npm", d.Install.Kind)
	}
	if d.Install.Package != codexPackage {
		t.Errorf("包名 = %q", d.Install.Package)
	}
	if d.Install.Pin != codexPin {
		t.Errorf("pin = %q, 期望 %q", d.Install.Pin, codexPin)
	}
	if d.AdapterPath != "/work/codexacp/"+codexAdapterRel {
		t.Errorf("adapter = %q", d.AdapterPath)
	}
	if d.Auth.Kind != AuthGatewayKey {
		t.Errorf("auth = %q, 期望 gateway-key", d.Auth.Kind)
	}
	if d.Auth.EnvKey != "CODEX_GPTLOAD_API_KEY" {
		t.Errorf("auth env = %q", d.Auth.EnvKey)
	}
	if !containsStr(d.Auth.ExtraKeyEnvs, "CODEX_API_KEY") {
		t.Errorf("ExtraKeyEnvs 缺 CODEX_API_KEY: %v", d.Auth.ExtraKeyEnvs)
	}
	if d.SmokeAuth != "api-key" {
		t.Errorf("SmokeAuth = %q, 期望 api-key", d.SmokeAuth)
	}
	if d.Env["CODEX_HOME"] != "/work/.codex" {
		t.Errorf("CODEX_HOME = %q", d.Env["CODEX_HOME"])
	}
	if d.ModelConfig.Model != codexModel {
		t.Errorf("model = %q", d.ModelConfig.Model)
	}
	if d.ACPArgs == nil {
		t.Error("ACPArgs 不应为 nil")
	}
	if d.Resident {
		t.Error("create 默认应按需（resident=false）")
	}
}

func TestRenderSpecCodex(t *testing.T) {
	d, _ := Get("codex-remote")
	spec, err := RenderSpec(opencodeTemplate(), d, "sk-gateway-key")
	if err != nil {
		t.Fatal(err)
	}
	tgt := spec.Spec.Binary["linux-x86_64"]

	if !hasPair(tgt.Args, "-adapter", "/work/codexacp/"+codexAdapterRel) {
		t.Errorf("adapter 未替换: %v", tgt.Args)
	}
	// 通用外壳保留。
	if !hasPair(tgt.Args, "-backend", "agent") {
		t.Error("丢了 -backend agent")
	}
	if !hasPair(tgt.Args, "-mcp-url", "ws://127.0.0.1:18996/v1/mcp") {
		t.Error("丢了 -mcp-url")
	}
	if !hasPair(tgt.Args, "-mcp-wrapper", "/work/.bridge/bin/codeg-mcp") {
		t.Error("丢了 -mcp-wrapper")
	}
	if !contains(tgt.Args, "-fallback") {
		t.Error("丢了 -fallback")
	}
	// opencode 专属 -set 清掉；codex 的 -set CODEX_HOME 并入。
	for _, a := range tgt.Args {
		if strings.Contains(a, "OPENCODE_CONFIG_CONTENT") {
			t.Errorf("残留 opencode -set: %q", a)
		}
	}
	if !hasPair(tgt.Args, "-set", "CODEX_HOME=/work/.codex") {
		t.Errorf("-set CODEX_HOME 未并入: %v", tgt.Args)
	}
	// 无 ACP 位置参数，不应出现孤立的 --。
	if contains(tgt.Args, "--") {
		t.Errorf("ACPArgs 为空却出现 --: %v", tgt.Args)
	}
	// -env 白名单含两个认证键，且不含 baseURL（codex 的 base_url 在 config.toml）。
	var wl string
	for i, a := range tgt.Args {
		if a == "-env" && i+1 < len(tgt.Args) {
			wl = tgt.Args[i+1]
		}
	}
	if !strings.Contains(wl, "CODEX_GPTLOAD_API_KEY") || !strings.Contains(wl, "CODEX_API_KEY") {
		t.Errorf("-env 白名单缺认证键: %q", wl)
	}
	// env 块：两个 key 都是同一个网关 key；CODEX_HOME 保留。
	if tgt.Env["CODEX_GPTLOAD_API_KEY"] != "sk-gateway-key" {
		t.Errorf("CODEX_GPTLOAD_API_KEY = %q", tgt.Env["CODEX_GPTLOAD_API_KEY"])
	}
	if tgt.Env["CODEX_API_KEY"] != "sk-gateway-key" {
		t.Errorf("CODEX_API_KEY = %q", tgt.Env["CODEX_API_KEY"])
	}
	if tgt.Env["CODEX_HOME"] != "/work/.codex" {
		t.Errorf("CODEX_HOME = %q", tgt.Env["CODEX_HOME"])
	}
}

func containsStr(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}
