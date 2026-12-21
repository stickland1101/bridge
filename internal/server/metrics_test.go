package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stickland1101/bridge/internal/metrics"
)

// /metrics 是免签只读端点：验证 JSON 形状、GET-only，
// 以及 /v1/health 访问会计入 relay_health_checks。
func TestMetricsEndpoint(t *testing.T) {
	before := metrics.Default.Snapshot().RelayHealthChecks
	srv := New(Config{Token: "0123456789abcdef0123456789abcdef", MaxJobs: 2})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// /v1/health 应免签可达，且计入探活次数。
	resp, err := http.Get(ts.URL + "/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health 状态码=%d，应为 200（免签）", resp.StatusCode)
	}
	if got := metrics.Default.Snapshot().RelayHealthChecks; got != before+1 {
		t.Fatalf("health 访问后 relay_health_checks=%d，应为 %d", got, before+1)
	}

	// /metrics 应返回计数器快照。
	resp, err = http.Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("metrics 状态码=%d，应为 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("metrics Content-Type=%q，应为 application/json", ct)
	}
	var m map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatalf("metrics 不是合法 JSON: %v", err)
	}
	for _, k := range []string{"sessions_current", "sessions_total", "reaps_queued",
		"reaps_zombie", "reaps_remote_idle", "relay_health_checks",
		"name", "uptime_s", "sessions", "max_sessions", "memory"} {
		if _, ok := m[k]; !ok {
			t.Errorf("metrics 缺字段 %q: %v", k, m)
		}
	}
	mem, ok := m["memory"].(map[string]any)
	if !ok {
		t.Fatalf("metrics.memory 不是对象: %v", m["memory"])
	}
	for _, k := range []string{"rss_mb", "heap_alloc_bytes", "gomemlimit_bytes",
		"gogc_percent", "cgroup_readable", "cgroup_current_mb",
		"cgroup_working_mb", "cgroup_high_mb", "cgroup_max_mb"} {
		if _, ok := mem[k]; !ok {
			t.Errorf("metrics.memory 缺字段 %q: %v", k, mem)
		}
	}
	if _, ok := mem["cgroup_path"]; ok {
		t.Errorf("metrics.memory 不应输出 cgroup_path: %v", mem)
	}
	if m["relay_health_checks"].(float64) < 1 {
		t.Errorf("relay_health_checks 应 >= 1: %v", m)
	}

	// 非 GET 应 405。
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/metrics", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /metrics 状态码=%d，应为 405", resp.StatusCode)
	}
}
