package piauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/server"
)

const testToken = "0123456789abcdef0123456789abcdef"

// testEnv 搭一个带 fs 端点的测试服务端 + 指过去的 client，并把 HOME 指向
// 一份含三份 pi 配置文件的临时目录。
func testEnv(t *testing.T) (*client.Client, string, string) {
	t.Helper()
	home := t.TempDir()
	agentDir := filepath.Join(home, ".pi", "agent")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"auth.json":     `{"gptload":{"type":"str","key":"k"}}`,
		"models.json":   `{"v":1}`,
		"settings.json": `{"defaultModel":"hy4-flash-free"}`,
	} {
		if err := os.WriteFile(filepath.Join(agentDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)

	root := t.TempDir()
	srv := httptest.NewServer(server.New(server.Config{
		Token:        testToken,
		Name:         "t",
		MaxOutput:    1 << 20,
		AllowedRoots: []string{root},
	}).Handler())
	t.Cleanup(srv.Close)
	c := client.New(client.Backend{Name: "t", URL: srv.URL, Token: testToken})
	return c, root, agentDir
}

func TestSyncPushesMissingFiles(t *testing.T) {
	c, root, agentDir := testEnv(t)
	ctx := context.Background()
	remoteDir := filepath.Join(root, ".pi", "agent")

	Sync(ctx, c, remoteDir, t.Logf)
	for _, name := range Files {
		want, err := os.ReadFile(filepath.Join(agentDir, name))
		if err != nil {
			t.Fatal(err)
		}
		// L4：settings.json 缺 retry 块时 piauth 会补上（见 WithGatewayRetrySettings）。
		if name == "settings.json" {
			want, _ = WithGatewayRetrySettings(want)
		}
		got, err := c.GetFile(ctx, remoteDir+"/"+name)
		if err != nil || string(got) != string(want) {
			t.Fatalf("%s 未推上去: %q %v", name, got, err)
		}
	}
}

func TestSyncRepushesChangedContent(t *testing.T) {
	c, root, agentDir := testEnv(t)
	ctx := context.Background()
	remoteDir := filepath.Join(root, ".pi", "agent")

	Sync(ctx, c, remoteDir, t.Logf)
	// 控制面改了 models.json：必须覆盖远端旧副本（不只首次推）。
	if err := os.WriteFile(filepath.Join(agentDir, "models.json"), []byte(`{"v":2,"compat":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	Sync(ctx, c, remoteDir, t.Logf)
	got, err := c.GetFile(ctx, remoteDir+"/models.json")
	if err != nil || string(got) != `{"v":2,"compat":true}` {
		t.Fatalf("改动内容未覆盖: %q %v", got, err)
	}
	// 内容没变再调一次：远端仍一致（幂等）。
	Sync(ctx, c, remoteDir, t.Logf)
	got, err = c.GetFile(ctx, remoteDir+"/models.json")
	if err != nil || string(got) != `{"v":2,"compat":true}` {
		t.Fatalf("幂等调用后内容变了: %q %v", got, err)
	}
}

func TestRemoteAgentDir(t *testing.T) {
	t.Setenv("BRIDGE_REMOTE_AGENT_DIR", "")
	h := client.Health{PiAgentDir: "/x/agent", PiSessionDir: "/x/sessions", ChildHome: "/home/c"}
	if got := RemoteAgentDir(h); got != "/x/agent" {
		t.Fatalf("agentDir = %q", got)
	}
	if got := RemoteAgentDir(client.Health{ChildHome: "/home/c"}); got != "/home/c/.pi/agent" {
		t.Fatalf("child_home 推导错误: %q", got)
	}
	if got := RemoteAgentDir(client.Health{ChildHome: `C:\work\.home`}); got != `C:\work\.home\.pi\agent` {
		t.Fatalf("Windows child_home 推导错误: %q", got)
	}
	if got := RemoteAgentDir(client.Health{PiAgentDir: `C:\work\.home\.pi\agent`}); got != `C:\work\.home\.pi\agent` {
		t.Fatalf("Windows health PiAgentDir 错误: %q", got)
	}
	if got := RemoteAgentDir(client.Health{}); got != "/tmp/.pi/agent" {
		t.Fatalf("兜底错误: %q", got)
	}
	t.Setenv("BRIDGE_REMOTE_AGENT_DIR", "/env/agent/")
	if got := RemoteAgentDir(h); got != "/env/agent" {
		t.Fatalf("环境变量应优先: %q", got)
	}
}

// SyncAll 应把认证推给每一个 kind=colab 且有 listen.backend 端口的后端，
// 而不是只推给主目标；非 colab 策略跳过。
func TestSyncAllPushesToAllColabBackends(t *testing.T) {
	home := t.TempDir()
	agentDir := filepath.Join(home, ".pi", "agent")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"auth.json":     `{"gptload":{"type":"str","key":"k"}}`,
		"models.json":   `{"v":1}`,
		"settings.json": `{"defaultModel":"hy4-flash-free"}`,
	} {
		if err := os.WriteFile(filepath.Join(agentDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)

	tokFile := filepath.Join(home, "colab.token")
	if err := os.WriteFile(tokFile, []byte(testToken), 0o600); err != nil {
		t.Fatal(err)
	}

	// 两个测试服务端共用一个 root（远端目录相同），分别代表两个池后端。
	root := t.TempDir()
	type backend struct {
		srv *httptest.Server
		c   *client.Client
	}
	var backends []backend
	for i := 0; i < 2; i++ {
		srv := httptest.NewServer(server.New(server.Config{
			Token:        testToken,
			Name:         "t",
			MaxOutput:    1 << 20,
			AllowedRoots: []string{root},
		}).Handler())
		t.Cleanup(srv.Close)
		c := client.New(client.Backend{Name: "t", URL: srv.URL, Token: testToken})
		backends = append(backends, backend{srv, c})
	}

	// 执行端策略目录：两个 colab 后端 + 一个常驻后端（应跳过）。
	execDir := t.TempDir()
	for i, b := range backends {
		u := strings.TrimPrefix(b.srv.URL, "http://")
		_, portStr, err := net.SplitHostPort(u)
		if err != nil {
			t.Fatal(err)
		}
		port, err := strconv.Atoi(portStr)
		if err != nil {
			t.Fatal(err)
		}
		pol := map[string]any{
			"version":    1,
			"name":       fmt.Sprintf("colab-%c", 'x'+i),
			"kind":       "colab",
			"token_file": tokFile,
			"lease_file": "~/.config/bridge/colab-lease.json",
			"listen":     map[string]any{"backend": port},
		}
		raw, err := json.Marshal(pol)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(execDir, fmt.Sprintf("colab-%c.json", 'x'+i)), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	plain := map[string]any{"version": 1, "name": "agent", "token_file": tokFile, "listen": map[string]any{"backend": 19001}}
	raw, _ := json.Marshal(plain)
	if err := os.WriteFile(filepath.Join(execDir, "agent.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	ctx := context.Background()
	remoteDir := filepath.Join(root, ".pi", "agent")
	SyncAll(ctx, backends[0].c, remoteDir, execDir, logf)

	// 三份文件都应推上去（任一后端读到即证明主目标 + 直推都走了）。
	for _, name := range Files {
		want, err := os.ReadFile(filepath.Join(agentDir, name))
		if err != nil {
			t.Fatal(err)
		}
		// L4：settings.json 缺 retry 块时 piauth 会补上。
		if name == "settings.json" {
			want, _ = WithGatewayRetrySettings(want)
		}
		got, err := backends[1].c.GetFile(ctx, remoteDir+"/"+name)
		if err != nil || string(got) != string(want) {
			t.Fatalf("%s 未推到第二个后端: %q %v", name, got, err)
		}
	}
	// 两个 colab 后端都应被直推，常驻后端不应出现。
	joined := strings.Join(logs, "\n")
	for _, want := range []string{"backend=colab-x", "backend=colab-y"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("应直推 %s，日志：\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "backend=agent") {
		t.Fatalf("常驻后端不应被直推，日志：\n%s", joined)
	}
}

// L4：settings.json 缺 retry 块时补网关瞬断重试预算（pi 1.5.2 schema）。
func TestWithGatewayRetrySettings(t *testing.T) {
	// 缺 retry：补上，其它键原样保留且仍是合法 JSON。
	raw := []byte("{\n  \"defaultProvider\": \"gptload\",\n  \"defaultModel\": \"deepseek-flash\"\n}")
	got, ok := WithGatewayRetrySettings(raw)
	if !ok {
		t.Fatal("缺 retry 块时应补")
	}
	var obj struct {
		DefaultProvider string `json:"defaultProvider"`
		DefaultModel    string `json:"defaultModel"`
		Retry           struct {
			Enabled         bool `json:"enabled"`
			MaxRetries      int  `json:"maxRetries"`
			BaseDelayMs     int  `json:"baseDelayMs"`
			MaxAgentDelayMs int  `json:"maxAgentDelayMs"`
		} `json:"retry"`
	}
	if err := json.Unmarshal(got, &obj); err != nil {
		t.Fatalf("补丁后不是合法 JSON: %v\n%s", err, got)
	}
	if obj.DefaultProvider != "gptload" || obj.DefaultModel != "deepseek-flash" {
		t.Fatalf("原有键被改动: %+v", obj)
	}
	if !obj.Retry.Enabled || obj.Retry.MaxRetries != 8 || obj.Retry.BaseDelayMs != 10000 || obj.Retry.MaxAgentDelayMs != 30000 {
		t.Fatalf("retry 键值不对: %+v", obj.Retry)
	}
	// 幂等：再补一次不重复插入。
	again, ok := WithGatewayRetrySettings(got)
	if ok || string(again) != string(got) {
		t.Fatalf("已有 retry 时不应再改: ok=%v\n%s", ok, again)
	}

	// 控制面显式配置的 retry 块一律尊重（不覆盖）。
	explicit := []byte(`{"retry":{"maxRetries":2}}`)
	if got, ok := WithGatewayRetrySettings(explicit); ok || string(got) != string(explicit) {
		t.Fatalf("显式 retry 不应被覆盖: ok=%v %s", ok, got)
	}

	// 空对象也要能补。
	for _, src := range []string{"{}", "{\n}", "{ }"} {
		got, ok := WithGatewayRetrySettings([]byte(src))
		if !ok {
			t.Fatalf("%q 应补 retry", src)
		}
		if !json.Valid(got) || !strings.Contains(string(got), `"maxRetries": 8`) {
			t.Fatalf("%q 补丁结果不对: %s", src, got)
		}
	}

	// 非 JSON / 非对象：原样返回，绝不改坏。
	for _, src := range []string{"not json", "[]", ""} {
		if got, ok := WithGatewayRetrySettings([]byte(src)); ok || string(got) != src {
			t.Fatalf("%q 不应被改: ok=%v %s", src, ok, got)
		}
	}
}

// thinkingLevelMap 的 "none" 会被 pi 发成 reasoning_effort=none 并被网关 400
// （muse-ember-1.1-free 实测，supported values 不含 none）。下发前必须钳制为 null，
// pi 据此隐藏 off 档并把 off 请求钳到 minimal，或直接省略参数。
func TestSanitizeNoneThinkingLevelMap(t *testing.T) {
	raw := []byte(`{
  "providers": {
    "gptload": {
      "baseUrl": "https://example.invalid/v1",
      "api": "openai-completions",
      "apiKey": "k",
      "cacheRetention": "none",
      "models": [
        {"id": "muse-ember-1.1-free", "reasoning": true, "contextWindow": 256000,
         "thinkingLevelMap": {"off": "none", "xhigh": "xhigh", "max": "max"},
         "samplingParams": {"reasoning_effort": "none", "reasoningEffort": "none", "reasoning": {"effort": "none"}, "temperature": 0.5}},
        {"id": "deepseek-v4.1-flash", "reasoning": true,
         "thinkingLevelMap": {"off": "none", "max": "max"}},
        {"id": "gpt-5.6-free", "reasoning": true},
        {"id": "deepseek-v4.1-pro", "reasoning": true,
         "thinkingLevelMap": {"xhigh": "xhigh", "max": "max"}},
        {"id": "hy-4-flash", "reasoning": false,
         "thinkingLevelMap": {"max": null, "off": "None", "xhigh": null}},
        {"id": "hy-4-flash-pro", "reasoning": false,
         "thinkingLevelMap": {"max": "max"}},
        {"id": "subq-savant-1.4-free"}
      ],
      "modelOverrides": {
        "some-model": {"thinkingLevelMap": {"off": " none "}},
        "gpt-override": {"reasoning": true},
        "low-model": {"thinkingLevelMap": {"off": "minimal", "max": "max"}}
      }
    }
  }
}`)
	got, ok := SanitizeNoneThinkingLevelMap(raw)
	if !ok {
		t.Fatal("含 thinkingLevelMap none 时应补丁")
	}
	var doc struct {
		Providers map[string]struct {
			CacheRetention string `json:"cacheRetention"`
			Models         []struct {
				ID               string             `json:"id"`
				ContextWindow    int                `json:"contextWindow"`
				ThinkingLevelMap map[string]*string `json:"thinkingLevelMap"`
				SamplingParams   map[string]any     `json:"samplingParams"`
			} `json:"models"`
			ModelOverrides map[string]struct {
				ThinkingLevelMap map[string]*string `json:"thinkingLevelMap"`
			} `json:"modelOverrides"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatalf("补丁后不是合法 JSON: %v\n%s", err, got)
	}
	p := doc.Providers["gptload"]
	// 与 reasoning 无关的 "none"（cacheRetention）不应被误伤。
	if p.CacheRetention != "none" {
		t.Fatalf("cacheRetention 被误伤: %q", p.CacheRetention)
	}
	byID := map[string]int{}
	for i, m := range p.Models {
		byID[m.ID] = i
		for level, v := range m.ThinkingLevelMap {
			if v != nil && strings.EqualFold(strings.TrimSpace(*v), "none") {
				t.Fatalf("模型 %s thinkingLevelMap[%s] 仍为 none", m.ID, level)
			}
		}
	}
	ember := p.Models[byID["muse-ember-1.1-free"]]
	if v, present := ember.ThinkingLevelMap["off"]; !present || v != nil {
		t.Fatalf("ember off 应为 null（隐藏 off 档，请求钳到 minimal）: present=%v v=%v", present, v)
	}
	if ember.ThinkingLevelMap["max"] == nil || *ember.ThinkingLevelMap["max"] != "max" {
		t.Fatalf("ember max 被改动: %v", ember.ThinkingLevelMap["max"])
	}
	if ember.ContextWindow != 256000 {
		t.Fatalf("contextWindow 被改坏: %d", ember.ContextWindow)
	}
	if _, present := ember.SamplingParams["reasoning_effort"]; present {
		t.Fatalf("samplingParams.reasoning_effort=none 应删除: %v", ember.SamplingParams)
	}
	if _, present := ember.SamplingParams["reasoningEffort"]; present {
		t.Fatalf("samplingParams.reasoningEffort=none 应删除: %v", ember.SamplingParams)
	}
	if rm, ok := ember.SamplingParams["reasoning"].(map[string]any); ok {
		if _, present := rm["effort"]; present {
			t.Fatalf("samplingParams.reasoning.effort=none 应删除: %v", rm)
		}
	}
	if ember.SamplingParams["temperature"] != 0.5 {
		t.Fatalf("无关 samplingParams 被误伤: %v", ember.SamplingParams)
	}
	// reasoning 模型缺 map / 缺 off 键：pi 在 responses/openrouter 格式下会用
	// `off ?? "none"` 自行合成 effort=none，必须补 off=null（max 不变）。
	for _, id := range []string{"gpt-5.6-free", "deepseek-v4.1-pro", "hy-4-flash-pro"} {
		m := p.Models[byID[id]]
		if v, present := m.ThinkingLevelMap["off"]; !present || v != nil {
			t.Fatalf("模型 %s off 应补为 null: present=%v v=%v map=%v", id, present, v, m.ThinkingLevelMap)
		}
	}
	if v := p.Models[byID["deepseek-v4.1-pro"]].ThinkingLevelMap["max"]; v == nil || *v != "max" {
		t.Fatalf("deepseek-v4.1-pro max 被改动: %v", v)
	}
	if v := p.Models[byID["hy-4-flash-pro"]].ThinkingLevelMap["max"]; v == nil || *v != "max" {
		t.Fatalf("hy-4-flash-pro max 被改动: %v", v)
	}
	// 非 reasoning 且无 map：原样不动，不无谓注入。
	if m := p.Models[byID["subq-savant-1.4-free"]]; len(m.ThinkingLevelMap) != 0 {
		t.Fatalf("subq 无 map 条目不应被注入: %v", m.ThinkingLevelMap)
	}
	if ov := p.ModelOverrides["some-model"].ThinkingLevelMap["off"]; ov != nil {
		t.Fatalf("modelOverrides off 应为 null: %v", ov)
	}
	if ov, present := p.ModelOverrides["gpt-override"].ThinkingLevelMap["off"]; !present || ov != nil {
		t.Fatalf("modelOverrides reasoning 条目 off 应补 null: present=%v", present)
	}
	// 显式低档 off 映射（非 none）尊重不改。
	if ov := p.ModelOverrides["low-model"].ThinkingLevelMap["off"]; ov == nil || *ov != "minimal" {
		t.Fatalf("modelOverrides 显式 off=minimal 不应被改: %v", ov)
	}
	// 幂等：再钳一次不改。
	again, ok := SanitizeNoneThinkingLevelMap(got)
	if ok || string(again) != string(got) {
		t.Fatalf("幂等失败: ok=%v\n%s", ok, again)
	}
	// 无 none：原样返回。
	clean := []byte(`{"providers":{"gptload":{"models":[{"id":"m","thinkingLevelMap":{"off":null,"max":"max"}}]}}}`)
	if got, ok := SanitizeNoneThinkingLevelMap(clean); ok || string(got) != string(clean) {
		t.Fatalf("无 none 不应改: ok=%v %s", ok, got)
	}
	// 非 JSON / 非对象：原样返回，绝不改坏。
	for _, src := range []string{"not json", "[]", ""} {
		if got, ok := SanitizeNoneThinkingLevelMap([]byte(src)); ok || string(got) != src {
			t.Fatalf("%q 不应被改: ok=%v %s", src, ok, got)
		}
	}
}

// Sync 推到租约的 models.json 必须已钳制 none，且重复 Sync 不重复推送。
func TestSyncSanitizesNoneThinkingLevelMap(t *testing.T) {
	c, root, agentDir := testEnv(t)
	ctx := context.Background()
	remoteDir := filepath.Join(root, ".pi", "agent")
	fixture := []byte(`{"providers":{"gptload":{"models":[{"id":"muse-ember-1.1-free","reasoning":true,"thinkingLevelMap":{"off":"none","max":"max"}},{"id":"deepseek-v4.1-flash","reasoning":true},{"id":"gpt-5.6-free","reasoning":true,"thinkingLevelMap":{"max":"max"}},{"id":"hy-4-flash","reasoning":false,"thinkingLevelMap":{"off":"None","max":"max"}}]}}}`)
	if err := os.WriteFile(filepath.Join(agentDir, "models.json"), fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	Sync(ctx, c, remoteDir, logf)
	got, err := c.GetFile(ctx, remoteDir+"/models.json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), `"none"`) {
		t.Fatalf("远端 models.json 仍含 none: %s", got)
	}
	var doc struct {
		Providers map[string]struct {
			Models []struct {
				ID               string             `json:"id"`
				ThinkingLevelMap map[string]*string `json:"thinkingLevelMap"`
			} `json:"models"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatalf("远端 models.json 不是合法 JSON: %v", err)
	}
	for _, m := range doc.Providers["gptload"].Models {
		if v, present := m.ThinkingLevelMap["off"]; !present || v != nil {
			t.Fatalf("远端模型 %s off 应为 null(present): present=%v map=%v", m.ID, present, m.ThinkingLevelMap)
		}
		if _, hasMax := m.ThinkingLevelMap["max"]; hasMax {
			if v := m.ThinkingLevelMap["max"]; v == nil || *v != "max" {
				t.Fatalf("远端 max 映射被改动: %v", m.ThinkingLevelMap)
			}
		}
	}
	before := len(logs)
	Sync(ctx, c, remoteDir, logf)
	got2, err := c.GetFile(ctx, remoteDir+"/models.json")
	if err != nil || string(got2) != string(got) {
		t.Fatalf("重复 Sync 改动了内容: %q %v", got2, err)
	}
	for _, l := range logs[before:] {
		if strings.Contains(l, "AUTH-PUSH models.json") {
			t.Fatalf("内容一致时不应重复推送: %v", logs[before:])
		}
	}
}

// L4：Sync 推给租约的 settings.json 自带 retry 预算，且重复 Sync 不会叠加。
func TestSyncInjectsGatewayRetry(t *testing.T) {
	c, root, _ := testEnv(t)
	ctx := context.Background()
	remoteDir := filepath.Join(root, ".pi", "agent")

	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	Sync(ctx, c, remoteDir, logf)
	got, err := c.GetFile(ctx, remoteDir+"/settings.json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"maxRetries": 8`) {
		t.Fatalf("远端 settings.json 未补 retry: %s", got)
	}
	var obj map[string]any
	if err := json.Unmarshal(got, &obj); err != nil {
		t.Fatalf("远端 settings.json 不是合法 JSON: %v", err)
	}
	// 第二次 Sync：远端已经是补丁后的内容，不应重复推送/叠加。
	before := len(logs)
	Sync(ctx, c, remoteDir, logf)
	got2, err := c.GetFile(ctx, remoteDir+"/settings.json")
	if err != nil || string(got2) != string(got) {
		t.Fatalf("重复 Sync 改动了内容: %q %v", got2, err)
	}
	for _, l := range logs[before:] {
		if strings.Contains(l, "AUTH-PUSH settings.json") {
			t.Fatalf("内容一致时不应重复推送: %v", logs[before:])
		}
	}
}
