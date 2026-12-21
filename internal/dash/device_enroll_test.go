package dash

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/enroll"
	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/relay"
	"github.com/stickland1101/bridge/internal/tunnel"
)

func reqWithPrincipal(method, target string, body string, p *Principal) *http.Request {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Bridge-Dash", "1")
	r.RemoteAddr = "127.0.0.1:12345"
	if p != nil {
		r = r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
	}
	return r
}

func newDeviceTestCollector(t *testing.T) (*Collector, string, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	storePath := filepath.Join(dir, "codes.json")
	st, err := enroll.Open(storePath)
	if err != nil {
		t.Fatal(err)
	}
	polDir := filepath.Join(dir, "executors")
	auditPath := filepath.Join(dir, "audit.jsonl")
	admin, err := NewAdminStore("", auditPath, "", "")
	if err != nil {
		t.Fatal(err)
	}
	c := New(nil, Config{
		EnrollStore: st, EnrollServerURL: "https://code.example.test",
		EnrollRelayHost: "code.example.test", EnrollTokenDir: filepath.Join(dir, "tokens"),
		ExecutorPolicyDir: polDir, DeviceStatePath: filepath.Join(dir, "devices.json"),
		BackendsPath:       filepath.Join(dir, "backends.json"),
		SchedPolicyPath:    filepath.Join(dir, "sched.json"),
		ExecutorsPath:      filepath.Join(dir, "executors.json"),
		AdminStore:         admin,
		DeleteDrainTimeout: time.Millisecond, DeleteWaitTimeout: 5 * time.Millisecond,
	})
	return c, storePath, auditPath
}

