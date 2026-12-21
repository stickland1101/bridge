package router

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

// fakeHealth 起一个只回答 /v1/health 的假执行端。
func fakeHealth(t *testing.T, fields map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(fields)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func loadRouter(t *testing.T, cfg map[string]any) *Router {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "backends.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

// 会话满但任务空闲时：会话请求必须被排除，一次性 exec 仍可用。
// 旧逻辑两者共用 active/max_jobs，会把空闲任务槽一起判死。
func TestSessionCapacityIsSeparateFromJobs(t *testing.T) {
	srv := fakeHealth(t, map[string]any{
		"ok": true, "active": 0, "max_jobs": 4,
		"sessions": 4, "max_sessions": 4, "session": true,
	})
	rt := loadRouter(t, map[string]any{
		"backends": []map[string]any{{
			"name": "b", "url": srv.URL, "priority": 10,
			"session": true, "exec": true, "max_concurrent": 4,
		}},
		"health_ttl_s": 30,
	})
	ctx := context.Background()

	if got := rt.Candidates(ctx, true); len(got) != 0 {
		t.Fatalf("会话已饱和仍被选中: %+v", got)
	}
	if got := rt.Candidates(ctx, false); len(got) != 1 {
		t.Fatalf("任务槽空闲却没被选中: %+v", got)
	}
}

// 会话空闲时应重新可选（回归：饱和重探必须用会话口径）。
func TestSessionAvailableWhenUnderCap(t *testing.T) {
	srv := fakeHealth(t, map[string]any{
		"ok": true, "active": 0, "max_jobs": 4,
		"sessions": 1, "max_sessions": 4, "session": true,
	})
	rt := loadRouter(t, map[string]any{
		"backends": []map[string]any{{
			"name": "b", "url": srv.URL, "priority": 10,
			"session": true, "exec": true,
		}},
	})
	if got := rt.Candidates(context.Background(), true); len(got) != 1 {
		t.Fatalf("未满的会话后端被排除: %+v", got)
	}
}

// 旧版执行端不报 sessions/max_sessions，行为必须与升级前一致。
func TestLegacyBackendFallsBackToJobCapacity(t *testing.T) {
	srv := fakeHealth(t, map[string]any{
		"ok": true, "active": 4, "max_jobs": 4, "session": true,
	})
	rt := loadRouter(t, map[string]any{
		"backends": []map[string]any{{
			"name": "old", "url": srv.URL, "priority": 10,
			"session": true, "exec": true,
		}},
	})
	ctx := context.Background()
	if got := rt.Candidates(ctx, true); len(got) != 0 {
		t.Fatalf("旧后端饱和仍被选中: %+v", got)
	}
	if _, _, err := rt.Pick(ctx, false); err == nil {
		t.Fatal("旧后端饱和时 Pick 应报错")
	}
}

// 还有容量时必须选中（防止上面的过滤把好后端也挡掉）。
func TestPickReturnsHealthyBackend(t *testing.T) {
	srv := fakeHealth(t, map[string]any{
		"ok": true, "active": 0, "max_jobs": 2, "sessions": 0, "max_sessions": 2,
	})
	rt := loadRouter(t, map[string]any{
		"backends": []map[string]any{{
			"name": "b", "url": srv.URL, "priority": 10, "session": true, "exec": true,
		}},
	})
	b, _, err := rt.Pick(context.Background(), true)
	if err != nil {
		t.Fatalf("Pick 失败: %v", err)
	}
	if b.Name != "b" {
		t.Fatalf("选错后端: %s", b.Name)
	}
	if b.URL != srv.URL {
		t.Fatalf("后端 URL 丢失: %s", b.URL)
	}
}

// 健康但饱和的后端：Candidates 排除（不压给它），QueuedCandidates 给出（去排队）；
// 不健康的后端两边都不给（排也排不到）。
func TestQueuedCandidatesOnlyHealthySaturated(t *testing.T) {
	free := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "sessions": 0, "max_sessions": 1, "session": true})
	}))
	defer free.Close()
	busy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "sessions": 1, "max_sessions": 1, "session": true})
	}))
	defer busy.Close()
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no executor", http.StatusServiceUnavailable)
	}))
	defer dead.Close()

	cfg := Config{HealthTTLS: 30, Backends: []client.Backend{
		{Name: "free", URL: free.URL, Priority: 30, Session: true},
		{Name: "busy", URL: busy.URL, Priority: 20, Session: true},
		{Name: "dead", URL: dead.URL, Priority: 10, Session: true},
		{Name: "other", Local: true, Session: true},
	}}
	rt := &Router{cfg: cfg, cache: map[string]cached{}}
	ctx := context.Background()

	if got := names(rt.Candidates(ctx, true)); strings.Join(got, ",") != "free,other" {
		t.Fatalf("Candidates = %v", got)
	}
	if got := names(rt.QueuedCandidates(ctx, true)); strings.Join(got, ",") != "busy" {
		t.Fatalf("QueuedCandidates = %v（只应给出健康但饱和的远端）", got)
	}
	// 非会话请求看 jobs 口径：两个服务端都没报 jobs，饱和判定为 false。
	if got := names(rt.QueuedCandidates(ctx, false)); len(got) != 0 {
		t.Fatalf("needSession=false 时 QueuedCandidates = %v", got)
	}
}

