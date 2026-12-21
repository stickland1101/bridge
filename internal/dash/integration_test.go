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
)

func newTestCollector(t *testing.T) (*Collector, *AdminStore, string) {
	t.Helper()
	dir := t.TempDir()
	af := filepath.Join(dir, "admins.json")
	ap := filepath.Join(dir, "audit.jsonl")
	lf := filepath.Join(dir, "logsources.json")
	logFile := filepath.Join(dir, "test.log")
	_ = os.WriteFile(logFile, []byte("line1\nERROR boom\nline3\n"), 0o600)

	st, err := NewAdminStore(af, ap, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertUser("admin", "apw", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertUser("view", "vpw", RoleViewer); err != nil {
		t.Fatal(err)
	}
	ls, err := NewLogStore(lf, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ls.Add("test", logFile); err != nil {
		t.Fatal(err)
	}

	rt := loadRouter(t, "")
	col := New(rt, Config{AdminStore: st, LogStore: ls})
	return col, st, dir
}

func doReq(h http.Handler, method, path, user, pass, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	if method == http.MethodPost {
		req.Header.Set("X-Bridge-Dash", "1")
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestIntegrationAuthAndMe(t *testing.T) {
	col, _, _ := newTestCollector(t)
	h := col.Handler("")

	// 无认证 → 401
	if w := doReq(h, "GET", "/api/state", "", "", ""); w.Code != 401 {
		t.Fatalf("无认证应 401, got %d", w.Code)
	}
	// 错误密码 → 401
	if w := doReq(h, "GET", "/api/state", "admin", "wrong", ""); w.Code != 401 {
		t.Fatalf("错误密码应 401, got %d", w.Code)
	}
	// admin 登录 → me.is_admin=true
	w := doReq(h, "GET", "/api/state", "admin", "apw", "")
	if w.Code != 200 {
		t.Fatalf("admin 应 200, got %d: %s", w.Code, w.Body.String())
	}
	var snap Snapshot
	if json.Unmarshal(w.Body.Bytes(), &snap) != nil {
		t.Fatal("state 非 JSON")
	}
	if !snap.Me.IsAdmin || snap.Me.User != "admin" || snap.Me.Role != RoleAdmin || !snap.Me.AdminOn || !snap.Me.LogsOn {
		t.Fatalf("me 异常: %+v", snap.Me)
	}
	// viewer 登录 → is_admin=false
	w = doReq(h, "GET", "/api/state", "view", "vpw", "")
	snap = Snapshot{}
	json.Unmarshal(w.Body.Bytes(), &snap)
	if snap.Me.IsAdmin || snap.Me.Role != RoleViewer || snap.Me.User != "view" {
		t.Fatalf("viewer me 异常: %+v", snap.Me)
	}
}

func TestIntegrationLogsPermissions(t *testing.T) {
	col, _, _ := newTestCollector(t)
	h := col.Handler("")

	// viewer 可读日志
	w := doReq(h, "GET", "/api/logs?source=test&lines=10", "view", "vpw", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "ERROR boom") {
		t.Fatalf("viewer 应能读日志: %d %s", w.Code, w.Body.String())
	}
	// viewer 不可改日志源
	w = doReq(h, "POST", "/api/logs/sources", "view", "vpw", `{"op":"add","name":"x","path":"/tmp/x"}`)
	if w.Code != 403 {
		t.Fatalf("viewer 改日志源应 403, got %d: %s", w.Code, w.Body.String())
	}
	// admin 可改
	w = doReq(h, "POST", "/api/logs/sources", "admin", "apw", `{"op":"add","name":"x","path":"/tmp/x.log"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("admin 改日志源应成功: %d %s", w.Code, w.Body.String())
	}
	// 缺 CSRF 头 → 403（用无 POST 头的请求）
	req := httptest.NewRequest("POST", "/api/logs/sources", strings.NewReader(`{"op":"add","name":"y","path":"/tmp/y"}`))
	req.SetBasicAuth("admin", "apw")
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, req)
	if w2.Code != 403 {
		t.Fatalf("缺 CSRF 应 403, got %d", w2.Code)
	}
}

func TestIntegrationAdminPermissions(t *testing.T) {
	col, st, _ := newTestCollector(t)
	h := col.Handler("")

	// viewer 不可列账号
	if w := doReq(h, "GET", "/api/admin/users", "view", "vpw", ""); w.Code != 403 {
		t.Fatalf("viewer 列账号应 403, got %d", w.Code)
	}
	// admin 可列
	w := doReq(h, "GET", "/api/admin/users", "admin", "apw", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "alice") && !strings.Contains(w.Body.String(), "admin") {
		t.Fatalf("admin 列账号失败: %d %s", w.Code, w.Body.String())
	}
	// admin 加账号
	w = doReq(h, "POST", "/api/admin/users", "admin", "apw", `{"op":"add","user":"carol","pass":"cpw","role":"viewer"}`)
	if w.Code != 200 {
		t.Fatalf("admin 加账号失败: %d %s", w.Code, w.Body.String())
	}
	if p := st.Authenticate("carol", "cpw"); p == nil || p.Role != RoleViewer {
		t.Fatal("新账号未生效")
	}
	// viewer 不可查审计
	if w := doReq(h, "GET", "/api/admin/audit", "view", "vpw", ""); w.Code != 403 {
		t.Fatalf("viewer 查审计应 403, got %d", w.Code)
	}
	// admin 可查审计，且刚才的写操作已留痕
	w = doReq(h, "GET", "/api/admin/audit?n=20", "admin", "apw", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "admin.users") {
		t.Fatalf("admin 查审计应含 admin.users: %d %s", w.Code, w.Body.String())
	}
}

func TestIntegrationFallbackMode(t *testing.T) {
	// 无账号文件 + 旧 -auth：单账号仍可登录并视为 admin（向后兼容）
	rt := loadRouter(t, "")
	st, _ := NewAdminStore("", "", "olduser", "oldpass")
	col := New(rt, Config{AdminStore: st})
	h := col.Handler("olduser:oldpass")
	if w := doReq(h, "GET", "/api/state", "olduser", "oldpass", ""); w.Code != 200 {
		t.Fatalf("回退单账号应可登录: %d", w.Code)
	}
	w := doReq(h, "GET", "/api/state", "olduser", "oldpass", "")
	var snap Snapshot
	json.Unmarshal(w.Body.Bytes(), &snap)
	if !snap.Me.IsAdmin || snap.Me.AdminOn {
		t.Fatalf("回退模式 me 异常: %+v", snap.Me)
	}
}

func TestIntegrationProxyAuth(t *testing.T) {
	col, _, _ := newTestCollector(t)
	col.cfg.TrustProxy = true
	h := col.Handler("")

	// 非回环来源 → 401（模拟外部伪造）
	req := httptest.NewRequest("GET", "/api/state", nil)
	req.RemoteAddr = "8.8.8.8:1234"
	req.Header.Set("X-Forwarded-User", "admin")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatalf("非回环来源应 401, got %d", w.Code)
	}

	// 回环 + 已授权用户（admin 在账号表中）→ admin
	req = httptest.NewRequest("GET", "/api/state", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Header.Set("X-Forwarded-User", "admin")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("回环代理认证应 200, got %d: %s", w.Code, w.Body.String())
	}
	var snap Snapshot
	json.Unmarshal(w.Body.Bytes(), &snap)
	if !snap.Me.IsAdmin || snap.Me.User != "admin" {
		t.Fatalf("代理 admin 身份异常: %+v", snap.Me)
	}

	// 回环 + viewer 用户 → 只读
	req = httptest.NewRequest("GET", "/api/state", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Header.Set("X-Forwarded-User", "view")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	snap = Snapshot{}
	json.Unmarshal(w.Body.Bytes(), &snap)
	if snap.Me.IsAdmin || snap.Me.Role != RoleViewer {
		t.Fatalf("代理 viewer 身份异常: %+v", snap.Me)
	}

	// 回环 + 不在账号表中的用户 → 403
	req = httptest.NewRequest("GET", "/api/state", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Header.Set("X-Forwarded-User", "stranger")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("未知用户应 403, got %d", w.Code)
	}

	// 无账号文件时：回环代理用户视为 admin（nginx 已认证即可）
	st2, _ := NewAdminStore("", "", "", "")
	col2 := New(loadRouter(t, ""), Config{TrustProxy: true, AdminStore: st2})
	h2 := col2.Handler("")
	req = httptest.NewRequest("GET", "/api/state", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Header.Set("X-Forwarded-User", "collin")
	w = httptest.NewRecorder()
	h2.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("无账号文件代理认证应 200, got %d", w.Code)
	}
	snap = Snapshot{}
	json.Unmarshal(w.Body.Bytes(), &snap)
	if !snap.Me.IsAdmin {
		t.Fatalf("无账号文件时代理用户应为 admin: %+v", snap.Me)
	}
}

func TestIntegrationSessionEvents(t *testing.T) {
	col, _, dir := newTestCollector(t)
	// 写一份会话事件文件，然后让采集器读它。
	evPath := filepath.Join(dir, "sessions.jsonl")
	events := "{\"ts\":1000,\"id\":\"s1\",\"kind\":\"START\"}\n" +
		"{\"ts\":1001,\"id\":\"s1\",\"kind\":\"ROUTE\",\"backend\":\"agent-b\"}\n" +
		"{\"ts\":1002,\"id\":\"s1\",\"kind\":\"RETRY\",\"reason\":\"net reset\"}\n" +
		"{\"ts\":1003,\"id\":\"s1\",\"kind\":\"END\",\"code\":137,\"fail\":true}\n"
	if err := os.WriteFile(evPath, []byte(events), 0o644); err != nil {
		t.Fatal(err)
	}
	col.cfg.SessionEventsPath = evPath
	col.Refresh(context.Background())
	h := col.Handler("")

	// viewer 也可读会话/失败视图（只读排障数据）。
	w := doReq(h, "GET", "/api/sessions", "view", "vpw", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "agent-b") {
		t.Fatalf("sessions 接口异常: %d %s", w.Code, w.Body.String())
	}
	w = doReq(h, "GET", "/api/failures", "view", "vpw", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "137") {
		t.Fatalf("failures 接口异常: %d %s", w.Code, w.Body.String())
	}
	// api/state 也应包含聚合结果。
	w = doReq(h, "GET", "/api/state", "admin", "apw", "")
	var snap Snapshot
	if json.Unmarshal(w.Body.Bytes(), &snap) != nil || len(snap.Sessions) != 1 || len(snap.Failures) < 1 {
		t.Fatalf("state 未含会话事件: %+v", snap)
	}
}

// 指定了 -admin-file 但文件暂时缺失时必须 fail-closed，不能退化成无认证。
func TestIntegrationMissingAdminFileFailsClosed(t *testing.T) {
	st, err := NewAdminStore(filepath.Join(t.TempDir(), "missing.json"), "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	col := New(loadRouter(t, ""), Config{AdminStore: st})
	h := col.Handler("")
	req := httptest.NewRequest("GET", "/api/state", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("账号文件缺失时应 401，得到 %d", w.Code)
	}
}