func TestEnrollGenerateRedeemCardHiddenDelete(t *testing.T) {
	c, storePath, auditPath := newDeviceTestCollector(t)
	admin := &Principal{User: "root", Role: RoleAdmin}

	// 生成：明文码只在响应里，审计/磁盘无明文。
	w := httptest.NewRecorder()
	c.handleEnrollGenerate(w, reqWithPrincipal(http.MethodPost, "/api/devices/enroll",
		`{"name":"edge-01","provider":"edge","profile":"docker","agents":["pi","codex"],"max_concurrent":3,"ttl_minutes":15}`, admin))
	if w.Code != 200 {
		t.Fatalf("generate status=%d body=%s", w.Code, w.Body.String())
	}
	var gen struct {
		OK       bool   `json:"ok"`
		Code     string `json:"code"`
		Name     string `json:"name"`
		Commands []struct {
			ID      string `json:"id"`
			Command string `json:"command"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &gen); err != nil {
		t.Fatal(err)
	}
	if !gen.OK || !strings.HasPrefix(gen.Code, "brg1_") || gen.Name != "edge-01" || len(gen.Commands) != 4 {
		t.Fatalf("生成响应不对: %+v", gen)
	}
	// 第四个 tab 是 Windows（原生 PowerShell），顺序固定为 linux/wsl2/docker/windows。
	if gen.Commands[3].ID != "windows" || !strings.Contains(gen.Commands[3].Command, "install-bridge.ps1") {
		t.Fatalf("Windows tab 缺失: %+v", gen.Commands)
	}
	if strings.Contains(gen.Commands[0].Command, "BRIDGE_ENROLL_CODE='"+gen.Code+"'") == false {
		t.Fatalf("命令应包含一次性码: %s", gen.Commands[0].Command)
	}
	if !strings.Contains(gen.Commands[2].Command, "BRIDGE_ENROLL_IN_CONTAINER=1") ||
		!strings.Contains(gen.Commands[2].Command, "bridge-edge-01") ||
		!strings.Contains(gen.Commands[2].Command, "BRIDGE_ENROLL_CODE='"+gen.Code+"'") {
		t.Fatalf("Docker 命令不应在容器内再调 docker/systemd: %s", gen.Commands[2].Command)
	}
	raw, _ := os.ReadFile(storePath)
	if strings.Contains(string(raw), gen.Code) {
		t.Fatal("注册码文件不得含明文")
	}

	// 兑换：token/策略/backends 落盘，返回设备 token。
	w = httptest.NewRecorder()
	c.handleDeviceRedeem(w, reqWithPrincipal(http.MethodPost, "/api/device/enroll", `{"code":"`+gen.Code+`"}`, nil))
	if w.Code != 200 {
		t.Fatalf("redeem status=%d body=%s", w.Code, w.Body.String())
	}
	var red struct {
		OK            bool   `json:"ok"`
		Token         string `json:"token"`
		TokenFile     string `json:"token_file"`
		ConnectURL    string `json:"connect_url"`
		RegisterPath  string `json:"register_path"`
		MaxConcurrent int    `json:"max_concurrent"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &red); err != nil {
		t.Fatal(err)
	}
	if !red.OK || red.Token == "" || red.MaxConcurrent != 3 {
		t.Fatalf("兑换响应不对: %+v", red)
	}
	if !strings.Contains(red.ConnectURL, "wss://code.example.test") || !strings.Contains(red.RegisterPath, "register-edge") {
		t.Fatalf("connect/register 不对: %+v", red)
	}
	if mode, _ := enroll.FileMode(red.TokenFile); mode != 0o600 {
		t.Fatalf("token 权限=%o", mode)
	}
	tokRaw, _ := os.ReadFile(red.TokenFile)
	if strings.TrimSpace(string(tokRaw)) != red.Token {
		t.Fatal("token 文件内容不一致")
	}
	polPath := filepath.Join(c.policyDir(), "edge-01.json")
	if _, err := os.Stat(polPath); err != nil {
		t.Fatalf("策略未落盘: %v", err)
	}
	if mode, _ := enroll.FileMode(polPath); mode != 0o600 {
		t.Fatalf("策略权限=%o", mode)
	}
	pol, err := executor.Load(polPath)
	if err != nil {
		t.Fatalf("策略不可读: %v", err)
	}
	if pol.Listen.Backend <= 0 || pol.Listen.Relay != executor.DefaultPlainRelayPort ||
		!strings.Contains(pol.RegisterPath(), "register-edge") || len(pol.Roots) == 0 || pol.MaxConcurrent != 3 {
		t.Fatalf("策略端口/路径/roots 不对: %+v", pol)
	}
	braw, _ := os.ReadFile(c.cfg.BackendsPath)
	if !strings.Contains(string(braw), "edge-01") {
		t.Fatalf("backends 未包含新设备: %s", braw)
	}

	// 用落盘的策略/token 起一个按名取密钥的 relay，模拟设备 `bridge serve`
	// 携带兑换到的 token 注册；注册成功即等价于卡片进入在线候选。
	rs := relay.New(relay.Config{
		Backends: []string{"edge-01"},
		TokenSourceFor: func(name string) string {
			p, err := executor.Load(filepath.Join(c.policyDir(), name+".json"))
			if err != nil {
				return ""
			}
			raw, err := os.ReadFile(p.TokenFile)
			if err != nil {
				return ""
			}
			return strings.TrimSpace(string(raw))
		},
	})
	srv := httptest.NewServer(rs.Handler())
	t.Cleanup(func() { srv.Close(); rs.Close() })
	mux, err := relay.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http")+red.RegisterPath,
		"edge-01", red.Token, tunnel.Options{PingInterval: 50 * time.Millisecond, PongTimeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("模拟 serve 注册失败: %v", err)
	}
	defer mux.Close()
	deadlineReg := time.Now().Add(2 * time.Second)
	for len(rs.Agents()) == 0 && time.Now().Before(deadlineReg) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(rs.Agents()) != 1 || rs.Agents()[0].Name != "edge-01" {
		t.Fatalf("relay 未出现在线设备: %+v", rs.Agents())
	}

	// 二次兑换：已用码单独提示，不重复建策略。
	w = httptest.NewRecorder()
	c.handleDeviceRedeem(w, reqWithPrincipal(http.MethodPost, "/api/device/enroll", `{"code":"`+gen.Code+`"}`, nil))
	if w.Code != 409 || !strings.Contains(w.Body.String(), "already_enrolled") {
		t.Fatalf("二次兑换应 409 already_enrolled: %d %s", w.Code, w.Body.String())
	}

	// 卡片出现 + 隐藏持久化。
	c.mu.Lock()
	c.snap.Backends = []Backend{{Name: "edge-01", Kind: "server", OK: true}}
	c.mu.Unlock()
	snap := c.Snapshot()
	if len(snap.Backends) != 1 || snap.Backends[0].Hidden {
		t.Fatalf("初始卡片不对: %+v", snap.Backends)
	}
	w = httptest.NewRecorder()
	c.handleDeviceHidden(w, reqWithPrincipal(http.MethodPost, "/api/devices/hidden", `{"name":"edge-01","hidden":true}`, admin))
	if w.Code != 200 {
		t.Fatalf("隐藏失败: %d %s", w.Code, w.Body.String())
	}
	if snap := c.Snapshot(); !snap.Backends[0].Hidden {
		t.Fatal("快照应标记 hidden")
	}
	// 新 Collector 读同一个状态文件：重启不丢。
	c2 := New(nil, Config{DeviceStatePath: c.cfg.DeviceStatePath})
	c2.mu.Lock()
	c2.snap.Backends = []Backend{{Name: "edge-01"}}
	c2.mu.Unlock()
	if snap := c2.Snapshot(); !snap.Backends[0].Hidden {
		t.Fatal("重启后隐藏状态应保留")
	}
	w = httptest.NewRecorder()
	c.handleDeviceHidden(w, reqWithPrincipal(http.MethodPost, "/api/devices/hidden", `{"name":"edge-01","hidden":false}`, admin))
	if w.Code != 200 || c.Snapshot().Backends[0].Hidden {
		t.Fatal("取消隐藏失败")
	}

	// viewer 写接口 403。
	w = httptest.NewRecorder()
	c.handleDeviceHidden(w, reqWithPrincipal(http.MethodPost, "/api/devices/hidden", `{"name":"edge-01","hidden":true}`, &Principal{User: "v", Role: RoleViewer}))
	if w.Code != 403 {
		t.Fatalf("viewer 隐藏应 403: %d", w.Code)
	}
	w = httptest.NewRecorder()
	c.handleEnrollGenerate(w, reqWithPrincipal(http.MethodPost, "/api/devices/enroll", `{"name":"x"}`, &Principal{User: "v", Role: RoleViewer}))
	if w.Code != 403 {
		t.Fatalf("viewer 生成应 403: %d", w.Code)
	}
	w = httptest.NewRecorder()
	c.handleDeviceDelete(w, reqWithPrincipal(http.MethodPost, "/api/devices/delete", `{"name":"edge-01"}`, &Principal{User: "v", Role: RoleViewer}))
	if w.Code != 403 {
		t.Fatalf("viewer 删除应 403: %d", w.Code)
	}

	// 删除全流程（后端端口不存在 -> 探活视为会话已归零）。
	w = httptest.NewRecorder()
	c.handleDeviceDelete(w, reqWithPrincipal(http.MethodPost, "/api/devices/delete", `{"name":"edge-01"}`, admin))
	if w.Code != 202 {
		t.Fatalf("删除应 202: %d %s", w.Code, w.Body.String())
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		op, ok := c.getDeviceOp("edge-01")
		if ok && op.State == "deleted" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("删除未完成: %+v", op)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(c.policyDir(), "edge-01.json")); !os.IsNotExist(err) {
		t.Fatal("策略应已删除")
	}
	if _, err := os.Stat(red.TokenFile); !os.IsNotExist(err) {
		t.Fatal("token 应已吊销")
	}
	if strings.Contains(string(deviceRead(t, c.cfg.BackendsPath)), "edge-01") {
		t.Fatal("backends 应已注销")
	}

	// 审计：无明文码/token。
	audit := deviceRead(t, auditPath)
	for _, secret := range []string{gen.Code, red.Token} {
		if strings.Contains(audit, secret) {
			t.Fatalf("审计泄露凭据: %s", audit)
		}
	}

	// 删除后同名重新注册应可用（策略/token 都已清干净，不复用旧码）。
	w = httptest.NewRecorder()
	c.handleEnrollGenerate(w, reqWithPrincipal(http.MethodPost, "/api/devices/enroll", `{"name":"edge-01","provider":"edge"}`, admin))
	if w.Code != 200 {
		t.Fatalf("删除后重新生成应 200: %d %s", w.Code, w.Body.String())
	}
	var gen2 struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &gen2)
	if gen2.Code == "" || gen2.Code == gen.Code {
		t.Fatal("重新生成应得到新码")
	}
	w = httptest.NewRecorder()
	c.handleDeviceRedeem(w, reqWithPrincipal(http.MethodPost, "/api/device/enroll", `{"code":"`+gen2.Code+`"}`, nil))
	if w.Code != 200 {
		t.Fatalf("删除后同名兑换应 200: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(c.policyDir(), "edge-01.json")); err != nil {
		t.Fatal("重新注册后策略应存在")
	}
}

func TestEnrollRejectionsAndNameConflict(t *testing.T) {
	c, _, _ := newDeviceTestCollector(t)
	admin := &Principal{User: "root", Role: RoleAdmin}
	// 非法名字。
	w := httptest.NewRecorder()
	c.handleEnrollGenerate(w, reqWithPrincipal(http.MethodPost, "/api/devices/enroll", `{"name":"../x"}`, admin))
	if w.Code != 400 {
		t.Fatalf("非法名字应 400: %d", w.Code)
	}
	// 先建一份同名策略：生成应冲突。
	_ = os.MkdirAll(c.policyDir(), 0o700)
	if err := os.WriteFile(filepath.Join(c.policyDir(), "dup.json"), []byte(`{"version":2,"name":"dup","kind":"resident","token_file":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	c.handleEnrollGenerate(w, reqWithPrincipal(http.MethodPost, "/api/devices/enroll", `{"name":"dup"}`, admin))
	if w.Code != 409 {
		t.Fatalf("同名应 409: %d %s", w.Code, w.Body.String())
	}
	// 错码统一文案。
	w = httptest.NewRecorder()
	c.handleDeviceRedeem(w, reqWithPrincipal(http.MethodPost, "/api/device/enroll", `{"code":"brg1_nope"}`, nil))
	if w.Code != 403 || strings.Contains(w.Body.String(), "dup") {
		t.Fatalf("错码应统一 403 且不泄露: %d %s", w.Code, w.Body.String())
	}
	// 撤销后拒绝。
	w = httptest.NewRecorder()
	c.handleEnrollGenerate(w, reqWithPrincipal(http.MethodPost, "/api/devices/enroll", `{"name":"rev-1"}`, admin))
	var gen struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &gen)
	if gen.ID == "" {
		t.Fatal("生成失败")
	}
	w = httptest.NewRecorder()
	c.handleEnrollRevoke(w, reqWithPrincipal(http.MethodPost, "/api/devices/enroll/revoke", `{"id":"`+gen.ID+`"}`, admin))
	if w.Code != 200 {
		t.Fatal("撤销失败")
	}
	w = httptest.NewRecorder()
	c.handleDeviceRedeem(w, reqWithPrincipal(http.MethodPost, "/api/device/enroll", `{"code":"`+gen.Code+`"}`, nil))
	if w.Code != 403 {
		t.Fatalf("撤销码应 403: %d", w.Code)
	}
}

func TestDeviceRedeemBypassesAdminAuthOnly(t *testing.T) {
	c, _, _ := newDeviceTestCollector(t)
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true; w.WriteHeader(204) })
	h := c.allowDeviceRedeem(next)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, reqWithPrincipal(http.MethodPost, "/api/device/enroll", `{"code":"x"}`, nil))
	if called {
		t.Fatal("兑换路径不应落到管理认证/旧 handler")
	}
	if w.Code != 403 {
		t.Fatalf("错码应 403，得到 %d", w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, reqWithPrincipal(http.MethodGet, "/api/state", "", nil))
	if !called || w.Code != 204 {
		t.Fatal("其它路径必须继续走原认证链")
	}
}

func deviceRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Windows tab：一条管理员 PowerShell 命令，注入 code/server 后由 4841 的
// install-bridge.ps1 完成 exe 下载+SHA-256 校验、兑换、token ACL、计划任务与 serve 启动。
func TestEnrollWindowsCommandGeneration(t *testing.T) {
	const base = "https://code.example.test/"
	const code = "brg1_0123456789abcdef"

	roots := []string{`C:\work`, `C:\Windows\Temp`}
	cmds := enrollCommands(base, code, enroll.ProfileWindows, "win-desk-1", "", roots)
	if len(cmds) != 4 {
		t.Fatalf("应有 4 个平台命令: %+v", cmds)
	}
	if cmds[0]["id"] != "windows" {
		t.Fatalf("profile=windows 时 Windows tab 应排第一: %+v", cmds)
	}
	win := cmds[0]["command"]
	for _, want := range []string{
		"$env:BRIDGE_ENROLL_CODE='" + code + "'",
		"$env:BRIDGE_ENROLL_SERVER='https://code.example.test'",
		"Set-ExecutionPolicy -Scope Process Bypass",
		"https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/install-bridge.ps1",
		windowsInstallScriptURL,
		"https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/bridge-windows-amd64.exe",
		windowsBinaryURL,
		"https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/bridge-windows-amd64.exe.sha256",
		windowsBinarySHA256URL,
		"-DownloadUrl 'https://github.com/stickland1101/bridge-release/releases/download/v0.1.0/bridge-windows-amd64.exe'",
		"-Sha256 $s",
		"-Roots 'C:\\work,C:\\Windows\\Temp'",
	} {
		if !strings.Contains(win, want) {
			t.Fatalf("Windows 命令缺少 %q: %s", want, win)
		}
	}
	if strings.Contains(win, "github.com/stickland1101/bridge/releases") {
		t.Fatalf("Windows 命令不应再指向不存在的私有 GitHub release: %s", win)
	}
	if strings.Contains(win, "code.stickland.top/dl") {
		t.Fatalf("Windows 命令不应再指向 /dl/ 镜像: %s", win)
	}
	if strings.Contains(win, "arm64") {
		t.Fatalf("Windows 命令不应引用公开仓未发布的 arm64 资产: %s", win)
	}
	if strings.Contains(win, "\n") || strings.Contains(win, "\r") {
		t.Fatalf("Windows 命令必须是单行: %q", win)
	}
	// 其它平台命令保持原契约（不回归）。
	if cmds[1]["id"] != "linux" || !strings.Contains(cmds[1]["command"], "BRIDGE_ENROLL_CODE='"+code+"'") {
		t.Fatalf("Linux 命令回归: %+v", cmds[1])
	}
	if cmds[2]["id"] != "wsl2" || !strings.Contains(cmds[2]["command"], "bridge enroll -force") {
		t.Fatalf("WSL2 命令回归: %+v", cmds[2])
	}
	if cmds[3]["id"] != "docker" || !strings.Contains(cmds[3]["command"], "BRIDGE_ENROLL_IN_CONTAINER=1") {
		t.Fatalf("Docker 命令回归: %+v", cmds[3])
	}
	if strings.Contains(cmds[2]["note"], "不要在 PowerShell") || !strings.Contains(cmds[2]["note"], "Windows tab") {
		t.Fatalf("WSL2 note 应改为指向 Windows tab: %q", cmds[2]["note"])
	}
	if !strings.Contains(win, "install-bridge.ps1") || !strings.Contains(cmds[0]["note"], "sha256") {
		t.Fatalf("Windows note/命令应说明哈希校验: %q %q", win, cmds[0]["note"])
	}

	// 非 windows profile：Windows tab 仍可用，但排在最后，前三项顺序不变。
	cmds = enrollCommands(base, code, enroll.ProfileDocker, "edge-01", "", nil)
	if len(cmds) != 4 || cmds[0]["id"] != "linux" || cmds[2]["id"] != "docker" || cmds[3]["id"] != "windows" {
		t.Fatalf("默认顺序回归: %+v", cmds)
	}
}

// 码/server 是管理员可见的一次性值，但仍必须按 PowerShell 单引号规则转义，
// 不能让引号闭合后拼出额外语句。
func TestEnrollWindowsCommandEscaping(t *testing.T) {
	code := `brg1_a'; Write-Host pwned; '`
	base := `https://x.test/'; Remove-Item C:\ -Recurse; '`
	roots := []string{`C:\a'b`, `D:\work`}
	cmds := enrollCommands(base, code, enroll.ProfileWindows, "win-desk-1", "", roots)
	win := cmds[0]["command"]
	if strings.Contains(win, `'brg1_a'; Write-Host`) || strings.Contains(win, `'https://x.test/'; Remove-Item`) {
		t.Fatalf("引号未转义，存在命令注入: %s", win)
	}
	if !strings.Contains(win, `'brg1_a''; Write-Host pwned; '''`) {
		t.Fatalf("code 应按 '' 双写转义: %s", win)
	}
	if !strings.Contains(win, `'https://x.test/''; Remove-Item C:\ -Recurse; '''`) {
		t.Fatalf("server 应按 '' 双写转义: %s", win)
	}
	if !strings.Contains(win, `-Roots 'C:\a''b,D:\work'`) {
		t.Fatalf("roots 应按 '' 双写转义: %s", win)
	}
	if got, want := psQuote(`a'b`), `'a''b'`; got != want {
		t.Fatalf("psQuote=%q want %q", got, want)
	}
}

// 端到端（控制面侧）：profile=windows 生成 → 兑换后策略走 register-windows、
// roots 是 Windows 绝对路径；非法 profile 在生成阶段直接 400。
func TestEnrollWindowsProfileRedeem(t *testing.T) {
	c, _, _ := newDeviceTestCollector(t)
	admin := &Principal{User: "root", Role: RoleAdmin}

	w := httptest.NewRecorder()
	c.handleEnrollGenerate(w, reqWithPrincipal(http.MethodPost, "/api/devices/enroll",
		`{"name":"win-desk-1","profile":"windows","agents":["pi"],"max_concurrent":2,"ttl_minutes":15}`, admin))
	if w.Code != 200 {
		t.Fatalf("windows profile 生成应 200: %d %s", w.Code, w.Body.String())
	}
	var gen struct {
		OK       bool   `json:"ok"`
		Code     string `json:"code"`
		Provider string `json:"provider"`
		Profile  string `json:"profile"`
		Commands []struct {
			ID      string `json:"id"`
			Command string `json:"command"`
			Note    string `json:"note"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &gen); err != nil {
		t.Fatal(err)
	}
	if !gen.OK || gen.Profile != "windows" || gen.Provider != "windows" {
		t.Fatalf("响应应绑定 profile/provider=windows: %+v", gen)
	}
	if len(gen.Commands) != 4 || gen.Commands[0].ID != "windows" ||
		!strings.Contains(gen.Commands[0].Command, gen.Code) ||
		!strings.Contains(gen.Commands[0].Command, `-Roots 'C:\work,C:\Windows\Temp'`) {
		t.Fatalf("命令面板应含 Windows tab 并注入本次码: %+v", gen.Commands)
	}

	w = httptest.NewRecorder()
	c.handleDeviceRedeem(w, reqWithPrincipal(http.MethodPost, "/api/device/enroll", `{"code":"`+gen.Code+`"}`, nil))
	if w.Code != 200 {
		t.Fatalf("windows 码兑换应 200: %d %s", w.Code, w.Body.String())
	}
	var red struct {
		OK           bool   `json:"ok"`
		RegisterPath string `json:"register_path"`
		ConnectURL   string `json:"connect_url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &red); err != nil {
		t.Fatal(err)
	}
	if !red.OK || red.RegisterPath != "/v1/tunnel/register-windows" ||
		red.ConnectURL != "wss://code.example.test/v1/tunnel/register-windows" {
		t.Fatalf("windows 注册路径应为 register-windows: %+v", red)
	}
	pol, err := executor.Load(filepath.Join(c.policyDir(), "win-desk-1.json"))
	if err != nil {
		t.Fatalf("windows 策略未落盘: %v", err)
	}
	if pol.Bootstrap.Profile != executor.BootstrapWindows ||
		strings.Join(pol.Roots, ",") != `C:\work,C:\Windows\Temp` {
		t.Fatalf("windows 策略 profile/roots 不对: %+v", pol)
	}

	// 非法 profile 在生成阶段拒绝，且错误文案列出可选值。
	w = httptest.NewRecorder()
	c.handleEnrollGenerate(w, reqWithPrincipal(http.MethodPost, "/api/devices/enroll",
		`{"name":"win-desk-2","profile":"wsl2"}`, admin))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "windows") {
		t.Fatalf("非法 profile 应 400 并提示可选值: %d %s", w.Code, w.Body.String())
	}
}
