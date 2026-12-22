package bridgedb

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func openFlagTestStore(t *testing.T, now time.Time) *Store {
	t.Helper()
	st, err := Open(context.Background(), Options{
		Path: filepath.Join(t.TempDir(), "flags.db"), Role: "flag-test", NoRegister: true,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("open flag db: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func registerTestFlag(t *testing.T, st *Store, key string, expires int64) Flag {
	t.Helper()
	f, _, err := st.RegisterFlag(context.Background(), FlagRegisterInput{
		Key: key, Type: FlagTypeRelease, Owner: "dash", ExpiresAtMS: expires,
		CleanupLane: "flag-cleanup", CleanupPointer: "PLAN#flag-cleanup:" + key,
		Actor: "test", Reason: "fixture",
	})
	if err != nil {
		t.Fatalf("register %s: %v", key, err)
	}
	return f
}

func TestFlagRegisterRequiresExpiryAndStartsOff(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	st := openFlagTestStore(t, now)
	_, _, err := st.RegisterFlag(ctx, FlagRegisterInput{
		Key: "no-expiry", Type: FlagTypeOps, Owner: "ops",
	})
	if !errors.Is(err, ErrFlagExpiryRequired) {
		t.Fatalf("missing expiry err = %v, want ErrFlagExpiryRequired", err)
	}
	f := registerTestFlag(t, st, "dash-db-read-shadow", now.Add(24*time.Hour).UnixMilli())
	if f.Status != FlagStatusOff {
		t.Fatalf("new flag status = %q, want off", f.Status)
	}
	events, err := st.ListFlagEvents(ctx, f.Key, 10)
	if err != nil || len(events) != 1 || events[0].Kind != "register" {
		t.Fatalf("register audit = %+v, %v; want one register event", events, err)
	}
}

func TestFlagStateMachineAndAuditHistory(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	st := openFlagTestStore(t, now)
	f := registerTestFlag(t, st, "dash-db-read-shadow", now.Add(48*time.Hour).UnixMilli())

	if _, _, err := st.TransitionFlag(ctx, FlagTransitionInput{Key: f.Key, To: FlagStatusOn, Actor: "test", Reason: "skip"}); !errors.Is(err, ErrInvalidFlagTransition) {
		t.Fatalf("off->on err = %v, want ErrInvalidFlagTransition", err)
	}
	for _, to := range []string{FlagStatusShadow, FlagStatusCanary, FlagStatusOn} {
		got, ev, err := st.TransitionFlag(ctx, FlagTransitionInput{Key: f.Key, To: to, Actor: "test", Reason: "walk"})
		if err != nil {
			t.Fatalf("transition to %s: %v", to, err)
		}
		if got.Status != to || ev.ToStatus != to || ev.FromStatus == to {
			t.Fatalf("transition %s => flag=%+v event=%+v", to, got, ev)
		}
	}
	if _, _, err := st.TransitionFlag(ctx, FlagTransitionInput{Key: f.Key, To: FlagStatusCleanup, Actor: "test", Reason: "cleanup"}); err != nil {
		t.Fatalf("on->cleanup: %v", err)
	}
	if _, _, err := st.TransitionFlag(ctx, FlagTransitionInput{Key: f.Key, To: FlagStatusOn, Actor: "test", Reason: "resurrect"}); !errors.Is(err, ErrInvalidFlagTransition) {
		t.Fatalf("cleanup->on err = %v, want ErrInvalidFlagTransition", err)
	}
	events, err := st.ListFlagEvents(ctx, f.Key, 20)
	if err != nil || len(events) != 5 {
		t.Fatalf("events=%d err=%v, want register+4 transitions", len(events), err)
	}
}

func TestFlagTransitionRequiresAuditMetadata(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	st := openFlagTestStore(t, now)
	f := registerTestFlag(t, st, "ops-audit", now.Add(time.Hour).UnixMilli())
	if _, _, err := st.TransitionFlag(ctx, FlagTransitionInput{Key: f.Key, To: FlagStatusShadow}); !errors.Is(err, ErrFlagAuditRequired) {
		t.Fatalf("no actor/reason err = %v, want ErrFlagAuditRequired", err)
	}
	got, err := st.GetFlag(ctx, f.Key)
	if err != nil || got.Status != FlagStatusOff {
		t.Fatalf("rejected transition changed state: %+v, %v", got, err)
	}
}

func TestKillSwitchTrustedIdentityAndAtomicAudit(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	st := openFlagTestStore(t, now)
	f := registerTestFlag(t, st, "ops-kill", now.Add(time.Hour).UnixMilli())
	if _, err := st.SQL().ExecContext(ctx, `UPDATE flags SET status='on' WHERE flag_key=?`, f.Key); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.KillSwitchFlag(ctx, FlagKillSwitchInput{Key: f.Key, Actor: "mallory", Reason: "x", Trusted: false}); !errors.Is(err, ErrFlagUntrustedActor) {
		t.Fatalf("untrusted err = %v, want ErrFlagUntrustedActor", err)
	}
	if _, _, err := st.KillSwitchFlag(ctx, FlagKillSwitchInput{Key: f.Key, Actor: "admin", Reason: "", Trusted: true}); !errors.Is(err, ErrFlagAuditRequired) {
		t.Fatalf("missing reason err = %v, want ErrFlagAuditRequired", err)
	}
	// Simulate an audit sink failure: the status write must roll back with it.
	if _, err := st.SQL().ExecContext(ctx, `CREATE TRIGGER fail_flag_audit BEFORE INSERT ON flag_events
		BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END;`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.KillSwitchFlag(ctx, FlagKillSwitchInput{Key: f.Key, Actor: "admin", Reason: "incident", Trusted: true}); err == nil {
		t.Fatal("kill switch succeeded without an audit row")
	}
	got, _ := st.GetFlag(ctx, f.Key)
	if got.Status != FlagStatusOn {
		t.Fatalf("failed audit left status=%s, want on (rollback)", got.Status)
	}
	if _, err := st.SQL().ExecContext(ctx, `DROP TRIGGER fail_flag_audit`); err != nil {
		t.Fatal(err)
	}
	killed, ev, err := st.KillSwitchFlag(ctx, FlagKillSwitchInput{Key: f.Key, Actor: "admin", Reason: "incident", Trusted: true})
	if err != nil || killed.Status != FlagStatusOff || ev.Kind != "kill_switch" || ev.Actor != "admin" {
		t.Fatalf("kill switch = %+v %+v %v", killed, ev, err)
	}
}

func TestDeploymentSnapshotVersionMustMatchContent(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	st := openFlagTestStore(t, now)
	snap := `{"flags":[],"schema":"bridge.flags/v1"}`
	digest, err := CanonicalJSONDigest(snap)
	if err != nil {
		t.Fatal(err)
	}
	in := Deployment{DeploymentID: "deploy-1", Repo: "bridge", Environment: "beta",
		FlagSnapshotVersion: digest, FlagSnapshotJSON: snap, DeployedAtMS: now.UnixMilli()}
	if _, err := st.RecordDeployment(ctx, in); err != nil {
		t.Fatalf("record deployment: %v", err)
	}
	in.DeploymentID = "deploy-2"
	in.FlagSnapshotVersion = "deadbeef"
	if _, err := st.RecordDeployment(ctx, in); !errors.Is(err, ErrConflict) {
		t.Fatalf("mismatched version err = %v, want ErrConflict", err)
	}
	got, err := st.LatestDeployment(ctx, "bridge", "beta")
	if err != nil || got.FlagSnapshotVersion != digest {
		t.Fatalf("latest deployment = %+v, %v", got, err)
	}
}

func TestFlagMetricsReuseMetricsSamples(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	st := openFlagTestStore(t, now)
	registerTestFlag(t, st, "expired-live", now.Add(-time.Minute).UnixMilli())
	live := registerTestFlag(t, st, "active-shadow", now.Add(time.Hour).UnixMilli())
	if _, _, err := st.TransitionFlag(ctx, FlagTransitionInput{Key: live.Key, To: FlagStatusShadow, Actor: "test", Reason: "walk"}); err != nil {
		t.Fatal(err)
	}
	m, err := st.RecordFlagMetrics(ctx, now.UnixMilli())
	if err != nil {
		t.Fatalf("record metrics: %v", err)
	}
	if m.Total != 2 || m.Expired != 1 || m.Active != 1 || m.ByStatus[FlagStatusShadow] != 1 {
		t.Fatalf("metrics = %+v", m)
	}
	var n int
	if err := st.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM metrics_samples WHERE source='flags' AND subject='registry'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n < 5 {
		t.Fatalf("metrics_samples rows = %d, want >= 5", n)
	}
}
