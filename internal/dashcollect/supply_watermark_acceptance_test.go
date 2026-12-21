package dashcollect

// Supply-watermark acceptance replay. On the unfixed tree the first
// pool_watermark query fails with "no such table"; after the fix this covers
// F1 (four all-dead waves, 01:00 thinning, 09:18 active/agents false positive)
// and F2 (automatic close plus dedupe).

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/relayctl"
)

type supplyReplay struct {
	opts Options
	dir  string
	day  time.Time
}

func newSupplyReplay(t *testing.T) *supplyReplay {
	t.Helper()
	dir := t.TempDir()
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	backends := filepath.Join(dir, "backends.json")
	leases := filepath.Join(dir, "leases.json")
	colab := filepath.Join(dir, "colab-lease.json")
	kaggle := filepath.Join(dir, "kaggle-lease.json")
	modelscope := filepath.Join(dir, "modelscope-lease.json")
	sessions := filepath.Join(dir, "sessions.jsonl")

	writeFile(t, backends, `{"backends":[
		{"name":"colab-a","kind":"colab","session":true},
		{"name":"kaggle-a","kind":"kaggle","session":true},
		{"name":"local-a","local":true,"session":true}
	]}`)
	writeFile(t, leases, `{"version":1,"leases":{"r1":{
		"key":"r1","agent":"pi","backend":"local-a","mode":"local","pid":123,
		"created_at":1700000000,"heartbeat_at":1700000005
	}}}`)
	writeFile(t, colab, `{"version":1,"leases":[{
		"id":"cl1","backend":"colab-a","status":"active","role":"active",
		"started":1700000000,"updated":1700000005,"expires_at":1900003600
	}]}`)
	writeFile(t, kaggle, `{"version":1,"leases":[{
		"id":"kg1","backend":"kaggle-a","status":"active","role":"active",
		"started":1700000000,"updated":1700000005,"expires_at":1900003600
	}]}`)
	writeFile(t, sessions, "")

	return &supplyReplay{
		dir: dir,
		day: day,
		opts: Options{
			DBPath:              filepath.Join(dir, "bridge.db"),
			BackendsPath:        backends,
			LeasesPath:          leases,
			ColabLeasePath:      colab,
			KaggleLeasePath:     kaggle,
			ModelScopeLeasePath: modelscope,
			SessionsPath:        sessions,
			InboxRoot:           filepath.Join(dir, "inbox"),
		},
	}
}

func (r *supplyReplay) at(hour, minute int) time.Time {
	return r.day.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
}

func (r *supplyReplay) seedRelay(t *testing.T, at time.Time, colab, kaggle, resident int) {
	t.Helper()
	ctx := context.Background()
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: r.opts.DBPath, Role: "replay-seed", NoRegister: true, Now: func() time.Time { return at }})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	groups := []bridgedb.ObservedRelayGroup{
		{Port: 18881, Enabled: true, Agents: colab, Members: names("colab-a", colab), Backends: []string{"colab-a"}},
		{Port: 18882, Enabled: true, Agents: kaggle, Members: names("kaggle-a", kaggle), Backends: []string{"kaggle-a"}},
		{Port: 18883, Enabled: true, Agents: resident, Members: names("local-a", resident), Backends: []string{"local-a"}},
	}
	if _, err := store.PublishRelaySnapshot(ctx, bridgedb.RelaySnapshot{ObservedAtMS: at.UnixMilli(), Groups: groups}); err != nil {
		t.Fatal(err)
	}
}

