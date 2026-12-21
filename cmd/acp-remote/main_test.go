package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/router"
)

func TestPickRemoteFailsFastOnUnavailableBackend(t *testing.T) {
	isolateColabState(t)
	agent := healthServer(t, client.Health{OK: true, Name: "agent", Session: true,
		MaxJobs: 4, SessionResume: true})
	colab := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "empty backend", http.StatusServiceUnavailable)
	}))
	t.Cleanup(colab.Close)
	rt := loadRouter(t, writeBackends(t, []map[string]any{
		{"name": "colab", "url": colab.URL, "kind": "colab", "priority": 100,
			"session": true, "exec": true},
		{"name": "agent", "url": agent.URL, "priority": 50, "session": true, "exec": true},
	}))

	opts := preflight.Options{NeedSession: true, Agent: "pi", EstMB: 200, RemoteOnly: true}
	if _, _, err := pickRemote(rt, context.Background(), "colab", opts, false, "t1"); err == nil {
		t.Fatal("显式 colab 不可用时应直接失败，而不是 503 才发现")
	}
	b, target, err := pickRemote(rt, context.Background(), "colab", opts, true, "t2")
	if err != nil {
		t.Fatal(err)
	}
	if b.Name != "agent" || target.Reason == "" {
		t.Fatalf("fallback 应选 agent 并带原因：%s %+v", b.Name, target)
	}
}

func TestPickRemoteRejectsAgentWithoutCapability(t *testing.T) {
	isolateColabState(t)
	agent := healthServer(t, client.Health{OK: true, Name: "agent", Session: true,
		MaxJobs: 4})
	rt := loadRouter(t, writeBackends(t, []map[string]any{
		{"name": "agent", "url": agent.URL, "session": true, "exec": true},
	}))
	opts := preflight.Options{NeedSession: true, Agent: "claude", EstMB: 300, RemoteOnly: true}
	if _, _, err := pickRemote(rt, context.Background(), "", opts, false, "t3"); err == nil {
		t.Fatal("未声明 claude 能力的后端不应被选中")
	}
}

func TestHasPiCredEnv(t *testing.T) {
	if !hasPiCredEnv([]string{"PI_CRED_KEY_85F73AE7AC428A2E=value"}) {
		t.Fatal("PI_CRED_KEY_* must be recognized as a pi cred env")
	}
	if hasPiCredEnv([]string{"HOME=/tmp"}) {
		t.Fatal("HOME is not a pi cred env")
	}
}

