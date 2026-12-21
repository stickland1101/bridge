package bridgedb

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func clearDBEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{EnableEnv, ModeEnv, DualWriteEnv, WriteEnv, ReadEnv, DefaultPathEnv} {
		t.Setenv(k, "")
	}
}

func TestPhase1ConfigSwitchesDefaultOffAndPrecedence(t *testing.T) {
	clearDBEnv(t)
	for _, d := range []string{"lane_queue", "relay", "dash", "provider_status"} {
		if EnabledFor(d) || WriteEnabledFor(d) || ReadRequestedFor(d) {
			t.Fatalf("default %s must be disabled", d)
		}
		if got := WriteConfiguredPath(d); got != "" {
			t.Fatalf("default WriteConfiguredPath(%s)=%q", d, got)
		}
		if got := ConfiguredPath(d); got != "" {
			t.Fatalf("default ConfiguredPath(%s)=%q", d, got)
		}
	}
	if _, err := OpenConfigured(context.Background(), Options{Path: filepath.Join(t.TempDir(), "x.db")}, "relay"); err != nil {
		t.Fatalf("OpenConfigured disabled must be no-op: %v", err)
	}

	t.Setenv(EnableEnv, "lane_queue")
	if !EnabledFor("lane_queue") || EnabledFor("relay") {
		t.Fatal("domain allowlist not applied")
	}
	if got := WriteConfiguredPath("lane_queue"); got == "" {
		t.Fatal("writer path empty for enabled domain")
	}
	if got := WriteConfiguredPath("relay"); got != "" {
		t.Fatal("writer path set for disabled domain")
	}
	if got := ConfiguredPath("dash"); got == "" {
		t.Fatal("dash should see path when a DB domain is enabled")
	}

	t.Setenv(WriteEnv, "0")
	if WriteEnabledFor("lane_queue") || WriteConfiguredPath("lane_queue") != "" {
		t.Fatal("BRIDGE_DB_WRITE=0 must kill writes")
	}
	if !EnabledFor("lane_queue") {
		t.Fatal("kill switch should not erase domain enablement")
	}
	t.Setenv(WriteEnv, "lane_queue")
	if !WriteEnabledFor("lane_queue") {
		t.Fatal("write allowlist should allow lane_queue")
	}

	t.Setenv(EnableEnv, "")
	t.Setenv(WriteEnv, "")
	t.Setenv(ReadEnv, "relay")
	if EnabledFor("relay") || WriteEnabledFor("relay") {
		t.Fatal("BRIDGE_DB_READ must not enable writers")
	}
	if !ReadRequestedFor("relay") || ReadRequestedFor("lane_queue") {
		t.Fatal("BRIDGE_DB_READ allowlist wrong")
	}
	if WriteConfiguredPath("relay") != "" {
		t.Fatal("read-only flag must not produce writer path")
	}
	if ConfiguredPath("dash") == "" {
		t.Fatal("dash should see path when read requested")
	}

	t.Setenv(ReadEnv, "")
	t.Setenv(EnableEnv, "all")
	if !EnabledFor("lane_queue") || !EnabledFor("relay") || !EnabledFor("provider_status") {
		t.Fatal("all should enable all domains")
	}
	t.Setenv(EnableEnv, "")
	t.Setenv(DualWriteEnv, "1")
	if !EnabledFor("lane_queue") || !WriteEnabledFor("relay") {
		t.Fatal("BRIDGE_DB_DUAL_WRITE=1 should enable domains")
	}
	t.Setenv(DualWriteEnv, "")
	explicit := filepath.Join(t.TempDir(), "explicit.db")
	t.Setenv(DefaultPathEnv, explicit)
	if !WriteEnabledFor("relay") || WriteConfiguredPath("relay") != explicit {
		t.Fatal("explicit BRIDGE_DB path should opt in")
	}

	t.Setenv(ModeEnv, "service")
	if WriteConfiguredPath("relay") != "" || ConfiguredPath("dash") != "" {
		t.Fatal("service mode must not return an embedded path")
	}
	_, err := OpenConfigured(context.Background(), Options{Path: filepath.Join(t.TempDir(), "x.db")}, "relay")
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("service mode err=%v want ErrUnsupported", err)
	}
}

