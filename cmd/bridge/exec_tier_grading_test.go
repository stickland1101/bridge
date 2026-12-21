package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

func TestExecTargetsAutoOrdersByRuntimeTier(t *testing.T) {
	isolateArtifactSched(t)
	t.Setenv("BRIDGE_EXECUTOR_DEAD", filepath.Join(t.TempDir(), "dead.json"))
	resident := artifactHealthServer(t, client.Health{OK: true, Name: "resident", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 4,
		MemTotalMB: 8000, MemAvailMB: 6000, Load1: 0.1, CPU: 4})
	colab := artifactHealthServer(t, client.Health{OK: true, Name: "colab", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 4,
		MemTotalMB: 12000, MemAvailMB: 10000, Load1: 0.1, CPU: 2,
		RuntimeKind: "colab", RuntimeID: "c1", LeaseStatus: "active",
		LeaseExpiresAt: time.Now().Add(2 * time.Hour).Unix()})
	kaggle := artifactHealthServer(t, client.Health{OK: true, Name: "kaggle", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 4,
		MemTotalMB: 12000, MemAvailMB: 10000, Load1: 0.1, CPU: 2,
		RuntimeKind: "kaggle", RuntimeID: "k1", LeaseStatus: "active",
		LeaseExpiresAt: time.Now().Add(2 * time.Hour).Unix()})
	path := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(map[string]any{"health_ttl_s": 1, "backends": []map[string]any{
		{"name": "local", "local": true, "priority": 1000},
		{"name": "colab", "url": colab.URL, "kind": "colab", "priority": 100, "session": true, "exec": true, "max_concurrent": 4},
		{"name": "kaggle", "url": kaggle.URL, "kind": "kaggle", "priority": 90, "session": true, "exec": true, "max_concurrent": 4},
		{"name": "resident", "url": resident.URL, "kind": "resident", "priority": 10, "session": true, "exec": true, "max_concurrent": 4},
	}})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rt := mustRouter(path)
	mgr := sched.NewManager(loadExecPolicy(), sched.OpenStore(""))
	targets, plan, err := execTargets(context.Background(), rt, mgr, preflight.Options{
		NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: t.TempDir(),
	}, "auto", false)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.OK() || plan.Target.Backend.Name != "resident" || plan.Target.RuntimeTier != "resident" {
		t.Fatalf("auto chose %+v (OK=%v)", plan.Target, plan.OK())
	}
	var names []string
	for _, tgt := range targets {
		names = append(names, tgt.Backend.Name)
		if tgt.Backend.Local {
			t.Fatalf("control plane leaked into auto targets: %+v", tgt)
		}
	}
	if len(names) != 3 || names[0] != "resident" || names[1] != "colab" || names[2] != "kaggle" {
		t.Fatalf("auto target order = %v, want [resident colab kaggle]", names)
	}
}
