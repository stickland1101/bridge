package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

// A generic router row samples the first lease, but preflight can probe each
// concrete lease directly. The fake executors refuse preparation so a round
// can exercise real selection and cleanup without starting an adapter.
func migrationPoolRunner(t *testing.T, kind string, now time.Time, names ...string) (*acpRunner, string, []sched.ColabLease) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	isolateColabState(t)
	t.Setenv("BRIDGE_EXECUTOR_DEAD", filepath.Join(t.TempDir(), "executor-dead.json"))
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	dir := t.TempDir()
	t.Setenv("BRIDGE_SCHED", filepath.Join(dir, "sched.json"))
	leasePath := os.Getenv("BRIDGE_COLAB_LEASE")
	if kind == sched.LeaseKindKaggle {
		leasePath = filepath.Join(dir, "kaggle-lease.json")
		t.Setenv("BRIDGE_KAGGLE_LEASE", leasePath)
	}
	var leases []sched.ColabLease
	var servers []string
	for i, name := range names {
		lease := sched.ColabLease{
			Backend: name, ID: "id-" + name, Status: "active", Role: "pool",
			Started: now.Add(-time.Hour).Unix(), ExpiresAt: now.Add(2 * time.Hour).Unix(),
		}
		leases = append(leases, lease)
		h := client.Health{OK: true, Name: name, Session: true, RuntimeKind: kind, RuntimeID: lease.ID,
			LeaseStatus: lease.Status, LeaseExpiresAt: lease.ExpiresAt,
			Sessions: int64(i * 3), MaxSessions: 10, MemTotalMB: 12000, MemAvailMB: 11000, CPU: 2}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path != "/v1/health" {
				http.Error(w, "test executor refuses prepare", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(h)
		}))
		t.Cleanup(srv.Close)
		servers = append(servers, srv.URL)
	}
	writeFixture := func(path string, value any) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture(leasePath, map[string]any{"version": 1, "leases": leases})
	cfg := writeBackends(t, []map[string]any{{"name": kind, "kind": kind, "url": servers[0],
		"session": true, "exec": true, "agents": []string{"pi", "claude"}}})
	execDir := filepath.Join(filepath.Dir(cfg), "executors")
	if err := os.Mkdir(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "executor.token")
	if err := os.WriteFile(token, []byte("0123456789abcdefghijklmnopqrstuv"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, lease := range leases {
		u, _ := url.Parse(servers[i])
		port, _ := strconv.Atoi(u.Port())
		writeFixture(filepath.Join(execDir, lease.Backend+".json"), map[string]any{
			"version": 1, "name": lease.Backend, "kind": kind, "token_file": token,
			"lease_file": leasePath, "listen": map[string]int{"backend": port, "relay": 18881},
		})
	}
	r, tasks := testRunner(t, nil)
	r.ctx = context.Background()
	r.cfg.rt = loadRouter(t, cfg)
	r.f.cfgPath = cfg
	r.opts = preflight.Options{Want: kind, NeedSession: true, RemoteOnly: true, Agent: "pi", EstMB: 200, ExecutorsDir: execDir}
	r.mgr = sched.NewManager(acpPolicy(), sched.OpenStore(filepath.Join(dir, "state.json")))
	r.inflight = newInflightHold(r.mgr)
	t.Cleanup(r.inflight.releaseAll)
	return r, tasks, leases
}

func migrationPoolSource(t *testing.T, r *acpRunner, want string) preflight.Target {
	t.Helper()
	ts, rejected := remoteTargets(r.cfg.rt, r.ctx, r.opts.Want, r.opts, false, r.cfg.trace)
	if len(ts) != 1 || ts[0].Lease.Backend != want || ts[0].Inflight != want {
		t.Fatalf("initial dispatch did not claim %s: %+v; %s", want, ts, rejected)
	}
	r.inflight.holdTarget(ts[0])
	r.inflight.releaseAll()
	return ts[0]
}

func TestMigrationPoolWS1006TargetsHealthyPeer(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "3s")
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "off")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "5s")
	r, tasks, _ := migrationPoolRunner(t, "colab", time.Now(), "colab-c", "colab-d")
	source := migrationPoolSource(t, r, "colab-c")
	// A connected transport dying is not a success: do not clear the
	// previous strike before counting this one toward cooldown.
	if err := r.mgr.Colab.NoteFailure("colab-c", "previous disconnect", time.Now(), 2, 300); err != nil {
		t.Fatal(err)
	}
	res := migrateResult()
	if step := r.handleSessionResult(nil, res, 0, []preflight.Target{source}); step.action != stepMigrate {
		t.Fatalf("1006 should enter migration: %+v", step)
	}
	_, _, _, fatal := r.migrateSession(nil, res, []preflight.Target{source}, 0)
	if fatal == nil {
		t.Fatal("test executor should refuse preparation")
	}
	var tried string
	for _, rec := range readTaskPhases(t, tasks) {
		if rec["phase"] == "migrate" && strings.Contains(toStr(rec["reason"]), "phase=prepare") {
			tried = toStr(rec["backend"])
		}
	}
	if tried != "colab-d" {
		t.Errorf("same-pool peer should be tried, got %q: %s", tried, fatal.fatal)
	}
	h := readColabHealth(t, r.mgr.Colab.HealthPath)
	if h["colab-c"].ConsecutiveFailures != 2 || h["colab-c"].CooldownUntil <= time.Now().Unix() ||
		h["colab"].ConsecutiveFailures != 0 {
		t.Errorf("record the 1006 only on its concrete lease, got %+v", h)
	}
	if n := inflightTotal(r.mgr); n != 0 {
		t.Fatalf("failed preparation leaked %d reservations", n)
	}
}

