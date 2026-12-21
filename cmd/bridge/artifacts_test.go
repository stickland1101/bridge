package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

func TestChooseArtifactBackendHonorsColabLease(t *testing.T) {
	isolateArtifactSched(t)
	srv := artifactHealthServer(t, client.Health{
		OK: true, Name: "colab", Session: true,
		Active: 0, MaxJobs: 2, Sessions: 0, MaxSessions: 2,
		RuntimeKind: "colab", RuntimeID: "lease-1", LeaseStatus: "active",
		LeaseExpiresAt: time.Now().Add(2 * time.Hour).Unix(),
	})
	cfg := writeArtifactBackends(t, srv.URL)
	tgt, reason, err := chooseArtifactBackend(cfg, "colab", false)
	if err != nil {
		t.Fatal(err)
	}
	if tgt.Backend.Name != "colab" || reason == "" || tgt.RemainingS < 0 {
		t.Fatalf("target=%+v reason=%q", tgt, reason)
	}
}

func TestChooseArtifactBackendRejectsDrain(t *testing.T) {
	isolateArtifactSched(t)
	srv := artifactHealthServer(t, client.Health{
		OK: true, Name: "colab", Session: true,
		Active: 0, MaxJobs: 2, Sessions: 0, MaxSessions: 2,
		RuntimeKind: "colab", RuntimeID: "lease-1", LeaseStatus: "active",
		LeaseExpiresAt: time.Now().Add(2 * time.Hour).Unix(),
	})
	cfg := writeArtifactBackends(t, srv.URL)
	control := filepath.Join(t.TempDir(), "control.json")
	raw, _ := json.Marshal(map[string]any{"version": 1, "backends": map[string]any{
		"colab": map[string]any{"drain_until": time.Now().Add(10 * time.Minute).Unix(),
			"reason": "maintenance"},
	}})
	if err := os.WriteFile(control, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BRIDGE_COLAB_CONTROL", control)
	if _, _, err := chooseArtifactBackend(cfg, "colab", false); err == nil {
		t.Fatal("排空中的后端不应通过工件预检")
	}
}

func isolateArtifactSched(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BRIDGE_COLAB_LEASE", filepath.Join(dir, "lease.json"))
	t.Setenv("BRIDGE_COLAB_CONTROL", filepath.Join(dir, "control.json"))
	t.Setenv("BRIDGE_COLAB_HEALTH", filepath.Join(dir, "health.json"))
}

func artifactHealthServer(t *testing.T, h client.Health) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(h)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeArtifactBackends(t *testing.T, url string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backends.json")
	raw, _ := json.Marshal(map[string]any{
		"health_ttl_s": 1,
		"backends": []map[string]any{{
			"name": "colab", "url": url, "kind": "colab",
			"session": true, "exec": true, "priority": 50, "max_concurrent": 2,
		}},
	})
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
