package featureflags

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func testStore(t *testing.T, now time.Time) *bridgedb.Store {
	t.Helper()
	st, err := bridgedb.Open(context.Background(), bridgedb.Options{
		Path: filepath.Join(t.TempDir(), "flags.db"), Role: "featureflags-test", NoRegister: true,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func mustRegister(t *testing.T, st *bridgedb.Store, key string, expires int64) bridgedb.Flag {
	t.Helper()
	f, _, err := st.RegisterFlag(context.Background(), bridgedb.FlagRegisterInput{
		Key: key, Type: bridgedb.FlagTypeRelease, Owner: "dash", ExpiresAtMS: expires,
		CleanupLane: "flag-cleanup", CleanupPointer: CleanupPointer(key),
	})
	if err != nil {
		t.Fatalf("register %s: %v", key, err)
	}
	return f
}

func TestIntakeRejectsUnregisteredAndMissingExpiry(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	st := testStore(t, now)
	decl, err := ParseDeclaration("new-flag@2027-01-01")
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckIntake(ctx, st, []Declaration{decl}); !errors.Is(err, ErrUnregisteredFlag) {
		t.Fatalf("unregistered intake err = %v, want ErrUnregisteredFlag", err)
	}
	f := mustRegister(t, st, "new-flag", now.Add(48*time.Hour).UnixMilli())
	if _, err := st.SQL().ExecContext(ctx, `UPDATE flags SET expires_at_ms=0 WHERE flag_key=?`, f.Key); err != nil {
		t.Fatal(err)
	}
	if err := CheckIntake(ctx, st, []Declaration{{Key: f.Key}}); !errors.Is(err, bridgedb.ErrFlagExpiryRequired) {
		t.Fatalf("missing expiry intake err = %v, want ErrFlagExpiryRequired", err)
	}
	if _, err := st.SQL().ExecContext(ctx, `UPDATE flags SET expires_at_ms=? WHERE flag_key=?`, now.Add(72*time.Hour).UnixMilli(), f.Key); err != nil {
		t.Fatal(err)
	}
	if err := CheckIntake(ctx, st, []Declaration{decl}); !errors.Is(err, ErrExpiryMismatch) {
		t.Fatalf("expiry mismatch err = %v, want ErrExpiryMismatch", err)
	}
	okDecl, _ := ParseDeclaration("new-flag@" + time.UnixMilli(now.Add(72*time.Hour).UnixMilli()).UTC().Format("2006-01-02"))
	if err := CheckIntake(ctx, st, []Declaration{okDecl}); err != nil {
		t.Fatalf("registered intake: %v", err)
	}
}

func TestReconcileEmitsExpiredNotCleanupAlert(t *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	st := testStore(t, now)
	expired := mustRegister(t, st, "expired-flag", now.Add(-time.Minute).UnixMilli())
	mustRegister(t, st, "orphan-flag", now.Add(time.Hour).UnixMilli())
	refs := []Reference{{Key: expired.Key, Path: "x.go", Line: 1, Kind: "marker"},
		{Key: "ghost-flag", Path: "y.go", Line: 2, Kind: "call"}}
	flags, err := st.ListFlags(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	rep := Reconcile(flags, refs, now.UnixMilli())
	if rep.OK {
		t.Fatalf("report should not be OK: %+v", rep)
	}
	if len(rep.ExpiredNotCleanup) != 1 || rep.ExpiredNotCleanup[0] != expired.Key {
		t.Fatalf("expired = %v", rep.ExpiredNotCleanup)
	}
	if len(rep.OrphanFlags) != 1 || rep.OrphanFlags[0] != "orphan-flag" {
		t.Fatalf("orphans = %v", rep.OrphanFlags)
	}
	if len(rep.UnregisteredReferences) != 1 || rep.UnregisteredReferences[0].Key != "ghost-flag" {
		t.Fatalf("unregistered = %v", rep.UnregisteredReferences)
	}
	var sawAlert bool
	for _, a := range rep.Alerts {
		if a.Code == "expired-not-cleanup" && a.Flag == expired.Key {
			sawAlert = true
		}
	}
	if !sawAlert {
		t.Fatalf("alerts = %+v, want expired-not-cleanup", rep.Alerts)
	}
}

func TestScanReferencesOnlyExplicitForms(t *testing.T) {
	dir := t.TempDir()
	body := "// flag: marker-flag\nv := featureflags.Get(ctx, \"call-flag\")\n// prose mentions flag-not-a-ref\n"
	if err := os.WriteFile(filepath.Join(dir, "x.go"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	refs, err := ScanReferences(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 || refs[0].Key != "call-flag" || refs[1].Key != "marker-flag" {
		t.Fatalf("refs = %+v", refs)
	}
}

func TestCleanupPlanIsIdempotentAndCompensated(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	st := testStore(t, now)
	plan := filepath.Join(t.TempDir(), "PLAN.md")
	f := mustRegister(t, st, "plan-flag", now.Add(time.Hour).UnixMilli())
	p1, appended, err := EnsureCleanupTask(plan, f)
	if err != nil || !appended || p1 != CleanupPointer(f.Key) {
		t.Fatalf("first ensure = %q %v %v", p1, appended, err)
	}
	if _, appended, err := EnsureCleanupTask(plan, f); err != nil || appended {
		t.Fatalf("second ensure appended=%v err=%v", appended, err)
	}
	raw, _ := os.ReadFile(plan)
	if strings.Count(string(raw), CleanupMarker(f.Key)) != 1 {
		t.Fatalf("PLAN = %q", raw)
	}
	// A duplicate registration on a fresh PLAN appends then compensates the
	// new line (the first PLAN keeps its original task).
	plan2 := filepath.Join(t.TempDir(), "PLAN2.md")
	input := bridgedb.FlagRegisterInput{Key: f.Key, Type: bridgedb.FlagTypeOps, Owner: "ops", ExpiresAtMS: now.Add(2 * time.Hour).UnixMilli()}
	if _, _, err := RegisterWithCleanup(ctx, st, input, plan2); err == nil {
		t.Fatal("duplicate registration succeeded")
	}
	raw2, _ := os.ReadFile(plan2)
	if strings.Contains(string(raw2), CleanupMarker(f.Key)) {
		t.Fatalf("compensation left line: %q", raw2)
	}
	raw, _ = os.ReadFile(plan)
	if strings.Count(string(raw), CleanupMarker(f.Key)) != 1 {
		t.Fatalf("original PLAN changed: %q", raw)
	}
}

func TestRuntimeCacheInvalidatesByEventWatermark(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	st := testStore(t, now)
	f := mustRegister(t, st, "runtime-flag", now.Add(time.Hour).UnixMilli())
	clock := now
	rt := NewRuntime(st, time.Minute)
	rt.now = func() time.Time { return clock }
	got, err := rt.Get(ctx, f.Key)
	if err != nil || got.Status != bridgedb.FlagStatusOff {
		t.Fatalf("first get = %+v %v", got, err)
	}
	if _, _, err := st.TransitionFlag(ctx, bridgedb.FlagTransitionInput{Key: f.Key, To: bridgedb.FlagStatusShadow, Actor: "test", Reason: "walk"}); err != nil {
		t.Fatal(err)
	}
	got, _ = rt.Get(ctx, f.Key)
	if got.Status != bridgedb.FlagStatusOff {
		t.Fatalf("cache did not serve stale value: %+v", got)
	}
	if changed, err := rt.Refresh(ctx); err != nil || !changed {
		t.Fatalf("refresh changed=%v err=%v", changed, err)
	}
	got, _ = rt.Get(ctx, f.Key)
	if got.Status != bridgedb.FlagStatusShadow {
		t.Fatalf("after refresh = %+v", got)
	}
	clock = clock.Add(2 * time.Minute)
	if _, _, err := st.TransitionFlag(ctx, bridgedb.FlagTransitionInput{Key: f.Key, To: bridgedb.FlagStatusCanary, Actor: "test", Reason: "walk"}); err != nil {
		t.Fatal(err)
	}
	got, _ = rt.Get(ctx, f.Key)
	if got.Status != bridgedb.FlagStatusCanary {
		t.Fatalf("TTL expiry did not refresh: %+v", got)
	}
}

func TestSnapshotVersionAndDeploymentPayload(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	st := testStore(t, now)
	mustRegister(t, st, "snap-b", now.Add(time.Hour).UnixMilli())
	mustRegister(t, st, "snap-a", now.Add(2*time.Hour).UnixMilli())
	snap, raw, err := ExportSnapshot(ctx, st, now.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if snap.Version == "" || !strings.Contains(string(raw), "snap-a") {
		t.Fatalf("snapshot = %+v %s", snap, raw)
	}
	decoded, err := DecodeSnapshot(raw)
	if err != nil || decoded.Version != snap.Version {
		t.Fatalf("decode = %+v %v", decoded, err)
	}
	var tampered Snapshot
	_ = json.Unmarshal(raw, &tampered)
	tampered.Version = "deadbeef"
	bad, _ := json.Marshal(tampered)
	if _, err := DecodeSnapshot(bad); err == nil {
		t.Fatal("tampered snapshot accepted")
	}
	dep, err := DeploymentFor(decoded, "dep-1", "bridge", "beta", "abc123", "tester", now.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := st.RecordDeployment(ctx, dep); err != nil || got.FlagSnapshotVersion != snap.Version {
		t.Fatalf("record deployment = %+v %v", got, err)
	}
}
