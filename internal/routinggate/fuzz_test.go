package routinggate

import "testing"

// FuzzJudge: 畸形证据不得 panic，rc 只在 {0,1,2,3}。
func FuzzJudge(f *testing.F) {
	f.Add("8.221.108.244", int64(1), "shadow", 20)
	f.Add("", int64(-1), "x", -5)
	f.Fuzz(func(t *testing.T, host string, ts int64, mode string, rows int) {
		rc, _ := Judge(Evidence{SourceHost: host, ExportedAtMs: ts, RoutingMode: mode, RoutingDecisionRows: rows}, ts+1000)
		if rc < 0 || rc > 3 {
			t.Fatalf("rc out of range %d", rc)
		}
	})
}
