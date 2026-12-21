package router

import (
	"context"
	"testing"
)

// A resident Windows executor reports C:\... roots. The adapter spelling that
// reaches the router is still the control-plane Linux one (/work/...), so the
// allowed-roots check must compare in the executor's path shape instead of
// resolving C:\work as a relative path on Linux (which filtered the only
// Windows candidate out before preflight ever selected it).
func TestWindowsBackendAdapterPathFits(t *testing.T) {
	srv := fakeHealth(t, map[string]any{
		"ok": true, "active": 0, "max_jobs": 4,
		"sessions": 0, "max_sessions": 4, "session": true,
		"os": "windows", "child_home": `C:\work\.home`,
	})
	rt := loadRouter(t, map[string]any{
		"backends": []map[string]any{{
			"name": "unicom", "url": srv.URL, "priority": 100,
			"session": true, "exec": true,
		}},
		"health_ttl_s": 30,
		"allowed_roots": map[string][]string{
			"unicom": {`C:\work`},
		},
	})

	got := names(rt.CandidatesFor(context.Background(), Request{
		NeedSession: true, AdapterPath: "/work/pi-acp-pkg.cjs",
	}))
	if len(got) != 1 || got[0] != "unicom" {
		t.Fatalf("Windows backend with C:\\work root should accept /work adapter, got %v", got)
	}
}
