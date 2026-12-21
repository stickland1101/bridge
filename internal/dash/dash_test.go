package dash

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/auth"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/tasklog"
	"github.com/stickland1101/bridge/internal/taskqueue"
)

const testToken = "dash-test-token"

// fakeBackend 模拟一个执行端：/v1/health 公开，/v1/sysinfo 需 HMAC。
// 用真实的 auth.Verify 校验签名，这样客户端签名逻辑一旦回退，测试就会红。
type fakeBackend struct {
	srv       *httptest.Server
	healthy   atomic.Bool
	calls     atomic.Int64 // sysinfo 被调用次数
	procCalls atomic.Int64 // procs 被调用次数
	killed    atomic.Value // 最近一次 kill 请求体
	memAvail  int64
}

func newFakeBackend(t *testing.T) *fakeBackend {
	t.Helper()
	f := &fakeBackend{memAvail: 512}
	f.healthy.Store(true)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/health":
			if !f.healthy.Load() {
				http.Error(w, "down", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"name":"fake","active":1,"max_jobs":4,
				"sessions":2,"max_sessions":6,"session_idle_s":2700,"session":true}`))
		case "/v1/sysinfo":
			f.calls.Add(1)
			if err := auth.Verify(testToken, r.Header.Get(auth.HeaderTs), r.Header.Get(auth.HeaderNonce),
				r.Method, r.URL.Path, r.URL.RawQuery, "", r.Header.Get(auth.HeaderSig), time.Now()); err != nil {
				http.Error(w, err.Error(), http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"name":"fake","host":"h","uptime_s":10,
				"load1":0.5,"cpu":2,"mem_total_mb":1024,"mem_avail_mb":` + itoa(f.memAvail) + `,
				"mem_used_pct":50,"swap_total_mb":100,"swap_used_mb":10,
				"disk_path":"/","disk_total_mb":1000,"disk_used_mb":100,"disk_used_pct":10,"procs":7}`))
		case "/v1/procs":
			f.procCalls.Add(1)
			if err := auth.Verify(testToken, r.Header.Get(auth.HeaderTs), r.Header.Get(auth.HeaderNonce),
				r.Method, r.URL.Path, r.URL.RawQuery, "", r.Header.Get(auth.HeaderSig), time.Now()); err != nil {
				http.Error(w, err.Error(), http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"name":"fake","ts":1700000000,"total":42,"list":[
				{"pid":100,"ppid":1,"user":"u","cpu":12.5,"rss_mb":64,"etimes":3600,
				 "cmd":"pi --mode rpc","agent":true},
				{"pid":101,"ppid":1,"user":"u","cpu":1.5,"rss_mb":8,"etimes":60,
				 "cmd":"nginx: worker","agent":false}]}`))
		case "/v1/kill":
			// 服务端也把 body 纳入哈希：这里必须照样算，否则测不出客户端漏签。
			body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<10))
			if err := auth.Verify(testToken, r.Header.Get(auth.HeaderTs), r.Header.Get(auth.HeaderNonce),
				r.Method, r.URL.Path, r.URL.RawQuery, auth.BodyHash(body), r.Header.Get(auth.HeaderSig), time.Now()); err != nil {
				http.Error(w, err.Error(), http.StatusUnauthorized)
				return
			}
			f.killed.Store(string(body))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"pid":100,"signal":"TERM"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func itoa(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// loadRouter 用临时配置文件构造 router（router 只提供 Load，不导出构造函数）。
func loadRouter(t *testing.T, backends string) *router.Router {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "backends.json")
	if err := os.WriteFile(p, []byte(`{"health_ttl_s":1,"backends":[`+backends+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := router.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func TestCheckOptions(t *testing.T) {
	cases := []struct {
		name string
		in   Options
		ok   bool
	}{
		{"回环无认证", Options{Listen: "127.0.0.1:8765"}, true},
		{"localhost 无认证", Options{Listen: "localhost:8765"}, true},
		{"IPv6 回环无认证", Options{Listen: "[::1]:8765"}, true},
		{"公网无认证", Options{Listen: "0.0.0.0:8765"}, false},
		{"公网 IP 无认证", Options{Listen: "188.239.22.114:8765"}, false},
		{"公网带认证", Options{Listen: "0.0.0.0:8765", Auth: "u:p"}, true},
		{"认证格式错误", Options{Listen: "127.0.0.1:1", Auth: "nopass"}, false},
		{"监听地址非法", Options{Listen: "8765"}, false},
		{"空地址", Options{}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := CheckOptions(c.in)
			if c.ok && err != nil {
				t.Fatalf("应通过却报错: %v", err)
			}
			if !c.ok && err == nil {
				t.Fatal("应拒绝却通过")
			}
		})
	}
}

func TestRefreshCollectsCapacityAndSysinfo(t *testing.T) {
	f := newFakeBackend(t)
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":10}`)
	c := New(rt, Config{History: 10, ProviderStatusDir: filepath.Join(t.TempDir(), "provider-status")})

	c.Refresh(context.Background())
	snap := c.Snapshot()
	if len(snap.Backends) != 1 {
		t.Fatalf("后端数 = %d", len(snap.Backends))
	}
	b := snap.Backends[0]
	if !b.OK || b.Name != "fake" || b.MaxJobs != 4 || b.MaxSessions != 6 {
		t.Fatalf("容量字段错误: %+v", b)
	}
	if b.Active != 1 || b.Sessions != 2 || b.SessionIdleS != 2700 {
		t.Fatalf("会话/任务字段错误: %+v", b)
	}
	if !b.Sys.OK || b.Sys.MemAvailM != 512 || b.Sys.Procs != 7 {
		t.Fatalf("画像字段错误: %+v", b.Sys)
	}
	if len(b.History) != 1 || b.History[0].MemUsed != 50 || b.History[0].Load1 != 0.5 {
		t.Fatalf("历史样本错误: %+v", b.History)
	}
}

// 趋势是环形缓冲：写超过上限后只保留最近 N 个，且顺序仍是从旧到新。
func TestHistoryRingIsCapped(t *testing.T) {
	f := newFakeBackend(t)
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":10}`)
	c := New(rt, Config{History: 3})

	for i := 0; i < 5; i++ {
		f.memAvail = int64(100 + i)
		c.Refresh(context.Background())
		time.Sleep(2 * time.Millisecond) // 让 TS 至少可能不同
	}
	h := c.Snapshot().Backends[0].History
	if len(h) != 3 {
		t.Fatalf("历史长度 = %d，应为 3", len(h))
	}
}

// 后端健康检查失败时不应再去打 sysinfo：那只会白等一个超时。
func TestUnhealthyBackendSkipsSysinfo(t *testing.T) {
	f := newFakeBackend(t)
	f.healthy.Store(false)
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":10}`)
	c := New(rt, Config{History: 10})

	c.Refresh(context.Background())
	b := c.Snapshot().Backends[0]
	if b.OK {
		t.Fatal("503 的后端不应判为健康")
	}
	if f.calls.Load() != 0 {
		t.Fatalf("健康检查失败后仍调用了 %d 次 sysinfo", f.calls.Load())
	}
	if b.Sys.ErrText == "" || b.Note == "" {
		t.Fatalf("应带上不可用原因: sys=%q note=%q", b.Sys.ErrText, b.Note)
	}
}

// local 后端没有 serve 进程，画像由注入的采集函数提供。
func TestLocalBackendUsesInjectedCollector(t *testing.T) {
	rt := loadRouter(t, `{"name":"local","local":true,"priority":0}`)
	called := 0
	c := New(rt, Config{History: 10, LocalSys: func() proto.SysInfo {
		called++
		return proto.SysInfo{OK: true, Name: "local", MemTotalM: 1806, MemAvailM: 546, MemUsedP: 69.7, Procs: 150}
	}})

	// local 后端没有 URL，健康检查走本地判定；只要画像与历史被记录即可。
	c.Refresh(context.Background())
	b := c.Snapshot().Backends[0]
	if called == 0 {
		t.Fatal("注入的采集函数未被调用")
	}
	if !b.Sys.OK || b.Sys.MemAvailM != 546 {
		t.Fatalf("local 画像错误: %+v", b.Sys)
	}
	if len(b.History) != 1 || b.History[0].Procs != 150 {
		t.Fatalf("local 历史错误: %+v", b.History)
	}
	if b.Note != "本机执行" {
		t.Fatalf("local 备注 = %q", b.Note)
	}
}

func TestStateEndpointJSON(t *testing.T) {
	f := newFakeBackend(t)
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":10}`)
	c := New(rt, Config{History: 10, ProviderStatusDir: filepath.Join(t.TempDir(), "provider-status")})
	c.Refresh(context.Background())

	srv := httptest.NewServer(c.Handler(""))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/state")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var snap Snapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	if len(snap.Backends) != 1 || snap.Backends[0].Name != "fake" {
		t.Fatalf("快照内容错误: %+v", snap)
	}
}

