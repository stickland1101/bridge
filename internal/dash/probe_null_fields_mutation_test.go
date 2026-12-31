package dash

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func i64p(v int64) *int64 { return &v }

func TestProbeMetricExactJSON(t *testing.T) {
	raw, _ := json.Marshal(DBReadShadowMetric{})
	if string(raw) != `{"legacy":null,"db":null,"delta":null,"status":"","detail":""}` {
		t.Fatalf("zero metric json=%s", raw)
	}
	raw, _ = json.Marshal(DBReadShadowSourceFreshness{})
	want := `{"source":"","status":"","observed_at_ms":null,"age_s":null,"row_count":null,"revision":null,"reason":""}`
	if string(raw) != want {
		t.Fatalf("zero freshness json=%s", raw)
	}
	raw, _ = json.Marshal(DBReadShadowFreshness{})
	if string(raw) != `{"status":"","max_age_s":null,"sources":null,"reason":""}` {
		t.Fatalf("zero freshness agg json=%s", raw)
	}
}

func TestProbeUnknownMetricMutation(t *testing.T) {
	for _, d := range []string{"", " ", "  \t\n "} {
		m := unknownShadowMetric(nil, nil, d)
		if m.Detail != "metric not comparable: source unobserved" || m.Status != "UNKNOWN" || m.Delta != nil || m.Legacy != nil || m.DB != nil {
			t.Fatalf("detail %q -> %+v", d, m)
		}
	}
	// non-empty preserved verbatim incl surrounding space
	m := unknownShadowMetric(i64p(3), i64p(5), " x ")
	if m.Detail != " x " || *m.Legacy != 3 || *m.DB != 5 {
		t.Fatalf("%+v", m)
	}
	// copy independence
	l, d := i64p(1), i64p(2)
	m = unknownShadowMetric(l, d, "r")
	*l, *d = 99, 98
	if *m.Legacy != 1 || *m.DB != 2 {
		t.Fatalf("aliasing %+v", m)
	}
}

func TestProbeSourceFreshnessMutation(t *testing.T) {
	u := shadowSourceFreshness("s", bridgedb.SourceObservation{ObservedAtMS: 5000, RowCount: 7, Revision: 9}, false, 999999)
	if u.Source != "s" || u.Status != "UNKNOWN" || u.Reason != "source unobserved" || u.ObservedAtMS != nil || u.AgeS != nil || u.RowCount != nil || u.Revision != nil {
		t.Fatalf("unobserved %+v", u)
	}
	now := int64(1_000_000)
	obs := bridgedb.SourceObservation{ObservedAtMS: now - 1500, RowCount: 7, Revision: 9}
	o := shadowSourceFreshness("s", obs, true, now)
	if o.Status != "ok" || *o.AgeS != 1 || *o.ObservedAtMS != now-1500 || *o.RowCount != 7 || *o.Revision != 9 {
		t.Fatalf("ok %+v age=%v", o, o.AgeS)
	}
	// boundary age == max => ok; max+1 => stale
	obs.ObservedAtMS = now - DBReadShadowFreshnessMaxAgeS*1000
	if got := shadowSourceFreshness("s", obs, true, now); got.Status != "ok" || *got.AgeS != DBReadShadowFreshnessMaxAgeS {
		t.Fatalf("boundary %+v", got)
	}
	obs.ObservedAtMS = now - (DBReadShadowFreshnessMaxAgeS+1)*1000
	if got := shadowSourceFreshness("s", obs, true, now); got.Status != "stale" {
		t.Fatalf("stale %+v", got)
	}
	// future observed clamps age 0, still ok
	obs.ObservedAtMS = now + 5000
	if got := shadowSourceFreshness("s", obs, true, now); got.Status != "ok" || *got.AgeS != 0 {
		t.Fatalf("future %+v", got)
	}
	if DBReadShadowFreshnessMaxAgeS != 300 {
		t.Fatalf("maxAge=%d want 300", DBReadShadowFreshnessMaxAgeS)
	}
}