func (r *supplyReplay) seedProviderActive(t *testing.T, at time.Time, active int) {
	t.Helper()
	ctx := context.Background()
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: r.opts.DBPath, Role: "replay-seed", NoRegister: true, Now: func() time.Time { return at }})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	state := "active"
	if active == 0 {
		state = "stopped"
	}
	if _, err := store.UpsertProviderStatus(ctx, bridgedb.ProviderStatusInput{
		Source: "colab-lab", Provider: "colab", Backend: "colab-a", Kind: "leased",
		State: state, HealthOK: active > 0, SessionsActive: 0, SessionsMax: 28,
		UpdatedAt: at.UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
}

// seedRelayStatus writes the authoritative relay-status.json. The sampling
// pass must consume it even when no separate `db import-relay` step ran.
func (r *supplyReplay) seedRelayStatus(t *testing.T, at time.Time, colab, kaggle, resident int) {
	t.Helper()
	if r.opts.RelayStatusPath == "" {
		t.Fatal("RelayStatusPath not configured")
	}
	st := &relayctl.StatusFile{
		Version: relayctl.Version,
		Updated: at.Unix(),
		Groups: []relayctl.GroupStatus{
			{ID: "18881", Enabled: true, Agents: colab, Members: names("colab-a", colab), Backends: []string{"colab-a"}, Updated: at.Unix()},
			{ID: "18882", Enabled: true, Agents: kaggle, Members: names("kaggle-a", kaggle), Backends: []string{"kaggle-a"}, Updated: at.Unix()},
			{ID: "18883", Enabled: true, Agents: resident, Members: names("local-a", resident), Backends: []string{"local-a"}, Updated: at.Unix()},
		},
	}
	if err := relayctl.WriteStatus(r.opts.RelayStatusPath, st); err != nil {
		t.Fatal(err)
	}
}

func names(prefix string, n int) []string {
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, fmt.Sprintf("%s-%d", prefix, i))
	}
	return out
}

func (r *supplyReplay) collect(t *testing.T, at time.Time) {
	t.Helper()
	opts := r.opts
	opts.Now = func() time.Time { return at }
	if _, err := CollectOnce(context.Background(), opts); err != nil {
		t.Fatalf("collect at %s: %v", at.Format("15:04"), err)
	}
}

func (r *supplyReplay) watermarkRows(t *testing.T) int {
	t.Helper()
	db := openReadOnly(t, r.opts.DBPath)
	defer db.Close()
	return countRows(t, db, "pool_watermark")
}

