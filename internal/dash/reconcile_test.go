package dash

// DASH-IDENTITY-A/B 对账语义：保留集只认「当前可信」的来源。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRegistrySourcesIgnoreStaleRelay(t *testing.T) {
	dir := t.TempDir()
	polDir := filepath.Join(dir, "executors")
	writePolicy(t, polDir, "edge", `{"name":"edge","kind":"resident"}`)
	exPath := filepath.Join(dir, "executors.json")
	writeFile(t, exPath, `{"version":1,"executors":{
		"edge":{"backend_url":"http://127.0.0.1:19001"},
		"only-in-stale-relay":{"backend_url":"http://127.0.0.1:19002"}}}`)

	cfg := Config{
		History:           5,
		ExecutorsPath:     exPath,
		ExecutorPolicyDir: polDir,
		RelayControlPath:  filepath.Join(dir, "relay-control.json"),
		RelayStatusPath:   filepath.Join(dir, "relay-status.json"),
	}
	c := New(loadRouter(t, `{"name":"edge","url":"http://127.0.0.1:19001"}`), cfg)

	// relay 上报已过期（12-09 的旧文件）：其成员不能算「还在」，否则残留条目
	// 永远删不掉——这正是 prized 活下来的原因。
	stale := &RelayState{
		Reported: true, Stale: true,
		Groups: []RelayGroup{{ID: "18882", Members: []string{"only-in-stale-relay"}}},
	}
	st := c.reconcileState(stale, time.Now())
	if st == nil || len(st.Pruned) != 1 || st.Pruned[0].Name != "only-in-stale-relay" {
		t.Fatalf("过期 relay 的成员不应保护摘要条目：%+v", st)
	}

	// 新鲜的 relay 上报里还有它：保留。
	fresh := &RelayState{
		Reported: true, Stale: false,
		Groups: []RelayGroup{{ID: "18882", Members: []string{"only-in-stale-relay"}}},
	}
	writeFile(t, exPath, `{"version":1,"executors":{
		"only-in-stale-relay":{"backend_url":"http://127.0.0.1:19002"}}}`)
	st = c.reconcileState(fresh, time.Now())
	if st == nil || len(st.Pruned) != 0 {
		t.Fatalf("新鲜 relay 上报的成员应保留：%+v", st)
	}
	raw, err := os.ReadFile(exPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "only-in-stale-relay") {
		t.Fatalf("有效条目被误删：%s", raw)
	}
}