func TestProbeShadowFreshnessMutation(t *testing.T) {
	if f := shadowFreshness(nil); f.Status != "UNKNOWN" || f.MaxAgeS != nil || len(f.Sources) != 0 {
		t.Fatalf("empty %+v", f)
	}
	mk := func(st string, age *int64) DBReadShadowSourceFreshness {
		return DBReadShadowSourceFreshness{Status: st, AgeS: age}
	}
	if f := shadowFreshness([]DBReadShadowSourceFreshness{mk("ok", i64p(5)), mk("ok", i64p(9)), mk("ok", i64p(9))}); f.Status != "ok" || *f.MaxAgeS != 9 {
		t.Fatalf("ok %+v", f)
	}
	if f := shadowFreshness([]DBReadShadowSourceFreshness{mk("stale", i64p(400)), mk("ok", i64p(1))}); f.Status != "stale" || *f.MaxAgeS != 400 {
		t.Fatalf("stale %+v", f)
	}
	// UNKNOWN outranks stale regardless order
	for _, in := range [][]DBReadShadowSourceFreshness{
		{mk("UNKNOWN", nil), mk("stale", i64p(400))},
		{mk("stale", i64p(400)), mk("UNKNOWN", nil)},
	} {
		if f := shadowFreshness(in); f.Status != "UNKNOWN" || *f.MaxAgeS != 400 {
			t.Fatalf("priority %+v", f)
		}
	}
	// equal age does not replace (max stays), nil ages ignored
	if f := shadowFreshness([]DBReadShadowSourceFreshness{mk("ok", nil), mk("ok", i64p(3))}); *f.MaxAgeS != 3 {
		t.Fatalf("nil age %+v", f)
	}
	// copy: mutating input slice element after call must not affect Sources header copy
	in := []DBReadShadowSourceFreshness{mk("ok", i64p(1))}
	f := shadowFreshness(in)
	in[0].Status = "stale"
	if f.Sources[0].Status != "ok" {
		t.Fatalf("slice aliasing")
	}
}

func TestProbeBaseReportExact(t *testing.T) {
	r := dbReadShadowBaseReport("/x/db.sqlite", 4242)
	if r.Applied || !r.ReadOnly || r.Status != "UNKNOWN" || r.GeneratedAtMS != 4242 ||
		r.LegacySource != "legacy_json_probe" || r.DBSource != "bridge.db" || r.DBPath != "/x/db.sqlite" ||
		r.CompareMode != "legacy_vs_db" || r.EvidenceReason != "not_applied" ||
		r.ObservationStart != "2026-12-21" || r.MinObservationDays != 7 ||
		r.ReviewDate != "2026-12-28" || r.LegacyRetireDate != "2027-01-04" || r.Error != "" {
		t.Fatalf("base %+v", r)
	}
	if r.Residuals == nil || len(r.Residuals) != 0 {
		t.Fatalf("residuals must be non-nil empty: %#v", r.Residuals)
	}
	if len(r.ExitCriteria) != 5 {
		t.Fatalf("criteria %d", len(r.ExitCriteria))
	}
	raw, _ := json.Marshal(r)
	for _, frag := range []string{`"compare_mode":"legacy_vs_db"`, `"evidence_reason":"not_applied"`, `"residuals":[]`, `"error":""`, `"db_path":"/x/db.sqlite"`} {
		if !strings.Contains(string(raw), frag) {
			t.Fatalf("json missing %s in %s", frag, raw)
		}
	}
}

func TestProbeUnknownPoolsMutation(t *testing.T) {
	live := i64p(2)
	legacy := &OverviewSummary{Pools: []OverviewPool{
		{Pool: "colab", Total: 10, Online: 4, Sessions: 3, LiveSessions: live},
		{Pool: "kaggle", Total: 1, Online: 0, Sessions: 9, SessionsStatus: DataSourceStatusNoData},
		{Pool: "local", Total: 2, Online: 2, Sessions: 8, SessionsStatus: DataSourceStatusError},
	}}
	r := unknownPoolsReport("", legacy, 1000, "db path empty")
	if r.Error != "db path empty" || len(r.Pools) != 3 {
		t.Fatalf("%+v", r)
	}
	wantPools := []string{"colab", "kaggle", "local"}
	for i, p := range r.Pools {
		if p.Pool != wantPools[i] || p.Status != "UNKNOWN" || p.Label == "" {
			t.Fatalf("pool %d %+v", i, p)
		}
		if len(p.Metrics) != 4 {
			t.Fatalf("metrics %d", len(p.Metrics))
		}
		for name, m := range p.Metrics {
			if m.Status != "UNKNOWN" || m.DB != nil || m.Delta != nil || m.Detail == "" {
				t.Fatalf("%s/%s %+v", p.Pool, name, m)
			}
		}
	}
	colab := r.Pools[0].Metrics
	if *colab["components_total"].Legacy != 10 || *colab["components_online"].Legacy != 4 ||
		*colab["sessions"].Legacy != 3 || *colab["live_sessions"].Legacy != 2 {
		t.Fatalf("colab legacy values %+v", colab)
	}
	// no_data/error sessions => legacy nil, not fabricated
	if r.Pools[1].Metrics["sessions"].Legacy != nil || r.Pools[2].Metrics["sessions"].Legacy != nil {
		t.Fatalf("sessions must be nil")
	}
	if r.Pools[1].Metrics["live_sessions"].Detail != "db missing/unobserved" {
		t.Fatalf("live detail %q", r.Pools[1].Metrics["live_sessions"].Detail)
	}
	// freshness sources exact order/reason/nulls
	if len(r.Freshness.Sources) != 4 || r.Freshness.Status != "UNKNOWN" || r.Freshness.MaxAgeS != nil {
		t.Fatalf("fresh %+v", r.Freshness)
	}
	for _, s := range r.Freshness.Sources {
		if s.Status != "UNKNOWN" || s.Reason != "source unobserved" || s.ObservedAtMS != nil || s.AgeS != nil || s.RowCount != nil || s.Revision != nil || s.Source == "" {
			t.Fatalf("source %+v", s)
		}
	}
	// nil legacy: all legacy nil, live detail specific
	r2 := unknownPoolsReport("p", nil, 5, "e")
	for _, p := range r2.Pools {
		for name, m := range p.Metrics {
			if m.Legacy != nil {
				t.Fatalf("nil legacy %s/%s=%v", p.Pool, name, *m.Legacy)
			}
		}
		if p.Metrics["live_sessions"].Detail != "legacy live session data unavailable" {
			t.Fatalf("live detail %q", p.Metrics["live_sessions"].Detail)
		}
		if p.Metrics["components_total"].Detail != "db missing/unobserved" {
			t.Fatalf("total detail %q", p.Metrics["components_total"].Detail)
		}
	}
}

