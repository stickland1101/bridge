package sched

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

const specFileBody = `{
  "registryId": "TEST-x",
  "name": "TEST X",
  "version": "0.1.0",
  "distributionKind": "binary",
  "spec": {"binary": {"linux-x86_64": {
    "archive": "http://127.0.0.1:18766/acp-remote.tar.gz",
    "cmd": "./acp-remote",
    "args": ["-adapter", "/work/test"],
    "env": {"K": "V"},
    "sha256": "abc"
  }}}
}`

const registrySpecBody = `{"binary": {"linux-x86_64": {
  "archive": "http://127.0.0.1:18766/acp-remote.tar.gz",
  "cmd": "./acp-remote",
  "args": ["-adapter", "/work/test"],
  "sha256": "abc"
}}}`

func TestSummarizeCustomAgentSpecHandlesBothShapes(t *testing.T) {
	for name, raw := range map[string]string{"file": specFileBody, "registry": registrySpecBody} {
		info, err := SummarizeCustomAgentSpec([]byte(raw))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if info.SHA256 != "abc" || info.Adapter != "/work/test" {
			t.Fatalf("%s: %+v", name, info)
		}
	}
}

func TestSummarizeCustomAgentSpecRejectsGarbage(t *testing.T) {
	for _, raw := range []string{"", "{}", `{"spec":{}}`, "not json"} {
		if _, err := SummarizeCustomAgentSpec([]byte(raw)); err == nil {
			t.Fatalf("%q should fail", raw)
		}
	}
}

func TestSameRuntimeComparesSHAAndArgsOnly(t *testing.T) {
	a := CustomAgentSpecInfo{SHA256: "x", Args: []string{"-a", "1"}}
	if !a.SameRuntime(CustomAgentSpecInfo{SHA256: "x", Args: []string{"-a", "1"}, Env: map[string]string{"z": "1"}}) {
		t.Fatal("env 差异不应影响判定")
	}
	if a.SameRuntime(CustomAgentSpecInfo{SHA256: "y", Args: []string{"-a", "1"}}) {
		t.Fatal("sha 不同必须判定不一致")
	}
	if a.SameRuntime(CustomAgentSpecInfo{SHA256: "x", Args: []string{"-a", "2"}}) {
		t.Fatal("args 不同必须判定不一致")
	}
	if a.SameRuntime(CustomAgentSpecInfo{SHA256: "x", Args: []string{"-a"}}) {
		t.Fatal("args 数量不同必须判定不一致")
	}
}

func TestSaveCustomAgentWrapsParams(t *testing.T) {
	var got map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/acp_save_custom_agent" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode: %v", err)
		}
		_, _ = w.Write([]byte("null"))
	}))
	defer srv.Close()

	api := &CodegHTTPAPI{BaseURL: srv.URL, Token: "t"}
	if err := api.SaveCustomAgent(context.Background(), json.RawMessage(specFileBody)); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["params"]; !ok {
		t.Fatalf("body 必须包在 params 里: %v", got)
	}
	var inner struct {
		RegistryID string `json:"registryId"`
	}
	if err := json.Unmarshal(got["params"], &inner); err != nil {
		t.Fatal(err)
	}
	if inner.RegistryID != "TEST-x" {
		t.Fatalf("params.registryId = %q", inner.RegistryID)
	}
}

