package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/router"
)

// pinCandidates 是“显式钉住一个后端”的真实入口。旧实现先探全部后端再过滤；
// 这里用计数后端锁住修复后的行为：Only 之外的后端一次都不该被探活。
func TestPinCandidatesProbesOnlyPinned(t *testing.T) {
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

	cfg := map[string]any{"backends": []map[string]any{
		{"name": "pinned", "url": pinned.URL, "priority": 10, "session": true},
		{"name": "other", "url": other.URL, "priority": 20, "session": true},
	}}
	raw, _ := json.Marshal(cfg)
	path := filepath.Join(t.TempDir(), "backends.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := router.Load(path)
	if err != nil {
		t.Fatalf("router.Load: %v", err)
	}
	t.Setenv("BRIDGE_PLACEMENT_WAIT", "1")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	got := pinCandidates(rt, ctx, "pinned", testLogger(t))
	if len(got) != 1 || got[0].Name != "pinned" {
		t.Fatalf("pinCandidates = %v, want [pinned]", got)
	}
	if n := otherHits.Load(); n != 0 {
		t.Fatalf("未被钉住的后端被探活 %d 次，want 0", n)
	}
	if n := pinnedHits.Load(); n == 0 {
		t.Fatal("被钉住的后端没有被探活")
	}
}
