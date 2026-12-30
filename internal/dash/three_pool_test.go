package dash

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sessionlog "github.com/stickland1101/bridge/internal/session"
)

func testThreePoolCollector(now *time.Time, collect func() (*ThreePoolState, error)) *Collector {
	c := &Collector{
		threePoolNow:     func() time.Time { return *now },
		threePoolCollect: collect,
	}
	return c
}

func sampleThreePoolState() *ThreePoolState {
	minutes := 12.5
	busy := true
	return &ThreePoolState{
		Sources: []SupplySource{{Key: "colab", Name: "Colab", State: "observed"}},
		Metrics: []RuntimeMetric{{Source: "colab", EffectiveMinutes: &minutes}},
		Leases:  []LeaseDetail{{Source: "colab", Backend: "colab-a", Busy: &busy}},
		Gate:    FloorGate{Known: true, Text: "已观测"},
	}
}

func TestCachedThreePoolDeepCopyIsolation(t *testing.T) {
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	c := testThreePoolCollector(&now, func() (*ThreePoolState, error) {
		return sampleThreePoolState(), nil
	})

	first := c.cachedThreePool()
	*first.Metrics[0].EffectiveMinutes = 99
	*first.Leases[0].Busy = false
	first.Sources[0].Name = "changed"
	first.Leases = append(first.Leases, LeaseDetail{Backend: "caller-only"})

	second := c.cachedThreePool()
	if got := *second.Metrics[0].EffectiveMinutes; got != 12.5 {
		t.Fatalf("metric pointer mutation leaked into cache: %v", got)
	}
	if got := *second.Leases[0].Busy; !got {
		t.Fatal("lease pointer mutation leaked into cache")
	}
	if second.Sources[0].Name != "Colab" || len(second.Leases) != 1 {
		t.Fatalf("slice mutation leaked into cache: %+v", second)
	}
}

func TestCachedThreePoolRefreshesAfterTTL(t *testing.T) {
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	c := testThreePoolCollector(&now, func() (*ThreePoolState, error) {
		calls.Add(1)
		state := sampleThreePoolState()
		state.Sources[0].Name = "Colab #" + string(rune('0'+calls.Load()))
		return state, nil
	})

	if got := c.cachedThreePool().Sources[0].Name; got != "Colab #1" {
		t.Fatalf("first collection = %q", got)
	}
	now = now.Add(threePoolCacheTTL - time.Nanosecond)
	if got := c.cachedThreePool().Sources[0].Name; got != "Colab #1" {
		t.Fatalf("cache refreshed before TTL: %q", got)
	}
	now = now.Add(time.Nanosecond)
	if got := c.cachedThreePool().Sources[0].Name; got != "Colab #2" {
		t.Fatalf("cache did not refresh at TTL: %q", got)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("collector calls = %d, want 2", got)
	}
}

func TestCachedThreePoolFallsBackToStaleOnFailureAndPanic(t *testing.T) {
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	var fail atomic.Bool
	c := testThreePoolCollector(&now, func() (*ThreePoolState, error) {
		if fail.Load() {
			return nil, errors.New("lease file unavailable")
		}
		return sampleThreePoolState(), nil
	})
	first := c.cachedThreePool()
	if first.Stale {
		t.Fatal("initial snapshot marked stale")
	}
	fail.Store(true)
	now = now.Add(threePoolCacheTTL)
	stale := c.cachedThreePool()
	if !stale.Stale || stale.Error == "" {
		t.Fatalf("failed refresh did not mark stale: %+v", stale)
	}
	if stale.Sources[0].Name != "Colab" {
		t.Fatalf("failed refresh discarded old snapshot: %+v", stale)
	}

	c.threePoolCollect = func() (*ThreePoolState, error) { panic("collector blew up") }
	now = now.Add(threePoolCacheTTL)
	stale = c.cachedThreePool()
	if !stale.Stale || stale.Error == "" {
		t.Fatalf("panic refresh did not fall back stale: %+v", stale)
	}
}

