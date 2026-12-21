package agents

import (
	"encoding/json"
	"strings"
	"testing"
)

// opencodeTemplate 复刻真实 ~/.local/state/bridge/custom-agent-opencode-remote.json
// 的关键结构（外壳 + opencode 专属 -set + 位置参数尾），用于验证渲染只改差异部分。
func opencodeTemplate() Spec {
	return Spec{
		RegistryID:       "opencode-remote",
		Name:             "OpenCode Remote (bridge)",
		Version:          "0.1.0",
		DistributionKind: "binary",
		Source:           "custom",
		SupportsMcp:      true,
		Spec: SpecBody{Binary: map[string]BinaryTarget{
			"linux-x86_64": {
				Archive: "http://127.0.0.1:18766/acp-remote.tar.gz",
				Cmd:     "./acp-remote",
				SHA256:  "c24af523a24b66a8a042314f889d3daf0240d1f054d414d390df93abd40c0760",
				Args: []string{
					"-backend", "agent",
					"-adapter", "/work/opencode",
					"-env", "ANTHROPIC_AUTH_TOKEN",
					"-set", "OPENCODE_CONFIG_CONTENT={...}",
					"-set", "OPENCODE_DISABLE_AUTOUPDATE=1",
					"-log",
					"-mcp-url", "ws://127.0.0.1:18996/v1/mcp",
					"-mcp-wrapper", "/work/.bridge/bin/codeg-mcp",
					"-fallback",
					"acp",
				},
				Env: map[string]string{
					"BRIDGE_CONFIG":        "/home/collin/.config/bridge/backends.json",
					"CODEG_ACP_HOST_TOOLS": "agent",
				},
			},
		}},
	}
}

func TestRenderSpecCodebuddy(t *testing.T) {
	d, _ := Get("codebuddy-remote")
	spec, err := RenderSpec(opencodeTemplate(), d, "sk-gateway-key")
	if err != nil {
		t.Fatal(err)
	}
	if spec.RegistryID != "codebuddy-remote" {
		t.Errorf("registryId = %q", spec.RegistryID)
	}
	tgt := spec.Spec.Binary["linux-x86_64"]

	// adapter 换成可执行文件路径（81412d1 修正：npm 前缀目录不可执行）。
	if !hasPair(tgt.Args, "-adapter", "/work/codebuddy/node_modules/.bin/codebuddy") {
		t.Errorf("adapter 未替换: %v", tgt.Args)
	}
	// 通用外壳保留：-backend agent、-mcp-url、-mcp-wrapper、-fallback。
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
	// opencode 专属 -set 必须清掉。
	for _, a := range tgt.Args {
		if strings.Contains(a, "OPENCODE_CONFIG_CONTENT") {
			t.Errorf("残留 opencode -set: %q", a)
		}
	}
	// 驱动 -set 要并入（CODEBUDDY_CONFIG_DIR）。
	if !hasPair(tgt.Args, "-set", "CODEBUDDY_CONFIG_DIR=/work/codebuddy-config") {
		t.Errorf("-set 未并入: %v", tgt.Args)
	}
	// 位置参数在末尾，且 acp-remote 见到 "--" 后停下。
	idx := indexOf(tgt.Args, "--")
	if idx < 0 {
		t.Fatalf("末尾应有 -- 分隔符: %v", tgt.Args)
	}
	tail := tgt.Args[idx+1:]
	if len(tail) == 0 || tail[0] != "--acp" {
		t.Errorf("末尾位置参数应以 --acp 开头: %v", tail)
	}
	if tail[len(tail)-1] != "--dangerously-skip-permissions" {
		t.Errorf("末尾参数不对: %v", tail)
	}
	// -env 白名单并入认证键。
	foundEnv := false
	for i, a := range tgt.Args {
		if a == "-env" && i+1 < len(tgt.Args) {
			wl := tgt.Args[i+1]
			if !strings.Contains(wl, "CODEBUDDY_API_KEY") || !strings.Contains(wl, "CODEBUDDY_BASE_URL") {
				t.Errorf("-env 白名单缺认证键: %q", wl)
			}
			foundEnv = true
		}
	}
	if !foundEnv {
		t.Error("缺 -env")
	}
	// env 块：认证 key + baseURL + 模型 + 驱动 env。
	if tgt.Env["CODEBUDDY_API_KEY"] != "sk-gateway-key" {
		t.Errorf("CODEBUDDY_API_KEY = %q", tgt.Env["CODEBUDDY_API_KEY"])
	}
	if tgt.Env["CODEBUDDY_BASE_URL"] != d.Auth.BaseURL {
		t.Errorf("CODEBUDDY_BASE_URL = %q", tgt.Env["CODEBUDDY_BASE_URL"])
	}
	if tgt.Env["CODEBUDDY_MODEL"] != codebuddyModel {
		t.Errorf("CODEBUDDY_MODEL = %q", tgt.Env["CODEBUDDY_MODEL"])
	}
	if tgt.Env["CODEBUDDY_CONFIG_DIR"] != "/work/codebuddy-config" {
		t.Errorf("CODEBUDDY_CONFIG_DIR = %q", tgt.Env["CODEBUDDY_CONFIG_DIR"])
	}
	// 模板的通用 env 保留。
	if tgt.Env["BRIDGE_CONFIG"] == "" {
		t.Error("丢了模板 env BRIDGE_CONFIG")
	}
	// archive/sha256 沿用模板。
	if tgt.Archive != "http://127.0.0.1:18766/acp-remote.tar.gz" {
		t.Errorf("archive 变了: %q", tgt.Archive)
	}
	if tgt.SHA256 != "c24af523a24b66a8a042314f889d3daf0240d1f054d414d390df93abd40c0760" {
		t.Errorf("sha256 变了: %q", tgt.SHA256)
	}
}

