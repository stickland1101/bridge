package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
)

func TestArtifactBreakerShortTTLSkipAndExpiry(t *testing.T) {
	isolateColabState(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	breakerPath := filepath.Join(home, "artifact-breaker.json")
	t.Setenv("BRIDGE_ARTIFACT_BREAKER", breakerPath)

	target := preflight.Target{Backend: client.Backend{Name: "unicorn"}}
	before := time.Now()
	entry, err := markArtifactBreaker(target, errors.New("artifact ensure 失败 (exit=3): 403 repo-not-allowed"))
	if err != nil {
		t.Fatal(err)
	}
	if entry.TTLSeconds != int64(artifactBreakerTTL/time.Second) {
		t.Fatalf("TTL=%ds, want %ds", entry.TTLSeconds, int64(artifactBreakerTTL/time.Second))
	}
	if entry.UntilUnix < before.Add(artifactBreakerTTL-time.Second).Unix() ||
		entry.UntilUnix > before.Add(artifactBreakerTTL+time.Second).Unix() {
		t.Fatalf("unexpected breaker until=%d before=%d ttl=%s", entry.UntilUnix, before.Unix(), artifactBreakerTTL)
	}
	if _, ok := artifactBreakerOpen("unicorn", time.Now()); !ok {
		t.Fatal("fresh artifact breaker not open")
	}
	targets := []preflight.Target{
		{Backend: client.Backend{Name: "unicorn"}},
		{Backend: client.Backend{Name: "fallback"}},
	}
	kept, skipped := filterArtifactBreakerTargets(targets, time.Now())
	if len(kept) != 1 || kept[0].Backend.Name != "fallback" {
		t.Fatalf("kept=%v, want only fallback", kept)
	}
	if len(skipped) != 1 || !strings.Contains(skipped[0], "artifact_breaker_open backend=unicorn") {
		t.Fatalf("skipped=%v, want artifact_breaker_open unicorn", skipped)
	}
	// Expiry: same persisted shape but until in the past -> open false and target retained.
	expired := artifactBreakerState{
		Version: artifactBreakerVersion,
		Backends: map[string]artifactBreakerEntry{
			"unicorn": {UntilUnix: time.Now().Add(-time.Second).Unix(), Reason: "old"},
		},
	}
	if err := writeArtifactBreakerLocked(breakerPath, expired); err != nil {
		t.Fatal(err)
	}
	if _, ok := artifactBreakerOpen("unicorn", time.Now()); ok {
		t.Fatal("expired artifact breaker still open")
	}
	kept, skipped = filterArtifactBreakerTargets(targets, time.Now())
	if len(kept) != 2 || len(skipped) != 0 {
		t.Fatalf("expired breaker kept=%d skipped=%d, want 2/0", len(kept), len(skipped))
	}
}

func TestRemoteTargetsSkipsOpenArtifactBreaker(t *testing.T) {
	isolateColabState(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_ARTIFACT_BREAKER", filepath.Join(home, "artifact-breaker.json"))
	t.Setenv("BRIDGE_EXECUTOR_DEAD", filepath.Join(home, "dead.json"))

	unicorn := healthServer(t, client.Health{OK: true, Name: "unicorn", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 4,
		MemTotalMB: 8000, MemAvailMB: 6000, Load1: 0.1, CPU: 4})
	fallback := healthServer(t, client.Health{OK: true, Name: "fallback", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 4,
		MemTotalMB: 8000, MemAvailMB: 6000, Load1: 0.1, CPU: 4})
	path := writeBackends(t, []map[string]any{
		{"name": "unicorn", "url": unicorn.URL, "kind": "resident", "token": "tok", "priority": 100, "session": true, "exec": true, "max_concurrent": 4},
		{"name": "fallback", "url": fallback.URL, "kind": "resident", "token": "tok", "priority": 50, "session": true, "exec": true, "max_concurrent": 4},
	})
	rt := loadRouter(t, path)
	opts := preflight.Options{NeedSession: true, Agent: "pi", EstMB: 80, RemoteOnly: true, ExecutorsDir: t.TempDir()}
	if _, err := markArtifactBreaker(preflight.Target{Backend: client.Backend{Name: "unicorn"}}, errors.New("403")); err != nil {
		t.Fatal(err)
	}
	targets, rejected := remoteTargets(rt, context.Background(), "unicorn", opts, false, "trace-breaker-test")
	if len(targets) != 1 || targets[0].Backend.Name != "fallback" {
		t.Fatalf("targets=%v, want fallback after unicorn breaker; rejected=%s", targets, rejected)
	}
	if !strings.Contains(rejected, "artifact_breaker_open backend=unicorn") {
		t.Fatalf("rejected missing breaker reason: %s", rejected)
	}

	// Auto mode still returns the fallback and never the open-breaker resident.
	auto, autoRejected := remoteTargets(rt, context.Background(), "auto", opts, false, "trace-breaker-test")
	if len(auto) != 1 || auto[0].Backend.Name != "fallback" {
		t.Fatalf("auto targets=%v, want fallback only; rejected=%s", auto, autoRejected)
	}
}