func TestPageAndUnknownPath(t *testing.T) {
	rt := loadRouter(t, `{"name":"local","local":true,"priority":0}`)
	c := New(rt, Config{History: 10})
	srv := httptest.NewServer(c.Handler(""))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	page := string(body)
	// width=device-width 是移动端识别的前置条件：少了它手机会按 980px 虚拟屏渲染。
	for _, want := range []string{"bridge", "api/state", "自动刷新", "width=device-width", "data-device",
		"id=\"sessions\"", "id=\"failures\"", "id=\"tasks\"", "api/sessions", "api/failures",
		"会话生命周期", "失败事件", "任务历史", "q.missing"} {
		if !strings.Contains(page, want) {
			t.Fatalf("页面缺少 %q", want)
		}
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("首页 status = %d", resp.StatusCode)
	}

	// 反代常见形态：前缀保留（/dash/）与剥掉（/）都必须能出页面和状态。
	for _, p := range []string{"/dash/", "/"} {
		r1, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		b1, _ := io.ReadAll(r1.Body)
		r1.Body.Close()
		if r1.StatusCode != http.StatusOK || !strings.Contains(string(b1), "api/state") {
			t.Fatalf("%s 未返回面板页面（status=%d）", p, r1.StatusCode)
		}
		r2, err := http.Get(srv.URL + strings.TrimSuffix(p, "/") + "/api/state")
		if err != nil {
			t.Fatal(err)
		}
		r2.Body.Close()
		if r2.StatusCode != http.StatusOK {
			t.Fatalf("%sapi/state status = %d", p, r2.StatusCode)
		}
	}

	nf, err := http.Get(srv.URL + "/nope")
	if err != nil {
		t.Fatal(err)
	}
	nf.Body.Close()
	if nf.StatusCode != http.StatusNotFound {
		t.Fatalf("未知路径 status = %d，应为 404", nf.StatusCode)
	}
}