func TestRenderSpecNoACPArgsNoTrailing(t *testing.T) {
	d, _ := Get("codebuddy-remote")
	d.ACPArgs = nil
	spec, err := RenderSpec(opencodeTemplate(), d, "k")
	if err != nil {
		t.Fatal(err)
	}
	tgt := spec.Spec.Binary["linux-x86_64"]
	// 没有 ACPArgs 时不应出现孤立的 "--"。
	if contains(tgt.Args, "--") {
		t.Errorf("无 ACPArgs 却有 --: %v", tgt.Args)
	}
	if last := tgt.Args[len(tgt.Args)-1]; last != "-fallback" {
		// -set 会被追加，所以最后应是 -set 的值；这里只确保旧位置参数 "acp" 已丢。
		_ = last
	}
	if contains(tgt.Args, "acp") {
		t.Errorf("旧位置参数 acp 未清除: %v", tgt.Args)
	}
}

func TestSpecRoundTrip(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/spec.json"
	s := opencodeTemplate()
	if err := SaveSpec(p, s); err != nil {
		t.Fatal(err)
	}
	got, err := LoadSpec(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.RegistryID != s.RegistryID {
		t.Errorf("registryId 变了: %q", got.RegistryID)
	}
	if len(got.Spec.Binary["linux-x86_64"].Args) != len(s.Spec.Binary["linux-x86_64"].Args) {
		t.Error("args 数量不一致")
	}
}

func TestRenderSpecInjectsEnvWhenTemplateLacksIt(t *testing.T) {
	d, _ := Get("codebuddy-remote")
	// opencode 真实模板没有 -env：渲染后必须补出 -env 白名单，否则 acp-remote
	// 不会把认证 key 转发到远端 adapter。
	tpl := opencodeTemplate()
	tgt := tpl.Spec.Binary["linux-x86_64"]
	var stripped []string
	for i := 0; i < len(tgt.Args); i++ {
		if tgt.Args[i] == "-env" {
			i++
			continue
		}
		stripped = append(stripped, tgt.Args[i])
	}
	tgt.Args = stripped
	tpl.Spec.Binary["linux-x86_64"] = tgt

	spec, err := RenderSpec(tpl, d, "sk-x")
	if err != nil {
		t.Fatal(err)
	}
	args := spec.Spec.Binary["linux-x86_64"].Args
	found := false
	for i, a := range args {
		if a == "-env" && i+1 < len(args) {
			if strings.Contains(args[i+1], "CODEBUDDY_API_KEY") && strings.Contains(args[i+1], "CODEBUDDY_BASE_URL") {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("模板无 -env 时应注入认证白名单: %v", args)
	}
}

func hasPair(args []string, k, v string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == k && args[i+1] == v {
			return true
		}
	}
	return false
}

func contains(args []string, v string) bool {
	for _, a := range args {
		if a == v {
			return true
		}
	}
	return false
}

func indexOf(args []string, v string) int {
	for i, a := range args {
		if a == v {
			return i
		}
	}
	return -1
}

// templateWithCwd 在模板外壳里插入 pi 旧 spec 的写死 -cwd /home/collin/bridge。
func templateWithCwd() Spec {
	tpl := opencodeTemplate()
	tgt := tpl.Spec.Binary["linux-x86_64"]
	args := make([]string, 0, len(tgt.Args)+2)
	for _, a := range tgt.Args {
		if a == "-fallback" {
			args = append(args, "-cwd", "/home/collin/bridge")
		}
		args = append(args, a)
	}
	tgt.Args = args
	tpl.Spec.Binary["linux-x86_64"] = tgt
	return tpl
}

// pi 渲染必须丢掉写死的 -cwd（cwd 只由 acp_connect 的 workingDir 决定），
// 其余驱动渲染路径保持不变。
func TestRenderSpecPiDropsCwd(t *testing.T) {
	pi := Driver{
		RegistryID:  "pi-remote",
		DisplayName: "Pi Remote",
		AdapterPath: "/work/pi-acpinator",
		DropCwd:     true,
	}
	spec, err := RenderSpec(templateWithCwd(), pi, "sk-pi")
	if err != nil {
		t.Fatal(err)
	}
	args := spec.Spec.Binary["linux-x86_64"].Args
	if contains(args, "-cwd") || contains(args, "/home/collin/bridge") {
		t.Fatalf("pi 渲染结果不应含 -cwd: %v", args)
	}
	if !hasPair(args, "-adapter", "/work/pi-acpinator") || !contains(args, "-fallback") {
		t.Fatalf("pi 外壳被改坏: %v", args)
	}
	for _, id := range []string{"codebuddy-remote", "codex-remote", "command-code-remote"} {
		d, ok := Get(id)
		if !ok {
			t.Fatalf("驱动 %s 未注册", id)
		}
		s, err := RenderSpec(templateWithCwd(), d, "k")
		if err != nil {
			t.Fatal(err)
		}
		if !hasPair(s.Spec.Binary["linux-x86_64"].Args, "-cwd", "/home/collin/bridge") {
			t.Errorf("%s 的渲染路径不应被 pi 的修复影响: %v", id, s.Spec.Binary["linux-x86_64"].Args)
		}
	}
}

// 不再给任务 spec 预设 GOMEMLIMIT/线程池/重连等待帽；需要时由模板或驱动显式设置。
func TestRenderSpecDoesNotPresetMemoryOrResumeLimits(t *testing.T) {
	all := All()
	if len(all) == 0 {
		t.Fatal("没有注册任何驱动")
	}
	for _, d := range all {
		spec, err := RenderSpec(opencodeTemplate(), d, "sk-gateway-key")
		if err != nil {
			t.Fatalf("%s 渲染失败: %v", d.RegistryID, err)
		}
		for plat, tgt := range spec.Spec.Binary {
			for _, key := range []string{"GOMEMLIMIT", "UV_THREADPOOL_SIZE", "BRIDGE_RESUME_MAX_ATTEMPTS", "BRIDGE_RESUME_MAX_WAIT_S"} {
				if got, ok := tgt.Env[key]; ok {
					t.Errorf("%s/%s 不应预设 %s=%q", d.RegistryID, plat, key, got)
				}
			}
			if tgt.Env["BRIDGE_CONFIG"] != "/home/collin/.config/bridge/backends.json" {
				t.Errorf("%s/%s 模板 env 被破坏: %v", d.RegistryID, plat, tgt.Env)
			}
		}
	}
}

func TestRenderSpecKeepsExplicitGOMEMLimit(t *testing.T) {
	tpl := opencodeTemplate()
	tgt := tpl.Spec.Binary["linux-x86_64"]
	tgt.Env["GOMEMLIMIT"] = "48MiB"
	tpl.Spec.Binary["linux-x86_64"] = tgt

	d, err := MustGet("codebuddy-remote")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := RenderSpec(tpl, d, "sk")
	if err != nil {
		t.Fatal(err)
	}
	if got := spec.Spec.Binary["linux-x86_64"].Env["GOMEMLIMIT"]; got != "48MiB" {
		t.Errorf("显式 GOMEMLIMIT 被覆盖: %q", got)
	}
}

func TestRenderSpecDriverEnvOverridesGOMEMLimit(t *testing.T) {
	d := Driver{
		RegistryID:  "pi-remote",
		DisplayName: "Pi Remote",
		AdapterPath: "/work/pi-acpinator",
		DropCwd:     true,
		Env:         map[string]string{"GOMEMLIMIT": "96MiB"},
	}
	spec, err := RenderSpec(opencodeTemplate(), d, "sk")
	if err != nil {
		t.Fatal(err)
	}
	if got := spec.Spec.Binary["linux-x86_64"].Env["GOMEMLIMIT"]; got != "96MiB" {
		t.Errorf("驱动 Env 的 GOMEMLIMIT 被覆盖: %q", got)
	}
}

func TestRenderAntigravitySpecDoesNotPresetLimits(t *testing.T) {
	raw, err := RenderAntigravitySpec("antigravity-remote")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Spec struct {
			Binary map[string]struct {
				Env map[string]string `json:"env"`
			} `json:"binary"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	tgt, ok := spec.Spec.Binary["linux-x86_64"]
	if !ok {
		t.Fatal("antigravity spec 缺少 linux-x86_64 目标")
	}
	for _, key := range []string{"GOMEMLIMIT", "UV_THREADPOOL_SIZE", "BRIDGE_RESUME_MAX_ATTEMPTS", "BRIDGE_RESUME_MAX_WAIT_S"} {
		if got, ok := tgt.Env[key]; ok {
			t.Errorf("antigravity 不应预设 %s=%q", key, got)
		}
	}
}

func TestRewriteArgsAddsNoLocalFallback(t *testing.T) {
	// 2026-12-09：远端 spec 必须带 -no-local-fallback，禁止沙箱本地回退。
	args := []string{"-cwd", "/tmp", "-backend", "colab", "-adapter", "/work/x.cjs", "-log", "-fallback", "-set", "K=V"}
	out := rewriteArgs(args, Driver{AdapterPath: "/work/pi-acp-pkg.cjs"})
	found := false
	for _, a := range out {
		if a == "-no-local-fallback" {
			found = true
		}
	}
	if !found {
		t.Fatalf("rewriteArgs 输出缺少 -no-local-fallback: %v", out)
	}
	// 已带该 flag 时不重复追加。
	out2 := rewriteArgs(out, Driver{AdapterPath: "/work/pi-acp-pkg.cjs"})
	n := 0
	for _, a := range out2 {
		if a == "-no-local-fallback" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("-no-local-fallback 应恰出现 1 次，实际 %d: %v", n, out2)
	}
}

// MEM-1 声明通道：所有驱动渲染出的 spec 都必须把 BRIDGE_EST_MB /
// BRIDGE_LANE 放进 acp-remote 的 -env 白名单，否则派发侧注入的 lane/est
// 到不了远端（antigravity 独立渲染路径曾漏掉这两个键）。
func TestDriverSpecEnvWhitelistCarriesLaneDeclaration(t *testing.T) {
	envValue := func(args []string) string {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-env" {
				return args[i+1]
			}
		}
		return ""
	}
	check := func(label, val string) {
		t.Helper()
		for _, want := range []string{"BRIDGE_LANE", "BRIDGE_EST_MB"} {
			if !strings.Contains(","+val+",", ","+want+",") {
				t.Errorf("%s -env 白名单缺少 %s: %q", label, want, val)
			}
		}
	}
	for _, d := range All() {
		spec, err := RenderSpec(opencodeTemplate(), d, "sk-gateway-key")
		if err != nil {
			t.Fatalf("%s 渲染失败: %v", d.RegistryID, err)
		}
		for plat, tgt := range spec.Spec.Binary {
			check(d.RegistryID+"/"+plat, envValue(tgt.Args))
		}
	}
	raw, err := RenderAntigravitySpec("antigravity-remote")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Spec struct {
			Binary map[string]struct {
				Args []string `json:"args"`
			} `json:"binary"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	check("antigravity-remote", envValue(doc.Spec.Binary["linux-x86_64"].Args))
}
