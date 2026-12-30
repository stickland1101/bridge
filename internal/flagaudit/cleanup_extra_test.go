package flagaudit

import "testing"

func TestCleanupDueSortAndStrictBranches(t *testing.T) {
	r := Registry{Knobs: []Knob{
		{Name: "z", Verdict: DeleteCandidate, Owner: "o", Exit: "e", Deadline: "2026-12-29"},
		{Name: "y", Verdict: DeleteCandidate, Owner: "o", Exit: "e", Deadline: "2026-12-29"},
		{Name: "a", Verdict: DeleteCandidate, Owner: "o", Exit: "e", Deadline: "2026-12-30"},
	}}
	due := r.CleanupDue("2026-12-30")
	if len(due) != 3 || due[0].Name != "y" || due[1].Name != "z" || due[2].Name != "a" {
		t.Fatalf("due=%v", due)
	}
	if err := (Registry{Knobs: []Knob{{Name: "x", Verdict: KeepConfig, Owner: "", Exit: "e", Deadline: "2026-12-29"}}}).ValidateStrict(); err == nil {
		t.Fatal("empty owner accepted")
	}
	if err := r.ValidateStrict(); err != nil {
		t.Fatal(err)
	}
}
