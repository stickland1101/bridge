package tasktablereconcile

import "testing"

func TestReconcileExactDrifts(t *testing.T) {
	truth := []Row{{ID:"a",State:"蓝",Owner:"x"},{ID:"b",State:"红",Owner:"y"}}
	d := Reconcile(truth, map[string][]Row{"q":{{ID:"a",State:"ready",Owner:"z"},{ID:"c",State:"ready"}}})
	if d.Total != 4 || d.ByView["q"] != 4 { t.Fatalf("%+v", d) }
	kinds := map[string]bool{}
	for _, dr := range d.Drifts { kinds[dr.Kind] = true; if dr.View != "q" { t.Fatal(dr) } }
	for _, k := range []string{"state_drift","owner_drift","orphan_in_view","missing_in_view"} {
		if !kinds[k] { t.Fatalf("missing %s %+v", k, d) }
	}
	// empty owner unprojected: no owner drift, state equal => clean for a; b missing only
	d2 := Reconcile(truth, map[string][]Row{"q":{{ID:"a",State:"蓝"}}})
	if d2.Total != 1 || d2.Drifts[0].Kind != "missing_in_view" || d2.Drifts[0].ID != "b" || d2.Drifts[0].Truth != "红" { t.Fatalf("%+v", d2) }
	// empty truth: all orphan
	d3 := Reconcile(nil, map[string][]Row{"q":{{ID:"a",State:"蓝"}}})
	if d3.Total != 1 || d3.Drifts[0].Kind != "orphan_in_view" || d3.Drifts[0].Got != "蓝" { t.Fatalf("%+v", d3) }
	if MayStrangle(0) || MayStrangle(19) || !MayStrangle(20) || !MayStrangle(21) { t.Fatal("gate") }
	if (Diff{}).HasDrift() || !(Diff{Total:1}).HasDrift() { t.Fatal("hasdrift") }
	// sort order view,id,kind
	d4 := Reconcile(truth, map[string][]Row{"z":{}, "a":{}})
	if d4.Drifts[0].View != "a" || d4.Drifts[0].ID != "a" || d4.Drifts[1].ID != "b" { t.Fatalf("sort %+v", d4.Drifts) }
}