func TestDeleteCustomAgentNotFoundIsIdempotent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"custom agent not found: TEST-x"}`))
	}))
	defer srv.Close()
	api := &CodegHTTPAPI{BaseURL: srv.URL, Token: "t"}
	if err := api.DeleteCustomAgent(context.Background(), "TEST-x"); err != nil {
		t.Fatalf("not found 应幂等: %v", err)
	}
}

func TestDeleteCustomAgentUsesCamelCaseAndNoTranscripts(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte("null"))
	}))
	defer srv.Close()
	api := &CodegHTTPAPI{BaseURL: srv.URL, Token: "t"}
	if err := api.DeleteCustomAgent(context.Background(), "TEST-x"); err != nil {
		t.Fatal(err)
	}
	if got["registryId"] != "TEST-x" {
		t.Fatalf("必须用 camelCase registryId: %v", got)
	}
	if got["deleteTranscripts"] != false {
		t.Fatalf("deleteTranscripts 必须为 false: %v", got)
	}
	if _, ok := got["registry_id"]; ok {
		t.Fatal("不能发送 registry_id（会 422）")
	}
}

// SetAgentEnabled 必须原样回写 env，否则会清空已有配置。
func TestSetAgentEnabledPreservesEnv(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/acp_list_agents":
			_ = json.NewEncoder(w).Encode([]CodegAgent{
				{AgentType: "custom:TEST-x", Enabled: true, Env: map[string]string{"KEEP": "1"}},
			})
		case "/api/acp_update_agent_preferences":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			bodies = append(bodies, b)
			_, _ = w.Write([]byte("0"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	api := &CodegHTTPAPI{BaseURL: srv.URL, Token: "t"}
	if err := api.SetAgentEnabled(context.Background(), "custom:TEST-x", false); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 {
		t.Fatalf("bodies = %d", len(bodies))
	}
	if bodies[0]["enabled"] != false {
		t.Fatalf("enabled = %v", bodies[0]["enabled"])
	}
	env, ok := bodies[0]["env"].(map[string]any)
	if !ok || env["KEEP"] != "1" {
		t.Fatalf("env 必须原样回写: %v", bodies[0]["env"])
	}
	if bodies[0]["agentType"] != "custom:TEST-x" {
		t.Fatalf("agentType = %v", bodies[0]["agentType"])
	}
}

func TestSetAgentEnabledUnknownAgentFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]CodegAgent{})
	}))
	defer srv.Close()
	api := &CodegHTTPAPI{BaseURL: srv.URL, Token: "t"}
	if err := api.SetAgentEnabled(context.Background(), "custom:nope", false); err == nil {
		t.Fatal("未注册的 agent 必须报错，不能制造悬空设置行")
	}
}

func TestAgentTypeForRegistry(t *testing.T) {
	cases := map[string]string{
		"pi-remote":        "custom:pi-remote",
		"custom:pi-remote": "custom:pi-remote",
		"  pi-remote  ":    "custom:pi-remote",
	}
	for in, want := range cases {
		if got := AgentTypeForRegistry(in); got != want {
			t.Fatalf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestConnectionMatchesAgent(t *testing.T) {
	if !ConnectionMatchesAgent(CodegConnection{AgentType: "custom:pi-remote"}, "pi-remote") {
		t.Fatal("custom: 前缀应匹配")
	}
	if !ConnectionMatchesAgent(CodegConnection{AgentType: "pi-remote"}, "pi-remote") {
		t.Fatal("裸 registry id 应匹配")
	}
	if ConnectionMatchesAgent(CodegConnection{AgentType: "claude_code"}, "pi-remote") {
		t.Fatal("内置 agent 不应匹配")
	}
}

func TestLoadCodegTokenFromEnvFile(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "codeg")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("OTHER=1\nCODEG_TOKEN=tok-123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEG_TOKEN", "")
	tok, err := LoadCodegToken(home)
	if err != nil {
		t.Fatal(err)
	}
	if tok != "tok-123" {
		t.Fatalf("token = %q", tok)
	}
}

func TestLoadCodegTokenEnvWins(t *testing.T) {
	t.Setenv("CODEG_TOKEN", "from-env")
	tok, err := LoadCodegToken(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if tok != "from-env" {
		t.Fatalf("token = %q", tok)
	}
}

func TestNewCodegAPIDefaultsTo3080(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "codeg")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("CODEG_TOKEN=tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEG_PORT", "")
	t.Setenv("CODEG_HOST", "0.0.0.0")
	t.Setenv("CODEG_TOKEN", "")
	api, err := NewCodegAPI(home)
	if err != nil {
		t.Fatal(err)
	}
	if api.BaseURL != "http://127.0.0.1:3080" {
		t.Fatalf("base = %q", api.BaseURL)
	}
	if api.Token != "tok" {
		t.Fatalf("token = %q", api.Token)
	}
}