func TestFaviconSilentNoContent(t *testing.T) {
	rt := loadRouter(t, `{"name":"local","local":true,"priority":0}`)
	c := New(rt, Config{History: 10})
	srv := httptest.NewServer(c.Handler(""))
	defer srv.Close()

	// 浏览器探 favicon 不应产生 404 噪音：静默 204。
	for _, p := range []string{"/favicon.ico", "/dash/favicon.ico"} {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("%s status = %d，应为 204", p, resp.StatusCode)
		}
	}
}

func TestBasicAuthGuard(t *testing.T) {
	rt := loadRouter(t, `{"name":"local","local":true,"priority":0}`)
	c := New(rt, Config{History: 10})
	srv := httptest.NewServer(c.Handler("admin:s3cret"))
	defer srv.Close()

	unauth, err := http.Get(srv.URL + "/api/state")
	if err != nil {
		t.Fatal(err)
	}
	unauth.Body.Close()
	if unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("无凭据 status = %d，应为 401", unauth.StatusCode)
	}
	if unauth.Header.Get("WWW-Authenticate") == "" {
		t.Fatal("401 应带 WWW-Authenticate，否则浏览器不会弹框")
	}

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/state", nil)
	req.SetBasicAuth("admin", "s3cret")
	ok, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer ok.Body.Close()
	if ok.StatusCode != http.StatusOK {
		t.Fatalf("正确凭据 status = %d", ok.StatusCode)
	}

	bad, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/state", nil)
	bad.SetBasicAuth("admin", "wrong")
	badResp, err := http.DefaultClient.Do(bad)
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("错误凭据 status = %d", badResp.StatusCode)
	}
}

// 没有样本的后端要返回空数组而不是 null：前端 `len(history)` 直接报错。
func TestHistoryNeverNullForBrokenBackend(t *testing.T) {
	f := newFakeBackend(t)
	f.healthy.Store(false)
	rt := loadRouter(t, `{"name":"dead","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":10}`)
	c := New(rt, Config{History: 10})
	c.Refresh(context.Background())

	raw, err := json.Marshal(c.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"history":null`) {
		t.Fatalf("history 序列化成 null:\n%s", raw)
	}
}

// —— 进程表 ——

func TestRefreshCollectsProcs(t *testing.T) {
	f := newFakeBackend(t)
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":10}`)
	c := New(rt, Config{History: 5, ProcsLimit: 10})

	c.Refresh(context.Background())
	b := c.Snapshot().Backends[0]
	if len(b.Procs) != 2 || b.ProcsTotal != 42 {
		t.Fatalf("进程表 = %d 条 / total %d", len(b.Procs), b.ProcsTotal)
	}
	if !b.Procs[0].Agent || b.Procs[0].PID != 100 || b.Procs[0].CPUPct != 12.5 {
		t.Fatalf("进程字段错误: %+v", b.Procs[0])
	}
	if b.ProcsErr != "" {
		t.Fatalf("不该有错误: %s", b.ProcsErr)
	}
}

// ProcsLimit=0 时完全不采集进程，省掉每轮一次的额外请求。
func TestProcsLimitZeroSkipsCollection(t *testing.T) {
	f := newFakeBackend(t)
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":10}`)
	c := New(rt, Config{History: 5, ProcsLimit: -1})

	c.Refresh(context.Background())
	if got := f.procCalls.Load(); got != 0 {
		t.Fatalf("ProcsLimit<0 仍请求了 %d 次 /v1/procs", got)
	}
	if len(c.Snapshot().Backends[0].Procs) != 0 {
		t.Fatal("不应有进程数据")
	}
}

// 后端不可用时不该再问进程表：那只会白等一个超时。
func TestUnhealthyBackendSkipsProcs(t *testing.T) {
	f := newFakeBackend(t)
	f.healthy.Store(false)
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":10}`)
	c := New(rt, Config{History: 5, ProcsLimit: 10})

	c.Refresh(context.Background())
	if got := f.procCalls.Load(); got != 0 {
		t.Fatalf("不可用后端仍请求了 %d 次 /v1/procs", got)
	}
}

// —— 趋势落盘 ——

