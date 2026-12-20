//go:build unix

package stateowner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/credevents"
	"github.com/stickland1101/bridge/internal/fslock"
	"github.com/stickland1101/bridge/internal/spawnverdict"
)

func startOwner(t *testing.T, socket, db string) (*Client, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var serveErr error
	go func() {
		defer close(done)
		serveErr = Serve(ctx, socket, bridgedb.Options{Path: db, NoRegister: true})
	}()
	stop := func() {
		cancel()
		select {
		case <-done:
			if serveErr != nil {
				t.Errorf("owner: %v", serveErr)
			}
		case <-time.After(6 * time.Second):
			t.Error("owner did not shut down")
		}
	}
	t.Cleanup(stop)
	c := NewClient(socket)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		probe, end := context.WithTimeout(ctx, 100*time.Millisecond)
		_, err := c.ReadRelay(probe)
		end()
		if err == nil || errors.Is(err, bridgedb.ErrNotFound) {
			return c, stop
		}
		select {
		case <-done:
			t.Fatalf("owner startup: %v", serveErr)
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatal("owner startup timed out")
	return nil, nil
}

func TestOwner(t *testing.T) {
	dir := testOwnerSocketDir(t)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path, socket := filepath.Join(dir, "state.db"), filepath.Join(dir, "owner.sock")
	c, stop := startOwner(t, socket, path)
	ctx := context.Background()
	if fi, err := os.Stat(socket); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("private socket: %v, %v", fi, err)
	}
	if _, err := c.ReadRelay(ctx); !errors.Is(err, bridgedb.ErrNotFound) {
		t.Fatalf("unpublished observation: %v", err)
	}
	alias := filepath.Join(dir, "alias.db")
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	if s, err := credevents.Open(ctx, credevents.Options{Path: alias}); !errors.Is(err, fslock.ErrSQLiteWriterBusy) {
		if s != nil {
			s.Close()
		}
		t.Fatalf("credential direct writer not fenced: %v", err)
	}
	if s, err := bridgedb.Open(ctx, bridgedb.Options{Path: path}); !errors.Is(err, fslock.ErrSQLiteWriterBusy) {
		if s != nil {
			s.Close()
		}
		t.Fatalf("unified direct writer not fenced: %v", err)
	}
	tryServe := func(socket, path string) error {
		attempt, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return Serve(attempt, socket, bridgedb.Options{Path: path})
	}
	if err := tryServe(filepath.Join(dir, "other.sock"), alias); !errors.Is(err, fslock.ErrSQLiteWriterBusy) {
		t.Fatalf("second owner not fenced: %v", err)
	}

	at := time.Now().UnixMilli()
	in := bridgedb.RelaySnapshot{ObservedAtMS: at, Groups: []bridgedb.ObservedRelayGroup{}}
	publish := func(want int64) {
		t.Helper()
		if got, err := c.PublishRelay(ctx, in); err != nil || got != want {
			t.Fatalf("publish: rev=%d, err=%v; want %d", got, err, want)
		}
	}
	publish(1)
	if got, err := c.ReadRelay(ctx); err != nil || !reflect.DeepEqual(got.RelaySnapshot, in) {
		t.Fatalf("observed empty is not missing: %+v, %v", got, err)
	}
	publish(1) // exact retry
	in.ObservedAtMS++
	publish(1) // heartbeat
	in.Groups = []bridgedb.ObservedRelayGroup{{Port: 18881, Agents: 1, Enabled: true, Members: []string{"good"}, Backends: []string{"good"}}}
	if _, err := c.PublishRelay(ctx, in); !errors.Is(err, bridgedb.ErrConflict) {
		t.Fatalf("same timestamp with different content: %v", err)
	}
	in.ObservedAtMS--
	if _, err := c.PublishRelay(ctx, in); !errors.Is(err, bridgedb.ErrConflict) {
		t.Fatalf("out of order publish: %v", err)
	}
	in.ObservedAtMS += 2
	publish(2)
	in.ObservedAtMS++
	publish(2)
	if _, err := c.PublishRelay(ctx, bridgedb.RelaySnapshot{ObservedAtMS: at + 4}); !errors.Is(err, bridgedb.ErrInvalid) {
		t.Fatalf("null groups should not clear current: %v", err)
	}
	stop()
	if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left behind: %v", err)
	}

	c, stop2 := startOwner(t, socket, path)
	if got, err := c.ReadRelay(ctx); err != nil || got.Revision != 2 || !reflect.DeepEqual(got.RelaySnapshot, in) {
		t.Fatalf("restart did not reload committed view: %+v, %v", got, err)
	}
	stop2()
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: alias, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if store.Path() != path {
		t.Fatalf("opening alias yielded %q", store.Path())
	}
	if evs, err := store.QueryEvents(ctx, bridgedb.EventQuery{Kind: "relay.snapshot_changed"}); err != nil || len(evs) != 2 {
		t.Fatalf("want only two structural events, got %+v, %v", evs, err)
	}
	if err := tryServe(socket, path); !errors.Is(err, fslock.ErrSQLiteWriterBusy) {
		t.Fatalf("legacy writer should block owner during rollback: %v", err)
	}
	if err := store.SyncRelayGroups(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadRelayObservation(ctx); !errors.Is(err, bridgedb.ErrNotFound) {
		t.Fatalf("legacy write should invalidate owner coverage: %v", err)
	}
}

func TestOwnerPrivateSocketDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.db")
	if err := Serve(context.Background(), filepath.Join(dir, "owner.sock"), bridgedb.Options{Path: path}); err == nil {
		t.Fatal("served from non-private directory")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid config touched DB: %v", err)
	}
}

func TestOwnerDeployCanaryRoute(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path, socket := filepath.Join(dir, "state.db"), filepath.Join(dir, "owner.sock")
	c, stop := startOwner(t, socket, path)
	defer stop()
	ctx := context.Background()
	checks := map[string]bridgedb.DeployCanaryCheck{}
	for _, name := range []string{"spawn", "capability_exact_repo", "four_repo_read", "insteadof"} {
		checks[name] = bridgedb.DeployCanaryCheck{OK: true, DurationMS: 10, Reason: name + " ok"}
	}
	in := bridgedb.DeployCanaryResult{
		RunID: "owner-canary-1", ObservedAtMS: 1_700_000_000_000,
		Tag: "sha-1eeb091", SHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Checks: checks, Overall: bridgedb.DeployCanaryPass,
	}
	got, err := c.RecordDeployCanary(ctx, in)
	if err != nil || got.RunID != in.RunID || got.Overall != bridgedb.DeployCanaryPass {
		t.Fatalf("record canary: %+v, %v", got, err)
	}
	if again, err := c.RecordDeployCanary(ctx, in); err != nil || again.RunID != in.RunID {
		t.Fatalf("idempotent canary: %+v, %v", again, err)
	}
	conflict := in
	conflict.Tag = "sha-other"
	if _, err := c.RecordDeployCanary(ctx, conflict); !errors.Is(err, bridgedb.ErrConflict) {
		t.Fatalf("conflict canary: %v", err)
	}
	bad := in
	bad.RunID = "owner-canary-bad"
	bad.Checks = map[string]bridgedb.DeployCanaryCheck{}
	for k, v := range checks {
		bad.Checks[k] = v
	}
	bad.Checks["spawn"] = bridgedb.DeployCanaryCheck{OK: false, Reason: "bad"}
	if _, err := c.RecordDeployCanary(ctx, bad); !errors.Is(err, bridgedb.ErrInvalid) {
		t.Fatalf("invalid passing canary: %v", err)
	}
	items, err := c.ListDeployCanary(ctx, 0)
	if err != nil || len(items) != 1 || items[0].RunID != in.RunID {
		t.Fatalf("list canary: %+v, %v", items, err)
	}
	if _, err := c.ListDeployCanary(ctx, 201); !errors.Is(err, bridgedb.ErrInvalid) {
		t.Fatalf("list canary limit: %v", err)
	}
	if s, err := bridgedb.Open(ctx, bridgedb.Options{Path: path}); !errors.Is(err, fslock.ErrSQLiteWriterBusy) {
		if s != nil {
			s.Close()
		}
		t.Fatalf("direct writer not fenced while owner active: %v", err)
	}
}

