package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/remotepath"
)

// Smoke for -backend auto with a synthetic resident Windows executor. The
// adapter arrives in control-plane spelling (/work/...); selection must keep
// the Windows backend and every wire path must be mapped to C:\work\...
func TestWindowsAutoTargetKeepsWindowsPaths(t *testing.T) {
	isolateColabState(t)
	t.Setenv("BRIDGE_EXECUTOR_DEAD", filepath.Join(t.TempDir(), "dead.json"))

	win := healthServer(t, client.Health{
		OK: true, Name: "unicom", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 4,
		MemTotalMB: 8000, MemAvailMB: 6000, Load1: 0.1, CPU: 4,
		OS: "windows", ChildHome: `C:\work\.home`,
	})
	cfg := map[string]any{
		"backends": []map[string]any{{
			"name": "unicom", "url": win.URL, "kind": "resident",
			"priority": 100, "session": true, "exec": true, "max_concurrent": 4,
		}},
		"health_ttl_s": 30,
		"allowed_roots": map[string][]string{
			"unicom": {`C:\work`},
		},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "backends.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rt := loadRouter(t, path)
	trace := "windows-auto-smoke"
	opts := preflight.Options{
		NeedSession: true, Agent: "pi", RemoteOnly: true,
		AdapterPath: "/work/pi-acp-pkg.cjs", ExecutorsDir: t.TempDir(),
	}
	targets, rejected := remoteTargets(rt, context.Background(), "auto", opts, false, trace)
	if len(targets) != 1 || targets[0].Backend.Name != "unicom" {
		t.Fatalf("targets=%v rejected=%s", namesOfTargets(targets), rejected)
	}
	h := targets[0].Health
	rules := rt.Config().PathMap

	cwd := remoteCwdForTarget(h, rules, trace, "/tmp")
	if !remotepath.IsWindowsAbs(cwd) || !strings.HasPrefix(strings.ToLower(cwd), `c:\work`) {
		t.Fatalf("cwd=%q, want Windows path under C:\\work", cwd)
	}
	cmd, leading := adapterExecForTarget("/work/pi-acp-pkg.cjs", h, rules, trace)
	if cmd != "node.exe" || len(leading) != 1 || leading[0] != `C:\work\pi-acp-pkg.cjs` {
		t.Fatalf("adapter=%q %v, want node.exe C:\\work\\pi-acp-pkg.cjs", cmd, leading)
	}
}

func namesOfTargets(ts []preflight.Target) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.Backend.Name)
	}
	return out
}