func TestHistoryPersistsAcrossRestart(t *testing.T) {
	f := newFakeBackend(t)
	statePath := filepath.Join(t.TempDir(), "hist.jsonl")
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":10}`)

	c1 := New(rt, Config{History: 5, StatePath: statePath, LegacyStateWriter: true})
	for i := 0; i < 3; i++ {
		f.memAvail = int64(100 + i)
		c1.Refresh(context.Background())
	}
	if got := len(c1.Snapshot().Backends[0].History); got != 3 {
		t.Fatalf("首次运行历史 = %d", got)
	}
	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("落盘文件不存在: %v", err)
	}

	// "重启"：新建采集器应当把磁盘上的点读回来，且不重复计数。
	c2 := New(rt, Config{History: 5, StatePath: statePath})
	c2.Refresh(context.Background())
	h := c2.Snapshot().Backends[0].History
	if len(h) != 4 {
		t.Fatalf("重启后历史 = %d，应为 3(旧)+1(新)", len(h))
	}
	// 顺序必须是从旧到新：末点是最新一次采集。
	if h[len(h)-1].MemUsed != 50 {
		t.Fatalf("末点不是最新样本: %+v", h[len(h)-1])
	}
}

// 环上限对落盘数据同样生效：读回来的历史也要裁到 history 个点。
func TestHistoryLoadRespectsCap(t *testing.T) {
	f := newFakeBackend(t)
	statePath := filepath.Join(t.TempDir(), "hist.jsonl")
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":10}`)

	c1 := New(rt, Config{History: 10, StatePath: statePath, LegacyStateWriter: true})
	for i := 0; i < 6; i++ {
		c1.Refresh(context.Background())
	}
	c2 := New(rt, Config{History: 2, StatePath: statePath})
	c2.Refresh(context.Background())
	if got := len(c2.Snapshot().Backends[0].History); got != 2 {
		t.Fatalf("历史 = %d，应被裁到 2", got)
	}
}

// 损坏行不能阻止面板启动：跳过即可，历史是锦上添花。
func TestHistorySkipsCorruptLines(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "hist.jsonl")
	body := `{"name":"fake","ts":1,"mem":10,"swap":0,"load":0.1,"procs":1}
not-json-at-all
{"name":"","ts":2}
{"name":"fake","ts":3,"mem":20,"swap":0,"load":0.2,"procs":2}
`
	if err := os.WriteFile(statePath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFakeBackend(t)
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":10}`)
	c := New(rt, Config{History: 10, StatePath: statePath})
	c.Refresh(context.Background())
	h := c.Snapshot().Backends[0].History
	if len(h) != 3 {
		t.Fatalf("历史 = %d，应为 2 条有效 + 1 条新采集", len(h))
	}
	if h[0].MemUsed != 10 || h[1].MemUsed != 20 {
		t.Fatalf("旧样本顺序/内容错误: %+v", h)
	}
}

// —— kill 端点 ——

// postKill 走完整 HTTP 链路（含 basic auth/自定义头）。
func postKill(t *testing.T, url, body string, withHeader bool) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url+"/api/kill", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if withHeader {
		req.Header.Set("X-Bridge-Dash", "1")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, string(out)
}

func TestKillProxyToRemoteBackend(t *testing.T) {
	f := newFakeBackend(t)
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":10}`)
	srv := httptest.NewServer(New(rt, Config{History: 5}).Handler(""))
	defer srv.Close()

	code, body := postKill(t, srv.URL, `{"backend":"fake","pid":4242,"signal":"KILL"}`, true)
	if code != http.StatusOK {
		t.Fatalf("kill 返回 %d: %s", code, body)
	}
	got, _ := f.killed.Load().(string)
	if !strings.Contains(got, `"pid":4242`) || !strings.Contains(got, `"signal":"KILL"`) {
		t.Fatalf("远端收到的请求体不对: %q", got)
	}
}

// 自定义头缺失时拒绝：这是跨站请求伪造的屏障。
func TestKillRequiresCustomHeader(t *testing.T) {
	rt := loadRouter(t, `{"name":"local","local":true,"priority":0}`)
	srv := httptest.NewServer(New(rt, Config{History: 5}).Handler(""))
	defer srv.Close()

	code, body := postKill(t, srv.URL, `{"backend":"local","pid":2}`, false)
	if code != http.StatusForbidden {
		t.Fatalf("缺头应 403，得到 %d: %s", code, body)
	}
}

func TestKillRejectsBadInput(t *testing.T) {
	f := newFakeBackend(t)
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":10}`)
	srv := httptest.NewServer(New(rt, Config{History: 5}).Handler(""))
	defer srv.Close()

	cases := []struct {
		name, body string
		want       int
	}{
		{"pid=1", `{"backend":"fake","pid":1}`, http.StatusBadRequest},
		{"pid=0", `{"backend":"fake","pid":0}`, http.StatusBadRequest},
		{"pid 负数", `{"backend":"fake","pid":-5}`, http.StatusBadRequest},
		{"未知后端", `{"backend":"nope","pid":100}`, http.StatusBadRequest},
		{"非法信号", `{"backend":"fake","pid":100,"signal":"SEGV"}`, http.StatusBadRequest},
		{"坏 JSON", `{`, http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, body := postKill(t, srv.URL, c.body, true)
			if code != c.want {
				t.Fatalf("返回 %d，应为 %d: %s", code, c.want, body)
			}
		})
	}
	// GET 不允许：只读操作才用 GET。
	resp, err := http.Get(srv.URL + "/api/kill")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("GET /api/kill 不应成功")
	}
}

