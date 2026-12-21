package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
)

func TestRemoteTargetsAutoOrdersByRuntimeTier(t *testing.T) {
	isolateColabState(t)
	t.Setenv("BRIDGE_EXECUTOR_DEAD", filepath.Join(t.TempDir(), "dead.json"))
	resident := healthServer(t, client.Health{OK: true, Name: "resident", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 4,
		MemTotalMB: 8000, MemAvailMB: 6000, Load1: 0.1, CPU: 4})
	colab := healthServer(t, client.Health{OK: true, Name: "colab", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 4,
		MemTotalMB: 12000, MemAvailMB: 10000, Load1: 0.1, CPU: 2,
		RuntimeKind: "colab", RuntimeID: "c1", LeaseStatus: "active",
		LeaseExpiresAt: time.Now().Add(2 * time.Hour).Unix()})
	kaggle := healthServer(t, client.Health{OK: true, Name: "kaggle", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 4,
		MemTotalMB: 12000, MemAvailMB: 10000, Load1: 0.1, CPU: 2,
		RuntimeKind: "kaggle", RuntimeID: "k1", LeaseStatus: "active",
		LeaseExpiresAt: time.Now().Add(2 * time.Hour).Unix()})
	path := writeBackends(t, []map[string]any{
		{"name": "local", "local": true, "priority": 1000},
		{"name": "colab", "url": colab.URL, "kind": "colab", "priority": 100, "session": true, "exec": true, "max_concurrent": 4},
		{"name": "kaggle", "url": kaggle.URL, "kind": "kaggle", "priority": 90, "session": true, "exec": true, "max_concurrent": 4},
		{"name": "resident", "url": resident.URL, "kind": "resident", "priority": 10, "session": true, "exec": true, "max_concurrent": 4},
	})
	rt := loadRouter(t, path)
	opts := preflight.Options{NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: t.TempDir()}
	targets, rejected := remoteTargets(rt, context.Background(), "auto", opts, false, "tier-test")
	if rejected != "" && !strings.Contains(rejected, "control plane excluded") {
		t.Fatalf("unexpected rejected: %s", rejected)
	}
	if len(targets) != 3 {
		t.Fatalf("targets = %d, want 3", len(targets))
	}
	want := []string{"resident", "colab", "kaggle"}
	for i, name := range want {
		if targets[i].Backend.Name != name {
			t.Fatalf("targets[%d] = %s, want %s", i, targets[i].Backend.Name, name)
		}
		if targets[i].Backend.Local {
			t.Fatalf("control plane leaked: %+v", targets[i])
		}
	}
}