func names(bs []client.Backend) []string {
	out := make([]string, len(bs))
	for i, b := range bs {
		out[i] = b.Name
	}
	return out
}

// 新执行端上报 cgroup 水位后：内存不够的后端不能选；EstMB=0 时保持旧顺序。
func TestCandidatesResourceFit(t *testing.T) {
	tight := fakeHealth(t, map[string]any{
		"ok": true, "session": true, "sessions": 0, "max_sessions": 6,
		"mem_total_mb": 1024, "mem_max_mb": 1024, "mem_working_mb": 900,
		"mem_avail_mb": 2600, "load1": 0.1, "cpu": 2,
	})
	roomy := fakeHealth(t, map[string]any{
		"ok": true, "session": true, "sessions": 0, "max_sessions": 6,
		"mem_total_mb": 2400, "mem_max_mb": 2400, "mem_working_mb": 500,
		"mem_avail_mb": 2600, "load1": 0.1, "cpu": 2,
	})
	cfg := Config{HealthTTLS: 30, Backends: []client.Backend{
		{Name: "tight", URL: tight.URL, Priority: 100, Session: true},
		{Name: "roomy", URL: roomy.URL, Priority: 10, Session: true},
	}}
	rt := &Router{cfg: cfg, cache: map[string]cached{}}
	ctx := context.Background()

	// 不看资源时还是优先级顺序（严格向后兼容）。
	if got := names(rt.CandidatesFor(ctx, Request{NeedSession: true})); strings.Join(got, ",") != "tight,roomy" {
		t.Fatalf("EstMB=0 顺序 = %v", got)
	}
	// 300MB 的会话：tight 只有 124MB 余量，必须跳过。
	if got := names(rt.CandidatesFor(ctx, Request{NeedSession: true, EstMB: 300})); strings.Join(got, ",") != "roomy" {
		t.Fatalf("EstMB=300 = %v", got)
	}
}

// 两个都能接时，余量更大的排前面。
func TestCandidatesResourceScoring(t *testing.T) {
	a := fakeHealth(t, map[string]any{
		"ok": true, "session": true, "sessions": 0, "max_sessions": 6,
		"mem_total_mb": 3000, "mem_max_mb": 3000, "mem_working_mb": 500,
		"mem_avail_mb": 2600, "load1": 0.1, "cpu": 2,
	})
	b := fakeHealth(t, map[string]any{
		"ok": true, "session": true, "sessions": 0, "max_sessions": 6,
		"mem_total_mb": 3000, "mem_max_mb": 3000, "mem_working_mb": 1200,
		"mem_avail_mb": 2600, "load1": 0.1, "cpu": 2,
	})
	cfg := Config{HealthTTLS: 30, Backends: []client.Backend{
		{Name: "lowprior", URL: a.URL, Priority: 1, Session: true},
		{Name: "highprior", URL: b.URL, Priority: 100, Session: true},
	}}
	rt := &Router{cfg: cfg, cache: map[string]cached{}}
	got := names(rt.CandidatesFor(context.Background(), Request{NeedSession: true, EstMB: 300}))
	if strings.Join(got, ",") != "lowprior,highprior" {
		t.Fatalf("应按余量排序，got=%v", got)
	}
}

