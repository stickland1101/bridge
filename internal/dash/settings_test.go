package dash

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
)

// settingsServer 搭一个带 settings 接口的测试面板：admin 账号 admin:pass。
func settingsServer(t *testing.T) (*httptest.Server, *router.Router, string, string) {
	t.Helper()
	dir := t.TempDir()
	backendsPath := filepath.Join(dir, "backends.json")
	raw := `{"health_ttl_s":1,"backends":[` +
		`{"name":"agent","url":"http://127.0.0.1:9","token":"SECRET-TOKEN","priority":100,` +
		`"session":true,"exec":true,"max_concurrent":6},` +
		`{"name":"local","local":true,"priority":0,"session":true,"exec":true}]}` + "\n"
	if err := os.WriteFile(backendsPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := router.Load(backendsPath)
	if err != nil {
		t.Fatal(err)
	}
	schedPath := filepath.Join(dir, "sched.json")
	if err := os.WriteFile(schedPath, []byte(`{"mode":"enforce"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c := New(rt, Config{History: 5, BackendsPath: backendsPath, SchedPolicyPath: schedPath})
	srv := httptest.NewServer(c.Handler("admin:pass"))
	t.Cleanup(srv.Close)
	return srv, rt, backendsPath, schedPath
}

func postSettings(t *testing.T, url, body string, csrf, withAuth bool) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if csrf {
		req.Header.Set("X-Bridge-Dash", "1")
	}
	if withAuth {
		req.SetBasicAuth("admin", "pass")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func getSettings(t *testing.T, url string) (int, string, settingsView) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("admin", "pass")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var view settingsView
	_ = json.Unmarshal(raw, &view)
	return resp.StatusCode, string(raw), view
}

func TestSettingsGetRedactsToken(t *testing.T) {
	srv, _, _, _ := settingsServer(t)
	code, raw, view := getSettings(t, srv.URL+"/api/settings")
	if code != http.StatusOK {
		t.Fatalf("GET 应 200，得到 %d：%s", code, raw)
	}
	if strings.Contains(raw, "SECRET-TOKEN") {
		t.Fatal("GET 回显了 token")
	}
	if len(view.Backends) != 2 {
		t.Fatalf("应返回 2 个后端，得到 %+v", view.Backends)
	}
	if !view.Backends[0].HasToken || view.Backends[0].TokenFile != "" {
		t.Fatalf("agent 应标记 has_token：%+v", view.Backends[0])
	}
	if view.Routing.Mode != "priority" || view.Routing.BalanceMetric != "score" {
		t.Fatalf("默认 routing 不对：%+v", view.Routing)
	}
	if view.Paths["backends"] == "" || view.Paths["sched"] == "" {
		t.Fatalf("paths 不完整：%v", view.Paths)
	}
	// /api/state 应声明设置页可用（前端据此显隐入口）。
	stReq, err := http.NewRequest(http.MethodGet, srv.URL+"/api/state", nil)
	if err != nil {
		t.Fatal(err)
	}
	stReq.SetBasicAuth("admin", "pass")
	stResp, err := http.DefaultClient.Do(stReq)
	if err != nil {
		t.Fatal(err)
	}
	defer stResp.Body.Close()
	raw2, _ := io.ReadAll(io.LimitReader(stResp.Body, 1<<20))
	if !strings.Contains(string(raw2), `"settings_on":true`) {
		t.Fatalf("/api/state 未声明 settings_on：%s", raw2)
	}
}

func TestSettingsPostRequiresCSRFAndAdmin(t *testing.T) {
	srv, _, _, schedPath := settingsServer(t)
	before, _ := os.ReadFile(schedPath)

	// 缺 CSRF 头 → 403（即使是 admin）。
	if code, _ := postSettings(t, srv.URL+"/api/settings",
		`{"op":"save_routing","routing":{"mode":"balance"}}`, false, true); code != http.StatusForbidden {
		t.Fatalf("缺 CSRF 头应 403，得到 %d", code)
	}
	// 未认证 → 401。
	if code, _ := postSettings(t, srv.URL+"/api/settings",
		`{"op":"save_routing","routing":{"mode":"balance"}}`, true, false); code != http.StatusUnauthorized {
		t.Fatalf("未认证应 401，得到 %d", code)
	}
	// viewer 主体直接调 handler → 403。
	_, rt, bp, sp := settingsServer(t)
	c := New(rt, Config{History: 5, BackendsPath: bp, SchedPolicyPath: sp})
	req := httptest.NewRequest(http.MethodPost, "/api/settings",
		strings.NewReader(`{"op":"save_routing","routing":{"mode":"balance"}}`))
	req.Header.Set("X-Bridge-Dash", "1")
	req = req.WithContext(context.WithValue(req.Context(), principalKey{}, &Principal{User: "v", Role: RoleViewer}))
	rr := httptest.NewRecorder()
	c.handleSettings(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("viewer POST 应 403，得到 %d", rr.Code)
	}
	after, _ := os.ReadFile(schedPath)
	if string(before) != string(after) {
		t.Fatal("被拒的请求不应改动磁盘文件")
	}
}

func TestSettingsSaveRoutingRejectsInvalid(t *testing.T) {
	srv, _, _, schedPath := settingsServer(t)
	before, _ := os.ReadFile(schedPath)
	code, body := postSettings(t, srv.URL+"/api/settings",
		`{"op":"save_routing","routing":{"mode":"bogus"}}`, true, true)
	if code != http.StatusBadRequest {
		t.Fatalf("非法 mode 应 400，得到 %d %v", code, body)
	}
	after, _ := os.ReadFile(schedPath)
	if string(before) != string(after) {
		t.Fatalf("非法配置拒绝落盘且磁盘文件不变，文件被改了：%s", after)
	}
	code, body = postSettings(t, srv.URL+"/api/settings",
		`{"op":"save_routing","routing":{"mode":"balance","balance_metric":"nope"}}`, true, true)
	if code != http.StatusBadRequest {
		t.Fatalf("非法 balance_metric 应 400，得到 %d %v", code, body)
	}
}

// TestSettingsSaveRoutingRejectsUnknownOrder：Order 非空时即为候选集全集，
// 名字写错一个就会把后端滤掉，所以未知后端名直接拒绝落盘（并点名）。
func TestSettingsSaveRoutingRejectsUnknownOrder(t *testing.T) {
	srv, _, _, schedPath := settingsServer(t)
	before, _ := os.ReadFile(schedPath)
	code, body := postSettings(t, srv.URL+"/api/settings",
		`{"op":"save_routing","routing":{"mode":"priority","order":["agent","nope"]}}`, true, true)
	if code != http.StatusBadRequest {
		t.Fatalf("未知 order 后端应 400，得到 %d %v", code, body)
	}
	if !strings.Contains(body["error"].(string), "nope") {
		t.Fatalf("错误应点名未知后端，得到 %v", body)
	}
	after, _ := os.ReadFile(schedPath)
	if string(before) != string(after) {
		t.Fatalf("非法配置拒绝落盘且磁盘文件不变，文件被改了：%s", after)
	}
}

func TestSettingsSaveRoutingRoundTrip(t *testing.T) {
	srv, _, _, schedPath := settingsServer(t)
	code, body := postSettings(t, srv.URL+"/api/settings",
		`{"op":"save_routing","routing":{"mode":"balance","order":["local","agent"],"balance_metric":"sessions","include_local":false,"failover_on_drop":true,"affinity_wait_s":60}}`,
		true, true)
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("合法保存应 200，得到 %d %v", code, body)
	}
	raw, _ := os.ReadFile(schedPath)
	if !strings.Contains(string(raw), `"mode": "balance"`) || !strings.Contains(string(raw), `"affinity_wait_s": 60`) {
		t.Fatalf("routing 未落盘：%s", raw)
	}
	// 备份文件应产生。
	matches, _ := filepath.Glob(schedPath + ".bak-*")
	if len(matches) == 0 {
		t.Fatal("保存后应产生 .bak-<时间戳> 备份")
	}
	_, _, view := getSettings(t, srv.URL+"/api/settings")
	if view.Routing.Mode != "balance" || view.Routing.BalanceMetric != "sessions" ||
		!view.Routing.FailoverOnDropEnabled() || view.Routing.AffinityWaitS != 60 {
		t.Fatalf("GET 未反映新 routing：%+v", view.Routing)
	}
	if strings.Join(view.Routing.Order, ",") != "local,agent" {
		t.Fatalf("GET 未回显 order：%+v", view.Routing)
	}
}

// TestSettingsSaveRoutingSchemeRoundTrip：派发方案（balance + 可用执行器）
// 的保存/回显：POST 一次，GET 与磁盘文件都要原样反映。
func TestSettingsSaveRoutingSchemeRoundTrip(t *testing.T) {
	srv, _, _, schedPath := settingsServer(t)
	code, body := postSettings(t, srv.URL+"/api/settings",
		`{"op":"save_routing","routing":{"mode":"balance","order":["agent"],"balance_metric":"load","include_local":true,"failover_on_drop":false,"affinity_wait_s":30}}`,
		true, true)
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("派发方案保存应 200，得到 %d %v", code, body)
	}
	raw, _ := os.ReadFile(schedPath)
	var onDisk sched.Policy
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatalf("落盘文件解析失败：%v：%s", err, raw)
	}
	if strings.Join(onDisk.Routing.Order, ",") != "agent" {
		t.Fatalf("order 数组未落盘：%s", raw)
	}
	_, _, view := getSettings(t, srv.URL+"/api/settings")
	if view.Routing.Mode != "balance" || view.Routing.BalanceMetric != "load" ||
		!view.Routing.IncludeLocalEnabled() || view.Routing.AffinityWaitS != 30 ||
		strings.Join(view.Routing.Order, ",") != "agent" {
		t.Fatalf("GET 未回显派发方案：%+v", view.Routing)
	}
	// 再切回执行器优先：order 顺序即派发顺序。
	code, body = postSettings(t, srv.URL+"/api/settings",
		`{"op":"save_routing","routing":{"mode":"priority","order":["local","agent"],"balance_metric":"load","include_local":true,"failover_on_drop":false,"affinity_wait_s":0}}`,
		true, true)
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("切回 priority 应 200，得到 %d %v", code, body)
	}
	_, _, view = getSettings(t, srv.URL+"/api/settings")
	if view.Routing.Mode != "priority" || strings.Join(view.Routing.Order, ",") != "local,agent" {
		t.Fatalf("GET 未回显 priority 方案：%+v", view.Routing)
	}
}

func TestSettingsSaveBackendsKeepsTokenAndReloads(t *testing.T) {
	srv, rt, backendsPath, _ := settingsServer(t)
	// 前端没传 token：只改 priority，token 必须保留磁盘原值。
	code, body := postSettings(t, srv.URL+"/api/settings",
		`{"op":"save_backends","backends":[`+
			`{"name":"agent","url":"http://127.0.0.1:9","priority":90,"session":true,"exec":true,"max_concurrent":6},`+
			`{"name":"local","local":true,"priority":0,"session":true,"exec":true}]}`,
		true, true)
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("合法保存应 200，得到 %d %v", code, body)
	}
	raw, _ := os.ReadFile(backendsPath)
	if !strings.Contains(string(raw), "SECRET-TOKEN") {
		t.Fatalf("没传 token 时磁盘原值被覆盖了：%s", raw)
	}
	if !strings.Contains(string(raw), `"priority": 90`) {
		t.Fatalf("priority 未落盘：%s", raw)
	}
	// Reload 已被调用：内存里的 Router 已换成新配置。
	if rt.Config().Backends[0].Priority != 90 {
		t.Fatalf("保存后 Router 应已热重载，得到 %+v", rt.Config().Backends[0])
	}
	if rt.Config().Backends[0].Token != "SECRET-TOKEN" {
		t.Fatal("热重载后 token 应仍在")
	}
	// 重复名应拒绝且文件不变。
	before := string(raw)
	code, _ = postSettings(t, srv.URL+"/api/settings",
		`{"op":"save_backends","backends":[{"name":"agent"},{"name":"agent"}]}`,
		true, true)
	if code != http.StatusBadRequest {
		t.Fatalf("重复后端名应 400，得到 %d", code)
	}
	after, _ := os.ReadFile(backendsPath)
	if string(after) != before {
		t.Fatal("被拒的保存不应改动文件")
	}
}

func TestSettingsSaveMaxLoadPerCPU(t *testing.T) {
	srv, rt, backendsPath, _ := settingsServer(t)
	// 合法值：落盘 + 热重载。
	code, body := postSettings(t, srv.URL+"/api/settings",
		`{"op":"save_backends","backends":[`+
			`{"name":"agent","url":"http://127.0.0.1:9","priority":100,"session":true,"exec":true,"max_concurrent":6},`+
			`{"name":"local","local":true,"priority":0,"session":true,"exec":true}],"max_load_per_cpu":2.5}`,
		true, true)
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("合法保存应 200，得到 %d %v", code, body)
	}
	raw, _ := os.ReadFile(backendsPath)
	if !strings.Contains(string(raw), `"max_load_per_cpu": 2.5`) {
		t.Fatalf("max_load_per_cpu 未落盘：%s", raw)
	}
	if rt.Config().MaxLoadPerCPU != 2.5 {
		t.Fatalf("保存后 Router 应已热重载到 2.5，得到 %v", rt.Config().MaxLoadPerCPU)
	}
	_, _, view := getSettings(t, srv.URL+"/api/settings")
	if view.MaxLoadPerCPU != 2.5 {
		t.Fatalf("GET 应返回 2.5，得到 %v", view.MaxLoadPerCPU)
	}
	// 0 合法（=不设上限）；负值非法：拒绝且文件不变。
	code, _ = postSettings(t, srv.URL+"/api/settings",
		`{"op":"save_backends","backends":[],"max_load_per_cpu":0}`,
		true, true)
	if code != http.StatusOK {
		t.Fatalf("max_load_per_cpu=0 应允许，得到 %d", code)
	}
	raw, _ = os.ReadFile(backendsPath)
	before := string(raw)
	code, _ = postSettings(t, srv.URL+"/api/settings",
		`{"op":"save_backends","backends":[],"max_load_per_cpu":-1}`,
		true, true)
	if code != http.StatusBadRequest {
		t.Fatalf("max_load_per_cpu<0 应 400，得到 %d", code)
	}
	after, _ := os.ReadFile(backendsPath)
	if string(after) != before {
		t.Fatal("被拒的保存不应改动文件")
	}
}

func TestPageHasSettingsUI(t *testing.T) {
	for _, want := range []string{"navSettings", "api/settings", "loadSettings", "rtSave", "rtScheme", "rtExecList", "rtMetricBox", "rtNotice", "rtMaxLoad", "rtMaxLoadSave", "stBackends", "settings:'设置'"} {
		if !strings.Contains(Page, want) {
			t.Fatalf("页面缺少设置 UI 片段 %q", want)
		}
	}
}

// TestSettingsSaveBackendsPreservesAllowedRoots：dash 保存 backends 时不得清掉
// 顶层 allowed_roots（本地后端 cwd 白名单的生成源）。saveBackends 以 router.Config
// 全量读写，allowed_roots 是该结构体字段，故应原样保留。
func TestSettingsSaveBackendsPreservesAllowedRoots(t *testing.T) {
	dir := t.TempDir()
	backendsPath := filepath.Join(dir, "backends.json")
	raw := `{"health_ttl_s":1,` +
		`"allowed_roots":{"local":["/home/collin/bridge","/tmp"]},` +
		`"backends":[` +
		`{"name":"agent","url":"http://127.0.0.1:9","token":"SECRET-TOKEN","priority":100,"session":true,"exec":true,"max_concurrent":6},` +
		`{"name":"local","local":true,"priority":0,"session":true,"exec":true}]}` + "\n"
	if err := os.WriteFile(backendsPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := router.Load(backendsPath)
	if err != nil {
		t.Fatal(err)
	}
	schedPath := filepath.Join(dir, "sched.json")
	if err := os.WriteFile(schedPath, []byte(`{"mode":"enforce"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c := New(rt, Config{History: 5, BackendsPath: backendsPath, SchedPolicyPath: schedPath})
	srv := httptest.NewServer(c.Handler("admin:pass"))
	t.Cleanup(srv.Close)

	// 前端保存时不传 allowed_roots（该字段不在 settings 请求里）。
	code, body := postSettings(t, srv.URL+"/api/settings",
		`{"op":"save_backends","backends":[`+
			`{"name":"agent","url":"http://127.0.0.1:9","priority":90,"session":true,"exec":true,"max_concurrent":6},`+
			`{"name":"local","local":true,"priority":0,"session":true,"exec":true}]}`,
		true, true)
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("合法保存应 200，得到 %d %v", code, body)
	}
	after, _ := os.ReadFile(backendsPath)
	if !strings.Contains(string(after), `"allowed_roots"`) ||
		!strings.Contains(string(after), `/home/collin/bridge`) {
		t.Fatalf("保存后 allowed_roots 被清掉了：%s", after)
	}
	if got := rt.Config().AllowedRoots["local"]; len(got) == 0 {
		t.Fatalf("热重载后 allowed_roots[local] 丢失：%v", rt.Config().AllowedRoots)
	}
}

// TestSettingsSaveRoutingDynamicAllowsUnknownOrder：动态模式下 order 只是
// 权重输入，允许先配权重后接执行端（未知名字不再拒绝落盘）。
func TestSettingsSaveRoutingDynamicAllowsUnknownOrder(t *testing.T) {
	srv, _, _, _ := settingsServer(t)
	code, body := postSettings(t, srv.URL+"/api/settings",
		`{"op":"save_routing","routing":{"mode":"priority","dynamic":true,"order":["agent","not-yet-joined"]}}`, true, true)
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("动态模式下未知 order 名字应允许保存，得到 %d %v", code, body)
	}
}
