package flagaudit

import "testing"

func TestCleanupDueEdges(t *testing.T) {
	for _, bad := range []string{"", "2026-13-01", "2026-02-30", "29-12-2026", "2026/12/29"} {
		if got := reg().CleanupDue(bad); got != nil {
			t.Fatalf("bad date %q: %v", bad, got)
		}
	}
	due := reg().CleanupDue("2026-12-28")
	if len(due) != 1 || due[0].Name != "c-flag" {
		t.Fatalf("boundary inclusive: %v", due)
	}
	for _, k := range reg().CleanupDue("2027-06-01") {
		if k.Verdict != DeleteCandidate {
			t.Fatalf("non-delete in due: %+v", k)
		}
	}
	if got := reg().CleanupDue("2027-06-01"); len(got) != 4 {
		t.Fatalf("all delete candidates due: %v", got)
	}
}

func TestValidateStrictEdges(t *testing.T) {
	for _, dl := range []string{"", "2026-2-8", "2026-02-30", "abcd-ef-gh"} {
		r := Registry{Knobs: []Knob{{Name: "x", Verdict: KeepConfig, Owner: "o", Exit: "e", Deadline: dl}}}
		if err := r.ValidateStrict(); err == nil {
			t.Fatalf("deadline %q accepted", dl)
		}
	}
	if err := (Registry{}).ValidateStrict(); err != nil {
		t.Fatal(err)
	}
}