// 旧执行端没有资源字段：EstMB 不应误伤。
func TestLegacyBackendIgnoresEstMB(t *testing.T) {
	srv := fakeHealth(t, map[string]any{"ok": true, "session": true, "sessions": 0, "max_sessions": 4})
	rt := loadRouter(t, map[string]any{
		"backends": []map[string]any{{
			"name": "old", "url": srv.URL, "priority": 10, "session": true, "exec": true,
		}},
	})
	if got := rt.CandidatesFor(context.Background(), Request{NeedSession: true, EstMB: 9999}); len(got) != 1 {
		t.Fatalf("旧后端不该被 EstMB 过滤: %+v", got)
	}
}

// token_file 路径回退：容器化后配置里的宿主绝对路径失效，应回退到
// 配置文件同目录下的同名文件（即挂载进容器的密钥），避免 HMAC 401。
func TestResolveTokenFileFallbackToConfigDir(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "backends.json")
	// 模拟容器内：配置在 /tmp/x/backends.json，密钥同目录，但配置里写的是宿主绝对路径。
	tokenPath := filepath.Join(dir, "ecs.token")
	if err := os.WriteFile(tokenPath, []byte("0123456789abcdef0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	hostAbs := filepath.Join(dir, "nonexistent-host", "ecs.token")
	got := resolveTokenFile(cfgPath, hostAbs)
	if got != tokenPath {
		t.Fatalf("期望回退到配置同目录 %s，得到 %s", tokenPath, got)
	}
	// 原路径可用时必须原样返回（宿主行为不变）。
	real := resolveTokenFile(cfgPath, tokenPath)
	if real != tokenPath {
		t.Fatalf("原路径可用应原样返回，得到 %s", real)
	}
	// 两者都不存在时保持原路径，不改变既有降级行为。
	missing := "/no/such/dir/nope.token"
	if r := resolveTokenFile(cfgPath, missing); r != missing {
		t.Fatalf("都不可用应返回原路径，得到 %s", r)
	}
}

// Load 端到端：配置的 token_file 指向失效宿主绝对路径时，仍应从配置同目录读到密钥。
func TestLoadTokenFileFallback(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "backends.json")
	if err := os.WriteFile(filepath.Join(dir, "ecs.token"), []byte("abcdef0123456789abcdef0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := map[string]any{
		"backends": []map[string]any{{
			"name": "agent", "url": "http://127.0.0.1:19001", "priority": 10,
			"token_file": filepath.Join(dir, "nonexistent-host", "ecs.token"),
		}},
	}
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	toks := rt.Config().Backends[0].Token
	if toks != "abcdef0123456789abcdef0123456789" {
		t.Fatalf("应从配置同目录读到密钥，得到 %q", toks)
	}
}

// 健康探测必须并发：3 个后端若串行，shim 选路会被 3×4s 拖住。
// 这里让每个 handler 等到 3 个探测都进来才回包，串行实现会等到 ctx 超时。
func TestProbeAllIsConcurrent(t *testing.T) {
	var active int32
	var once sync.Once
	all := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n := atomic.AddInt32(&active, 1); n == 3 {
			once.Do(func() { close(all) })
		}
		defer atomic.AddInt32(&active, -1)
		select {
		case <-all:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "session": true, "sessions": 0, "max_sessions": 4, "max_jobs": 4,
		})
	}))
	defer srv.Close()

	cfg := Config{HealthTTLS: 30, Backends: []client.Backend{
		{Name: "a", URL: srv.URL, Priority: 30, Session: true},
		{Name: "b", URL: srv.URL, Priority: 20, Session: true},
		{Name: "c", URL: srv.URL, Priority: 10, Session: true},
	}}
	rt := &Router{cfg: cfg, cache: map[string]cached{}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if got := names(rt.Candidates(ctx, true)); strings.Join(got, ",") != "a,b,c" {
		t.Fatalf("并发探测未拿到全部健康后端: %v (ctx err=%v)", got, ctx.Err())
	}
}

