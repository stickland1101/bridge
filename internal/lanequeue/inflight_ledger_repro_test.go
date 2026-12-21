package lanequeue

// 6240 §7.1/§7.2 的可回归复现（验收先行）：
//   - inflight 预留必须只在「health 还没反映这笔派发」的窗口里计数：
//     票据终结（complete/expire/cancel/failed）后立即释放，health 已反映
//     的会话不再被预留重复扣减（不双扣），health 没反映时预留仍然挡住
//     超派（不超派）。
//   - unknown 不是终态：保留预留到 TTL，宁可少派也不盲目释放。
//
// 这里用真实的 router 健康探测 + 真实的 sched.ColabRuntimeState 预留文件，
// 只把执行端换成脚本化的 fake /v1/health 与 fake dispatcher，所以断言的是
// 生产代码路径，而不是测试自带的计数模型。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
)

// scriptedHealth 是假执行端的 /v1/health：sessions/free 由测试控制，
// reflect=true 时每次 dispatch 请求都会让 sessions+1（模拟 health 立刻
// 反映了新会话）；reflect=false 时快照不变（模拟 health 还没反映）。
type scriptedHealth struct {
	mu       sync.Mutex
	sessions int64
	max      int
	reflect  bool
}

func (h *scriptedHealth) addSession() {
	h.mu.Lock()
	h.sessions++
	h.mu.Unlock()
}

func (h *scriptedHealth) setSessions(n int64) {
	h.mu.Lock()
	h.sessions = n
	h.mu.Unlock()
}

func (h *scriptedHealth) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/health" {
		http.NotFound(w, r)
		return
	}
	h.mu.Lock()
	sessions, max := h.sessions, h.max
	h.mu.Unlock()
	free := int64(max) - sessions
	if free < 0 {
		free = 0
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok": true, "name": "fake-exec", "session": true,
		"sessions": sessions, "max_sessions": max, "free_sessions": free,
		"active": 0, "queued": 0, "max_jobs": max, "host": "fake-local-not-prod",
	})
}

func startScriptedHealth(t *testing.T, h *scriptedHealth) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(h.handle))
	t.Cleanup(srv.Close)
	return srv
}

// testRouter 用临时 backends.json 构造真实 router（健康探测走 httptest）。
func testRouter(t *testing.T, url string) *router.Router {
	t.Helper()
	cfg := map[string]any{
		"backends": []map[string]any{{
			"name": "colab-a", "url": url, "priority": 10,
			"session": true, "exec": true,
		}},
		"health_ttl_s": 30,
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "backends.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := router.Load(p)
	if err != nil {
		t.Fatalf("router.Load: %v", err)
	}
	return rt
}

// lifecycleDispatcher 记录每次 dispatch；onDispatch 在返回前调用（用于让
// 假 health 立刻反映新会话）。
type lifecycleDispatcher struct {
	mu         sync.Mutex
	reqs       []Request
	err        error
	onDispatch func(Request)
}

func (d *lifecycleDispatcher) Dispatch(ctx context.Context, req Request) (Result, error) {
	d.mu.Lock()
	d.reqs = append(d.reqs, req)
	err, hook := d.err, d.onDispatch
	d.mu.Unlock()
	if hook != nil {
		hook(req)
	}
	if err != nil {
		return Result{}, err
	}
	return Result{ExternalID: "ext-" + req.DispatchID, Detail: "fake accepted"}, nil
}

func (d *lifecycleDispatcher) dispatchedIDs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0, len(d.reqs))
	for _, r := range d.reqs {
		out = append(out, r.DispatchID)
	}
	return out
}

func containsID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func newInflightEnv(t *testing.T, health *scriptedHealth) (*Store, *Engine, *lifecycleDispatcher, *sched.ColabRuntimeState, *time.Time) {
	t.Helper()
	s, nowPtr := testStore(t, 2)
	srv := startScriptedHealth(t, health)
	rt := testRouter(t, srv.URL)
	colab := &sched.ColabRuntimeState{LeasePath: filepath.Join(t.TempDir(), "colab-lease.json")}
	capacity := &RouterCapacity{Router: rt, Inflight: colab, Now: func() time.Time { return *nowPtr }}
	disp := &lifecycleDispatcher{}
	eng := &Engine{
		Store: s, Dispatcher: disp, Capacity: capacity, MaxBatch: 10,
		Now: func() time.Time { return *nowPtr },
	}
	return s, eng, disp, colab, nowPtr
}

func mustTick(t *testing.T, eng *Engine) TickResult {
	t.Helper()
	res, err := eng.Tick(context.Background())
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	return res
}