func (r *supplyReplay) openAlerts(t *testing.T) []string {
	t.Helper()
	db := openReadOnly(t, r.opts.DBPath)
	defer db.Close()
	rows, err := db.Query(`SELECT dedupe_key FROM supply_alerts WHERE state='open' ORDER BY dedupe_key`)
	if err != nil {
		t.Fatalf("open alerts: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		out = append(out, k)
	}
	return out
}

func (r *supplyReplay) alertHistory(t *testing.T, dedupe string) int {
	t.Helper()
	db := openReadOnly(t, r.opts.DBPath)
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM supply_alerts WHERE dedupe_key=?`, dedupe).Scan(&n); err != nil {
		t.Fatalf("alert history %s: %v", dedupe, err)
	}
	return n
}

func (r *supplyReplay) latestPool(t *testing.T, pool string) (agents, active, diff int) {
	t.Helper()
	db := openReadOnly(t, r.opts.DBPath)
	defer db.Close()
	if err := db.QueryRow(`SELECT relay_agents,provider_active,active_minus_agents
		FROM pool_watermark WHERE pool=? ORDER BY observed_at_ms DESC LIMIT 1`, pool).
		Scan(&agents, &active, &diff); err != nil {
		t.Fatalf("latest %s watermark: %v", pool, err)
	}
	return agents, active, diff
}

// TestSupplyThinningFromRelayStatusFile is the fail-first wiring acceptance:
// a thinning relay-status sample (colab 3 -> 1) must open the pool alert from
// one sampling round, without a separate manual import step.
func TestSupplyThinningFromRelayStatusFile(t *testing.T) {
	r := newSupplyReplay(t)
	r.opts.RelayStatusPath = filepath.Join(r.dir, "relay-status.json")

	at := r.at(12, 0)
	r.seedRelayStatus(t, at, 3, 3, 3)
	r.collect(t, at)

	at = at.Add(time.Minute)
	r.seedRelayStatus(t, at, 1, 3, 3)
	r.collect(t, at)

	agents, _, _ := r.latestPool(t, "colab")
	if agents != 1 {
		t.Fatalf("colab relay_agents=%d, want 1 from relay-status groups[].agents", agents)
	}
	if open := r.openAlerts(t); !contains(open, "pool_agents_low:colab") {
		t.Fatalf("thinning sample did not open colab low-watermark alert: %v", open)
	}
}

// TestSupplyWatermarkReplay is F1+F2: four all-dead waves, the 09:18
// provider-active/relay-agents false positive, and recovery/dedupe.
func TestSupplyWatermarkReplay(t *testing.T) {
	r := newSupplyReplay(t)

	// 01:00 thin pool: one colab + one kaggle + one resident. The colab pool
	// alert must fire at thinning time, not after total wipeout.
	for _, at := range []time.Time{r.at(1, 0), r.at(1, 1), r.at(1, 10), r.at(1, 16)} {
		r.seedRelay(t, at, 1, 1, 1)
		r.collect(t, at)
	}
	if got := r.watermarkRows(t); got == 0 {
		t.Fatalf("F1: no pool_watermark rows after 01:00 thinning")
	}
	open := r.openAlerts(t)
	if !contains(open, "pool_agents_low:colab") {
		t.Fatalf("F1: 01:00 thinning did not open colab low-watermark alert: %v", open)
	}
	if entries, err := os.ReadDir(filepath.Join(r.opts.InboxRoot, "supply-watermark-alerts")); err != nil || len(entries) == 0 {
		t.Fatalf("F1: no lane-inbox alert event: entries=%d err=%v", len(entries), err)
	}

	// Four all-dead waves from the recorded incident (03:33/06:33/09:03/10:35).
	for _, at := range []time.Time{
		r.at(3, 33), r.at(3, 34), r.at(3, 48),
		r.at(6, 33), r.at(6, 34),
		r.at(9, 3), r.at(9, 4),
	} {
		r.seedRelay(t, at, 0, 0, 0)
		r.collect(t, at)
	}
	if !contains(r.openAlerts(t), "total_relay_agents_low:total") {
		t.Fatalf("F1: total relay agents <=1 for 15m did not open total alert: %v", r.openAlerts(t))
	}

	// 09:18 false positive: provider_status says one active, relay says zero.
	// The watermark must stay on the relay/spawnable count (0), with active
	// recorded only as a difference column.
	for _, at := range []time.Time{r.at(9, 18), r.at(9, 28)} {
		r.seedRelay(t, at, 0, 0, 0)
		r.seedProviderActive(t, at, 1)
		r.collect(t, at)
	}
	agents, active, diff := r.latestPool(t, "colab")
	if agents != 0 || active != 1 || diff != 1 {
		t.Fatalf("F1 false positive: colab agents=%d active=%d diff=%d want 0/1/1", agents, active, diff)
	}
	if !contains(r.openAlerts(t), "active_agents_gap:colab") {
		t.Fatalf("F1: active-agents gap did not open: %v", r.openAlerts(t))
	}

	for _, at := range []time.Time{r.at(10, 35), r.at(10, 36)} {
		r.seedRelay(t, at, 0, 0, 0)
		r.collect(t, at)
	}

	// F2 recovery: three colab agents and healthy other pools. Every open
	// alert closes, and repeating the healthy samples must not reopen or
	// duplicate the same dedupe key.
	for _, at := range []time.Time{r.at(11, 0), r.at(11, 1), r.at(11, 10), r.at(11, 11)} {
		r.seedRelay(t, at, 3, 3, 3)
		r.collect(t, at)
	}
	if open := r.openAlerts(t); len(open) != 0 {
		t.Fatalf("F2: alerts not auto-closed after recovery: %v", open)
	}
	if n := r.alertHistory(t, "pool_agents_low:colab"); n != 1 {
		t.Fatalf("F2: colab low alert duplicated %d times, want 1 history row", n)
	}
	if n := r.alertHistory(t, "total_relay_agents_low:total"); n != 1 {
		t.Fatalf("F2: total alert duplicated %d times, want 1 history row", n)
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
