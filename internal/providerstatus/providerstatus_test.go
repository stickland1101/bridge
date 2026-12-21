package providerstatus

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	_ "modernc.org/sqlite"
)

func sampleStatus(provider string, updatedAt int64) Status {
	return Status{
		Provider: provider, Kind: "leased", UpdatedAt: updatedAt,
		Backends: []Backend{
			{
				Name: "colab-a", State: "healthy", HealthOK: true, Load: 0.42, MemPct: 61.5,
				Sessions: Sessions{Active: 2, Max: 5},
				Lease:    &Lease{Role: "primary", RemainingS: 1200, ExpiresAt: updatedAt + 1200},
				Region:   "us-central1", Size: "g2-standard-8",
				InstanceID: "11111111-1111-4111-8111-111111111111", Priority: 3,
			},
			{
				Name: "colab-b", State: "offline", HealthOK: false,
				Sessions:   Sessions{Active: 0},
				Balance:    &Balance{Amount: 12.5, Currency: "USD", RunwayH: 4.5},
				InstanceID: "22222222-2222-4222-8222-222222222222",
			},
		},
		Events: []Event{
			{TS: updatedAt - 30, Event: "health", Backend: "colab-a", Detail: "health probe ok"},
			{TS: updatedAt - 10, Event: "error", Backend: "colab-b", Detail: "bearer abcdefghijklmnop ghp_1234567890abcdef failed"},
		},
	}
}

