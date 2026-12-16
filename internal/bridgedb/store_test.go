package bridgedb

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func openTest(t *testing.T, dir, role, source string) *Store {
	t.Helper()
	s, err := Open(context.Background(), Options{
		Path: filepath.Join(dir, "bridge.db"), Role: role, Source: source,
		NoRegister: false,
	})
	if err != nil {
		t.Fatalf("Open(%s/%s): %v", role, source, err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestStandaloneInitIdempotentAndAllTables(t *testing.T) {
	roles := []struct{ role, source string }{
		{"dash", SourceBridge},
		{"relay", SourceBridge},
		{"laneq", SourceBridge},
		{"colab-lab", SourceColabLab},
		{"kaggle", SourceKaggle},
	}
	for _, tc := range roles {
		t.Run(tc.role, func(t *testing.T) {
			dir := t.TempDir()
			s := openTest(t, dir, tc.role, tc.source)
			ctx := context.Background()
			h := s.Health(ctx)
			if h.Status != "ok" || h.SchemaVersion != CurrentSchemaVersion {
				t.Fatalf("health=%+v", h)
			}
			if h.InstanceID == "" || s.InstanceID() == "" {
				t.Fatal("instance UUID was not created")
			}
			if err := s.HeartbeatInstance(ctx, "active"); err != nil {
				t.Fatalf("heartbeat instance: %v", err)
			}
			// Missing peers are simply empty state, not an Open error.
			for _, table := range []string{"lane_queue", "leases", "events", "provider_status", "relay_agents"} {
				var n int
				if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
					t.Fatalf("count %s: %v", table, err)
				}
				if n != 0 {
					t.Fatalf("%s has %d rows in standalone init", table, n)
				}
			}
			// Reopening applies nothing and remains healthy (idempotent init).
			if err := s.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}
			s2 := openTest(t, dir, tc.role, tc.source)
			if h2 := s2.Health(ctx); h2.Status != "ok" || h2.SchemaVersion != CurrentSchemaVersion {
				t.Fatalf("reopen health=%+v", h2)
			}
			var instances, migrationCount int
			if err := s2.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM instances`).Scan(&instances); err != nil {
				t.Fatal(err)
			}
			if instances != 2 {
				t.Fatalf("instances=%d want 2", instances)
			}
			if err := s2.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&migrationCount); err != nil {
				t.Fatal(err)
			}
			if migrationCount != len(migrations) {
				t.Fatalf("schema_migrations=%d want %d", migrationCount, len(migrations))
			}
			st, err := os.Stat(filepath.Join(dir, "bridge.db"))
			if err != nil {
				t.Fatal(err)
			}
			if st.Mode().Perm() != 0o600 {
				t.Fatalf("db mode=%o want 600", st.Mode().Perm())
			}
		})
	}
}

func TestSchemaHasRequiredTablesAndNoCredentialColumns(t *testing.T) {
	dir := t.TempDir()
	s := openTest(t, dir, "dash", SourceBridge)
	ctx := context.Background()
	required := []string{
		"lane_queue", "lanes", "sessions", "lease_queue", "leases",
		"lease_transitions", "backends", "executors", "events",
		"provider_status", "provider_status_history", "relay_groups",
		"relay_agents", "cred_audit", "dash_snapshots", "metrics_samples",
		"schema_migrations", "instances", "outbox", "idempotency_keys",
		"advisory_locks", "affinity", "placement_pins", "tasks", "dispatches",
		"receipts", "lane_inbox", "agent_ops", "runtime_state",
		"lane_bindings", "messages", "message_deliveries", "message_acks",
		"topic_subscriptions", "mailbox_cursors",
	}
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		have[name] = true
	}
	rows.Close()
	for _, name := range required {
		if !have[name] {
			t.Errorf("missing table %s", name)
		}
	}
	// cred_audit is metadata-only: no plaintext token, token hash, secret,
	// password, key, or ciphertext columns.
	colRows, err := s.db.QueryContext(ctx, `PRAGMA table_info(cred_audit)`)
	if err != nil {
		t.Fatal(err)
	}
	defer colRows.Close()
	forbidden := map[string]bool{
		"token": true, "token_hash": true, "token_sha256": true, "secret": true,
		"password": true, "key": true, "ciphertext": true, "credential": true,
	}
	for colRows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := colRows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		if forbidden[name] {
			t.Errorf("cred_audit has forbidden secret column %q", name)
		}
	}
}

func TestNewerSchemaStartsDegraded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bridge.db")
	s, err := Open(context.Background(), Options{Path: path, Role: "dash"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO schema_migrations(version,name,checksum,applied_at,applied_by)
		VALUES((SELECT MAX(version)+1 FROM schema_migrations),'future','x',1,'test')`); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	// Newer schema must not crash startup; it opens read-only degraded.
	s2, err := Open(context.Background(), Options{Path: path, Role: "dash"})
	if err != nil {
		t.Fatalf("open newer schema returned error: %v", err)
	}
	defer s2.Close()
	h := s2.Health(context.Background())
	if h.Status != "degraded" || h.DegradedReason != "schema_newer" || h.SchemaVersion != CurrentSchemaVersion+1 {
		t.Fatalf("health=%+v", h)
	}
	if _, err := s2.AppendEvent(context.Background(), EventInput{Kind: "test"}); err == nil {
		t.Fatal("degraded store accepted a write")
	}
}

func TestLaneQueueClaimHeartbeatComplete(t *testing.T) {
	dir := t.TempDir()
	s := openTest(t, dir, "laneq", SourceBridge)
	ctx := context.Background()

	t1, dedup, err := s.EnqueueLane(ctx, LaneEnqueueInput{DispatchID: "d-low", Priority: 1, AgentType: "pi", WorkingDir: "/work"})
	if err != nil || dedup {
		t.Fatalf("enqueue low: ticket=%+v dedup=%v err=%v", t1, dedup, err)
	}
	t2, dedup, err := s.EnqueueLane(ctx, LaneEnqueueInput{DispatchID: "d-high", Priority: 10, AgentType: "pi", WorkingDir: "/work"})
	if err != nil || dedup {
		t.Fatalf("enqueue high: %v %v", dedup, err)
	}
	dup, dedup, err := s.EnqueueLane(ctx, LaneEnqueueInput{DispatchID: "d-low", Priority: 99})
	if err != nil || !dedup || dup.TicketID != t1.TicketID {
		t.Fatalf("dedup: ticket=%+v dedup=%v err=%v", dup, dedup, err)
	}

	got, err := s.ClaimLane(ctx, "worker-1", time.Minute)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if got.TicketID != t2.TicketID || got.State != "granted" || got.ClaimToken == "" || got.Attempts != 1 {
		t.Fatalf("claimed=%+v want %s", got, t2.TicketID)
	}
	// Only the hash is stored.
	var storedHash string
	if err := s.db.QueryRowContext(ctx, `SELECT claim_token_hash FROM lane_queue WHERE ticket_id=?`, got.TicketID).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	if storedHash == "" || storedHash == got.ClaimToken {
		t.Fatal("claim token was not stored as a hash")
	}
	if err := s.HeartbeatLane(ctx, got.TicketID, "wrong-token", time.Minute); !errors.Is(err, ErrConflict) {
		t.Fatalf("heartbeat wrong token err=%v", err)
	}
	if err := s.HeartbeatLane(ctx, got.TicketID, got.ClaimToken, time.Minute); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if err := s.CompleteLane(ctx, got.TicketID, got.ClaimToken, "completed", ""); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if err := s.HeartbeatLane(ctx, got.TicketID, got.ClaimToken, time.Minute); !errors.Is(err, ErrConflict) {
		t.Fatalf("heartbeat completed err=%v", err)
	}

	got2, err := s.ClaimLane(ctx, "worker-2", time.Minute)
	if err != nil {
		t.Fatalf("claim second: %v", err)
	}
	if got2.TicketID != t1.TicketID {
		t.Fatalf("claimed %s want %s", got2.TicketID, t1.TicketID)
	}
	if _, err := s.ClaimLane(ctx, "worker-2", time.Minute); !errors.Is(err, ErrNoTicket) {
		t.Fatalf("empty claim err=%v", err)
	}

	// Expired/not-yet-due tickets are skipped.
	now := time.Now().UnixMilli()
	if _, _, err := s.EnqueueLane(ctx, LaneEnqueueInput{DispatchID: "d-expired", ExpiresAtMS: now - 1000}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.EnqueueLane(ctx, LaneEnqueueInput{DispatchID: "d-future", NotBeforeMS: now + 60000}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimLane(ctx, "worker-3", time.Minute); !errors.Is(err, ErrNoTicket) {
		t.Fatalf("expired/future claim err=%v", err)
	}
}

func TestLaneDoubleHeartbeatExpirySemantics(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	nowMS := func() int64 { return now.UnixMilli() }
	s, err := Open(context.Background(), Options{
		Path: filepath.Join(dir, "bridge.db"), Role: "laneq", Source: SourceBridge,
		NoRegister: true, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if _, _, err := s.EnqueueLane(ctx, LaneEnqueueInput{DispatchID: "d-double"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ClaimLaneWithTTLs(ctx, "worker-1", 10*time.Second, 60*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got.LeaseHeartbeatAt != LeaseHeartbeat(nowMS()) || got.ProgressHeartbeatAt != ProgressHeartbeat(nowMS()) {
		t.Fatalf("claim heartbeat fields=%+v", got)
	}
	if got.LeaseExpiresAt != nowMS()+10_000 || got.ProgressExpiresAt != nowMS()+60_000 {
		t.Fatalf("claim expiry fields=%+v", got)
	}
	token := got.ClaimToken
	if token == "" {
		t.Fatal("claim did not return a token")
	}

	now = now.Add(20 * time.Second)
	sweep, err := s.SweepLaneClaims(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(sweep.Released) != 0 || len(sweep.LivenessExpiredOnly) != 1 {
		t.Fatalf("liveness-only sweep=%+v", sweep)
	}
	if sweep.LivenessExpiredOnly[0].State != "granted" {
		t.Fatalf("liveness-only ticket state=%s", sweep.LivenessExpiredOnly[0].State)
	}

	if err := s.HeartbeatLaneProgress(ctx, got.TicketID, token, 60*time.Second); err != nil {
		t.Fatalf("progress heartbeat after liveness expiry: %v", err)
	}
	var leaseExp, progressExp int64
	if err := s.db.QueryRowContext(ctx, `SELECT lease_expires_at, progress_expires_at FROM lane_queue WHERE ticket_id=?`, got.TicketID).Scan(&leaseExp, &progressExp); err != nil {
		t.Fatal(err)
	}
	if leaseExp != nowMS()-10_000 || progressExp != nowMS()+60_000 {
		t.Fatalf("after progress heartbeat lease_exp=%d progress_exp=%d", leaseExp, progressExp)
	}

	now = now.Add(61 * time.Second)
	sweep, err = s.SweepLaneClaims(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(sweep.Released) != 1 || sweep.Released[0].TicketID != got.TicketID {
		t.Fatalf("progress-expiry sweep=%+v", sweep)
	}
	rel := sweep.Released[0]
	if rel.State != "queued" || rel.OwnerInstanceID != "" || rel.ClaimToken != "" ||
		rel.GrantedAt != 0 || rel.LeaseExpiresAt != 0 || rel.ProgressExpiresAt != 0 ||
		rel.LeaseHeartbeatAt != 0 || rel.ProgressHeartbeatAt != 0 {
		t.Fatalf("released ticket=%+v", rel)
	}
	var storedHash string
	if err := s.db.QueryRowContext(ctx, `SELECT claim_token_hash FROM lane_queue WHERE ticket_id=?`, got.TicketID).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	if storedHash != "" {
		t.Fatalf("released ticket kept token hash %q", storedHash)
	}
	if err := s.HeartbeatLane(ctx, got.TicketID, token, time.Minute); !errors.Is(err, ErrConflict) {
		t.Fatalf("heartbeat old released token err=%v", err)
	}
	got2, err := s.ClaimLaneWithTTLs(ctx, "worker-2", 10*time.Second, 60*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got2.TicketID != got.TicketID || got2.ClaimToken == token || got2.Attempts != 2 {
		t.Fatalf("reclaim=%+v original token=%q", got2, token)
	}
}

func TestLaneQueueAttemptEpochFencing(t *testing.T) {
	dir := t.TempDir()
	s := openTest(t, dir, "laneq", SourceBridge)
	ctx := context.Background()

	if err := ValidateAttemptEpoch(1, 0); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("ValidateAttemptEpoch(1,0) err=%v want ErrStaleEpoch", err)
	}
	if err := ValidateAttemptEpoch(1, 1); err != nil {
		t.Fatalf("ValidateAttemptEpoch(1,1) err=%v", err)
	}

	enq, _, err := s.EnqueueLane(ctx, LaneEnqueueInput{DispatchID: "epoch-1", AgentType: "pi", WorkingDir: "/work"})
	if err != nil {
		t.Fatal(err)
	}
	a1, err := s.ClaimLane(ctx, "worker-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if a1.TicketID != enq.TicketID || a1.Attempts != 1 || a1.Epoch != 1 {
		t.Fatalf("first claim=%+v want attempts=1 epoch=1", a1)
	}
	// No epoch / old epoch cannot heartbeat the fenced ticket.
	if err := s.HeartbeatLaneFenced(ctx, a1.TicketID, a1.ClaimToken, 0, time.Minute); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("epoch 0 heartbeat err=%v want ErrStaleEpoch", err)
	}

	// Simulate the ticket returning to queued and being claimed again: the
	// second claim advances epoch to 2 (phase-2 requeue API will do this).
	if _, err := s.db.ExecContext(ctx, `UPDATE lane_queue SET state='queued',owner_instance_id='',claim_token_hash='',granted_at=0,lease_expires_at=0,finished_at=0 WHERE ticket_id=?`, a1.TicketID); err != nil {
		t.Fatal(err)
	}
	a2, err := s.ClaimLane(ctx, "worker-2", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if a2.TicketID != a1.TicketID || a2.Attempts != 2 || a2.Epoch != 2 {
		t.Fatalf("second claim=%+v want attempts=2 epoch=2", a2)
	}

	// A stale attempt (epoch 1) is rejected on every fenced write path.
	if err := s.HeartbeatLaneFenced(ctx, a2.TicketID, a2.ClaimToken, 1, time.Minute); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("old epoch heartbeat err=%v want ErrStaleEpoch", err)
	}
	if err := s.CompleteLaneFenced(ctx, a2.TicketID, a2.ClaimToken, 1, "completed", ""); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("old epoch complete err=%v want ErrStaleEpoch", err)
	}
	// The current epoch (2) is accepted.
	if err := s.HeartbeatLaneFenced(ctx, a2.TicketID, a2.ClaimToken, a2.Epoch, time.Minute); err != nil {
		t.Fatalf("current epoch heartbeat: %v", err)
	}
	if err := s.CompleteLaneFenced(ctx, a2.TicketID, a2.ClaimToken, a2.Epoch, "completed", ""); err != nil {
		t.Fatalf("current epoch complete: %v", err)
	}
	var state string
	var epoch int64
	if err := s.db.QueryRowContext(ctx, `SELECT state,epoch FROM lane_queue WHERE ticket_id=?`, a2.TicketID).Scan(&state, &epoch); err != nil {
		t.Fatal(err)
	}
	if state != "completed" || epoch != 2 {
		t.Fatalf("final state=%q epoch=%d want completed/2", state, epoch)
	}
}

// TestUpsertLaneTicketEpochNeverRewinds is the v2 regression for the
// unified-mirror path: a stale mirror carrying an older epoch must not
// rewind lane_queue.epoch and un-fence a newer attempt, while a forward
// mirror still advances it.
func TestUpsertLaneTicketEpochNeverRewinds(t *testing.T) {
	s, err := Open(context.Background(), Options{Path: filepath.Join(t.TempDir(), "bridge.db"), Role: "laneq"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	base := LaneTicket{
		TicketID: "epoch-mirror", DispatchID: "epoch-mirror-d", AgentType: "pi",
		WorkingDir: "/work/x", State: "granted", Epoch: 2,
		EnqueuedAt: 1000, UpdatedAt: 2000,
	}
	got, err := s.UpsertLaneTicket(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if got.Epoch != 2 {
		t.Fatalf("first upsert epoch=%d want 2", got.Epoch)
	}
	stale := base
	stale.Epoch = 1
	stale.UpdatedAt = 3000 // newer row timestamp, older fencing epoch
	got, err = s.UpsertLaneTicket(ctx, stale)
	if err != nil {
		t.Fatal(err)
	}
	if got.Epoch != 2 {
		t.Fatalf("stale mirror rewound epoch to %d want 2", got.Epoch)
	}
	forward := base
	forward.Epoch = 3
	forward.UpdatedAt = 4000
	got, err = s.UpsertLaneTicket(ctx, forward)
	if err != nil {
		t.Fatal(err)
	}
	if got.Epoch != 3 {
		t.Fatalf("forward mirror epoch=%d want 3", got.Epoch)
	}
}

func TestLaneQueueConcurrentClaimsAreUnique(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bridge.db")
	s1, err := Open(context.Background(), Options{Path: path, Role: "laneq", NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close()
	s2, err := Open(context.Background(), Options{Path: path, Role: "laneq", NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	ctx := context.Background()
	for i := 0; i < 8; i++ {
		if _, _, err := s1.EnqueueLane(ctx, LaneEnqueueInput{DispatchID: "con-" + string(rune('a'+i))}); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := s1
			if i%2 == 1 {
				s = s2
			}
			ticket, err := s.ClaimLane(ctx, "worker", time.Minute)
			if err != nil {
				t.Errorf("claim %d: %v", i, err)
				return
			}
			mu.Lock()
			seen[ticket.TicketID]++
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	if len(seen) != 8 {
		t.Fatalf("unique claimed tickets=%d want 8 (%v)", len(seen), seen)
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("ticket %s claimed %d times", id, n)
		}
	}
}

func TestLeaseLifecycleAndHistory(t *testing.T) {
	dir := t.TempDir()
	s := openTest(t, dir, "colab-lab", SourceColabLab)
	ctx := context.Background()

	req, err := s.RequestLease(ctx, LeaseRequestInput{Kind: "colab", Backend: "colab-a", Account: "acct-1"})
	if err != nil {
		t.Fatalf("request lease: %v", err)
	}
	if req.State != "queued" || req.RequestID == "" {
		t.Fatalf("lease request=%+v", req)
	}
	lease, err := s.CreateLease(ctx, LeaseInput{RequestID: req.RequestID, Kind: "colab", Backend: "colab-a", Account: "acct-1"})
	if err != nil {
		t.Fatalf("create lease: %v", err)
	}
	if lease.State != LeaseRequested {
		t.Fatalf("initial state=%s", lease.State)
	}
	if _, err := s.TransitionLease(ctx, lease.LeaseID, LeaseActive, "", ""); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("requested->active err=%v", err)
	}
	if _, err := s.TransitionLease(ctx, lease.LeaseID, LeaseLost, "", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("lost without reason err=%v", err)
	}
	steps := []struct {
		to, reason string
	}{
		{LeaseStarting, "boot"},
		{LeaseActive, "ready"},
		{LeaseDraining, "rotate"},
		{LeaseStopped, "done"},
	}
	var cur Lease
	for _, step := range steps {
		cur, err = s.TransitionLease(ctx, lease.LeaseID, step.to, step.reason, "colab-ctrl")
		if err != nil {
			t.Fatalf("transition -> %s: %v", step.to, err)
		}
		if cur.State != step.to {
			t.Fatalf("state=%s want %s", cur.State, step.to)
		}
	}
	if cur.StartingAt == 0 || cur.ActiveAt == 0 || cur.DrainingAt == 0 || cur.StoppedAt == 0 {
		t.Fatalf("missing lifecycle timestamps: %+v", cur)
	}
	if cur.Reason != "done" {
		t.Fatalf("reason=%q", cur.Reason)
	}
	if _, err := s.TransitionLease(ctx, lease.LeaseID, LeaseStarting, "again", ""); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("stopped->starting err=%v", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT from_state,to_state,reason FROM lease_transitions WHERE lease_id=? ORDER BY transition_id`, lease.LeaseID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var from, to, reason string
		if err := rows.Scan(&from, &to, &reason); err != nil {
			t.Fatal(err)
		}
		got = append(got, from+">"+to+":"+reason)
	}
	want := []string{
		"requested>starting:boot", "starting>active:ready",
		"active>draining:rotate", "draining>stopped:done",
	}
	if len(got) != len(want) {
		t.Fatalf("history=%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("history[%d]=%q want %q", i, got[i], want[i])
		}
	}
}

func TestEventsProviderStatusAndCredAudit(t *testing.T) {
	dir := t.TempDir()
	s := openTest(t, dir, "colab-lab", SourceColabLab)
	ctx := context.Background()

	ev1, err := s.AppendEvent(ctx, EventInput{Level: "info", Kind: "session.start", Trace: "tr-1", Message: "started", DedupeKey: "k1"})
	if err != nil {
		t.Fatalf("append event: %v", err)
	}
	evDup, err := s.AppendEvent(ctx, EventInput{Level: "info", Kind: "session.start", Trace: "tr-1", Message: "duplicate", DedupeKey: "k1"})
	if err != nil {
		t.Fatalf("append duplicate: %v", err)
	}
	if evDup.Seq != ev1.Seq || evDup.EventID != ev1.EventID {
		t.Fatalf("dedupe returned %+v want %+v", evDup, ev1)
	}
	if _, err := s.AppendEvent(ctx, EventInput{Level: "error", Kind: "session.end", Trace: "tr-1", Message: "failed"}); err != nil {
		t.Fatal(err)
	}
	events, err := s.QueryEvents(ctx, EventQuery{Trace: "tr-1", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("events=%d want 2", len(events))
	}
	errorsOnly, err := s.QueryEvents(ctx, EventQuery{Level: "error", AfterSeq: ev1.Seq, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(errorsOnly) != 1 || errorsOnly[0].Kind != "session.end" {
		t.Fatalf("error query=%+v", errorsOnly)
	}

	p1, err := s.UpsertProviderStatus(ctx, ProviderStatusInput{Provider: "colab", Backend: "colab-a", Kind: "leased", State: "starting", HealthOK: false})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := s.UpsertProviderStatus(ctx, ProviderStatusInput{Provider: "colab", Backend: "colab-a", Kind: "leased", State: "active", HealthOK: true, SessionsActive: 1, SessionsMax: 2})
	if err != nil {
		t.Fatal(err)
	}
	if p1.UpdatedAt == 0 || p2.UpdatedAt == 0 {
		t.Fatal("provider status missing timestamp")
	}
	list, err := s.ListProviderStatus(ctx, SourceColabLab)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].State != "active" || !list[0].HealthOK || list[0].SessionsActive != 1 {
		t.Fatalf("current provider status=%+v", list)
	}
	var hist int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM provider_status_history`).Scan(&hist); err != nil {
		t.Fatal(err)
	}
	if hist != 2 {
		t.Fatalf("provider history=%d want 2", hist)
	}

	if err := s.AppendCredAudit(ctx, CredAuditInput{Action: "capability.issue", Kind: "git", Trace: "tr-1", Decision: "allow"}); err != nil {
		t.Fatalf("append cred audit: %v", err)
	}
	var audits int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM cred_audit`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("cred audits=%d", audits)
	}
	if err := s.AppendCredAudit(ctx, CredAuditInput{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty cred action err=%v", err)
	}
}
