package bridgedb

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestBranchEventsAndSLAMetricsShadowStore(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if h := st.Health(ctx); h.SchemaVersion != CurrentSchemaVersion || h.BinarySchemaVersion != CurrentSchemaVersion {
		t.Fatalf("schema=%d binary=%d want derived current %d (%+v)", h.SchemaVersion, h.BinarySchemaVersion, CurrentSchemaVersion, h)
	}
	if v, ok := SchemaVersionForMigration("20261222071242_branch_events_sla"); !ok || v <= 0 || v > CurrentSchemaVersion {
		t.Fatalf("branch_events_sla derived version=%d ok=%v current=%d", v, ok, CurrentSchemaVersion)
	}
	for _, table := range []string{"branch_events", "branch_sla_metrics"} {
		var n int
		if err := st.SQL().QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("table %s missing: n=%d err=%v", table, n, err)
		}
	}

	in := BranchEventInput{
		Repo: "bridge", Branch: "fix/topic-20261222", HeadSHA: "abc1234",
		Kind: "create", EventAtMS: 1_800_000_000_000, EventSource: "git-reflog",
	}
	ev, inserted, err := st.AppendBranchEvent(ctx, in)
	if err != nil || !inserted || ev.EventID == 0 || ev.EventKey == "" {
		t.Fatalf("append: ev=%+v inserted=%v err=%v", ev, inserted, err)
	}
	dup, inserted, err := st.AppendBranchEvent(ctx, in)
	if err != nil || inserted || dup.EventID != ev.EventID {
		t.Fatalf("idempotent retry: dup=%+v inserted=%v err=%v", dup, inserted, err)
	}
	conflict := in
	conflict.EventKey = ev.EventKey
	conflict.HeadSHA = "def5678"
	if _, _, err := st.AppendBranchEvent(ctx, conflict); !errors.Is(err, ErrConflict) {
		t.Fatalf("same key different content err=%v want ErrConflict", err)
	}
	if _, _, err := st.AppendBranchEvent(ctx, BranchEventInput{Branch: "fix/x", Kind: "bogus", EventAtMS: 1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bogus kind err=%v want ErrInvalid", err)
	}

	merged := BranchEventInput{
		Repo: "bridge", Branch: "fix/topic-20261222", HeadSHA: "abc1234",
		Kind: "merged", EventAtMS: 1_800_000_100_000, EventSource: "broker-audit",
	}
	if _, _, err := st.AppendBranchEvent(ctx, merged); err != nil {
		t.Fatal(err)
	}
	other := BranchEventInput{Repo: "bridge", Branch: "fix/other-20261222", Kind: "create", EventAtMS: 1_800_000_200_000}
	if _, _, err := st.AppendBranchEvent(ctx, other); err != nil {
		t.Fatal(err)
	}

	events, err := st.QueryBranchEvents(ctx, BranchEventQuery{Repo: "bridge", Branch: "fix/topic-20261222"})
	if err != nil || len(events) != 2 || events[0].Kind != "create" || events[1].Kind != "merged" {
		t.Fatalf("query events=%+v err=%v", events, err)
	}
	if events, err := st.QueryBranchEvents(ctx, BranchEventQuery{SinceMS: 1_800_000_150_000}); err != nil || len(events) != 1 || events[0].Branch != "fix/other-20261222" {
		t.Fatalf("since filter events=%+v err=%v", events, err)
	}

	metric := BranchSLAMetricInput{
		Repo: "bridge", Branch: "fix/topic-20261222", HeadSHA: "abc1234",
		State: "overdue", ReasonCode: "merged-not-deleted-over-2h",
		AnchorKind: "merged", AnchorAtMS: 1_800_000_100_000, AnchorSource: "broker-audit",
		AgeMS: 7_300_000, HasAge: true, EventCount: 2,
		PolicyJSON: `{"merged_delete":7200000000000}`, ComputedAtMS: 1_800_007_400_000,
	}
	m, inserted, err := st.AppendBranchSLAMetric(ctx, metric)
	if err != nil || !inserted || m.MetricID == "" {
		t.Fatalf("append metric=%+v inserted=%v err=%v", m, inserted, err)
	}
	if _, inserted, err := st.AppendBranchSLAMetric(ctx, metric); err != nil || inserted {
		t.Fatalf("metric retry inserted=%v err=%v", inserted, err)
	}
	metrics, err := st.QueryBranchSLAMetrics(ctx, BranchSLAMetricQuery{Repo: "bridge", Branch: "fix/topic-20261222"})
	if err != nil || len(metrics) != 1 || metrics[0].State != "overdue" || !metrics[0].HasAge || metrics[0].AgeMS != 7_300_000 {
		t.Fatalf("query metrics=%+v err=%v", metrics, err)
	}
}
