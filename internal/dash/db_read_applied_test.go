package dash

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func TestShadowStatusNeverPassesEmptyObservations(t *testing.T) {
	if got := shadowFreshness(nil).Status; got != DBReadShadowStatusUnknown {
		t.Fatalf("empty freshness=%s want UNKNOWN", got)
	}
	if got := aggregateShadowPoolStatus(nil); got != DBReadShadowStatusUnknown {
		t.Fatalf("empty pool metrics=%s want UNKNOWN", got)
	}
}

func TestShadowSessionPoolAttribution(t *testing.T) {
	pools := map[string]string{"colab-1": OverviewPoolColab, "device-1": OverviewPoolDevice}
	if got, ok := shadowSessionPool("colab-1", pools); !ok || got != OverviewPoolColab {
		t.Fatalf("configured colab = (%q,%v)", got, ok)
	}
	if got, ok := shadowSessionPool("device-1", pools); !ok || got != OverviewPoolDevice {
		t.Fatalf("configured device = (%q,%v)", got, ok)
	}
	if got, ok := shadowSessionPool("kaggle-x", pools); !ok || got != OverviewPoolKaggle {
		t.Fatalf("name fallback kaggle = (%q,%v)", got, ok)
	}
	if got, ok := shadowSessionPool("ghost", pools); ok || got != "" {
		t.Fatalf("unknown backend = (%q,%v), want unattributed", got, ok)
	}
}

func TestDashDBReadAppliedMarkerRoundTrip(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "state", "dash-db-read-applied.json")
	t.Setenv(DashDBReadMarkerEnv, marker)
	c := &Collector{cfg: Config{DashDBReadEnable: true}}

	applied, reason := c.dashDBReadAppliedState(time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC))
	if !applied || reason != "enabled" {
		t.Fatalf("applied state = (%v,%q), want (true,enabled)", applied, reason)
	}
	if err := verifyDashDBReadMarker(marker); err != nil {
		t.Fatalf("marker verify: %v", err)
	}
	fi, err := os.Stat(marker)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("marker mode=%04o want 0600", fi.Mode().Perm())
	}

	applied, reason = c.dashDBReadAppliedState(time.Date(2026, 12, 27, 23, 59, 59, 0, time.UTC))
	if applied || reason != "shadow_window_until_2026-12-28" {
		t.Fatalf("before window = (%v,%q)", applied, reason)
	}
}

func TestDBReadShadowAppliedOptionAndLedger(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	nowMS := time.Now().UnixMilli()
	writeDBReadShadowFixture(t, dbPath, nowMS, true)

	rep := buildDBReadShadowReportWithOptions(context.Background(), dbPath, shadowTestLegacyOverview(), nowMS, dbReadShadowOptions{
		applied: true, appliedReason: "enabled",
	})
	if !rep.Applied || rep.AppliedReason != "enabled" {
		t.Fatalf("applied option not wired: %+v", rep)
	}

	ledger := filepath.Join(dir, "ledger", "dash-db-read-shadow.jsonl")
	c := &Collector{cfg: Config{DashDBReadShadowLedger: ledger}}
	if err := c.appendDBReadShadowLedger(&rep); err != nil {
		t.Fatal(err)
	}
	rep.GeneratedAtMS++
	if err := c.appendDBReadShadowLedger(&rep); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("ledger lines=%d want 2: %q", len(lines), raw)
	}
	var lastTS int64
	for i, line := range lines {
		var e dbReadShadowLedgerEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("line %d: %v", i+1, err)
		}
		if e.Applied {
			t.Fatalf("line %d applied must stay false (shadow ledger)", i+1)
		}
		if e.Status != DBReadShadowStatusDiff || len(e.Pools) != 3 || e.Freshness != "ok" {
			t.Fatalf("line %d unexpected entry: %+v", i+1, e)
		}
		if e.TS < lastTS {
			t.Fatalf("line %d ts went backwards", i+1)
		}
		lastTS = e.TS
	}
}

func TestDBReadShadowUnattributedSessionIsUnknown(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	nowMS := time.Now().UnixMilli()
	ctx := context.Background()
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Source: bridgedb.SourceBridge, Role: "dash", NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	snap := bridgedb.DashSnapshot{
		ObservedAtMS: nowMS - 10_000, ComponentsPresent: true, LeasesPresent: true,
		SessionsPresent: true, EventsPresent: true,
		Components: []bridgedb.DashComponent{
			{Name: "colab-1", Kind: "leased", URL: "http://colab-1", State: "active", UpdatedAt: nowMS - 10_000, MetadataJSON: `{"provider":"colab"}`},
		},
		Sessions: []bridgedb.DashSession{
			{SessionID: "s-ghost", Backend: "ghost", State: "active", StartedAt: nowMS - 30_000, HeartbeatAt: nowMS - 10_000, MetadataJSON: `{}`},
		},
	}
	if _, err := st.SyncDashSnapshot(ctx, snap); err != nil {
		st.Close()
		t.Fatal(err)
	}
	st.Close()

	rep := buildDBReadShadowReport(ctx, dbPath, shadowTestLegacyOverview(), nowMS)
	for _, p := range rep.Pools {
		for _, name := range []string{"sessions", "live_sessions"} {
			m := p.Metrics[name]
			if m.Status != DBReadShadowStatusUnknown || !strings.Contains(m.Detail, "unattributed=1") {
				t.Fatalf("pool %s %s=%+v, want UNKNOWN unattributed", p.Pool, name, m)
			}
		}
	}
}

func TestCollectorRefreshWritesAppliedMarkerAndLedger(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	nowMS := time.Now().UnixMilli()
	writeDBReadShadowFixture(t, dbPath, nowMS, true)
	marker := filepath.Join(dir, "home", ".local", "state", "bridge", "dash-db-read-applied.json")
	ledger := filepath.Join(dir, "state", "dash-db-read-shadow.jsonl")
	t.Setenv(DashDBReadMarkerEnv, marker)
	t.Setenv(DashDBReadNowEnv, "2026-12-28")
	t.Setenv(DashDBReadDisabledEnv, "")
	cfg := Config{
		History: 5, BridgeDBPath: dbPath, LegacySQLiteReads: true,
		DashDBReadEnable: true, DashDBReadShadowLedger: ledger,
		SessionEventsPath: filepath.Join(dir, "missing-events.jsonl"),
		TasksPath:         filepath.Join(dir, "missing-tasks.json"),
		QueuePath:         filepath.Join(dir, "missing-queue.json"),
	}
	isolateColabStatePaths(t, &cfg)
	col := New(loadRouter(t, ""), cfg)
	snap := col.Refresh(context.Background())
	if snap.DBReadShadow == nil || !snap.DBReadShadow.Applied ||
		snap.DBReadShadow.AppliedReason != "enabled" {
		t.Fatalf("refresh applied state not wired: %+v", snap.DBReadShadow)
	}
	if err := verifyDashDBReadMarker(marker); err != nil {
		t.Fatalf("marker after refresh: %v", err)
	}
	raw, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatalf("ledger after refresh: %v", err)
	}
	var e dbReadShadowLedgerEntry
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &e); err != nil {
		t.Fatalf("ledger entry: %v", err)
	}
	if e.Applied || e.Status != snap.DBReadShadow.Status {
		t.Fatalf("ledger entry=%+v snapshot=%+v", e, snap.DBReadShadow)
	}
}