func TestProbeMakeMetricMutation(t *testing.T) {
	if m := makeShadowMetric(nil, i64p(1), ""); m.Status != "UNKNOWN" || m.Detail != "legacy metric unavailable" || m.Delta != nil {
		t.Fatalf("%+v", m)
	}
	if m := makeShadowMetric(i64p(1), nil, ""); m.Detail != "db metric unobserved" {
		t.Fatalf("%+v", m)
	}
	if m := makeShadowMetric(nil, nil, "given"); m.Detail != "given" {
		t.Fatalf("%+v", m)
	}
	if m := makeShadowMetric(i64p(5), i64p(5), "given"); m.Status != "match" || m.Delta != nil || m.Detail != "" {
		t.Fatalf("match %+v", m)
	}
	if m := makeShadowMetric(i64p(0), i64p(0), ""); m.Status != "match" {
		t.Fatalf("zero match %+v", m)
	}
	m := makeShadowMetric(i64p(7), i64p(4), "")
	if m.Status != "diff" || *m.Delta != 3 || m.Detail != "legacy=7 db=4 delta=3" {
		t.Fatalf("diff %+v", m)
	}
	m = makeShadowMetric(i64p(4), i64p(7), "given")
	if *m.Delta != -3 || m.Detail != "given" {
		t.Fatalf("neg diff %+v", m)
	}
}

func TestProbeHelpersMutation(t *testing.T) {
	if !isShadowPool("colab") || !isShadowPool("kaggle") || !isShadowPool("local") || isShadowPool("other") || isShadowPool("") || isShadowPool("COLAB") {
		t.Fatal("isShadowPool")
	}
	if copyInt64Ptr(nil) != nil {
		t.Fatal("copy nil")
	}
	v := i64p(6)
	c := copyInt64Ptr(v)
	*v = 7
	if *c != 6 {
		t.Fatal("copy alias")
	}
	for _, tc := range []struct {
		rev, at int64
		want    bool
	}{{0, 0, false}, {1, 0, false}, {0, 1, false}, {1, 1, true}, {-1, 5, false}, {5, -1, false}} {
		if got := observedWatermark(bridgedb.SourceObservation{Revision: tc.rev, ObservedAtMS: tc.at}); got != tc.want {
			t.Fatalf("watermark %+v=%v", tc, got)
		}
	}
	if aggregateShadowPoolStatus(nil) != "UNKNOWN" {
		t.Fatal("agg empty")
	}
	if aggregateShadowPoolStatus(map[string]DBReadShadowMetric{"a": {Status: "match"}}) != "match" {
		t.Fatal("agg match")
	}
	if aggregateShadowPoolStatus(map[string]DBReadShadowMetric{"a": {Status: "match"}, "b": {Status: "UNKNOWN"}}) != "UNKNOWN" {
		t.Fatal("agg unknown")
	}
	if aggregateShadowPoolStatus(map[string]DBReadShadowMetric{"a": {Status: "UNKNOWN"}, "b": {Status: "diff"}}) != "diff" {
		t.Fatal("agg diff priority")
	}
	// sessions excluded when live_sessions present
	if aggregateShadowPoolStatus(map[string]DBReadShadowMetric{
		"sessions": {Status: "diff"}, "live_sessions": {Status: "match"}}) != "match" {
		t.Fatal("agg sessions dedup")
	}
	if aggregateShadowPoolStatus(map[string]DBReadShadowMetric{"sessions": {Status: "diff"}}) != "diff" {
		t.Fatal("agg sessions alone")
	}
	if shadowMetricValue(nil) != "UNKNOWN" || shadowMetricValue(i64p(-3)) != "-3" || shadowMetricValue(i64p(0)) != "0" {
		t.Fatal("metricValue")
	}
	if summarizeDBReadShadow(nil) != "applied=false status=UNKNOWN" {
		t.Fatal("summarize nil")
	}
}