// 时序 1：health 一直不反映（静态 free_sessions=2）。complete A 之后必须
// 立即补位 C，但 B 还活着时不能同轮把 D 也派出去（不超派）。
//
// 改前失败原文：dispatched=[] free_slots=0 attempted=0（A/B 的 60s 预留
// 都没释放，补位被卡到 TTL 过期）。
func TestInflightReleasedOnCompleteStaticHealth(t *testing.T) {
	health := &scriptedHealth{max: 2}
	s, eng, disp, _, nowPtr := newInflightEnv(t, health)
	ctx := context.Background()

	enqueueTest(t, s, "d-a", 1)
	enqueueTest(t, s, "d-b", 2)
	if res := mustTick(t, eng); len(res.Dispatched) != 2 {
		t.Fatalf("首轮应派 A/B：dispatched=%d errors=%v", len(res.Dispatched), res.Errors)
	}
	// 固定时钟下 enqueued_at 会打平，按 ticket_id 排序不确定；推进 1ms
	// 让 C 先于 D 入队（与 6240 冒烟的 FIFO 顺序一致）。
	enqueueTest(t, s, "d-c", 0)
	*nowPtr = nowPtr.Add(time.Millisecond)
	enqueueTest(t, s, "d-d", 0)
	if _, err := s.Complete(ctx, "d-a", "done A"); err != nil {
		t.Fatalf("Complete A: %v", err)
	}
	res := mustTick(t, eng)
	got := disp.dispatchedIDs()
	if !containsID(got, "d-c") {
		t.Fatalf("complete A 后应立即补位 C：dispatched=%v free_slots=%d attempted=%d errors=%v",
			got, res.FreeSlots, res.Attempted, res.Errors)
	}
	if containsID(got, "d-d") {
		t.Fatalf("只有 1 个空位时不应同轮超派 D：dispatched=%v", got)
	}
}

// 时序 2：health 已经反映活跃会话（派 A/B 后 free=0，complete A 后 free=1）。
// complete A 后必须能派 C，且 B 的预留不能和 health 里的活跃会话重复扣减
// （不双扣），派了 C 之后 health 满员，D 不得同轮被派（不超派）。
//
// 改前失败原文：free_slots=0 attempted=0（A 未释放 2 笔预留 - health 1 = -1）。
func TestInflightNoDoubleDeductionWhenHealthReflects(t *testing.T) {
	health := &scriptedHealth{max: 2, reflect: true}
	s, eng, disp, _, nowPtr := newInflightEnv(t, health)
	ctx := context.Background()
	disp.onDispatch = func(Request) { health.addSession() }

	enqueueTest(t, s, "d-a", 1)
	enqueueTest(t, s, "d-b", 2)
	if res := mustTick(t, eng); len(res.Dispatched) != 2 {
		t.Fatalf("首轮应派 A/B：dispatched=%d errors=%v", len(res.Dispatched), res.Errors)
	}
	// 固定时钟下 enqueued_at 会打平，按 ticket_id 排序不确定；推进 1ms
	// 让 C 先于 D 入队（与 6240 冒烟的 FIFO 顺序一致）。
	enqueueTest(t, s, "d-c", 0)
	*nowPtr = nowPtr.Add(time.Millisecond)
	enqueueTest(t, s, "d-d", 0)
	if _, err := s.Complete(ctx, "d-a", "done A"); err != nil {
		t.Fatalf("Complete A: %v", err)
	}
	health.setSessions(1) // 会话真的结束了一条，health 回到 1
	res := mustTick(t, eng)
	got := disp.dispatchedIDs()
	if !containsID(got, "d-c") {
		t.Fatalf("health 已反映且 complete A 后应补位 C：dispatched=%v free_slots=%d attempted=%d errors=%v",
			got, res.FreeSlots, res.Attempted, res.Errors)
	}
	if containsID(got, "d-d") {
		t.Fatalf("health 满员时不应超派 D：dispatched=%v", got)
	}
}

// unknown 不是终态：预留保留到 TTL 兜底，不能假释放造成超派。
func TestInflightKeptForUnknownUntilTTL(t *testing.T) {
	health := &scriptedHealth{max: 2}
	s, eng, _, colab, nowPtr := newInflightEnv(t, health)
	ctx := context.Background()
	disp := &lifecycleDispatcher{err: fmt.Errorf("%w: endpoint timeout", ErrDispatchUnknown)}
	eng.Dispatcher = disp

	enqueueTest(t, s, "d-u", 1)
	mustTick(t, eng)
	if got := colab.InflightCounts(*nowPtr)["colab-a"]; got != 1 {
		t.Fatalf("unknown 票的预留应保留到 TTL，实际 counts=%d", got)
	}
	tk, err := s.Get(ctx, "d-u")
	if err != nil {
		t.Fatal(err)
	}
	if tk.State != StateUnknown {
		t.Fatalf("unknown 票状态应诚实记为 unknown，实际 %s", tk.State)
	}
	*nowPtr = nowPtr.Add(DefaultInflightTTL + time.Second)
	if got := colab.InflightCounts(*nowPtr)["colab-a"]; got != 0 {
		t.Fatalf("TTL 后预留应过期，实际 counts=%d", got)
	}
	// TTL 只释放预留，不能自动重发 unknown 票。
	mustTick(t, eng)
	if got := disp.dispatchedIDs(); len(got) != 1 {
		t.Fatalf("unknown 票不应自动重发，实际 dispatched=%v", got)
	}
}
