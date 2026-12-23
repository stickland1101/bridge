package executor

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTokenForTest 写一份够长的 token 文件并返回路径。
func writeTokenForTest(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "test.token")
	if err := os.WriteFile(p, []byte(strings.Repeat("a", 48)), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPlanOnboardPrizedDefaults(t *testing.T) {
	plan, err := PlanOnboard(OnboardOptions{Provider: "prized", Name: "prized"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := plan.Policy
	if p.Listen.Backend != 19021 || p.Listen.Relay != 18883 {
		t.Fatalf("端口 = %d/%d want 19021/18883", p.Listen.Backend, p.Listen.Relay)
	}
	if plan.RegisterPath != "/v1/tunnel/register-prized" || p.RegisterPath() != plan.RegisterPath {
		t.Fatalf("register = %q", plan.RegisterPath)
	}
	if p.Kind != KindResident || p.Provider != "prized" || !p.IsResidentRuntime() || p.IsLeasedRuntime() {
		t.Fatalf("kind/provider = %q/%q", p.Kind, p.Provider)
	}
	if p.MaxConcurrent != 0 || p.Priority != 100 {
		t.Fatalf("max_concurrent/priority = %d/%d want 0(不限)/100", p.MaxConcurrent, p.Priority)
	}
	if got := strings.Join(p.Agents, ","); got != "pi,claude,qoder,codex" {
		t.Fatalf("agents = %s", got)
	}
	if got := strings.Join(p.Roots, ","); got != "/work,/tmp" {
		t.Fatalf("roots = %s", got)
	}
	if p.Bootstrap.Profile != BootstrapVMSystemd {
		t.Fatalf("bootstrap profile = %q", p.Bootstrap.Profile)
	}
	if !strings.Contains(plan.NginxSnippet, "location = /v1/tunnel/register-prized") ||
		!strings.Contains(plan.NginxSnippet, "127.0.0.1:18883") {
		t.Fatalf("nginx snippet:\n%s", plan.NginxSnippet)
	}
	joined := strings.Join(plan.CanonicalChecklist, "\n")
	for _, want := range []string{"/opt/canonical/code.stickland.top", "deploy/watchdog/canonical/code.stickland.top", "nginx -t", "/v1/tunnel/register-prized"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("canonical 清单缺 %q:\n%s", want, joined)
		}
	}
	for _, want := range []string{"bridge serve", "-connect wss://code.stickland.top/v1/tunnel/register-prized", "systemd unit", "artifacts"} {
		if !strings.Contains(plan.BootstrapPackage, want) {
			t.Fatalf("bootstrap 包缺 %q", want)
		}
	}
	verify := strings.Join(plan.VerifyChecklist, "\n")
	for _, want := range []string{"18883/v1/health", "19021/v1/health", "executor check"} {
		if !strings.Contains(verify, want) {
			t.Fatalf("验证门缺 %q", want)
		}
	}
}

func TestPlanOnboardLeasedWithLeaseFile(t *testing.T) {
	dir := t.TempDir()
	lease := filepath.Join(dir, "instabox-lease.json")
	if err := os.WriteFile(lease, []byte(`{"version":1,"leases":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanOnboard(OnboardOptions{
		Provider: "instabox", Name: "instabox-canary", LeaseFile: lease,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := plan.Policy
	if p.Kind != KindLeased || p.Provider != "instabox" || !p.IsLeasedRuntime() || p.IsResidentRuntime() {
		t.Fatalf("policy = kind=%q provider=%q leased=%v", p.Kind, p.Provider, p.IsLeasedRuntime())
	}
	if p.LeaseFile != lease {
		t.Fatalf("lease_file = %q want %q", p.LeaseFile, lease)
	}
	if got := p.SchedSection(); got != KindColab {
		t.Fatalf("SchedSection = %q, want colab fallback", got)
	}
	if got := p.RegisterPath(); got != "/v1/tunnel/register-instabox" {
		t.Fatalf("register path = %q", got)
	}
}

func TestPlanOnboardAllocatesAndOverridesPorts(t *testing.T) {
	existing := []Policy{{Name: "agent", Listen: Listen{Backend: 19021, Relay: 18883}}}
	plan, err := PlanOnboard(OnboardOptions{Provider: "vps1", Name: "vps1"}, existing)
	if err != nil {
		t.Fatal(err)
	}
	if plan.BackendPort != 19022 || plan.RelayPort != 18884 {
		t.Fatalf("顺延端口 = %d/%d want 19022/18884", plan.BackendPort, plan.RelayPort)
	}
	plan2, err := PlanOnboard(OnboardOptions{Provider: "vps1", Name: "vps2", BackendPort: 19100, RelayPort: 18900}, existing)
	if err != nil {
		t.Fatal(err)
	}
	if plan2.BackendPort != 19100 || plan2.RelayPort != 18900 {
		t.Fatalf("显式端口未生效: %d/%d", plan2.BackendPort, plan2.RelayPort)
	}
	if _, err := PlanOnboard(OnboardOptions{Provider: "prized", Name: "prized"}, existing); err == nil {
		t.Fatal("prized 默认端口与现有冲突应报错")
	}
	if _, err := PlanOnboard(OnboardOptions{Provider: "prized", Name: "prized"}, []Policy{{Name: "prized"}}); err == nil {
		t.Fatal("同名策略应报错")
	}
}

func TestRegisterPathDerivation(t *testing.T) {
	if got := (Policy{Name: "agent"}).RegisterPath(); got != "/v1/tunnel/register" {
		t.Fatalf("legacy 无 provider register = %q", got)
	}
	if got := (Policy{Name: "x", Kind: KindResident}).RegisterPath(); got != "/v1/tunnel/register" {
		t.Fatalf("resident 无 provider register = %q", got)
	}
	if got := (Policy{Name: "prized", Kind: KindResident, Provider: "Prized"}).RegisterPath(); got != "/v1/tunnel/register-prized" {
		t.Fatalf("prized register = %q", got)
	}
	if got := RegisterPathForProvider("  My_VPS "); got != "/v1/tunnel/register-my_vps" {
		t.Fatalf("清洗 register = %q", got)
	}
}

func TestResidentAndLeasedValidation(t *testing.T) {
	dir := t.TempDir()
	tok := writeTokenForTest(t, dir)
	base := Policy{Name: "x", TokenFile: tok, Listen: Listen{Backend: 19101, Relay: 18901}}
	resident := base
	resident.Kind = KindResident
	resident.Provider = "prized"
	if err := resident.Validate(); err != nil {
		t.Fatalf("resident 应通过: %v", err)
	}
	badResident := resident
	badResident.LeaseFile = "/tmp/lease.json"
	if err := badResident.Validate(); err == nil || !strings.Contains(err.Error(), "lease_file") {
		t.Fatalf("resident 带 lease_file 应拒: %v", err)
	}
	legacy := base // 无 kind
	if err := legacy.Validate(); err != nil {
		t.Fatalf("legacy 无 kind 应通过: %v", err)
	}
	generic := base
	generic.Kind = KindLeased
	generic.Provider = "kaggle"
	if err := generic.Validate(); err == nil {
		t.Fatal("generic leased 无 lease_file 应拒")
	}
	generic.LeaseFile = "/tmp/lease.json"
	if err := generic.Validate(); err != nil {
		t.Fatalf("generic leased 带 lease_file 应通过: %v", err)
	}
	if generic.SchedSection() != KindKaggle || !generic.IsLeasedRuntime() || generic.RuntimeCategory() != "leased" {
		t.Fatalf("generic leased 段/类别错误: %s %s", generic.SchedSection(), generic.RuntimeCategory())
	}
	badProfile := resident
	badProfile.Bootstrap.Profile = "nope"
	if err := badProfile.Validate(); err == nil {
		t.Fatal("非法 bootstrap profile 应拒")
	}
	badProvider := resident
	badProvider.Provider = "9bad/name"
	if err := badProvider.Validate(); err == nil {
		t.Fatal("非法 provider 应拒")
	}
	// onboard 元数据双写：顶层写法 normalize 后进 Onboard。
	meta := resident
	meta.Provisioner = "hand"
	meta.normalize()
	if meta.Onboard.Provisioner != "hand" {
		t.Fatalf("onboard 元数据同步失败: %+v", meta.Onboard)
	}
}

func TestLegacyApplyByteStable(t *testing.T) {
	dir := t.TempDir()
	tok := writeTokenForTest(t, dir)
	writePolicy := func(name, body string) Policy {
		t.Helper()
		path := filepath.Join(dir, name+".json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		p, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	legacy := writePolicy("agent", `{"name":"agent","token_file":"`+tok+`","roots":["/work","/tmp"],"sessions":{"max":4,"idle":"45m"},"priority":100,"max_concurrent":4,"agents":["pi","claude"],"listen":{"backend":19001,"relay":18880}}`)
	if legacy.Kind != "" || !legacy.IsResidentRuntime() {
		t.Fatalf("legacy kind = %q resident=%v", legacy.Kind, legacy.IsResidentRuntime())
	}
	backendsPath := filepath.Join(dir, "backends.json")
	schedPath := filepath.Join(dir, "sched.json")
	statePath := filepath.Join(dir, "state.json")
	opts := Options{BackendsPath: backendsPath, SchedPath: schedPath, StatePath: statePath}
	if _, err := Apply([]Policy{legacy}, opts); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(backendsPath)
	var doc struct {
		Backends []map[string]any `json:"backends"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Backends) != 1 {
		t.Fatalf("backends 条目数 %d", len(doc.Backends))
	}
	b := doc.Backends[0]
	if _, ok := b["kind"]; ok {
		t.Fatalf("legacy 条目不应有 kind: %v", b)
	}
	if _, ok := b["provider"]; ok {
		t.Fatalf("legacy 条目不应有 provider: %v", b)
	}
	if b["url"] != "http://127.0.0.1:19001" || b["priority"] != float64(100) {
		t.Fatalf("legacy 条目内容漂移: %v", b)
	}
	// hash 零回归：与剔掉 bootstrap/onboard 空对象后的旧式 marshal 一致。
	rawPol, _ := json.Marshal(legacy)
	var m map[string]json.RawMessage
	if err := json.Unmarshal(rawPol, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"bootstrap", "onboard"} {
		if string(m[k]) == "{}" {
			delete(m, k)
		}
	}
	cleaned, _ := json.Marshal(m)
	sum := sha256.Sum256(cleaned)
	if want := hex.EncodeToString(sum[:8]); policyHash(legacy) != want {
		t.Fatalf("legacy hash 漂移: got %s want %s", policyHash(legacy), want)
	}
	// 同内容 legacy 策略 hash 稳定。
	h1 := policyHash(legacy)
	again := writePolicy("agent", `{"name":"agent","token_file":"`+tok+`","roots":["/work","/tmp"],"sessions":{"max":4,"idle":"45m"},"priority":100,"max_concurrent":4,"agents":["pi","claude"],"listen":{"backend":19001,"relay":18880}}`)
	if policyHash(again) != h1 {
		t.Fatal("同内容 legacy 策略 hash 不稳定")
	}
}

// TestOnboardCodexInBackends：codex 已注册为 agent 类，onboard 默认清单与
// 派生的 backends.json 都必须声明它。
func TestOnboardCodexInBackends(t *testing.T) {
	dir := t.TempDir()
	tok := writeTokenForTest(t, dir)
	plan, err := PlanOnboard(OnboardOptions{Provider: "vps", Name: "vps", TokenFile: tok}, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range plan.Policy.Agents {
		if a == "codex" {
			found = true
		}
	}
	if !found {
		t.Fatalf("onboard 默认 agents 缺 codex: %v", plan.Policy.Agents)
	}

	backendsPath := filepath.Join(dir, "backends.json")
	opts := Options{BackendsPath: backendsPath,
		SchedPath: filepath.Join(dir, "sched.json"),
		StatePath: filepath.Join(dir, "state.json")}
	if _, err := Apply([]Policy{plan.Policy}, opts); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(backendsPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Backends []struct {
			Name   string   `json:"name"`
			Agents []string `json:"agents"`
		} `json:"backends"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Backends) != 1 || doc.Backends[0].Name != "vps" {
		t.Fatalf("backends.json 条目异常: %s", raw)
	}
	for _, a := range doc.Backends[0].Agents {
		if a == "codex" {
			return
		}
	}
	t.Fatalf("backends.json 的 agents 缺 codex: %v", doc.Backends[0].Agents)
}

func TestResidentApplyWritesKindAndProvider(t *testing.T) {
	dir := t.TempDir()
	tok := writeTokenForTest(t, dir)
	p := Policy{Name: "prized", Kind: KindResident, Provider: "prized", TokenFile: tok,
		Listen: Listen{Backend: 19021, Relay: 18883}, Priority: 100, MaxConcurrent: 2,
		Agents: []string{"pi", "claude", "qoder"}, Roots: []string{"/work", "/tmp"}}
	backendsPath := filepath.Join(dir, "backends.json")
	schedPath := filepath.Join(dir, "sched.json")
	opts := Options{BackendsPath: backendsPath, SchedPath: schedPath, StatePath: filepath.Join(dir, "state.json")}
	if _, err := Apply([]Policy{p}, opts); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(backendsPath)
	var doc struct {
		Backends []map[string]any `json:"backends"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	b := doc.Backends[0]
	if b["kind"] != "resident" || b["provider"] != "prized" || b["url"] != "http://127.0.0.1:19021" {
		t.Fatalf("resident 条目: %v", b)
	}
	if _, err := os.Stat(schedPath); err == nil {
		t.Fatal("resident 不应写 sched.json（无 leased 段合并）")
	}
}

func TestTokenAndPolicyWriteRoundTrip(t *testing.T) {
	dir := t.TempDir()
	tokPath := filepath.Join(dir, "sub", "x.token")
	if err := WriteTokenFile(tokPath); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(tokPath)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("token 模式 %o want 600", fi.Mode().Perm())
	}
	if err := WriteTokenFile(tokPath); err == nil {
		t.Fatal("已存在 token 应拒绝覆盖")
	}
	plan, err := PlanOnboard(OnboardOptions{Provider: "prized", Name: "prized", TokenFile: tokPath}, nil)
	if err != nil {
		t.Fatal(err)
	}
	polDir := filepath.Join(dir, "executors")
	if err := WritePolicyFile(polDir, plan.Policy); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(filepath.Join(polDir, "prized.json"))
	if err != nil {
		t.Fatal(err)
	}
	if loaded.RegisterPath() != "/v1/tunnel/register-prized" || loaded.Listen.Backend != 19021 {
		t.Fatalf("回读策略不符: %+v", loaded.Listen)
	}
	// DeregisterBackend 摘除。
	removed, err := DeregisterBackend("prized", Options{BackendsPath: filepath.Join(dir, "backends.json"), StatePath: filepath.Join(dir, "state.json"), DryRun: false})
	if err != nil || removed {
		t.Fatalf("无条目时 removed=%v err=%v", removed, err)
	}
}

func TestPlanOffboardSteps(t *testing.T) {
	p := Policy{Name: "prized", Kind: KindResident, Provider: "prized", TokenFile: "/tmp/x.token", Listen: Listen{Backend: 19021, Relay: 18883}}
	plan := PlanOffboard(p)
	steps := strings.Join(plan.Steps, "\n")
	for _, want := range []string{"排空", "迁移等待", "注销后端", "注销 relay 组", "吊销 token", "/tmp/x.token"} {
		if !strings.Contains(steps, want) {
			t.Fatalf("offboard 步骤缺 %q:\n%s", want, steps)
		}
	}
	if plan.RegisterPath != "/v1/tunnel/register-prized" {
		t.Fatalf("register = %q", plan.RegisterPath)
	}
}

func TestBootstrapProfilesRender(t *testing.T) {
	base := Policy{Name: "x", Kind: KindResident, Provider: "vps1", Listen: Listen{Backend: 19030, Relay: 18890}, MaxConcurrent: 2, Roots: []string{"/work"}, Agents: []string{"pi"}}
	docker := base
	docker.Bootstrap = Bootstrap{Profile: BootstrapDocker, PiVersion: "1.2.3"}
	if out := RenderBootstrapPackage(docker); !strings.Contains(out, "docker run") || !strings.Contains(out, "1.2.3") {
		t.Fatalf("docker 包:\n%s", out)
	}
	blocking := base
	blocking.Bootstrap = Bootstrap{Profile: BootstrapKernelBlocking}
	if out := RenderBootstrapPackage(blocking); !strings.Contains(out, "while true") {
		t.Fatalf("kernel-blocking 包:\n%s", out)
	}
}

func TestWindowsBootstrapRenderAndServeCommand(t *testing.T) {
	p := Policy{
		Name:          "win-desk-1",
		Provider:      "windows",
		Bootstrap:     Bootstrap{Profile: BootstrapWindows},
		Roots:         []string{`C:\work`, `C:\Windows\Temp`},
		Sessions:      Sessions{Max: 2, Idle: "45m"},
		MaxConcurrent: 2,
	}
	p.Tunnel = "wss://code.stickland.top" + p.RegisterPath()
	cmd := ServeCommand(p)
	for _, want := range []string{
		`C:\ProgramData\bridge\bridge.exe`,
		"-token-file",
		`C:\ProgramData\bridge\bridge.token`,
		`C:\work`,
		"-connect wss://code.stickland.top/v1/tunnel/register-windows",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("ServeCommand missing %q:\n%s", want, cmd)
		}
	}
	if strings.Contains(cmd, "/work/.home") || strings.Contains(cmd, "-token-env") {
		t.Fatalf("windows ServeCommand leaked unix defaults:\n%s", cmd)
	}
	if !strings.Contains(cmd, `-child-home "C:\work\.home"`) {
		t.Fatalf("windows ServeCommand does not put child-home under first root:\n%s", cmd)
	}
	p.Roots = []string{`D:\work`, `C:\Windows\Temp`}
	if got := ServeCommand(p); !strings.Contains(got, `-child-home "D:\work\.home"`) || strings.Contains(got, `C:\work\.home`) {
		t.Fatalf("windows ServeCommand must derive child-home from first root:\n%s", got)
	}

	out := RenderBootstrapPackage(p)
	for _, want := range []string{
		"install-bridge.ps1",
		"/api/device/enroll",
		"bridge-serve",
		"bridge.token",
		"SHA-256",
		"uninstall-bridge.ps1",
		"TCP 443",
		"Set-ExecutionPolicy -Scope Process Bypass",
		"https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/install-bridge.ps1",
		"https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/bridge-windows-amd64.exe",
		"https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/bridge-windows-amd64.exe.sha256",
		"-DownloadUrl 'https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/bridge-windows-amd64.exe'",
		"-Sha256 $s",
		"-Roots 'D:\\work,C:\\Windows\\Temp'",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("windows bootstrap missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{
		"github.com/stickland1101/bridge/releases",
		"code.stickland.top/dl",
		"arm64",
	} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("windows bootstrap must not contain %q:\n%s", unwanted, out)
		}
	}
}

func TestWindowsOnboardDefaultsRoots(t *testing.T) {
	plan, err := PlanOnboard(OnboardOptions{
		Provider:  "windows",
		Name:      "win-desk-2",
		Bootstrap: Bootstrap{Profile: BootstrapWindows},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Policy.Roots) == 0 || plan.Policy.Roots[0] != `C:\work` {
		t.Fatalf("windows roots = %#v", plan.Policy.Roots)
	}
	if got := plan.Policy.RegisterPath(); got != "/v1/tunnel/register-windows" {
		t.Fatalf("register path = %q", got)
	}
	if plan.BootstrapPackage == "" {
		t.Fatal("empty windows bootstrap package")
	}
}

// PowerShell 安装器没有 Go 类型可测，这里锁住与 4840 enrollment 契约、
// token ACL、计划任务自启和卸载动作绑定的关键文本，防止后续重构悄悄丢字段。
func TestWindowsInstallScriptContract(t *testing.T) {
	install, err := os.ReadFile(filepath.Join("..", "..", "deploy", "windows", "install-bridge.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	uninstall, err := os.ReadFile(filepath.Join("..", "..", "deploy", "windows", "uninstall-bridge.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	checks := []string{
		"#Requires -RunAsAdministrator",
		"/api/device/enroll",
		"br" + "g1_", // avoid a literal code prefix in this source file
		"Get-FileHash",
		"SHA-256 mismatch",
		"icacls",
		"*S-1-5-18",
		"*S-1-5-32-544",
		"New-ScheduledTaskTrigger -AtStartup",
		"LogonType ServiceAccount",
		"-token-file",
		"/v1/tunnel/register-windows",
		// dash 的 Windows tab 一行命令只导出环境变量，脚本必须自己读。
		"$env:BRIDGE_ENROLL_CODE",
		"$env:BRIDGE_ENROLL_SERVER",
		// 仓库内安装器默认源仍是 flat 备用镜像（dash/bootstrap 命令显式传公开仓 URL）。
		`[string]$ReleaseBase = "https://code.stickland.top/dl"`,
		`return "$base/$file"`,
	}
	for _, want := range checks {
		if !strings.Contains(string(install), want) {
			t.Fatalf("install-bridge.ps1 missing %q", want)
		}
	}
	if strings.Contains(string(install), "github.com/stickland1101/bridge/releases") {
		t.Fatal("install-bridge.ps1 must not point at the nonexistent GitHub release")
	}
	for _, b := range install {
		if b > 0x7f {
			t.Fatalf("install-bridge.ps1 must stay ASCII for Windows PowerShell 5.1 (found 0x%x)", b)
		}
	}
	unchecks := []string{
		"Stop-ScheduledTask",
		"Unregister-ScheduledTask",
		"bridge.token",
		"Remove-Item",
	}
	for _, want := range unchecks {
		if !strings.Contains(string(uninstall), want) {
			t.Fatalf("uninstall-bridge.ps1 missing %q", want)
		}
	}
	for _, b := range uninstall {
		if b > 0x7f {
			t.Fatalf("uninstall-bridge.ps1 must stay ASCII for Windows PowerShell 5.1 (found 0x%x)", b)
		}
	}
}

func TestWindowsPolicyShapeValidation(t *testing.T) {
	dir := t.TempDir()
	tok := writeTokenForTest(t, dir)
	p := Policy{
		Name:      "win-desk",
		TokenFile: tok,
		Provider:  "windows",
		Roots:     []string{`C:\work`, `C:\Windows\Temp`},
		PathMap:   map[string]string{"/work": `C:\work`},
		Bootstrap: Bootstrap{Profile: BootstrapWindows},
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("Windows 绝对路径的 roots/path_map 应通过: %v", err)
	}
}