func TestReadOnlyOpenNoCreateNoRegisterAndNoMutation(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.db")
	if _, err := Open(context.Background(), Options{Path: missing, Role: "dash", ReadOnly: true}); err == nil {
		t.Fatal("read-only open of missing file should fail")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("read-only open created file: %v", err)
	}

	path := filepath.Join(dir, "bridge.db")
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	w, err := Open(context.Background(), Options{Path: path, Role: "laneq", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := w.UpsertLaneTicket(ctx, LaneTicket{
		TicketID: "t1", DispatchID: "d1", AgentType: "pi", State: "queued",
		EnqueuedAt: now.UnixMilli(), UpdatedAt: now.UnixMilli(), PayloadJSON: `{"model":"m"}`,
	}); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := w.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM instances`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	ro, err := Open(ctx, Options{Path: path, Role: "dash", ReadOnly: true, NoRegister: true})
	if err != nil {
		t.Fatalf("read-only open after close: %v", err)
	}
	defer ro.Close()
	if h := ro.Health(ctx); h.Status != "ok" || h.SchemaVersion < CurrentSchemaVersion {
		t.Fatalf("read-only health=%+v", h)
	}
	st, err := ro.LaneQueueStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Total != 1 || st.Queued != 1 {
		t.Fatalf("stats=%+v", st)
	}
	var after int
	if err := ro.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM instances`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("read-only open registered instance: before=%d after=%d", before, after)
	}
	if _, err := ro.UpsertLaneTicket(ctx, LaneTicket{
		TicketID: "t2", DispatchID: "d2", State: "queued",
	}); err == nil {
		t.Fatal("write on read-only store should fail")
	}
}

func TestNewerSchemaDegradesReadersAndWriters(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bridge.db")
	w, err := Open(context.Background(), Options{Path: path, Role: "laneq"})
	if err != nil {
		t.Fatal(err)
	}
	var futureVersion int
	if err := w.db.QueryRow(`SELECT MAX(version)+1 FROM schema_migrations`).Scan(&futureVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(`INSERT INTO schema_migrations(version,name,checksum,applied_at,applied_by)
		VALUES(?, 'future_migration','deadbeef',1,'test')`, futureVersion); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()

	ro, err := Open(context.Background(), Options{Path: path, Role: "dash", ReadOnly: true, NoRegister: true})
	if err != nil {
		t.Fatalf("newer read-only open should succeed degraded: %v", err)
	}
	h := ro.Health(context.Background())
	if h.Status != "degraded" || h.DegradedReason != "schema_newer" || h.SchemaVersion != futureVersion {
		t.Fatalf("health=%+v", h)
	}
	if _, err := ro.UpsertLaneTicket(context.Background(), LaneTicket{TicketID: "x", DispatchID: "x", State: "queued"}); err == nil {
		t.Fatal("degraded store must reject writes")
	}
	_ = ro.Close()

	rw, err := Open(context.Background(), Options{Path: path, Role: "relay"})
	if err != nil {
		t.Fatalf("newer write open should succeed degraded: %v", err)
	}
	defer rw.Close()
	if h := rw.Health(context.Background()); h.Status != "degraded" || h.DegradedReason != "schema_newer" {
		t.Fatalf("rw health=%+v", h)
	}
	if err := rw.SyncRelayGroups(context.Background(), nil, false); err == nil {
		t.Fatal("degraded store SyncRelayGroups must fail")
	}
}

func TestUpsertLaneTicketIdempotentMonotonicAndSecretFree(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(context.Background(), Options{Path: filepath.Join(dir, "bridge.db"), Role: "laneq"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	const secret = "super-secret-claim-token"
	base := LaneTicket{
		TicketID: "ticket-1", DispatchID: "disp-1", AgentType: "pi",
		WorkingDir: "/work/x", PromptRef: "ref-1",
		PayloadJSON: `{"model":"m","prompt_sha256":"abc"}`,
		State:       "queued", EnqueuedAt: 1000, UpdatedAt: 2000,
		ClaimToken: secret,
	}
	first, err := s.UpsertLaneTicket(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if first.State != "queued" || first.TicketID != "ticket-1" {
		t.Fatalf("first=%+v", first)
	}
	older := base
	older.State = "completed"
	older.UpdatedAt = 1500
	older.FinishedAt = 1400
	got, err := s.UpsertLaneTicket(ctx, older)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "queued" || got.FinishedAt != 0 || got.UpdatedAt != 2000 {
		t.Fatalf("older update regressed row: %+v", got)
	}
	newer := base
	newer.State = "completed"
	newer.UpdatedAt = 3000
	newer.FinishedAt = 2900
	newer.ClaimToken = ""
	got, err = s.UpsertLaneTicket(ctx, newer)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "completed" || got.FinishedAt != 2900 {
		t.Fatalf("newer update not applied: %+v", got)
	}
	var claimHash string
	if err := s.db.QueryRowContext(ctx,
		`SELECT claim_token_hash FROM lane_queue WHERE ticket_id=?`, "ticket-1").Scan(&claimHash); err != nil {
		t.Fatal(err)
	}
	if len(claimHash) != 64 {
		t.Fatalf("claim hash len=%d", len(claimHash))
	}
	if _, err := hex.DecodeString(claimHash); err != nil {
		t.Fatalf("claim hash not hex: %v", err)
	}
	if strings.Contains(claimHash, secret) || claimHash == secret {
		t.Fatal("raw claim token stored")
	}

	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(lane_queue)`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToLower(name), "prompt") && name != "prompt_ref" {
			t.Fatalf("unexpected prompt column %q", name)
		}
		if strings.Contains(strings.ToLower(name), "token") && name != "claim_token_hash" {
			t.Fatalf("unexpected token column %q", name)
		}
	}
	rows.Close()

	if _, err := s.UpsertLaneTicket(ctx, LaneTicket{TicketID: "bad", DispatchID: "bad", State: "nope"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid state err=%v", err)
	}
	if _, err := s.UpsertLaneTicket(ctx, LaneTicket{TicketID: "bad", DispatchID: "bad", State: "queued", EstMB: -1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("negative est_mb err=%v", err)
	}
}

func TestQueryLaneQueueOrderingAndStats(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(context.Background(), Options{Path: filepath.Join(dir, "bridge.db"), Role: "laneq"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	in := []LaneTicket{
		{TicketID: "q1", DispatchID: "d1", State: "queued", Priority: 1, EnqueuedAt: 100, UpdatedAt: 100},
		{TicketID: "q2", DispatchID: "d2", State: "queued", Priority: 5, EnqueuedAt: 200, UpdatedAt: 200},
		{TicketID: "done", DispatchID: "d3", State: "completed", Priority: 9, EnqueuedAt: 50, UpdatedAt: 300},
		{TicketID: "unk", DispatchID: "d4", State: "unknown", Priority: 0, EnqueuedAt: 10, UpdatedAt: 400},
		{TicketID: "grant", DispatchID: "d5", State: "granted", Priority: 2, EnqueuedAt: 120, UpdatedAt: 500},
	}
	for _, tkt := range in {
		if _, err := s.UpsertLaneTicket(ctx, tkt); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.QueryLaneQueue(ctx, LaneQueueQuery{})
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, r := range rows {
		order = append(order, r.TicketID)
	}
	want := []string{"q2", "q1", "grant", "unk", "done"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("order=%v want=%v", order, want)
	}
	filtered, err := s.QueryLaneQueue(ctx, LaneQueueQuery{State: "queued", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 1 || filtered[0].TicketID != "q2" {
		t.Fatalf("filtered=%+v", filtered)
	}
	st, err := s.LaneQueueStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Total != 5 || st.Queued != 2 || st.Granted != 1 || st.Completed != 1 ||
		st.Unknown != 1 || st.Depth != 2 || st.OldestQueuedAt != 100 {
		t.Fatalf("stats=%+v", st)
	}
	if got, err := s.GetLaneTicket(ctx, "d2"); err != nil || got.TicketID != "q2" {
		t.Fatalf("GetLaneTicket by dispatch = %+v, %v", got, err)
	}
	if _, err := s.GetLaneTicket(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing ticket err=%v", err)
	}
}

func TestRelayGroupSyncListAndPrune(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	s, err := Open(context.Background(), Options{
		Path: filepath.Join(dir, "bridge.db"), Role: "relay",
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	ms := now.UnixMilli()
	seed := []RelayGroup{
		{Name: "a", Listen: "127.0.0.1:18881", Enabled: true, UpdatedAt: ms - 1000, MetadataJSON: `{"v":1}`},
		{Name: "b", Listen: "127.0.0.1:18882", Enabled: false, UpdatedAt: ms - 120000},
		{Name: "d", Listen: "127.0.0.1:18884", Enabled: true, UpdatedAt: ms - 5000},
	}
	if err := s.SyncRelayGroups(ctx, seed, false); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListRelayGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].Name != "a" || rows[1].Name != "b" || rows[2].Name != "d" {
		t.Fatalf("rows=%+v", rows)
	}
	if rows[0].RelayGroupID != StableID("relay_group", "a") {
		t.Fatalf("stable id mismatch: %s", rows[0].RelayGroupID)
	}
	if rows[0].ControlState != "active" || rows[1].ControlState != "disabled" {
		t.Fatalf("control states: %+v", rows)
	}
	if err := s.SyncRelayGroups(ctx, []RelayGroup{{
		Name: "a", Listen: "127.0.0.1:18881", Enabled: true, UpdatedAt: ms,
	}}, true); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ListRelayGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Name != "a" || rows[1].Name != "d" {
		t.Fatalf("after prune rows=%+v", rows)
	}
	got, err := s.GetRelayGroup(ctx, "a")
	if err != nil || got.Listen != "127.0.0.1:18881" || !got.Enabled {
		t.Fatalf("get a=%+v err=%v", got, err)
	}
	if _, err := s.GetRelayGroup(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing relay err=%v", err)
	}
	if err := s.SyncRelayGroups(ctx, []RelayGroup{{Name: "x"}, {Name: "x"}}, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate err=%v", err)
	}
	if err := s.SyncRelayGroups(ctx, []RelayGroup{{Name: "x", ControlState: "weird"}}, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad state err=%v", err)
	}
}

func TestDashConfiguredPathIncludesCollectionDomains(t *testing.T) {
	clearDBEnv(t)
	if got := ConfiguredPath("dash"); got != "" {
		t.Fatalf("default dash path=%q want empty", got)
	}
	for _, domain := range []string{"components", "leases", "sessions", "events"} {
		t.Setenv(ReadEnv, domain)
		if got := ConfiguredPath("dash"); got == "" {
			t.Fatalf("dash path empty when %s is requested", domain)
		}
	}
	t.Setenv(ReadEnv, "provider_status")
	if got := ConfiguredPath("dash"); got != "" {
		t.Fatalf("provider_status must not activate the dash DB path, got %q", got)
	}
}