func TestMigrationPoolTriedWinnerDoesNotHidePeer(t *testing.T) {
	r, _, _ := migrationPoolRunner(t, "colab", time.Now(), "colab-a", "colab-b")
	winner := migrationPoolSource(t, r, "colab-a")
	tried := &migrationTried{}
	tried.mark(winner)
	got, ok, why := r.migrationTargetWithReason(time.Now().Add(3*time.Second), tried, 5*time.Second)
	r.inflight.holdTarget(got)
	if !ok || got.Lease.Backend != "colab-b" || got.Inflight != "colab-b" {
		t.Fatalf("exclude tried generation before ranking and claiming: got %+v, reason=%s", got, why)
	}
	if n := inflightTotal(r.mgr); n != 1 {
		t.Fatalf("should hold just the selected peer's claim, got %d", n)
	}
	r.inflight.releaseAll()
	if n := inflightTotal(r.mgr); n != 0 {
		t.Fatalf("release left %d reservations", n)
	}
}

func TestMigrationPoolSoleCooldownBeyondBudget(t *testing.T) {
	c := newVClock()
	r, _, leases := migrationPoolRunner(t, "kaggle", c.now(), "kaggle-balsercamps-2")
	r.nowFn, r.sleepFn = c.now, c.sleep
	// This entry isn't a preflight candidate and must not trigger even a 1s wait.
	for name, secs := range map[string]int{leases[0].Backend: 709, "not-in-any-pool": 1} {
		if err := r.mgr.Colab.NoteFailure(name, "cooling", c.now(), 1, secs); err != nil {
			t.Fatal(err)
		}
	}
	cfg := migrationConfigFromEnv()
	cfg.total = 10 * time.Minute
	ledger := newMigrationLedger(c.now(), cfg)
	got, ok, why := r.migrationTargetLedger(ledger.deadline, &migrationTried{}, cfg.recheck, ledger)
	r.inflight.holdTarget(got)
	if ok || c.waited() != 0 || ledger.attempts != 0 || ledger.cooldownWaits != 0 {
		t.Fatalf("unreachable thaw must exhaust immediately: target=%+v waited=%s %s; %s", got, c.waited(), ledger.text(), why)
	}
	if !strings.Contains(why, "kaggle-balsercamps-2") || !strings.Contains(why, "cooldown") ||
		!strings.Contains(why, "冷却等不起") || strings.Contains(why, "not-in-any-pool") {
		t.Fatalf("expected candidate-specific cooldown exhaustion, got %q", why)
	}
	if n := inflightTotal(r.mgr); n != 0 {
		t.Fatalf("rejected candidate leaked %d reservations", n)
	}
}