// local 后端走进程内 syscall.Kill：起一个真子进程再停掉它。
func TestKillLocalProcess(t *testing.T) {
	rt := loadRouter(t, `{"name":"local","local":true,"priority":0}`)
	srv := httptest.NewServer(New(rt, Config{History: 5}).Handler(""))
	defer srv.Close()

	child, wait := spawnSleep(t)
	code, body := postKill(t, srv.URL, `{"backend":"local","pid":`+itoa(int64(child))+`,"signal":"TERM"}`, true)
	if code != http.StatusOK {
		childKill(wait)
		t.Fatalf("kill 返回 %d: %s", code, body)
	}
	select {
	case <-wait:
	case <-time.After(3 * time.Second):
		childKill(wait)
		t.Fatal("子进程未被终止")
	}
}

// 面板不允许把自己杀掉（否则一次误点就永久失联）。
func TestKillRejectsSelf(t *testing.T) {
	rt := loadRouter(t, `{"name":"local","local":true,"priority":0}`)
	srv := httptest.NewServer(New(rt, Config{History: 5}).Handler(""))
	defer srv.Close()

	code, body := postKill(t, srv.URL, `{"backend":"local","pid":`+itoa(int64(os.Getpid()))+`}`, true)
	if code != http.StatusBadRequest {
		t.Fatalf("杀自身应 400，得到 %d: %s", code, body)
	}
}

// —— 串行闸门 ——

func TestQueueReadsAndSanitizes(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "queue_state.json")
	body := `{"ts":"2026-11-19 20:38:19","enabled":true,"max_concurrent":1,
		"running":[{"pid":11,"cmd":"python3 backtest.py --slow","since":100}],
		"queued":[
			{"pid":12,"cmd":"curl -H Authorization: Bearer github_pat_11ABCDEFG0123456789 https://x","since":200},
			{"pid":13,"cmd":"bash -c sleep 9","since":300}],
		"counts":{"running":1,"queued":2}}`
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	q := readQueue(p)
	if !q.Available || !q.Enabled || q.MaxConcurrent != 1 {
		t.Fatalf("闸门基本字段错误: %+v", q)
	}
	if q.RunningN != 1 || q.QueuedN != 2 {
		t.Fatalf("计数错误: run=%d queued=%d", q.RunningN, q.QueuedN)
	}
	if len(q.Running) != 1 || len(q.Queued) != 2 {
		t.Fatalf("条目数错误: %+v", q)
	}
	// 排队命令带 PAT，落进浏览器前必须脱敏。
	for _, it := range q.Queued {
		if strings.Contains(it.Cmd, "github_pat_11ABCDEFG") {
			t.Fatalf("未脱敏: %q", it.Cmd)
		}
	}
}

// 状态文件不存在时标记 Missing，前端据此隐藏卡片；仅"不存在"能隐藏，
// 权限/IO/解析错误必须继续显示错误卡片，否则真正的故障会被静默吞掉。
func TestQueueMissingFile(t *testing.T) {
	// 未配置：不是文件缺失，保留提示供 API 诊断。
	if q := readQueue(""); q.Available || q.Err == "" || q.Missing {
		t.Fatalf("未配置时应 Available=false、Missing=false 且有提示: %+v", q)
	}
	// 文件不存在：Missing=true，前端隐藏卡片。
	q := readQueue(filepath.Join(t.TempDir(), "nope.json"))
	if q.Available || q.Err == "" || !q.Missing {
		t.Fatalf("文件缺失时应 Available=false、Missing=true 且有提示: %+v", q)
	}
	// 解析失败：不是缺失。
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if q := readQueue(bad); q.Missing || !strings.Contains(q.Err, "解析") {
		t.Fatalf("解析失败不应标为 Missing: %+v", q)
	}
	// 读失败（路径是目录，EISDIR）：不是缺失。
	if q := readQueue(t.TempDir()); q.Missing || q.Err == "" {
		t.Fatalf("目录读取失败不应标为 Missing: %+v", q)
	}
}

