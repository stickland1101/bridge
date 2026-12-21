package dash

// 阶段 4 事件化推送 + 探活分级的端到端测试（走真实 Handler / 假后端）。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// getState 拉一次 /api/state，返回原始 body 和 rev。
func getState(t *testing.T, base string, rev int64) (string, int64) {
	t.Helper()
	u := base + "/api/state"
	if rev > 0 {
		u += "?rev=" + strconv.FormatInt(rev, 10)
	}
	resp, err := http.Get(u)
	if err != nil {
		t.Fatalf("GET %s: %v", u, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var head struct {
		Rev       int64 `json:"rev"`
		Unchanged bool  `json:"unchanged"`
	}
	_ = json.Unmarshal(body, &head)
	return string(body), head.Rev
}

// TestStateEndpointEventizedPush 验证 HTTP 层的“状态没变不推全量”。
func TestStateEndpointEventizedPush(t *testing.T) {
	f := newFakeBackend(t)
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":20}`)
	// 档位压到 10ms：本测试验的是事件化推送，不打算真等 5s 档。
	pol := DefaultProbeTierPolicy()
	pol.Intervals = map[ProbeTier]time.Duration{
		ProbeTierCritical: 10 * time.Millisecond,
		ProbeTierNormal:   10 * time.Millisecond,
		ProbeTierLow:      10 * time.Millisecond,
	}
	c := New(rt, Config{History: 10, ProbeTiers: &pol})
	c.Refresh(context.Background())
	srv := httptest.NewServer(c.Handler(""))
	defer srv.Close()

	// 1) 首屏（无 rev）：全量快照，带 history。
	full, rev := getState(t, srv.URL, 0)
	if rev <= 0 {
		t.Fatalf("全量快照必须带 rev>0，得到 %d", rev)
	}
	if !strings.Contains(full, `"history"`) {
		t.Fatalf("首屏应是全量快照（含 history）: %s", truncate(full))
	}
	if strings.Contains(full, `"unchanged":true`) {
		t.Fatal("首屏不应是增量")
	}

	// 2) 状态未变 + 带相同 rev：只回增量。
	hb, rev2 := getState(t, srv.URL, rev)
	if rev2 != rev {
		t.Fatalf("状态未变 rev 不应变化：%d → %d", rev, rev2)
	}
	if !strings.Contains(hb, `"unchanged":true`) {
		t.Fatalf("状态未变时应回增量: %s", truncate(hb))
	}
	if strings.Contains(hb, `"history"`) {
		t.Fatalf("增量不应带整份趋势数组: %s", truncate(hb))
	}
	if len(hb) >= len(full) {
		t.Fatalf("增量应显著小于全量：增量 %d 字节，全量 %d 字节", len(hb), len(full))
	}

	// 3) 后端状态变化：指纹变化 → rev 前进 → 下一次拉取回全量。
	f.healthy.Store(false)
	time.Sleep(20 * time.Millisecond)
	c.Refresh(context.Background())
	after, rev3 := getState(t, srv.URL, rev)
	if rev3 == rev {
		t.Fatal("后端下线后 rev 必须前进（状态变化要推全量）")
	}
	if strings.Contains(after, `"unchanged":true`) {
		t.Fatalf("rev 落后时必须回全量: %s", truncate(after))
	}
	if !strings.Contains(after, `"ok":false`) {
		t.Fatalf("全量里应看到后端离线: %s", truncate(after))
	}

	// 4) 计数口径可读：全量/增量次数都记上了。
	st := c.StatePushStats()
	if st.FullPushes < 2 || st.Heartbeats < 1 {
		t.Fatalf("推送计数异常: %+v", st)
	}
	if st.HeartbeatBytes >= st.FullBytes {
		t.Fatalf("增量总字节应远小于全量: %+v", st)
	}
	t.Logf("推送计数: full=%d(%d B) heartbeat=%d(%d B)", st.FullPushes, st.FullBytes, st.Heartbeats, st.HeartbeatBytes)
}

// TestProbeTierCutsLowPrioritySampling 验证低优先级后端在档位间隔内
// 不会重复打 sysinfo/procs（这是探活请求量下降的直接证据）。
func TestProbeTierCutsLowPrioritySampling(t *testing.T) {
	f := newFakeBackend(t)
	// priority 0 → 低档 30s；三连采都在 30s 内。
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":0}`)
	pol := DefaultProbeTierPolicy()
	c := New(rt, Config{History: 10, ProcsLimit: 4, ProbeTiers: &pol, ProviderStatusDir: filepath.Join(t.TempDir(), "provider-status")})
	for i := 0; i < 3; i++ {
		c.Refresh(context.Background())
	}
	if got := f.calls.Load(); got != 1 {
		t.Fatalf("低档后端 3 轮内 sysinfo 应只打 1 次，实际 %d 次", got)
	}
	if got := f.procCalls.Load(); got != 1 {
		t.Fatalf("低档后端 3 轮内 procs 应只打 1 次，实际 %d 次", got)
	}
	// 未到点的轮次仍要有画像（不能变成空卡片）。
	snap := c.Snapshot()
	if len(snap.Backends) != 1 {
		t.Fatalf("快照后端数=%d", len(snap.Backends))
	}
	if !snap.Backends[0].Sys.OK {
		t.Fatal("未到点轮次应回填上一轮画像，而不是空画像")
	}
	if snap.Backends[0].Fresh {
		t.Fatal("未到点轮次不应标记为 Fresh")
	}
	if len(snap.Backends[0].History) != 1 {
		t.Fatalf("趋势点数=%d，未到点轮次不应重复追加点位", len(snap.Backends[0].History))
	}

	// 关掉分级（nil）→ 恢复改动前的每轮全量采样。
	rt2 := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":0}`)
	c2 := New(rt2, Config{History: 10, ProcsLimit: 4})
	before := f.calls.Load()
	for i := 0; i < 2; i++ {
		c2.Refresh(context.Background())
	}
	if got := f.calls.Load() - before; got != 2 {
		t.Fatalf("未启用分级时每轮都应采样 sysinfo，2 轮实际 %d 次", got)
	}
}

// TestProbeStatsEndpoint 验证 /api/dash/probe-stats 字段。
func TestProbeStatsEndpoint(t *testing.T) {
	f := newFakeBackend(t)
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":20}`)
	pol := DefaultProbeTierPolicy()
	c := New(rt, Config{History: 10, ProbeTiers: &pol})
	c.Refresh(context.Background())
	srv := httptest.NewServer(c.Handler(""))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/dash/probe-stats")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		ProbeStats
		StatePushes StatePushStats `json:"state_pushes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	if !out.Enabled {
		t.Fatal("启用分级后 enabled 应为 true")
	}
	if out.IntervalsS["critical"] != 5 || out.IntervalsS["normal"] != 15 || out.IntervalsS["low"] != 30 {
		t.Fatalf("档位间隔不符: %+v", out.IntervalsS)
	}
	if out.Probes <= 0 || out.BaselineProbes <= 0 {
		t.Fatalf("计数未开始累计: %+v", out)
	}
	if out.Round < 1 {
		t.Fatalf("轮次计数=%d", out.Round)
	}
}

func truncate(s string) string {
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}