// 同一后端重复探测必须复用 Transport，而不是每次 client.New。
func TestClientForReusesTransport(t *testing.T) {
	rt := &Router{cfg: Config{}, cache: map[string]cached{}}
	b := client.Backend{Name: "same", URL: "http://127.0.0.1:1"}
	c1 := rt.clientFor(b)
	c2 := rt.clientFor(b)
	if c1 != c2 {
		t.Fatal("同一后端每次探测都新建了 HTTP 客户端")
	}
	other := rt.clientFor(client.Backend{Name: "other", URL: "http://127.0.0.1:2"})
	if other == c1 {
		t.Fatal("不同后端复用了同一个 HTTP 客户端")
	}
}

// flakyHealth 起一个前 failTimes 次返回 500、之后返回 ok 的假执行端，
// 返回每次请求的计数（调用方用 atomic.LoadInt32 读）。
func flakyHealth(t *testing.T, failTimes int32) (*httptest.Server, *int32) {
	t.Helper()
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		if atomic.AddInt32(&n, 1) <= failTimes {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "session": true, "sessions": 0, "max_sessions": 4, "max_jobs": 4,
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func debounceRouter(t *testing.T, srv *httptest.Server, extra map[string]any) *Router {
	t.Helper()
	cfg := map[string]any{
		"backends": []map[string]any{{
			"name": "b", "url": srv.URL, "priority": 10,
			"session": true, "exec": true,
		}},
		"health_ttl_s":                30,
		"health_debounce_interval_ms": 1, // 测试里快进重试间隔
	}
	for k, v := range extra {
		cfg[k] = v
	}
	return loadRouter(t, cfg)
}

// 单次探测失败不应翻转：重探成功后后端仍可选，且只记一次告警。
func TestHealthDebounceSingleFailure(t *testing.T) {
	srv, hits := flakyHealth(t, 1)
	rt := debounceRouter(t, srv, nil)
	var warnings []string
	old := Logf
	Logf = func(format string, a ...any) { warnings = append(warnings, fmt.Sprintf(format, a...)) }
	t.Cleanup(func() { Logf = old })

	if got := rt.Candidates(context.Background(), true); len(got) != 1 {
		t.Fatalf("单次探测失败后后端被排除: %+v", got)
	}
	if n := atomic.LoadInt32(hits); n != 2 {
		t.Fatalf("单次失败应重探 1 次（共 2 次探测），实际 %d 次", n)
	}
	if len(warnings) != 1 {
		t.Fatalf("单次失败应记 1 次告警，实际 %d 次：%v", len(warnings), warnings)
	}
}

// 连续 N 次失败才判 unhealthy；阈值可配（health_debounce=2 时只探 2 次）。
func TestHealthDebounceConsecutiveFailures(t *testing.T) {
	srv, hits := flakyHealth(t, 1<<30) // 一直失败
	rt := debounceRouter(t, srv, nil)
	if got := rt.Candidates(context.Background(), true); len(got) != 0 {
		t.Fatalf("连续失败仍被选中: %+v", got)
	}
	if n := atomic.LoadInt32(hits); n != 3 {
		t.Fatalf("默认去抖应连续探测 3 次才判 unhealthy，实际 %d 次", n)
	}

	srv2, hits2 := flakyHealth(t, 1<<30)
	rt2 := debounceRouter(t, srv2, map[string]any{"health_debounce": 2})
	if got := rt2.Candidates(context.Background(), true); len(got) != 0 {
		t.Fatalf("health_debounce=2 时连续失败仍被选中: %+v", got)
	}
	if n := atomic.LoadInt32(hits2); n != 2 {
		t.Fatalf("health_debounce=2 应连续探测 2 次，实际 %d 次", n)
	}
}

// 恢复需连续 N 次 ok：前两次成功仍报 unhealthy，第 3 次才标回 healthy。
func TestHealthDebounceRecoveryNeedsConsecutiveOK(t *testing.T) {
	var fail int32 = 1 // 1=失败，0=成功
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if atomic.LoadInt32(&fail) == 1 {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "session": true, "sessions": 0, "max_sessions": 4, "max_jobs": 4,
		})
	}))
	t.Cleanup(srv.Close)
	rt := debounceRouter(t, srv, nil)
	ctx := context.Background()

	if got := rt.Candidates(ctx, true); len(got) != 0 {
		t.Fatalf("连续失败仍被选中: %+v", got)
	}
	atomic.StoreInt32(&fail, 0)
	for i := 1; i <= 2; i++ {
		if got := rt.Candidates(ctx, true); len(got) != 0 {
			t.Fatalf("恢复第 %d 次成功就被标回 healthy", i)
		}
	}
	if got := rt.Candidates(ctx, true); len(got) != 1 {
		t.Fatalf("连续 3 次成功仍未标回 healthy: %+v", got)
	}
}