func TestWriteDualWriteSuccessAndIdempotentRetry(t *testing.T) {
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "provider-status.d", "colab-lab.json")
	dbPath := filepath.Join(dir, "state", "bridge.db")
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	var logs []string
	w := NewWriter(Options{
		Path: statusPath, DBPath: dbPath,
		Now:  func() time.Time { return now },
		Logf: func(format string, args ...any) { logs = append(logs, format) },
	})
	ctx := context.Background()
	st := sampleStatus("colab-lab", 1796497955)
	if err := w.Write(ctx, st); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(logs) != 0 {
		t.Fatalf("unexpected warn logs: %v", logs)
	}
	stats := w.Stats()
	if stats.JSONWrites != 1 || stats.MirrorWrites != 1 || stats.MirrorFailures != 0 || stats.MirrorSkips != 0 {
		t.Fatalf("stats=%+v", stats)
	}
	if stats.DBPath != dbPath || stats.LastMirrorErr != "" {
		t.Fatalf("stats path/err=%+v", stats)
	}

	// JSON remains the authoritative file and preserves the frozen contract
	// (explicit null balance/lease, null unknown sessions.max).
	info, err := os.Stat(statusPath)
	if err != nil {
		t.Fatalf("stat JSON: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("JSON mode=%o want 600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("JSON decode: %v", err)
	}
	backends, _ := doc["backends"].([]any)
	if len(backends) != 2 {
		t.Fatalf("JSON backends=%v", doc["backends"])
	}
	b1 := backends[0].(map[string]any)
	if _, ok := b1["balance"]; !ok || b1["balance"] != nil {
		t.Fatalf("resident-side lease backend must have explicit null balance: %v", b1)
	}
	if b1["lease"] == nil {
		t.Fatalf("leased backend lost lease in JSON: %v", b1)
	}
	b2 := backends[1].(map[string]any)
	if _, ok := b2["lease"]; !ok || b2["lease"] != nil {
		t.Fatalf("backend with balance must have explicit null lease: %v", b2)
	}
	sessions2 := b2["sessions"].(map[string]any)
	if _, ok := sessions2["max"]; !ok || sessions2["max"] != nil {
		t.Fatalf("unknown sessions.max must stay null: %v", sessions2)
	}
	loaded, err := LoadFile(statusPath)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if loaded.Provider != "colab-lab" || len(loaded.Backends) != 2 {
		t.Fatalf("loaded=%+v", loaded)
	}
	if !loaded.Backends[0].Sessions.MaxKnown() || loaded.Backends[1].Sessions.MaxKnown() {
		t.Fatalf("sessions maxKnown roundtrip wrong: %+v", loaded.Backends)
	}
	if loaded.Path != statusPath {
		t.Fatalf("loaded path=%q", loaded.Path)
	}

	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT source,provider,backend,kind,state,health_ok,load,mem_pct,sessions_active,sessions_max,instance_id,updated_at,payload_json FROM provider_status ORDER BY backend`)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		source, provider, backend, kind, state string
		health                                 int
		load, mem                              float64
		active, max                            int
		instanceID                             string
		updatedAt                              int64
		payload                                string
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.source, &r.provider, &r.backend, &r.kind, &r.state,
			&r.health, &r.load, &r.mem, &r.active, &r.max, &r.instanceID, &r.updatedAt, &r.payload); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	rows.Close()
	if len(got) != 2 {
		t.Fatalf("provider_status rows=%d got=%+v", len(got), got)
	}
	if got[0].source != bridgedb.SourceColabLab || got[0].provider != "colab-lab" || got[0].backend != "colab-a" ||
		got[0].kind != "leased" || got[0].state != "active" || got[0].health != 1 ||
		got[0].active != 2 || got[0].max != 5 ||
		got[0].updatedAt != 1796497955000 {
		t.Fatalf("current row a=%+v", got[0])
	}
	if got[1].backend != "colab-b" || got[1].state != "stopped" || got[1].health != 0 ||
		got[1].updatedAt != 1796497955000 {
		t.Fatalf("current row b=%+v", got[1])
	}
	if !strings.Contains(got[0].payload, `"region":"us-central1"`) ||
		!strings.Contains(got[0].payload, `"lease"`) ||
		!strings.Contains(got[1].payload, `"balance"`) {
		t.Fatalf("payload_json lost metadata: a=%s b=%s", got[0].payload, got[1].payload)
	}

	var hist int
	var histObserved int64
	if err := db.QueryRow(`SELECT COUNT(*), MIN(observed_at) FROM provider_status_history`).Scan(&hist, &histObserved); err != nil {
		t.Fatal(err)
	}
	if hist != 2 || histObserved != 1796497955000 {
		t.Fatalf("history count=%d observed=%d", hist, histObserved)
	}

	evRows, err := db.Query(`SELECT kind,level,backend,message,payload_json,COALESCE(dedupe_key,'') FROM events ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	type evRow struct {
		kind, level, backend, message, payload, dedupe string
	}
	var events []evRow
	for evRows.Next() {
		var e evRow
		if err := evRows.Scan(&e.kind, &e.level, &e.backend, &e.message, &e.payload, &e.dedupe); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	evRows.Close()
	if len(events) != 4 {
		t.Fatalf("events=%d got=%+v", len(events), events)
	}
	stateEvents, lifecycleEvents := 0, 0
	for _, e := range events {
		if e.dedupe == "" {
			t.Fatalf("event missing dedupe key: %+v", e)
		}
		if strings.Contains(e.message, "ghp_1234567890abcdef") || strings.Contains(e.message, "abcdefghijklmnop") ||
			strings.Contains(e.payload, "ghp_1234567890abcdef") || strings.Contains(e.payload, "abcdefghijklmnop") {
			t.Fatalf("secret leaked into DB event: %+v", e)
		}
		if len(e.message) > maxEventMessageBytes {
			t.Fatalf("message too long: %d", len(e.message))
		}
		switch e.kind {
		case "provider_status.state_changed":
			stateEvents++
			if e.level != "info" {
				t.Fatalf("state event level=%q", e.level)
			}
		case "provider_status.health":
			lifecycleEvents++
			if e.level != "info" {
				t.Fatalf("health event level=%q", e.level)
			}
		case "provider_status.error":
			lifecycleEvents++
			if e.level != "error" || !strings.Contains(e.message, "[redacted]") || !strings.Contains(strings.ToLower(e.message), "bearer [redacted]") {
				t.Fatalf("error event not sanitized/classified: %+v", e)
			}
		default:
			t.Fatalf("unexpected event kind %q", e.kind)
		}
	}
	if stateEvents != 2 || lifecycleEvents != 2 {
		t.Fatalf("state=%d lifecycle=%d", stateEvents, lifecycleEvents)
	}

	// A retry with the same snapshot must not duplicate state events or
	// lifecycle events (dedupe_key), while current/history append once per call.
	w2 := NewWriter(Options{Path: statusPath, DBPath: dbPath, Now: func() time.Time { return now }})
	if err := w2.Write(ctx, st); err != nil {
		t.Fatalf("retry Write: %v", err)
	}
	rs := w2.Stats()
	if rs.MirrorWrites != 1 || rs.MirrorFailures != 0 {
		t.Fatalf("retry stats=%+v", rs)
	}
	if err := w2.Close(); err != nil {
		t.Fatal(err)
	}
	db2, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	if err := db2.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&hist); err != nil {
		t.Fatal(err)
	}
	if hist != 4 {
		t.Fatalf("retry duplicated events: %d", hist)
	}
	if err := db2.QueryRow(`SELECT COUNT(*) FROM provider_status_history`).Scan(&hist); err != nil {
		t.Fatal(err)
	}
	if hist != 4 {
		t.Fatalf("retry history rows=%d want 4", hist)
	}
}