func TestLoadSessionMetricsFromLifecycleEvents(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.jsonl")
	now := time.Unix(1700001000, 0)
	events := []sessionlog.Event{
		{TS: 1700000000, ID: "a", Kind: sessionlog.KindStart, Backend: "colab-a"},
		{TS: 1700000010, ID: "a", Kind: sessionlog.KindConnect, Backend: "colab-a"},
		{TS: 1700000070, ID: "a", Kind: sessionlog.KindDisconnect, Backend: "colab-a"},
		{TS: 1700000090, ID: "a", Kind: sessionlog.KindResume, Backend: "colab-a"},
		{TS: 1700000150, ID: "a", Kind: sessionlog.KindEnd, Backend: "colab-a"},
		{TS: 1700000200, ID: "b", Kind: sessionlog.KindStart, Backend: "kaggle-a"},
		{TS: 1700000210, ID: "b", Kind: sessionlog.KindConnect, Backend: "kaggle-a"},
		{TS: 1700000270, ID: "b", Kind: sessionlog.KindEnd, Backend: "kaggle-a", Fail: true, Code: 1},
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for _, e := range events {
		if err := enc.Encode(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got := loadSessionMetrics(path, now)
	if got["colab"].Samples != 1 || got["colab"].Completed != 1 {
		t.Fatalf("colab counts = %+v", got["colab"])
	}
	if got["colab"].Minutes != 2 || got["colab"].LossMin != 1/3.0 {
		t.Fatalf("colab durations = %+v", got["colab"])
	}
	if got["kaggle"].Completed != 0 || got["kaggle"].Minutes != 1 {
		t.Fatalf("kaggle failure = %+v", got["kaggle"])
	}
}

func TestCollectThreePoolWiresLeaseRuntimeMetrics(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "sched.json")
	lease := filepath.Join(dir, "colab.json")
	params := filepath.Join(dir, "lease-params.json")
	for path, body := range map[string]string{
		policy: `{"floor":{"include_leased_pools":false}}`,
		lease:  `{"updated":1700000000,"leases":[{"backend":"colab-a","account":"a","status":"active","expires_at":4102444800}]}`,
		params: `{"leases":[{"provider":"colab","account":"a","backend":"colab-a","effective_minutes_24h":42.5,"completion_rate_24h":0.75,"effective_start_p95_s_24h":12,"interruption_loss_min_24h":3.5,"rul_median_s":600}]}`,
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	state := collectThreePool(Config{
		ColabLeasePath: lease, LeaseParamsPath: params,
		KaggleLeasePath:       filepath.Join(dir, "missing-kaggle.json"),
		ModelScopeCNLeasePath: filepath.Join(dir, "missing-ms-cn.json"),
	}, policy, nil)
	if len(state.Metrics) == 0 {
		t.Fatal("missing metric rows")
	}
	m := state.Metrics[0]
	if m.EffectiveMinutes == nil || *m.EffectiveMinutes != 42.5 || m.CompletionRate == nil || *m.CompletionRate != 0.75 || m.EffectiveStartP95 == nil || *m.EffectiveStartP95 != 12 || m.InterruptionLoss == nil || *m.InterruptionLoss != 3.5 {
		t.Fatalf("runtime metrics not wired: %+v", m)
	}
	if state.Gate.IncludeLeasedPools || state.Gate.CurrentFloorCount != 1 {
		t.Fatalf("reserved pools changed floor semantics: %+v", state.Gate)
	}
}

func TestSurvivalValuesExposeInsufficientSamples(t *testing.T) {
	v := 0.75
	if got, n := sampleValue(&v, 2); got != nil || n != 2 {
		t.Fatalf("insufficient samples = %v/%d", got, n)
	}
	if got, n := sampleValue(&v, 5); got == nil || *got != v || n != 5 {
		t.Fatalf("sufficient samples = %v/%d", got, n)
	}
}

func TestCollectThreePoolGatePolicyStatus(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name        string
		path        string
		body        string
		wantKnown   bool
		wantInclude bool
		wantText    string
	}{
		{name: "missing", path: filepath.Join(dir, "missing.json"), wantText: "启用门状态未知"},
		{name: "omitted key", path: filepath.Join(dir, "omitted.json"), body: `{"mode":"observe"}`, wantText: "缺少 floor.include_leased_pools"},
		{name: "explicit false", path: filepath.Join(dir, "false.json"), body: `{"floor":{"include_leased_pools":false}}`, wantKnown: true, wantText: "启用门未翻牌"},
		{name: "explicit true", path: filepath.Join(dir, "true.json"), body: `{"floor":{"include_leased_pools":true}}`, wantKnown: true, wantInclude: true, wantText: "启用门已翻牌"},
		{name: "corrupt", path: filepath.Join(dir, "corrupt.json"), body: `{`, wantText: "启用门状态未知"},
		{name: "unreadable", path: dir, wantText: "启用门状态未知"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.body != "" {
				if err := os.WriteFile(tt.path, []byte(tt.body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			state := collectThreePool(Config{}, tt.path, nil)
			if state.Gate.Known != tt.wantKnown || state.Gate.IncludeLeasedPools != tt.wantInclude {
				t.Fatalf("gate = %+v, want known=%v include=%v", state.Gate, tt.wantKnown, tt.wantInclude)
			}
			if !strings.Contains(state.Gate.Text, tt.wantText) {
				t.Fatalf("gate text = %q, want %q", state.Gate.Text, tt.wantText)
			}
		})
	}
}

func TestCachedThreePoolConcurrentReads(t *testing.T) {
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	c := testThreePoolCollector(&now, func() (*ThreePoolState, error) {
		calls.Add(1)
		return sampleThreePoolState(), nil
	})

	const readers = 32
	var wg sync.WaitGroup
	wg.Add(readers)
	for i := 0; i < readers; i++ {
		go func() {
			defer wg.Done()
			state := c.cachedThreePool()
			state.Sources[0].Name = "caller mutation"
		}()
	}
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("concurrent readers triggered %d collections, want 1", got)
	}
	if got := c.cachedThreePool().Sources[0].Name; got != "Colab" {
		t.Fatalf("concurrent caller mutation leaked: %q", got)
	}
}

func TestLoadSentinelMarkerDualFormat(t *testing.T) {
	dir := t.TempDir()
	cur := filepath.Join(dir, "current.json")
	leg := filepath.Join(dir, "legacy.json")
	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(cur, []byte(`{"leases":{"k1":{"provider":"kaggle","slot":2,"mode":"busy","since":100}}}`), 0o600)
	os.WriteFile(leg, []byte(`{"lease_id":"k2","provider":"kaggle","mode":"idle","started":50}`), 0o600)
	os.WriteFile(bad, []byte(`{not json`), 0o600)
	m := loadSentinelMarker(cur)
	if m.Source != SentinelCurrent || m.Leases["k1"].Mode != "busy" || m.Leases["k1"].Slot != 2 {
		t.Fatalf("current format parse: %+v", m)
	}
	m = loadSentinelMarker(leg)
	if m.Source != SentinelLegacy || m.Leases["k2"].Mode != "idle" || m.Leases["k2"].Since != 50 {
		t.Fatalf("legacy format parse: %+v", m)
	}
	if m := loadSentinelMarker(bad); m.Source != SentinelInvalid {
		t.Fatalf("corrupt marker should degrade to invalid, got %q", m.Source)
	}
	if m := loadSentinelMarker(filepath.Join(dir, "nope.json")); m.Source != SentinelMissing {
		t.Fatalf("missing marker should be missing, got %q", m.Source)
	}
}

func TestHumanDuration(t *testing.T) {
	for sec, want := range map[int64]string{
		0: "0秒", 45: "45秒", 60: "1分钟", 300: "5分钟", 3725: "1小时2分",
		86400: "1天", 90000: "1天1小时",
	} {
		if got := humanDuration(sec); got != want {
			t.Fatalf("humanDuration(%d) = %q, want %q", sec, got, want)
		}
	}
}

func TestLoadKaggleBudget(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "budget.json")
	os.WriteFile(p, []byte(`{"version":1,"day":"2026-12-05","accounts":{"acct-a":3}}`), 0o600)
	b := loadKaggleBudget(p)
	if b.State != "observed" || b.Day != "2026-12-05" || len(b.Accounts) != 1 {
		t.Fatalf("budget parse: %+v", b)
	}
	a := b.Accounts[0]
	if a.Used != 3 || a.Cap != 0 || a.Remaining != 0 {
		t.Fatalf("budget account should expose observed used without invented cap: %+v", a)
	}
	if got := loadKaggleBudget(filepath.Join(dir, "nope.json")); got.State != SentinelMissing {
		t.Fatalf("missing budget state = %q", got.State)
	}
	os.WriteFile(p, []byte(`{`), 0o600)
	if got := loadKaggleBudget(p); got.State != SentinelInvalid {
		t.Fatalf("corrupt budget state = %q", got.State)
	}
}

func TestCollectThreePoolSentinelBadgeAndFloorExcludesSentinel(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "sched.json")
	lease := filepath.Join(dir, "colab.json")
	marker := filepath.Join(dir, "sentinel.json")
	os.WriteFile(policy, []byte(`{"floor":{"include_leased_pools":true}}`), 0o600)
	os.WriteFile(lease, []byte(`{"updated":1700000000,"leases":[
		{"backend":"colab-a","account":"a","kind":"colab","id":"L1","status":"active","expires_at":4102444800},
		{"backend":"colab-b","account":"b","kind":"colab","id":"L2","status":"active","expires_at":4102444800}
	]}`), 0o600)
	os.WriteFile(marker, []byte(`{"leases":{"L2":{"provider":"colab","slot":2,"mode":"busy","since":1}}}`), 0o600)
	t.Setenv("COLAB_LAB_SENTINEL_STATE", marker)
	t.Setenv("BRIDGE_KAGGLE_BUDGET", filepath.Join(dir, "no-budget.json"))
	state := collectThreePool(Config{ColabLeasePath: lease}, policy, nil)
	if state.Sentinel.Source != SentinelCurrent {
		t.Fatalf("sentinel source = %q", state.Sentinel.Source)
	}
	var l1, l2 *LeaseDetail
	for i := range state.Leases {
		if state.Leases[i].Backend == "colab-a" {
			l1 = &state.Leases[i]
		}
		if state.Leases[i].Backend == "colab-b" {
			l2 = &state.Leases[i]
		}
	}
	if l1 == nil || l2 == nil {
		t.Fatalf("leases missing: %+v", state.Leases)
	}
	if l1.Sentinel || l2.Sentinel != true || l2.SentinelMode == "" {
		t.Fatalf("sentinel badge wrong: l1=%+v l2=%+v", l1, l2)
	}
	var colab *FloorContrib
	for i := range state.Gate.Contribs {
		if state.Gate.Contribs[i].Source == "colab" {
			colab = &state.Gate.Contribs[i]
		}
	}
	if colab == nil || colab.Serviceable != 2 || colab.SentinelCount != 1 || colab.Counted != 1 {
		t.Fatalf("floor contrib should exclude sentinel: %+v", colab)
	}
	if !state.Gate.Configured || !state.Gate.IncludeLeasedPools {
		t.Fatalf("gate configured/include wrong: %+v", state.Gate)
	}
}

func TestRegisterTripleAndQueueLatencyHuman(t *testing.T) {
	tr := registerTripleFrom("active", false, leaseExtra{ProbeFailures: 0, LastError: ""})
	if !tr.Active || !tr.Healthy || !tr.ClaimConsumed {
		t.Fatalf("active lease triple: %+v", tr)
	}
	tr = registerTripleFrom("starting", false, leaseExtra{ProbeFailures: 2, LastError: "boom"})
	if tr.Active || tr.Healthy || tr.ClaimConsumed {
		t.Fatalf("starting lease triple: %+v", tr)
	}
	if got := humanDuration(3725); got != "1小时2分" {
		t.Fatalf("queue latency human = %q", got)
	}
}