// 执行端报 cgroup_readable=false 时，即使带 high/max 也不能拿假的 working
// 算余量——否则等于把"读不到"当成"满额余量"。
func TestCgroupHeadroomRespectsReadableFlag(t *testing.T) {
	no := false
	h := client.Health{
		MemHighMB: 1000, MemWorkingMB: 0, CgroupReadable: &no,
	}
	if got := cgroupHeadroom(h); got != 0 {
		t.Fatalf("cgroup_readable=false 时余量应为 0（无可用约束），得到 %d", got)
	}

	yes := true
	h.CgroupReadable = &yes
	if got := cgroupHeadroom(h); got != 1000 {
		t.Fatalf("可读时应为 1000-0=1000，得到 %d", got)
	}

	// 旧执行端不报 cgroup_readable（nil）：保持旧口径。
	h.CgroupReadable = nil
	if got := cgroupHeadroom(h); got != 1000 {
		t.Fatalf("nil 时应沿用旧口径 1000，得到 %d", got)
	}
}

// 报可读=false 的执行端不能被选去跑 300MB 会话（除非宿主内存够且有量）。
func TestCandidatesSkipUnknownCgroupOnlyByHost(t *testing.T) {
	srv := fakeHealth(t, map[string]any{
		"ok": true, "session": true, "sessions": 0, "max_sessions": 6,
		"mem_total_mb": 1024, "mem_high_mb": 1024, "mem_working_mb": 0,
		"cgroup_readable": false,
		// 宿主只剩 100MB：扣 reserve 512 后为负，不能接 300MB。
		"mem_avail_mb": 100, "load1": 0.1, "cpu": 2,
	})
	cfg := Config{HealthTTLS: 30, Backends: []client.Backend{
		{Name: "blinded", URL: srv.URL, Priority: 100, Session: true},
	}}
	rt := &Router{cfg: cfg, cache: map[string]cached{}}
	if got := names(rt.CandidatesFor(context.Background(), Request{NeedSession: true, EstMB: 300})); len(got) != 0 {
		t.Fatalf("宿主内存不够时不应选它，got=%v", got)
	}
	// 给足宿主内存：应当可接（cgroup 那道闸被跳过）。
	roomy := fakeHealth(t, map[string]any{
		"ok": true, "session": true, "sessions": 0, "max_sessions": 6,
		"mem_total_mb": 1024, "mem_high_mb": 1024, "mem_working_mb": 0,
		"cgroup_readable": false, "mem_avail_mb": 4000, "load1": 0.1, "cpu": 2,
	})
	cfg.Backends = []client.Backend{{Name: "roomy", URL: roomy.URL, Priority: 100, Session: true}}
	rt = &Router{cfg: cfg, cache: map[string]cached{}}
	if got := names(rt.CandidatesFor(context.Background(), Request{NeedSession: true, EstMB: 300})); len(got) != 1 {
		t.Fatalf("宿主内存充足时应可接，got=%v", got)
	}
}

// 0 字节/纯空白 backends.json 是冷启动的明确空态，不能报 JSON EOF。
func TestLoadConfigEmptyFileIsEmptyState(t *testing.T) {
	for _, raw := range []string{"", " \n\t\r\n"} {
		p := filepath.Join(t.TempDir(), "backends.json")
		if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(p)
		if err != nil {
			t.Fatalf("LoadConfig(%q) err = %v, want empty state", raw, err)
		}
		if len(cfg.Backends) != 0 {
			t.Fatalf("LoadConfig(%q) backends = %+v, want none", raw, cfg.Backends)
		}
		if cfg.HealthTTLS != 30 {
			t.Fatalf("LoadConfig(%q) 应补齐缺省值 HealthTTLS=30，得到 %d", raw, cfg.HealthTTLS)
		}
	}
}