func TestWriteDBFailureFailOpen(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	statusPath := filepath.Join(dir, "provider-status.d", "acme.json")
	w := NewWriter(Options{
		Path: statusPath, DBPath: filepath.Join(blocker, "bridge.db"),
		Now: func() time.Time { return time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC) },
	})
	var logs []string
	w.opts.Logf = func(format string, args ...any) {
		logs = append(logs, format)
	}
	st := Status{Provider: "acme", Kind: "resident", UpdatedAt: 1796497955, Backends: []Backend{{Name: "acme-a", State: "healthy", HealthOK: true}}}
	if err := w.Write(context.Background(), st); err != nil {
		t.Fatalf("DB failure must be fail-open, got %v", err)
	}
	if _, err := os.Stat(statusPath); err != nil {
		t.Fatalf("authoritative JSON was not written: %v", err)
	}
	loaded, err := LoadFile(statusPath)
	if err != nil || loaded.Provider != "acme" || len(loaded.Backends) != 1 {
		t.Fatalf("JSON readback failed: loaded=%+v err=%v", loaded, err)
	}
	stats := w.Stats()
	if stats.JSONWrites != 1 || stats.MirrorWrites != 0 || stats.MirrorFailures != 1 || stats.LastMirrorErr == "" {
		t.Fatalf("fail-open stats=%+v", stats)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "unified DB mirror failed") {
		t.Fatalf("expected warn log, got %v", logs)
	}
	if w.MirrorError() == nil {
		t.Fatal("MirrorError should retain last fail-open error")
	}
	// Second write keeps succeeding on the main path and increments failure count.
	if err := w.Write(context.Background(), st); err != nil {
		t.Fatalf("second fail-open Write: %v", err)
	}
	if stats = w.Stats(); stats.JSONWrites != 2 || stats.MirrorFailures != 2 {
		t.Fatalf("second fail-open stats=%+v", stats)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestMissingDBAutoCreateAsEmptyThenWrite(t *testing.T) {
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "provider-status.d", "prized.json")
	dbPath := filepath.Join(dir, "missing", "deep", "bridge.db")
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("precondition db exists: %v", err)
	}
	w := NewWriter(Options{Path: statusPath, DBPath: dbPath})
	// Empty snapshot on a missing DB: creates schema, leaves current state empty.
	if err := w.Write(context.Background(), Status{Provider: "prized", Kind: "resident", UpdatedAt: 1796497955}); err != nil {
		t.Fatalf("Write empty snapshot: %v", err)
	}
	if st := w.Stats(); st.MirrorWrites != 1 || st.MirrorFailures != 0 {
		t.Fatalf("stats=%+v", st)
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("missing DB was not auto-created: %v", err)
	}
	ctx := context.Background()
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "test-reader", ReadOnly: true, NoRegister: true})
	if err != nil {
		t.Fatalf("open created DB: %v", err)
	}
	rows, err := store.ListProviderStatus(ctx, "")
	_ = store.Close()
	if err != nil {
		t.Fatalf("list provider status: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("empty snapshot should leave empty state, got %+v", rows)
	}
	// Subsequent write populates the auto-created DB.
	if err := w.Write(ctx, Status{Provider: "prized", Kind: "resident", UpdatedAt: 1796497955,
		Backends: []Backend{{Name: "prized-a", State: "healthy", HealthOK: true}}}); err != nil {
		t.Fatalf("Write populated snapshot: %v", err)
	}
	if st := w.Stats(); st.MirrorWrites != 2 || st.MirrorFailures != 0 {
		t.Fatalf("stats after populate=%+v", st)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "test-reader", ReadOnly: true, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rows, err = store.ListProviderStatus(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Backend != "prized-a" || rows[0].State != "active" ||
		rows[0].Source != bridgedb.SourceExternal || rows[0].Kind != "resident" {
		t.Fatalf("rows=%+v", rows)
	}
}

func TestProviderStatusDomainConfigOptInAndAliases(t *testing.T) {
	clear := func(t *testing.T) {
		t.Helper()
		for _, k := range []string{bridgedb.EnableEnv, bridgedb.ModeEnv, bridgedb.DualWriteEnv,
			bridgedb.WriteEnv, bridgedb.ReadEnv, bridgedb.DefaultPathEnv} {
			t.Setenv(k, "")
		}
	}
	t.Run("default off", func(t *testing.T) {
		clear(t)
		if bridgedb.EnabledFor(Domain) || bridgedb.WriteEnabledFor(Domain) || bridgedb.ReadRequestedFor(Domain) {
			t.Fatal("provider_status must be opt-in by default")
		}
		dir := t.TempDir()
		statusPath := filepath.Join(dir, "acme.json")
		w := NewWriter(Options{Path: statusPath})
		if w.DBPath() != "" {
			t.Fatalf("default DBPath=%q", w.DBPath())
		}
		if err := w.Write(context.Background(), Status{Provider: "acme", Backends: []Backend{{Name: "a", State: "healthy"}}}); err != nil {
			t.Fatal(err)
		}
		st := w.Stats()
		if st.JSONWrites != 1 || st.MirrorWrites != 0 || st.MirrorSkips != 1 || st.MirrorFailures != 0 {
			t.Fatalf("default-off stats=%+v", st)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Fatalf("default-off should only write JSON, files=%v", entries)
		}
	})
	for _, alias := range []string{"provider_status", "provider-status", "provider", "providers", "provider-status.d"} {
		t.Run("alias "+alias, func(t *testing.T) {
			clear(t)
			t.Setenv(bridgedb.EnableEnv, alias)
			if !bridgedb.EnabledFor(Domain) || !bridgedb.WriteEnabledFor(Domain) {
				t.Fatalf("alias %q did not enable provider_status", alias)
			}
			if bridgedb.WriteConfiguredPath(Domain) == "" {
				t.Fatal("enabled provider_status has empty writer path")
			}
			if bridgedb.WriteEnabledFor("relay") {
				t.Fatalf("alias %q leaked to relay domain", alias)
			}
		})
	}
	t.Run("kv write allowlist and explicit db", func(t *testing.T) {
		clear(t)
		dbPath := filepath.Join(t.TempDir(), "explicit.db")
		t.Setenv(bridgedb.DefaultPathEnv, dbPath)
		t.Setenv(bridgedb.WriteEnv, "provider-status")
		if !bridgedb.WriteEnabledFor(Domain) || bridgedb.WriteConfiguredPath(Domain) != dbPath {
			t.Fatalf("write allowlist path=%q", bridgedb.WriteConfiguredPath(Domain))
		}
		w := NewWriter(Options{})
		if w.DBPath() != dbPath {
			t.Fatalf("writer DBPath=%q want %q", w.DBPath(), dbPath)
		}
	})
}

func TestSourceKindStateMappingSanitizeAndClip(t *testing.T) {
	cases := []struct {
		provider, kind, want string
	}{
		{"colab", "", bridgedb.SourceColabLab},
		{"colab-highmem", "resident", bridgedb.SourceColabLab},
		{"kaggle-gpu", "", bridgedb.SourceKaggle},
		{"modelscope-free", "", bridgedb.SourceModelScope},
		{"bridge", "", bridgedb.SourceBridge},
		{"acme", "resident", bridgedb.SourceExternal},
		{"prized", "leased", bridgedb.SourceExternal},
	}
	for _, c := range cases {
		if got := InferSource(c.provider, c.kind); got != c.want {
			t.Errorf("InferSource(%q,%q)=%q want %q", c.provider, c.kind, got, c.want)
		}
	}
	if got := NormalizeSource("colab_lab", "acme", ""); got != bridgedb.SourceColabLab {
		t.Errorf("NormalizeSource alias=%q", got)
	}
	states := map[string]string{
		"healthy": "active", "active": "active", "onboarded": "active",
		"starting": "starting", "planned": "starting",
		"degraded": "degraded", "draining": "draining",
		"lost": "lost", "missing": "lost",
		"offline": "stopped", "stopped": "stopped",
		"deregistered": "stopped", "weird": "unknown",
	}
	for raw, want := range states {
		if got := UnifiedState(raw); got != want {
			t.Errorf("UnifiedState(%q)=%q want %q", raw, got, want)
		}
	}
	if UnifiedKind("resident", Backend{Lease: &Lease{}}) != "resident" {
		t.Error("explicit resident kind must win")
	}
	if UnifiedKind("", Backend{Lease: &Lease{}}) != "leased" {
		t.Error("lease implies leased kind")
	}
	if UnifiedKind("", Backend{}) != "unknown" {
		t.Error("empty kind should be unknown")
	}

	raw := "x github_pat_1234567890abcdef Bearer abcdefghijklmnop sk-1234567890 ghp_abcdef123456"
	clean := SanitizeText(raw)
	for _, needle := range []string{"github_pat_123", "abcdefghijklmnop", "sk-1234567890", "ghp_abcdef123456"} {
		if strings.Contains(clean, needle) {
			t.Fatalf("secret %q not redacted: %q", needle, clean)
		}
	}
	if !strings.Contains(clean, "Bearer [redacted]") {
		t.Fatalf("bearer prefix lost: %q", clean)
	}
	long := strings.Repeat("界", 2000)
	clipped := ClipText(long, maxEventMessageBytes)
	if len(clipped) > maxEventMessageBytes {
		t.Fatalf("clipped len=%d", len(clipped))
	}
	if !strings.HasSuffix(clipped, "...") || !strings.HasPrefix(clipped, "界") {
		t.Fatalf("clipped boundary bad: %q", clipped[len(clipped)-10:])
	}
}