// 快照里必须带上闸门状态，前端才知道渲染什么。
func TestSnapshotCarriesQueue(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "q.json")
	if err := os.WriteFile(p, []byte(`{"enabled":true,"max_concurrent":2,"running":[],"queued":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := loadRouter(t, `{"name":"local","local":true,"priority":0}`)
	c := New(rt, Config{History: 3, QueuePath: p, ProcsLimit: -1,
		LocalSys: func() proto.SysInfo { return proto.SysInfo{OK: true, Name: "local"} }})
	c.Refresh(context.Background())
	q := c.Snapshot().Queue
	if !q.Available || q.MaxConcurrent != 2 {
		t.Fatalf("快照里的闸门状态错误: %+v", q)
	}
}

// 快照必须把 Missing 带出去，否则前端拿不到隐藏依据。
func TestSnapshotMarksMissingQueue(t *testing.T) {
	rt := loadRouter(t, `{"name":"local","local":true,"priority":0}`)
	c := New(rt, Config{History: 3, QueuePath: filepath.Join(t.TempDir(), "nope.json"), ProcsLimit: -1,
		LocalSys: func() proto.SysInfo { return proto.SysInfo{OK: true, Name: "local"} }})
	c.Refresh(context.Background())
	q := c.Snapshot().Queue
	if q.Available || !q.Missing {
		t.Fatalf("快照未标记文件缺失: %+v", q)
	}
}

// spawnSleep 起一个 sleep 子进程并返回 pid 与"已退出"信号。
func spawnSleep(t *testing.T) (int, chan struct{}) {
	t.Helper()
	cmd := exec.Command("/bin/sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("起子进程失败: %v", err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	return cmd.Process.Pid, done
}

func childKill(done chan struct{}) {
	select {
	case <-done:
	default:
	}
}

func TestSchedEndpoint(t *testing.T) {
	dir := t.TempDir()
	policyPath := filepath.Join(dir, "sched.json")
	if err := os.WriteFile(policyPath, []byte(`{"mode":"observe"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	leasesPath := filepath.Join(dir, "leases.json")
	now := time.Now().Unix()
	leases := `{"version":1,"leases":{"sid:a":{"key":"sid:a","agent":"claude","mode":"local","backend":"local","pid":` +
		fmt.Sprint(os.Getpid()) + `,"created_at":` + fmt.Sprint(now) + `,"heartbeat_at":` + fmt.Sprint(now) + `}}}`
	if err := os.WriteFile(leasesPath, []byte(leases), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{History: 10, SchedPolicyPath: policyPath, LeasesPath: leasesPath}
	isolateColabStatePaths(t, &cfg)
	c := New(loadRouter(t, ""), cfg)
	c.Refresh(context.Background())
	srv := httptest.NewServer(c.Handler(""))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/sched")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var st SchedState
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if st.Mode != "observe" {
		t.Fatalf("mode = %q", st.Mode)
	}
	if len(st.Leases) != 1 || st.Leases[0].Key != "sid:a" {
		t.Fatalf("leases = %+v", st.Leases)
	}
	if st.MaxLocalCLI != 0 {
		t.Fatalf("max_local_cli = %d（默认 0=不设自设帽）", st.MaxLocalCLI)
	}
}

func TestSchedEndpointIncludesColabLifecycle(t *testing.T) {
	dir := t.TempDir()
	policyPath := filepath.Join(dir, "sched.json")
	if err := os.WriteFile(policyPath, []byte(`{"mode":"observe"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	leasesPath := filepath.Join(dir, "leases.json")
	if err := os.WriteFile(leasesPath, []byte(`{"version":1,"leases":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	colabLease := filepath.Join(dir, "colab-lease.json")
	if err := os.WriteFile(colabLease, []byte(`{"version":1,"leases":[
		{"backend":"colab","id":"lease-1","status":"active","expires_at":`+
		fmt.Sprint(now+3600)+`}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	control := filepath.Join(dir, "colab-control.json")
	if err := os.WriteFile(control, []byte(`{"version":1,"backends":{
		"colab":{"drain_until":`+fmt.Sprint(now+600)+`,"reason":"maintenance"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	health := filepath.Join(dir, "colab-health.json")
	if err := os.WriteFile(health, []byte(`{"version":1,"backends":{
		"colab":{"consecutive_failures":2,"cooldown_until":`+fmt.Sprint(now+300)+
		`,"last_error":"http 503"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c := New(loadRouter(t, ""), Config{
		History: 10, SchedPolicyPath: policyPath, LeasesPath: leasesPath,
		ColabLeasePath: colabLease, ColabControlPath: control, ColabHealthPath: health,
	})
	c.Refresh(context.Background())
	st := c.Snapshot().Sched
	if st == nil || st.Colab == nil {
		t.Fatalf("sched/colab 未采集：%+v", st)
	}
	if len(st.Colab.Leases) != 1 || st.Colab.Leases[0].Backend != "colab" {
		t.Fatalf("colab leases = %+v", st.Colab.Leases)
	}
	if st.Colab.Control["colab"].Reason != "maintenance" {
		t.Fatalf("control = %+v", st.Colab.Control)
	}
	if st.Colab.Health["colab"].ConsecutiveFailures != 2 {
		t.Fatalf("health = %+v", st.Colab.Health)
	}
}

func TestTasksEndpoint(t *testing.T) {
	dir := t.TempDir()
	tasksPath := filepath.Join(dir, "tasks.jsonl")
	lines := []string{
		`{"phase":"start","trace":"tr-1","kind":"exec","backend":"colab","mode":"remote","argv0":"nvidia-smi","started_at":1700000000000}`,
		`{"phase":"end","trace":"tr-1","kind":"exec","backend":"colab","mode":"remote","exit_code":0,"dur_ms":42,"remote_pid":77,"peak_rss_mb":88,"ended_at":1700000000042}`,
		`{"phase":"start","trace":"tr-2","kind":"acp","backend":"agent","mode":"remote","adapter":"claude-agent-acp","started_at":1700000001000}`,
	}
	if err := os.WriteFile(tasksPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := New(loadRouter(t, ""), Config{History: 10, TasksPath: tasksPath, TasksN: 10})
	c.Refresh(context.Background())

	recs, err := tasklog.Read(tasksPath, 10)
	if err != nil || len(recs) != 2 {
		t.Fatalf("tasklog.Read = %+v err=%v", recs, err)
	}
	if recs[0].Trace != "tr-2" && recs[0].Trace != "tr-1" {
		t.Fatalf("任务顺序异常: %+v", recs)
	}

	srv := httptest.NewServer(c.Handler(""))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/tasks")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		OK      bool             `json:"ok"`
		Enabled bool             `json:"enabled"`
		Tasks   []tasklog.Record `json:"tasks"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || !body.Enabled || len(body.Tasks) != 2 {
		t.Fatalf("api/tasks = %d %+v", resp.StatusCode, body)
	}
	var merged tasklog.Record
	for _, r := range body.Tasks {
		if r.Trace == "tr-1" {
			merged = r
		}
	}
	if merged.PeakRSSMB != 88 || merged.RemotePID != 77 || merged.DurMS != 42 {
		t.Fatalf("start/end 未合并: %+v", merged)
	}
}

func TestExecQueueVisible(t *testing.T) {
	dir := t.TempDir()
	qpath := filepath.Join(dir, "exec-queue.json")
	q := taskqueue.Open(qpath)
	if _, err := q.Enqueue(taskqueue.Ticket{
		ID: "tr-q", PID: os.Getpid(), StartTicks: taskqueue.SelfStartTicks(),
		EstMB: 300, Want: "colab",
	}); err != nil {
		t.Fatal(err)
	}
	c := New(loadRouter(t, ""), Config{History: 10, ExecQueuePath: qpath})
	c.Refresh(context.Background())
	snap := c.Snapshot()
	if !snap.ExecQueueOn || len(snap.ExecQueue) != 1 {
		t.Fatalf("exec queue 未采集：on=%v q=%+v err=%q",
			snap.ExecQueueOn, snap.ExecQueue, snap.ExecQueueErr)
	}
	if snap.ExecQueue[0].ID != "tr-q" || snap.ExecQueue[0].EstMB != 300 {
		t.Fatalf("ticket = %+v", snap.ExecQueue[0])
	}
}

func TestLaneQueueMissingIsEmptyNotError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lane-queue.db")
	c := New(loadRouter(t, ""), Config{History: 10, LaneQueuePath: path})
	c.Refresh(context.Background())
	snap := c.Snapshot()
	if !snap.LaneQueueOn {
		t.Fatal("configured lane queue should be marked on")
	}
	if snap.LaneQueueErr != "" {
		t.Fatalf("missing db should not be an error: %q", snap.LaneQueueErr)
	}
	if snap.LaneQueue == nil || !snap.LaneQueue.Missing {
		t.Fatalf("lane queue = %+v, want Missing=true", snap.LaneQueue)
	}
	if snap.LaneQueue.Stats.Total != 0 || len(snap.LaneQueue.Tickets) != 0 {
		t.Fatalf("missing db should be empty: %+v", snap.LaneQueue)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("dash must not create the lane queue db: stat err=%v", err)
	}
}

func TestLaneQueueMissingAPIEmptyWithDataSourceAnnotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state", "lane-queue.db")
	c := New(loadRouter(t, ""), Config{History: 10, LaneQueuePath: path})
	c.Refresh(context.Background())
	srv := httptest.NewServer(c.Handler(""))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/state?full=1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("missing lane queue /api/state status = %d", resp.StatusCode)
	}
	var payload struct {
		LaneQueue *struct {
			Path        string            `json:"path"`
			Missing     bool              `json:"missing"`
			GeneratedMS int64             `json:"generated_ms"`
			Tickets     []json.RawMessage `json:"tickets"`
			Stats       struct {
				Total int `json:"total"`
			} `json:"stats"`
		} `json:"lane_queue"`
		LaneQueueErr string               `json:"lane_queue_err"`
		DataSources  []DataSourceEnvelope `json:"data_sources"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode /api/state: %v", err)
	}
	if payload.LaneQueueErr != "" {
		t.Fatalf("missing db must not surface an error: %q", payload.LaneQueueErr)
	}
	lq := payload.LaneQueue
	if lq == nil || !lq.Missing {
		t.Fatalf("lane_queue = %+v, want missing=true empty state", lq)
	}
	if lq.Path != path || lq.GeneratedMS <= 0 || lq.Stats.Total != 0 {
		t.Fatalf("missing lane_queue empty state lacks path/time/zero stats: %+v", lq)
	}
	if lq.Tickets == nil {
		t.Fatalf("missing lane_queue tickets must serialize as [] not null: %+v", lq)
	}
	env := envelopeBySource(t, payload.DataSources, "lane_queue")
	if !env.Expected || env.Observed || env.Status != DataSourceStatusNoData ||
		env.Error != "" || env.AgeS != nil {
		t.Fatalf("missing lane_queue data source must be expected+no_data without fake age/error: %+v", env)
	}
	if !strings.Contains(env.Detail, "未初始化") || !strings.Contains(env.Detail, path) {
		t.Fatalf("missing lane_queue data source detail must identify uninitialized path: %q", env.Detail)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("dash endpoint must not create the lane queue db: stat err=%v", err)
	}
}

func TestLaneQueueMissingLegacyCompatibilityReadIsCanonicalEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "lane-queue.db")
	c := New(loadRouter(t, ""), Config{History: 10, LaneQueuePath: path, LegacySQLiteReads: true})
	c.Refresh(context.Background())
	snap := c.Snapshot()
	if snap.LaneQueueErr != "" {
		t.Fatalf("missing db must not surface an error: %q", snap.LaneQueueErr)
	}
	view := snap.LaneQueue
	if view == nil || !view.Missing || view.Path != path || view.GeneratedMS <= 0 || view.Tickets == nil {
		t.Fatalf("missing compatibility view = %+v, want canonical empty state", view)
	}
	env := envelopeBySource(t, snap.DataSources, "lane_queue")
	if !env.Expected || env.Observed || env.Status != DataSourceStatusNoData || !strings.Contains(env.Detail, path) {
		t.Fatalf("missing lane_queue envelope = %+v", env)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("compatibility read must not create the db: stat err=%v", err)
	}
}

func TestLaneQueueCorruptIsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lane-queue.db")
	if err := os.WriteFile(path, []byte("not a sqlite database\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := New(loadRouter(t, ""), Config{History: 10, LaneQueuePath: path, LegacySQLiteReads: true})
	c.Refresh(context.Background())
	snap := c.Snapshot()
	if snap.LaneQueue != nil || snap.LaneQueueErr == "" {
		t.Fatalf("corrupt db should surface an error: view=%+v err=%q", snap.LaneQueue, snap.LaneQueueErr)
	}
	if !strings.Contains(snap.LaneQueueErr, "lane 队列不可读") {
		t.Fatalf("error = %q", snap.LaneQueueErr)
	}
}

func TestSchedEndpointDisabled(t *testing.T) {
	c := New(loadRouter(t, ""), Config{History: 10})
	c.Refresh(context.Background())
	srv := httptest.NewServer(c.Handler(""))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/sched")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

// local 卡片的会话数来自调度租约（活的本地租约），上限来自策略 max_local_cli。
// 回归：router.healthy 给 local 合成的健康检查不带会话数，卡片一直显示 "—"。
func TestRefreshFillsLocalSessions(t *testing.T) {
	rt := loadRouter(t, `{"name":"local","local":true,"priority":0}`)
	dir := t.TempDir()
	polPath := filepath.Join(dir, "sched.json")
	if err := os.WriteFile(polPath, []byte(`{"local":{"max_local_cli":3}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// 1 条活的本地租约（本进程，start_ticks 省略=0 即判活）、1 条死的本地租约、
	// 1 条活的远端租约：卡片只应数到 1。
	leasesPath := filepath.Join(dir, "leases.json")
	leases := fmt.Sprintf(`{"version":1,"leases":{`+
		`"live-local":{"key":"live-local","agent":"claude","backend":"local","mode":"local","pid":%d},`+
		`"dead-local":{"key":"dead-local","agent":"claude","backend":"local","mode":"local","pid":99999999},`+
		`"live-remote":{"key":"live-remote","agent":"claude","backend":"fake","mode":"remote","pid":%d}}}`,
		os.Getpid(), os.Getpid())
	if err := os.WriteFile(leasesPath, []byte(leases), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{History: 10, SchedPolicyPath: polPath, LeasesPath: leasesPath, LocalSys: func() proto.SysInfo {
		return proto.SysInfo{OK: true, Name: "local", MemTotalM: 1806, MemAvailM: 546, MemUsedP: 69.7, Procs: 150}
	}}
	// 隔离 colab 状态文件：否则会读到控制面线上的 colab-lease.json，
	// 多出一张 colab 卡，把"只数本地租约"的断言带偏。
	isolateColabStatePaths(t, &cfg)
	c := New(rt, cfg)

	c.Refresh(context.Background())
	snap := c.Snapshot()
	if len(snap.Backends) != 1 {
		t.Fatalf("后端数 = %d", len(snap.Backends))
	}
	b := snap.Backends[0]
	if b.Sessions != 1 {
		t.Fatalf("local 会话数 = %d，应为 1（只数活的本地租约）", b.Sessions)
	}
	if b.MaxSessions != 3 {
		t.Fatalf("local 会话上限 = %d，应为 3（策略 max_local_cli）", b.MaxSessions)
	}
	// 调度视图本身不受影响：三条租约都还在，只脱敏。
	if snap.Sched == nil || len(snap.Sched.Leases) != 3 {
		t.Fatalf("调度视图租约数错误: %+v", snap.Sched)
	}
	if snap.Sched.MaxLocalCLI != 3 {
		t.Fatalf("调度视图 max_local_cli = %d，应为 3", snap.Sched.MaxLocalCLI)
	}
}
