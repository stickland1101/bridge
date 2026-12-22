package branchdelete

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func applyItem(t *testing.T, d ShadowApplyDecision, branch string) ShadowApplyItem {
	t.Helper()
	for _, it := range d.Items {
		if it.Branch == branch {
			return it
		}
	}
	t.Fatalf("branch %s missing from apply plan: %+v", branch, d.Items)
	return ShadowApplyItem{}
}

func TestShadowApplyMergedOnlyPlanNeverExecutes(t *testing.T) {
	in := gateFixture(t)
	in.Enabled = true // recorded, never an execution permission
	d := ApplyShadowGate(in)
	if !d.Shadow || d.Execute || !d.TrueSwitch {
		t.Fatalf("apply decision must be shadow, record the switch and never execute: %+v", d)
	}
	if !d.Eligible || d.WouldDelete != 1 || d.Held != len(d.Items)-1 {
		t.Fatalf("merged fixture should produce one would-delete item: %+v", d)
	}
	it := applyItem(t, d, "fix/merged")
	if it.Action != ApplyActionWouldDelete || it.BlockedBy != "" {
		t.Fatalf("merged candidate not planned for shadow delete: %+v", it)
	}
	if got := applyItem(t, d, "fix/unmerged"); got.Action != ApplyActionHold || got.BlockedBy != "tier" {
		t.Fatalf("unmerged candidate must be held by tier: %+v", got)
	}
	if len(d.Gates) != 6 {
		t.Fatalf("gates=%d want the fixed six", len(d.Gates))
	}
}

func TestShadowApplyBlocksAncestry(t *testing.T) {
	in := gateFixture(t)
	delete(in.Ancestry, "fix/merged")
	d := ApplyShadowGate(in)
	if d.Eligible || d.WouldDelete != 0 {
		t.Fatalf("missing ancestry proof must block the plan: %+v", d)
	}
	it := applyItem(t, d, "fix/merged")
	if it.Action != ApplyActionHold || it.BlockedBy != GateAncestry {
		t.Fatalf("ancestry hold wrong: %+v", it)
	}
	if !strings.Contains(it.Reason, "ancestry") {
		t.Fatalf("hold reason does not name ancestry: %q", it.Reason)
	}
}

func TestShadowApplyBlocksProtectedList(t *testing.T) {
	in := gateFixture(t)
	in.Protected = []string{"fix/*"}
	d := ApplyShadowGate(in)
	if d.Eligible || d.WouldDelete != 0 {
		t.Fatalf("protected candidate must block: %+v", d)
	}
	it := applyItem(t, d, "fix/merged")
	if it.BlockedBy != GateProtected {
		t.Fatalf("protected hold wrong: %+v", it)
	}
	if len(d.Protected) != 3 || strings.Join(d.Protected, ",") != "beta,fix/*,main" {
		t.Fatalf("effective protected list=%v want [beta fix/* main]", d.Protected)
	}
}

func TestShadowApplyBlocksAndLists403(t *testing.T) {
	in := gateFixture(t)
	in.Denied = []DeniedRef{{Branch: "fix/merged", Head: "merged1", Status: 403, Reason: "delete-denied"}}
	d := ApplyShadowGate(in)
	if d.Eligible || d.WouldDelete != 0 {
		t.Fatalf("403 branch must block: %+v", d)
	}
	it := applyItem(t, d, "fix/merged")
	if it.BlockedBy != GateDenied403 || it.Reason != "delete-denied" {
		t.Fatalf("403 hold wrong: %+v", it)
	}
	if len(d.Denied403) != 1 || d.Denied403[0].Branch != "fix/merged" || d.Denied403[0].Status != 403 {
		t.Fatalf("403 list=%+v want the merged branch entry", d.Denied403)
	}
}

func TestShadowApply403ListExcludesUnknownBranches(t *testing.T) {
	in := gateFixture(t)
	in.Denied = []DeniedRef{
		{Branch: "fix/not-in-manifest", Status: 403, Reason: "delete-denied"},
		{Branch: "fix/merged", Status: 403, Reason: "protected-ref"},
	}
	d := ApplyShadowGate(in)
	if len(d.Denied403) != 1 || d.Denied403[0].Branch != "fix/merged" {
		t.Fatalf("403 list must only carry manifest branches: %+v", d.Denied403)
	}
}

func TestShadowApplyJSONCarriesPlanVerdict(t *testing.T) {
	raw, err := json.Marshal(ApplyShadowGate(gateFixture(t)))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"shadow", "execute", "eligible", "would_delete", "held", "protected", "denied_403", "gates", "items"} {
		if _, ok := got[key]; !ok {
			t.Fatalf("machine-readable apply plan lacks %q: %s", key, raw)
		}
	}
	if got["shadow"] != true || got["execute"] != false {
		t.Fatalf("shadow/execute verdict wrong: %s", raw)
	}
}

func TestShadowApplyMetricsAreDeterministicAndIdempotent(t *testing.T) {
	in := gateFixture(t)
	in.Denied = []DeniedRef{{Branch: "fix/merged", Status: 403, Reason: "delete-denied"}}
	d := ApplyShadowGate(in)
	first := ShadowApplyMetrics(d)
	second := ShadowApplyMetrics(ApplyShadowGate(in))
	if len(first) != len(second) {
		t.Fatalf("metric count changed between identical decisions: %d vs %d", len(first), len(second))
	}
	for i := range first {
		if first[i].Metric != second[i].Metric || first[i].Labels["decision"] != second[i].Labels["decision"] {
			t.Fatalf("metric %d not deterministic: %+v vs %+v", i, first[i], second[i])
		}
	}

	ctx := context.Background()
	db, err := bridgedb.Open(ctx, bridgedb.Options{Path: filepath.Join(t.TempDir(), "bridge.db"), NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := NewSQLStore(db.SQL())
	n, err := st.RecordShadowApplyMetrics(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if n != len(first) {
		t.Fatalf("inserted=%d want %d", n, len(first))
	}
	n, err = st.RecordShadowApplyMetrics(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("second identical apply inserted %d rows, want 0", n)
	}
	var count int
	if err := db.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM metrics_samples WHERE source=?`, ShadowApplyMetricSource).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != len(first) {
		t.Fatalf("persisted metrics=%d want %d", count, len(first))
	}
}
