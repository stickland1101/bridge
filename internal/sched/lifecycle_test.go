package sched

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSchedLifecycleDrainLogs(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	var lines []string
	m.Lifecyclef = func(l LifecycleLog) { lines = append(lines, l.LogLine()) }
	if err := m.ColabDrain("prized", time.Minute, "offboard"); err != nil {
		t.Fatal(err)
	}
	if err := m.ColabResume("prized"); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 {
		t.Fatalf("应 2 条生命周期行: %v", lines)
	}
	for _, line := range lines {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("非 JSON 行 %q: %v", line, err)
		}
		for _, k := range []string{"ts", "level", "provider", "backend", "kind", "event", "msg"} {
			if _, ok := row[k]; !ok {
				t.Fatalf("缺字段 %s: %v", k, row)
			}
		}
		if row["event"] != "drain" || row["backend"] != "prized" || row["kind"] != "resident" {
			t.Fatalf("行不对: %v", row)
		}
		// ts 为 Unix 秒 int64（JSON number），与 executor/relay 同形（Item 6）。
		if ts, ok := row["ts"].(float64); !ok || ts <= 0 {
			t.Fatalf("ts 应为正数 Unix 秒（number）: %v (%T)", row["ts"], row["ts"])
		}
	}
	if !strings.Contains(lines[0], "drain set") || !strings.Contains(lines[1], "drain cleared") {
		t.Fatalf("排空/恢复语义行: %v", lines)
	}
}

func TestSchedLifecycleKindLeased(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	// 把活跃租约写进 BRIDGE_COLAB_LEASE 指向的文件，再 reload（与生产同路径）。
	path := os.Getenv("BRIDGE_COLAB_LEASE")
	doc := `{"version":1,"leases":[{"backend":"kb","id":"l1","status":"active","expires_at":` +
		strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10) + `,"updated":1}]}`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	m.Colab.reload()
	var got *LifecycleLog
	m.Lifecyclef = func(l LifecycleLog) { cp := l; got = &cp }
	if err := m.ColabDrain("kb", time.Minute, "test"); err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Kind != "leased" || got.Event != "drain" {
		t.Fatalf("有租约后代应报 leased: %+v", got)
	}
}
