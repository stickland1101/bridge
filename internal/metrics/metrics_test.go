package metrics

import (
	"encoding/json"
	"sync"
	"testing"
)

func TestRegistryCounts(t *testing.T) {
	r := New()
	r.SessionStarted()
	r.SessionStarted()
	r.SessionEnded()
	r.Reap(ReasonQueued)
	r.Reap(ReasonZombie)
	r.Reap(ReasonRemoteIdle)
	r.Reap(ReasonRemoteIdle)
	r.RelayHealthCheck()
	r.RelayHealthCheck()
	r.RelayHealthCheck()
	s := r.Snapshot()
	if s.SessionsCurrent != 1 || s.SessionsTotal != 2 {
		t.Errorf("会话计数不对: %+v", s)
	}
	if s.ReapsQueued != 1 || s.ReapsZombie != 1 || s.ReapsRemoteIdle != 2 {
		t.Errorf("回收分桶不对: %+v", s)
	}
	if s.RelayHealthChecks != 3 {
		t.Errorf("健康检查计数不对: %+v", s)
	}
}

func TestReapUnknownReasonIgnored(t *testing.T) {
	r := New()
	r.Reap("bogus")
	if s := r.Snapshot(); s.ReapsQueued != 0 || s.ReapsZombie != 0 || s.ReapsRemoteIdle != 0 {
		t.Errorf("未知原因不应计入任何桶: %+v", s)
	}
}

func TestSnapshotJSONKeys(t *testing.T) {
	r := New()
	r.SessionStarted()
	b, err := json.Marshal(r.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"sessions_current", "sessions_total", "reaps_queued",
		"reaps_zombie", "reaps_remote_idle", "relay_health_checks"} {
		if _, ok := m[k]; !ok {
			t.Errorf("JSON 缺字段 %q: %s", k, b)
		}
	}
}

func TestConcurrentSafety(t *testing.T) {
	r := New()
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				r.SessionStarted()
				r.SessionEnded()
				r.Reap(ReasonQueued)
				r.RelayHealthCheck()
			}
		}()
	}
	wg.Wait()
	s := r.Snapshot()
	if s.SessionsCurrent != 0 || s.SessionsTotal != 10000 ||
		s.ReapsQueued != 10000 || s.RelayHealthChecks != 10000 {
		t.Errorf("并发计数不对: %+v", s)
	}
}