func TestOwnerDashCollectRoute(t *testing.T) {
	dir := testOwnerSocketDir(t)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path, socket := filepath.Join(dir, "state.db"), filepath.Join(dir, "owner.sock")
	c, stop := startOwner(t, socket, path)
	ctx := context.Background()
	at := time.Now().UnixMilli()
	in := bridgedb.DashSnapshot{
		ObservedAtMS:      at,
		ComponentsPresent: true,
		Components: []bridgedb.DashComponent{{
			Name: "owner-a", Kind: "leased", URL: "http://127.0.0.1:9001",
			State: "active", UpdatedAt: at,
		}},
		LeasesPresent: true,
		Leases: []bridgedb.DashLease{{
			LeaseID: "lease-1", Kind: "colab", Source: "colab-lab", Backend: "owner-a",
			State: "active", UpdatedAt: at,
		}},
		SessionsPresent: true,
		Sessions: []bridgedb.DashSession{{
			SessionID: "sess-1", Backend: "owner-a", State: "active",
			StartedAt: at, HeartbeatAt: at,
		}},
		EventsPresent: true,
		Events: []bridgedb.EventInput{{
			OccurredAt: at, Kind: "session.start", SessionID: "sess-1", Backend: "owner-a",
		}},
	}
	out, err := c.CollectDash(ctx, in)
	if err != nil {
		t.Fatalf("collect dash: %v", err)
	}
	if out.Target != path || out.ObservedAtMS != at || out.Components == nil || out.Components.RowCount != 1 ||
		out.Leases == nil || out.Leases.RowCount != 1 || out.Sessions == nil || out.Sessions.RowCount != 1 ||
		out.Events == nil || out.Events.RowCount != 1 {
		t.Fatalf("collect dash result: %+v", out)
	}
	bad := in
	bad.Components = []bridgedb.DashComponent{{Name: "bad", State: "bogus"}}
	if _, err := c.CollectDash(ctx, bad); !errors.Is(err, bridgedb.ErrInvalid) {
		t.Fatalf("invalid dash snapshot: %v", err)
	}
	if s, err := bridgedb.Open(ctx, bridgedb.Options{Path: path}); !errors.Is(err, fslock.ErrSQLiteWriterBusy) {
		if s != nil {
			s.Close()
		}
		t.Fatalf("direct writer not fenced after dash collect: %v", err)
	}
	stop()
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	comps, cobs, err := store.ListDashComponents(ctx)
	if err != nil || len(comps) != 1 || cobs.RowCount != 1 || comps[0].Name != "owner-a" {
		t.Fatalf("components=%+v obs=%+v err=%v", comps, cobs, err)
	}
	leases, lobby, err := store.ListDashLeases(ctx)
	if err != nil || len(leases) != 1 || lobby.RowCount != 1 || leases[0].LeaseID != "lease-1" {
		t.Fatalf("leases=%+v obs=%+v err=%v", leases, lobby, err)
	}
	sessions, sob, err := store.ListDashSessions(ctx)
	if err != nil || len(sessions) != 1 || sob.RowCount != 1 || sessions[0].SessionID != "sess-1" {
		t.Fatalf("sessions=%+v obs=%+v err=%v", sessions, sob, err)
	}
	evs, err := store.QueryDashEvents(ctx, "", 10)
	if err != nil || len(evs) != 1 || evs[0].Kind != "session.start" {
		t.Fatalf("events=%+v err=%v", evs, err)
	}
}

func TestOwnerDashCollectAbsentDomainsStayUnobserved(t *testing.T) {
	dir := testOwnerSocketDir(t)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path, socket := filepath.Join(dir, "state.db"), filepath.Join(dir, "owner.sock")
	c, stop := startOwner(t, socket, path)
	ctx := context.Background()
	at := time.Now().UnixMilli()
	out, err := c.CollectDash(ctx, bridgedb.DashSnapshot{ObservedAtMS: at})
	if err != nil {
		t.Fatalf("absent dash collect: %v", err)
	}
	if out.Target != path || out.ObservedAtMS != at ||
		out.Components != nil || out.Leases != nil || out.Sessions != nil || out.Events != nil {
		t.Fatalf("absent domains must not fabricate observations: %+v", out)
	}
	stop()
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: path, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, source := range []string{
		bridgedb.SourceDashComponents, bridgedb.SourceDashLeases,
		bridgedb.SourceDashSessions, bridgedb.SourceDashEvents,
	} {
		if _, err := store.ReadSourceObservation(ctx, source); !errors.Is(err, bridgedb.ErrNotFound) {
			t.Fatalf("absent source %s published observation: %v", source, err)
		}
	}
}

func TestOwnerSpawnVerdictRoute(t *testing.T) {
	dir := testOwnerSocketDir(t)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path, socket := filepath.Join(dir, "state.db"), filepath.Join(dir, "owner.sock")
	_, _ = startOwner(t, socket, path)
	ctx := context.Background()
	c := spawnverdict.NewClient(socket)

	in := spawnverdict.Verdict{
		VerdictID:         "trace-x:1:1",
		TraceID:           "trace-x",
		Wave:              1,
		Attempt:           1,
		Outcome:           spawnverdict.OutcomeFailed,
		FailureType:       "backend_dead",
		DurMS:             7,
		CandidateBackends: []string{"agent", "colab"},
		ObservedAtMS:      1_700_000_000_000,
	}
	got, err := c.Record(ctx, in)
	if err != nil || got.VerdictID != in.VerdictID {
		t.Fatalf("record: %+v err=%v", got, err)
	}
	if _, err := c.Record(ctx, in); err != nil {
		t.Fatalf("idempotent record: %v", err)
	}
	changed := in
	changed.DurMS++
	if _, err := c.Record(ctx, changed); !errors.Is(err, spawnverdict.ErrConflict) {
		t.Fatalf("changed record = %v", err)
	}
	bad := in
	bad.VerdictID = "trace-x:1:2"
	bad.ExternalPresent = true
	if _, err := c.Record(ctx, bad); !errors.Is(err, spawnverdict.ErrInvalid) {
		t.Fatalf("invalid record = %v", err)
	}
	list, err := c.List(ctx, "trace-x", 10)
	if err != nil || len(list) != 1 || list[0].FailureType != "backend_dead" {
		t.Fatalf("list: %+v err=%v", list, err)
	}
	empty, err := c.List(ctx, "trace-other", 10)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty list: %+v err=%v", empty, err)
	}
}
