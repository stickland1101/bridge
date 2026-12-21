package dash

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
)

func newExecutorTestCollector(t *testing.T) (*Collector, string) {
	t.Helper()
	dir := t.TempDir()
	return New(loadRouter(t, ""), Config{ExecutorConfigDir: dir}), dir
}

func executorSaveBody(t *testing.T, defaultProfile string, agents []map[string]any, mcp []map[string]any) string {
	t.Helper()
	body := map[string]any{
		"op":              "save",
		"default_profile": defaultProfile,
		"profiles": map[string]any{
			defaultProfile: map[string]any{
				"description":   "测试 profile",
				"default_model": "pi/1.8.0",
				"agents":        agents,
				"artifacts": []any{
					map[string]any{"manifest": "artifacts/pi-acp-pkg.json", "enabled": true},
				},
				"mcp":    mcp,
				"skills": []any{},
			},
		},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func doExecutorReq(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.SetBasicAuth("admin", "pass")
	if method == http.MethodPost {
		req.Header.Set("X-Bridge-Dash", "1")
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestExecutorDefaultViewIsReadOnlyBuiltin(t *testing.T) {
	col, dir := newExecutorTestCollector(t)
	v := col.executorViewOf()
	if v.Configured {
		t.Fatal("没有运行时文件时 configured 必须为 false")
	}
	if !v.ExecutorOn {
		t.Fatal("配置目录非空时 ExecutorOn 应为 true")
	}
	if v.DefaultProfile != "default" {
		t.Fatalf("默认 profile=%q", v.DefaultProfile)
	}
	if len(v.Profiles) < 5 {
		t.Fatalf("内置快照应至少有 5 个 profile, got %d", len(v.Profiles))
	}
	if _, err := os.Stat(filepath.Join(dir, "executor.yaml")); !os.IsNotExist(err) {
		t.Fatalf("只读视图不应创建 executor.yaml: %v", err)
	}
	var def *executorProfileView
	for i := range v.Profiles {
		if v.Profiles[i].Name == "default" {
			def = &v.Profiles[i]
		}
	}
	if def == nil {
		t.Fatal("缺少 default profile")
	}
	pi := def.Agents[0]
	if pi.Key != "agents/pi.json" || !pi.Required || !pi.Enabled || !pi.Present {
		t.Fatalf("pi 必须是锁定启用的必需项: %+v", pi)
	}
	foundArtifact := false
	for _, u := range def.Artifacts {
		if u.Key == "artifacts/pi-acp-pkg.json" && u.Required && u.Enabled {
			foundArtifact = true
		}
	}
	if !foundArtifact {
		t.Fatal("pi-acp-pkg 必须是锁定启用的必需项")
	}
}

func TestExecutorSaveWritesRuntimeConfigAndBackups(t *testing.T) {
	col, dir := newExecutorTestCollector(t)
	h := col.Handler("admin:pass")
	path := filepath.Join(dir, "executor.yaml")

	agents := []map[string]any{
		{"manifest": "agents/pi.json", "present": true, "enabled": true},
		{"manifest": "agents/claude.json", "present": false, "enabled": true},
	}
	w := doExecutorReq(t, h, "POST", "/api/executor/config", executorSaveBody(t, "default", agents, nil))
	if w.Code != 200 {
		t.Fatalf("save 失败: %d %s", w.Code, w.Body.String())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseExecutorDoc(raw)
	if err != nil {
		t.Fatal(err)
	}
	if doc["default_profile"] != "default" || len(asMap(doc["profiles"])) == 0 {
		t.Fatalf("落盘内容不对: %s", raw)
	}
	prof := asMap(asMap(doc["profiles"])["default"])
	claude := false
	for _, row := range asSlice(prof["agents"]) {
		e := asMap(row)
		if asString(e["manifest"]) == "agents/claude.json" {
			claude = true
			if b, _ := asBool(e["enabled"]); !b {
				t.Fatalf("claude 应 enabled: %+v", e)
			}
		}
	}
	if !claude {
		t.Fatalf("claude 未落盘: %s", raw)
	}
	if len(asSlice(prof["artifacts"])) == 0 {
		t.Fatal("缺少自动补齐的 pi-acp-pkg")
	}

	// 取消 claude：已存在条目应写 enabled=false，而不是消失。
	agents[1]["present"] = true
	agents[1]["enabled"] = false
	w = doExecutorReq(t, h, "POST", "/api/executor/config", executorSaveBody(t, "default", agents, nil))
	if w.Code != 200 {
		t.Fatalf("第二次 save 失败: %d %s", w.Code, w.Body.String())
	}
	raw, _ = os.ReadFile(path)
	doc, _ = parseExecutorDoc(raw)
	prof = asMap(asMap(doc["profiles"])["default"])
	for _, row := range asSlice(prof["agents"]) {
		e := asMap(row)
		if asString(e["manifest"]) == "agents/claude.json" {
			if b, _ := asBool(e["enabled"]); b {
				t.Fatalf("claude 应显式停用: %+v", e)
			}
		}
	}

	baks, _ := filepath.Glob(path + ".bak-*")
	if len(baks) == 0 {
		t.Fatal("保存前应写备份")
	}
	// 连续保存后只保留最近 5 份。
	for i := 0; i < 8; i++ {
		w = doExecutorReq(t, h, "POST", "/api/executor/config", executorSaveBody(t, "default", agents, nil))
		if w.Code != 200 {
			t.Fatalf("第 %d 次 save 失败: %d %s", i, w.Code, w.Body.String())
		}
	}
	baks, _ = filepath.Glob(path + ".bak-*")
	if len(baks) > executorBackupKeep {
		t.Fatalf("备份应只保留 %d 份, got %d: %v", executorBackupKeep, len(baks), baks)
	}
	tmps, _ := filepath.Glob(filepath.Join(dir, ".settings-*"))
	if len(tmps) != 0 {
		t.Fatalf("原子写不应留下临时文件: %v", tmps)
	}
}

func TestExecutorSaveConflictAndValidation(t *testing.T) {
	col, dir := newExecutorTestCollector(t)
	h := col.Handler("admin:pass")
	body := executorSaveBody(t, "default", []map[string]any{
		{"manifest": "agents/pi.json", "present": true, "enabled": true},
	}, nil)
	w := doExecutorReq(t, h, "POST", "/api/executor/config", body)
	if w.Code != 200 {
		t.Fatalf("save 失败: %d %s", w.Code, w.Body.String())
	}
	// 用过期 version 保存 → 409。
	var payload map[string]any
	_ = json.Unmarshal([]byte(body), &payload)
	payload["expected"] = "stale"
	raw, _ := json.Marshal(payload)
	w = doExecutorReq(t, h, "POST", "/api/executor/config", string(raw))
	if w.Code != http.StatusConflict {
		t.Fatalf("过期版本应 409, got %d %s", w.Code, w.Body.String())
	}

	// 非法 profile 名。
	bad := executorSaveBody(t, "Bad_Name", []map[string]any{
		{"manifest": "agents/pi.json", "present": true, "enabled": true},
	}, nil)
	w = doExecutorReq(t, h, "POST", "/api/executor/config", bad)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 profile 名应 400, got %d %s", w.Code, w.Body.String())
	}

	// 凭据字段：saved request 的强类型结构会丢弃未知字段，因此直接校验落盘
	// 文档，确保任何路径写出的 executor.yaml 都过同一道检查。
	credDoc := builtinExecutorDoc()
	asMap(asMap(credDoc["profiles"])["default"])["api_key"] = "x"
	if err := validateExecutorDoc(credDoc); err == nil || !strings.Contains(err.Error(), "凭据") {
		t.Fatalf("凭据字段应被拒: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "executor.yaml")); err != nil {
		t.Fatalf("校验失败不应破坏已有配置: %v", err)
	}
}

func TestExecutorImportValidationAndWrite(t *testing.T) {
	col, dir := newExecutorTestCollector(t)
	h := col.Handler("admin:pass")
	body := executorSaveBody(t, "default", []map[string]any{
		{"manifest": "agents/pi.json", "present": true, "enabled": true},
	}, nil)
	if w := doExecutorReq(t, h, "POST", "/api/executor/config", body); w.Code != 200 {
		t.Fatalf("初始化配置失败: %d %s", w.Code, w.Body.String())
	}

	serverJSON := []byte(`{"name":"io.github.acme/probe","version":"1.0.0","packages":[{"identifier":"acme/probe","transport":{"type":"stdio"}}]}`)
	skillMD := []byte("---\nname: acme-skill\ndescription: 测试 skill\n---\n\n# 用法\n")
	agentJSON := []byte(`{"kind":"agent","name":"acme-agent","version":"1.0.0","installer":"npm","source":{"type":"npm","package":"acme-agent"}}`)

	col.cfg.ExecutorFetch = func(ctx context.Context, raw string) ([]byte, string, error) {
		switch {
		case strings.HasSuffix(raw, "/server.json"):
			return serverJSON, "application/json", nil
		case strings.HasSuffix(raw, "/SKILL.md"):
			return skillMD, "text/markdown", nil
		default:
			return agentJSON, "application/json", nil
		}
	}

	w := doExecutorReq(t, h, "POST", "/api/executor/import",
		`{"kind":"mcp","url":"https://example.com/server.json","profile":"default"}`)
	if w.Code != 200 {
		t.Fatalf("mcp 导入失败: %d %s", w.Code, w.Body.String())
	}
	mcpTarget := filepath.Join(dir, "manifests", "mcp", "io.github.acme-probe", "server.json")
	if _, err := os.Stat(mcpTarget); err != nil {
		t.Fatalf("server.json 未落盘: %v", err)
	}
	cfg := readExecutorDocForTest(t, filepath.Join(dir, "executor.yaml"))
	var mcpEnabled bool
	for _, row := range asSlice(asMap(asMap(cfg["profiles"])["default"])["mcp"]) {
		e := asMap(row)
		if asString(e["manifest"]) == "mcp/io.github.acme-probe/server.json" {
			mcpEnabled, _ = asBool(e["enabled"])
		}
	}
	if !mcpEnabled {
		t.Fatal("导入的 mcp 应默认启用并加入 profile")
	}

	w = doExecutorReq(t, h, "POST", "/api/executor/import",
		`{"kind":"skills","url":"https://example.com/SKILL.md","profile":"default"}`)
	if w.Code != 200 {
		t.Fatalf("skill 导入失败: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "manifests", "skills", "acme-skill", "SKILL.md")); err != nil {
		t.Fatalf("SKILL.md 未落盘: %v", err)
	}

	w = doExecutorReq(t, h, "POST", "/api/executor/import",
		`{"kind":"agents","url":"https://example.com/agent.json","profile":"default"}`)
	if w.Code != 200 {
		t.Fatalf("agent 导入失败: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "manifests", "agents", "acme-agent.json")); err != nil {
		t.Fatalf("agent manifest 未落盘: %v", err)
	}

	// 重名不覆盖。
	w = doExecutorReq(t, h, "POST", "/api/executor/import",
		`{"kind":"mcp","url":"https://example.com/server.json","profile":"default"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "已存在") {
		t.Fatalf("重名应 400 且不覆盖, got %d %s", w.Code, w.Body.String())
	}

	// 私网 / 回环 / userinfo 都应在拉取前被拒。
	for _, u := range []string{
		"https://127.0.0.1/server.json",
		"https://10.0.0.8/server.json",
		"https://169.254.169.254/latest/meta-data",
		"https://user:pass@example.com/server.json",
		"http://example.com/server.json",
	} {
		w = doExecutorReq(t, h, "POST", "/api/executor/import",
			`{"kind":"mcp","url":"`+u+`","profile":"default"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("地址 %s 应被拒, got %d %s", u, w.Code, w.Body.String())
		}
	}

	// 凭据字段 / 超限。
	col.cfg.ExecutorFetch = func(ctx context.Context, raw string) ([]byte, string, error) {
		return []byte(`{"name":"io.github.acme/secret","version":"1","packages":[{"identifier":"x","api_key":"k"}]}`), "application/json", nil
	}
	w = doExecutorReq(t, h, "POST", "/api/executor/import",
		`{"kind":"mcp","url":"https://example.com/server.json","profile":"default"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "凭据") {
		t.Fatalf("凭据字段应 400, got %d %s", w.Code, w.Body.String())
	}
	col.cfg.ExecutorFetch = func(ctx context.Context, raw string) ([]byte, string, error) {
		return bytes.Repeat([]byte("a"), executorImportMaxBytes+1), "text/plain", nil
	}
	w = doExecutorReq(t, h, "POST", "/api/executor/import",
		`{"kind":"skills","url":"https://example.com/SKILL.md","profile":"default"}`)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限应 413, got %d %s", w.Code, w.Body.String())
	}
}

func readExecutorDocForTest(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseExecutorDoc(raw)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestPageHasExecutorInstallUI(t *testing.T) {
	for _, want := range []string{
		`data-sec="executor"`,
		`id="executor"`,
		`id="execSave"`,
		`id="execImportURL"`,
		"执行端安装",
	} {
		if !strings.Contains(Page, want) {
			t.Fatalf("页面缺少 %q", want)
		}
	}
}
