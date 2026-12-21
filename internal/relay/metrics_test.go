package relay

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestRelayMetricsEndpoint(t *testing.T) {
	f := newFixture(t, Config{})
	resp, err := f.client().Get(f.httpURL + "/metrics")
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
	if m["name"] != "relay" {
		t.Errorf("name=%v, want relay", m["name"])
	}
	for _, k := range []string{"uptime_s", "agents", "enabled", "memory"} {
		if _, ok := m[k]; !ok {
			t.Errorf("relay metrics 缺字段 %q: %v", k, m)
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
			t.Errorf("relay metrics.memory 缺字段 %q: %v", k, mem)
		}
	}
	if _, ok := mem["cgroup_path"]; ok {
		t.Errorf("relay metrics.memory 不应输出 cgroup_path: %v", mem)
	}

	req, _ := http.NewRequest(http.MethodPost, f.httpURL+"/metrics", nil)
	resp2, err := f.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /metrics 状态码=%d，应为 405", resp2.StatusCode)
	}
}