func TestRenderEnvFileEscapesAndRejectsInjection(t *testing.T) {
	if !hasSecretEnv([]string{"ANTHROPIC_AUTH_TOKEN=sk-x"}) {
		t.Fatal("ANTHROPIC_AUTH_TOKEN 应判定为敏感")
	}
	if hasSecretEnv([]string{"HOME=/tmp", "CLAUDE_CODE_EXECUTABLE=/work/x"}) {
		t.Fatal("普通变量不应触发 env 文件路径")
	}
	out, err := renderEnvFile([]string{"ANTHROPIC_AUTH_TOKEN=it's-ok", "HOME=/tmp"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, `export ANTHROPIC_AUTH_TOKEN='it'\''s-ok'`) {
		t.Fatalf("单引号转义错误：%s", s)
	}
	if _, err := renderEnvFile([]string{"BAD-NAME=x"}); err == nil {
		t.Fatal("非法变量名应被拒绝")
	}
	if _, err := renderEnvFile([]string{"K=a\nb"}); err == nil {
		t.Fatal("换行应被拒绝")
	}
}

func TestLoadEnvFileRequires0600(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "acp.env")
	if err := os.WriteFile(path, []byte("export ANTHROPIC_AUTH_TOKEN=sk-local\nHOME=/tmp\nQUOTED='it'\\''s ok'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env, err := loadEnvFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if env["ANTHROPIC_AUTH_TOKEN"] != "sk-local" || env["HOME"] != "/tmp" {
		t.Fatalf("env = %+v", env)
	}
	if env["QUOTED"] != "it's ok" {
		t.Fatalf("单引号转义未还原: %q", env["QUOTED"])
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadEnvFile(path); err == nil {
		t.Fatal("组/其他用户可读的 env 文件应被拒绝")
	}
	if err := os.WriteFile(path, []byte("BAD-NAME=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadEnvFile(path); err == nil {
		t.Fatal("非法变量名应被拒绝")
	}
}

func TestLocalDirSizeSkipsHeavyDirs(t *testing.T) {
	dir := t.TempDir()
	write := func(rel string, n int) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, bytes.Repeat([]byte("x"), n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", 100)
	write("sub/b.txt", 50)
	write(".git/objects/x", 1000)
	write("node_modules/pkg/y", 1000)
	got, err := localDirSize(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != 150 {
		t.Fatalf("size = %d, want 150", got)
	}
	if !syncOn("both", "push") || syncOn("none", "push") {
		t.Fatal("syncOn 语义错误")
	}
}

func isolateColabState(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BRIDGE_COLAB_LEASE", filepath.Join(dir, "lease.json"))
	t.Setenv("BRIDGE_COLAB_CONTROL", filepath.Join(dir, "control.json"))
	t.Setenv("BRIDGE_COLAB_HEALTH", filepath.Join(dir, "health.json"))
}

func healthServer(t *testing.T, h client.Health) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(h)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeBackends(t *testing.T, rows []map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(map[string]any{"backends": rows, "health_ttl_s": 1})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func loadRouter(t *testing.T, path string) *router.Router {
	t.Helper()
	rt, err := router.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func TestRenderEnvFileQuotesValues(t *testing.T) {
	raw, err := renderEnvFile([]string{"A=1", "TOKEN=a'b c", "EMPTY="})
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, "export TOKEN='a'\\''b c'") {
		t.Fatalf("单引号未转义: %s", s)
	}
	if !strings.Contains(s, "export EMPTY=''") {
		t.Fatalf("空值应保留: %s", s)
	}
	for _, bad := range []string{"NOEQ", "A=x\nB=y", "1BAD=x"} {
		if _, err := renderEnvFile([]string{bad}); err == nil {
			t.Fatalf("%q 应被拒绝", bad)
		}
	}
}

func TestHasSecretEnv(t *testing.T) {
	if !hasSecretEnv([]string{"ANTHROPIC_AUTH_TOKEN=x"}) || !hasSecretEnv([]string{"API_KEY=y"}) {
		t.Fatal("敏感变量应识别")
	}
	if hasSecretEnv([]string{"PATH=/bin", "HOME=/tmp"}) {
		t.Fatal("普通变量不应识别为敏感")
	}
}

func TestCollectEnvPairsPriority(t *testing.T) {
	lookup := func(k string) (string, bool) {
		m := map[string]string{"A": "proc", "B": "proc", "C": "proc"}
		v, ok := m[k]
		return v, ok
	}
	got := collectEnvPairs([]string{"A", "B", "C", "D"},
		map[string]string{"A": "file"},
		map[string]string{"A": "settings", "B": "settings"},
		lookup)
	want := []string{"A=file", "B=settings", "C=proc"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got=%v want=%v", got, want)
	}
}

func TestLoadSettingsEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	raw := `{"env": {"ANTHROPIC_MODEL": "claude-fable-5-2", "ANTHROPIC_DEFAULT_HAIKU_MODEL": "deepseek-flash", "ANTHROPIC_AUTH_TOKEN": "sk-settings", "ANTHROPIC_API_KEY": "key-settings", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", "NUM": 42, "BAD-NAME": "x"}, "other": true}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	env, err := loadSettingsEnv(path)
	if err != nil {
		t.Fatal(err)
	}
	if env["ANTHROPIC_MODEL"] != "claude-fable-5-2" || env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "deepseek-flash" {
		t.Fatalf("模型变量未读出: %+v", env)
	}
	if env["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] != "1" {
		t.Fatalf("开关变量未读出: %+v", env)
	}
	if _, ok := env["ANTHROPIC_AUTH_TOKEN"]; ok {
		t.Fatal("token 绝不能从 settings.json 转发")
	}
	if _, ok := env["ANTHROPIC_API_KEY"]; ok {
		t.Fatal("API key 绝不能从 settings.json 转发")
	}
	if _, ok := env["NUM"]; ok {
		t.Fatal("非字符串值应跳过")
	}
	if _, ok := env["BAD-NAME"]; ok {
		t.Fatal("非法变量名应跳过")
	}
	if env, err := loadSettingsEnv(filepath.Join(dir, "no-such.json")); err != nil || len(env) != 0 {
		t.Fatalf("文件不存在应返回空 map 且不报错: env=%v err=%v", env, err)
	}
	if env, err := loadSettingsEnv(""); err != nil || len(env) != 0 {
		t.Fatalf("空路径应返回空 map 且不报错: env=%v err=%v", env, err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSettingsEnv(path); err == nil {
		t.Fatal("损坏的 JSON 应报错")
	}
}

func TestDefaultSettingsPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ACP_REMOTE_SETTINGS", "")
	t.Setenv("HOME", dir)
	if got := defaultSettingsPath(); got != filepath.Join(dir, ".claude", "settings.json") {
		t.Fatalf("got=%q", got)
	}
	t.Setenv("ACP_REMOTE_SETTINGS", "/tmp/explicit-settings.json")
	if got := defaultSettingsPath(); got != "/tmp/explicit-settings.json" {
		t.Fatalf("显式路径优先: %q", got)
	}
}

func TestDefaultEnvFrom(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ACP_REMOTE_ENV_FILE", "")
	t.Setenv("HOME", dir)
	if got := defaultEnvFrom(); got != "" {
		t.Fatalf("无文件时应为空: %q", got)
	}
	path := filepath.Join(dir, ".config", "bridge", "acp-remote.env")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := defaultEnvFrom(); got != path {
		t.Fatalf("got=%q want %q", got, path)
	}
	t.Setenv("ACP_REMOTE_ENV_FILE", "/tmp/explicit.env")
	if got := defaultEnvFrom(); got != "/tmp/explicit.env" {
		t.Fatalf("显式路径优先: %q", got)
	}
}
