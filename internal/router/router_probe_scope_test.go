package router

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
)

// 显式钉住一个后端时，不能为了“过滤”先把其它后端都探一遍。
// 失败探测一次判定是 HealthDebounce 次请求；等待循环每秒一轮，
// 放大后就是探活风暴（STREAM-DROP RST 的候选来源之一）。
func TestOnlyScopesHealthProbes(t *testing.T) {
	var pinnedHits, otherHits atomic.Int64
	pinned := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pinnedHits.Add(1)
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "sessions": 0, "max_sessions": 4, "session": true})
	}))
	defer pinned.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherHits.Add(1)
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer other.Close()

	cfg := Config{
		HealthTTLS: 30, HealthDebounce: 1, HealthDebounceIntervalMS: 1,
		Backends: []client.Backend{
			{Name: "pinned", URL: pinned.URL, Priority: 10, Session: true},
			{Name: "other", URL: other.URL, Priority: 20, Session: true},
		},
	}
	rt := &Router{cfg: cfg, cache: map[string]cached{}}
	ctx := context.Background()
	req := Request{NeedSession: true, Only: []string{"pinned"}}

	if got := names(rt.CandidatesFor(ctx, req)); len(got) != 1 || got[0] != "pinned" {
		t.Fatalf("CandidatesFor(Only=pinned) = %v", got)
	}
	if got := names(rt.QueuedCandidatesFor(ctx, req)); len(got) != 0 {
		t.Fatalf("QueuedCandidatesFor(Only=pinned) = %v（pinned 未饱和）", got)
	}
	if n := otherHits.Load(); n != 0 {
		t.Fatalf("Only 之外的后端被探活 %d 次，want 0", n)
	}
	if n := pinnedHits.Load(); n == 0 {
		t.Fatal("pinned 后端没有被探活")
	}

	// 不设 Only 时语义不变：另一个后端仍会被探（这里故意是失败后端）。
	if got := names(rt.CandidatesFor(ctx, Request{NeedSession: true})); len(got) != 1 || got[0] != "pinned" {
		t.Fatalf("CandidatesFor(all) = %v", got)
	}
	if n := otherHits.Load(); n == 0 {
		t.Fatal("不设 Only 时其它后端应参与探活")
	}
}
