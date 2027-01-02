package ciingest

import (
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/gateevents"
)

func boolp(b bool) *bool { return &b }

func openStore(t *testing.T) *gateevents.Store {
	t.Helper()
	s, err := gateevents.Open(filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// S1 happy: ci.ok=true -> pass event; S4 wiring via real gateevents store.
func TestIngestCIPassOnlyWhenCIOK(t *testing.T) {
	s := openStore(t)
	ev, reused, err := IngestCI(s, CIResult{RowID: "r1", RunID: "123", HeadSHA: "abc", Workflow: "green-gate.yml", Conclusion: "success", CIOK: boolp(true), Verdict: "pass"})
	if err != nil || reused || ev.Verdict != "pass" || ev.Transition != "ci_probe" {
		t.Fatalf("ev=%+v reused=%v err=%v", ev, reused, err)
	}
	// idempotent re-ingest reuses, no new event (S5 regression:同输入只判一次)
	ev2, reused2, err := IngestCI(s, CIResult{RowID: "r1", RunID: "123", HeadSHA: "abc", Workflow: "green-gate.yml", Conclusion: "success", CIOK: boolp(true), Verdict: "pass"})
	if err != nil || !reused2 || ev2.EventID != ev.EventID {
		t.Fatalf("reuse ev=%+v reused=%v err=%v", ev2, reused2, err)
	}
}

// S3 error/regression: workflow success alone (ci.ok nil/false) never green.
func TestIngestCINeverGreenWithoutCIOK(t *testing.T) {
	s := openStore(t)
	for i, ok := range []*bool{nil, boolp(false)} {
		ev, _, err := IngestCI(s, CIResult{RowID: "r2", RunID: string(rune('a' + i)), HeadSHA: "def", Conclusion: "success", CIOK: ok})
		if err != nil || ev.Verdict != "block" || len(ev.Codes) == 0 || ev.Codes[0] != "R2" {
			t.Fatalf("i=%d ev=%+v err=%v", i, ev, err)
		}
	}
}

// S2 boundary: missing identity fields rejected, no event written.
func TestIngestCIRejectsMissingIdentity(t *testing.T) {
	s := openStore(t)
	if _, _, err := IngestCI(s, CIResult{Conclusion: "success", CIOK: boolp(true)}); err == nil {
		t.Fatal("want error")
	}
	sum, _ := s.Summary()
	if sum.Total != 0 {
		t.Fatalf("total=%d want 0", sum.Total)
	}
}

// S1/S4 merge ingest; S7 lifecycle: unmerged is block not pass, merged pass.
func TestIngestMerge(t *testing.T) {
	s := openStore(t)
	ev, _, err := IngestMerge(s, MergeResult{RowID: "r3", PR: 42, HeadSHA: "aaa", Merged: false})
	if err != nil || ev.Verdict != "block" || ev.Transition != "auto_merge" {
		t.Fatalf("unmerged ev=%+v err=%v", ev, err)
	}
	ev, _, err = IngestMerge(s, MergeResult{RowID: "r3", PR: 42, HeadSHA: "aaa", Merged: true, MergeSHA: "bbb"})
	if err != nil || ev.Verdict != "pass" {
		t.Fatalf("merged ev=%+v err=%v", ev, err)
	}
	if _, _, err := IngestMerge(s, MergeResult{Merged: true}); err == nil {
		t.Fatal("want error on missing identity")
	}
}

// S6 behavior/S8 presentation: shadow diff line visible, empty = neutral zero-diff.
func TestShadowCompare(t *testing.T) {
	d := ShadowCompare(nil)
	if !d.ZeroDiff() || d.Line() == "" {
		t.Fatalf("empty diff=%+v line=%q", d, d.Line())
	}
	d = ShadowCompare([]Pair{{RowID: "a", Keeper: "pass", Ingest: "pass"}, {RowID: "b", Keeper: "pass", Ingest: "block"}})
	if d.ZeroDiff() || d.Matched != 1 || d.Mismatched != 1 || len(d.MismatchRows) != 1 || d.MismatchRows[0] != "b" {
		t.Fatalf("diff=%+v", d)
	}
}
