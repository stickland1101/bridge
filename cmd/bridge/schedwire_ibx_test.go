package main

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/sched"
)

func TestObserveIBXShadowWritesOnlyShadowRows(t *testing.T) {
	ctx := context.Background()
	dbPath := t.TempDir() + "/bridge.db"
	now := time.Date(2026, time.December, 24, 12, 0, 0, 0, time.UTC)
	cands := []sched.Candidate{
		{
			Name: "instabox-canary-a", Provider: sched.IBXProvider, RuntimeKind: sched.IBXProvider,
			Healthy: true, Sessions: 1, MaxSessions: 2, CPU: 4,
			MemTotalMB: 8192, MemAvailMB: 6144, Load1: 0.1,
			LeaseExpiresAt: now.Add(time.Hour).Unix(),
		},
		{Name: "colab-a", Provider: "colab-lab", Healthy: true, CPU: 2, Load1: 0.2},
	}
	before := append([]sched.Candidate(nil), cands...)
	observeIBXShadow(ctx, dbPath, cands, now)
	if !reflect.DeepEqual(cands, before) {
		t.Fatalf("shadow observation mutated scheduler candidates")
	}

	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, NoRegister: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	rows, err := store.ListIBXShadowCandidates(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("candidates = %d, %v; want only the instabox row", len(rows), err)
	}
	if rows[0].Backend != "instabox-canary-a" || rows[0].Applied || rows[0].State != "open" {
		t.Fatalf("candidate = %+v; want open instabox-canary-a applied=false", rows[0])
	}
	usages, err := store.ListIBXShadowUsage(ctx, rows[0].CandidateID)
	if err != nil || len(usages) != 1 {
		t.Fatalf("usages = %d, %v; want 1", len(usages), err)
	}
	if usages[0].Applied || usages[0].Sessions != 1 || usages[0].LeaseRemainingS != 3600 {
		t.Fatalf("usage = %+v; want applied=false sessions=1 lease_remaining=3600", usages[0])
	}
}

func TestIBXShadowDBFromEnvDefaultOff(t *testing.T) {
	t.Setenv(ibxShadowEnv, "")
	if got := ibxShadowDBFromEnv(); got != "" {
		t.Fatalf("default = %q; want disabled", got)
	}
	t.Setenv(ibxShadowEnv, "1")
	t.Setenv(ibxShadowDBEnv, "/tmp/ibx-shadow-test.db")
	if got := ibxShadowDBFromEnv(); got != "/tmp/ibx-shadow-test.db" {
		t.Fatalf("enabled = %q; want the explicit DB path", got)
	}
}
