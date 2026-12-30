package flagaudit

import (
	"reflect"
	"strings"
	"testing"
)

// Mutation hardening for ValidateStrict/CleanupDue (decouple-1-kit CI
// mutation 68.42): every branch asserted on both sides of its boundary.
// S1 happy / S2 boundary / S3 error / S5 regression.

func strictKnob(name string, v Verdict, deadline string) Knob {
	return Knob{Name: name, Verdict: v, Owner: "o", Exit: "e", Deadline: deadline}
}

func TestValidateStrictVerdictVocabularyMutation(t *testing.T) {
	for _, v := range []Verdict{KeepConfig, KeepTuning, RegisterFlag, DeleteCandidate, Adjudicate} {
		r := Registry{Knobs: []Knob{strictKnob("K_"+string(v), v, "2027-01-10")}}
		if err := r.ValidateStrict(); err != nil {
			t.Errorf("verdict %q must pass strict: %v", v, err)
		}
	}
	for _, v := range []Verdict{"", "delete", "DELETE-CANDIDATE", "keep", "unknown", " delete-candidate"} {
		r := Registry{Knobs: []Knob{strictKnob("BADV", v, "2027-01-10")}}
		err := r.ValidateStrict()
		if err == nil {
			t.Errorf("verdict %q must fail strict", v)
			continue
		}
		if !strings.Contains(err.Error(), "BADV") || !strings.Contains(err.Error(), "unknown verdict") {
			t.Errorf("verdict %q error must name knob+cause, got %v", v, err)
		}
	}
	// Second knob bad: loop must not stop after first good knob.
	r := Registry{Knobs: []Knob{
		strictKnob("GOOD", KeepConfig, "2027-01-10"),
		strictKnob("SECOND", Verdict("bogus"), "2027-01-10"),
	}}
	if err := r.ValidateStrict(); err == nil || !strings.Contains(err.Error(), "SECOND") {
		t.Fatalf("second bad verdict must fail naming it, got %v", err)
	}
	if err := (Registry{}).ValidateStrict(); err != nil {
		t.Fatalf("empty registry strict must pass: %v", err)
	}
}

func TestValidateStrictDeadlineMutation(t *testing.T) {
	for _, d := range []string{"2027-01-10", "2028-02-29", "2026-12-31", "2027-01-01"} {
		r := Registry{Knobs: []Knob{strictKnob("DOK", KeepConfig, d)}}
		if err := r.ValidateStrict(); err != nil {
			t.Errorf("deadline %q must pass: %v", d, err)
		}
	}
	for _, d := range []string{"2027-13-01", "2027-02-30", "2027-02-29", "2027/01/10", "2027-1-10", "27-01-10", "2027-01-10T00:00:00Z", "soon", "2027-00-10", "2027-01-00", "2027-01-32"} {
		r := Registry{Knobs: []Knob{strictKnob("DBAD", KeepConfig, d)}}
		err := r.ValidateStrict()
		if err == nil {
			t.Errorf("deadline %q must fail strict", d)
			continue
		}
		if !strings.Contains(err.Error(), "DBAD") || !strings.Contains(err.Error(), "bad deadline") || !strings.Contains(err.Error(), d) {
			t.Errorf("deadline %q error must name knob+deadline, got %v", d, err)
		}
	}
	// Validate failures take precedence and still surface under strict.
	r := Registry{Knobs: []Knob{{Name: "NOOWNER", Verdict: Verdict("bogus"), Exit: "e", Deadline: "2027-01-10"}}}
	if err := r.ValidateStrict(); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing owner must fail strict via Validate, got %v", err)
	}
	dup := Registry{Knobs: []Knob{
		strictKnob("DUP", KeepConfig, "2027-01-10"),
		strictKnob("DUP", KeepTuning, "2027-01-11"),
	}}
	if err := dup.ValidateStrict(); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate must fail strict, got %v", err)
	}
}

func TestCleanupDueBoundaryMutation(t *testing.T) {
	r := Registry{Knobs: []Knob{
		strictKnob("PAST", DeleteCandidate, "2027-01-01"),
		strictKnob("AT", DeleteCandidate, "2027-01-10"),
		strictKnob("AFTER", DeleteCandidate, "2027-01-11"),
	}}
	got := r.CleanupDue("2027-01-10")
	names := []string{}
	for _, k := range got {
		names = append(names, k.Name)
	}
	if !reflect.DeepEqual(names, []string{"PAST", "AT"}) {
		t.Fatalf("due at boundary = %v, want [PAST AT] (equal included, after excluded)", names)
	}
	if got := r.CleanupDue("2026-12-31"); len(got) != 0 {
		t.Fatalf("before all deadlines due=%v want none", got)
	}
	if got := r.CleanupDue("2027-01-11"); len(got) != 3 {
		t.Fatalf("at last deadline due=%d want 3", len(got))
	}
	// Full knob preserved, not just name/deadline.
	if got[0].Owner != "o" || got[0].Exit != "e" || got[0].Verdict != DeleteCandidate || got[0].Deadline != "2027-01-01" {
		t.Fatalf("due knob fields mangled: %+v", got[0])
	}
}

func TestCleanupDueVerdictAndBadDateMutation(t *testing.T) {
	knobs := []Knob{}
	for _, v := range []Verdict{KeepConfig, KeepTuning, RegisterFlag, Adjudicate, Verdict("bogus"), Verdict("")} {
		knobs = append(knobs, strictKnob("V_"+string(v), v, "2020-01-01"))
	}
	knobs = append(knobs, strictKnob("ONLY", DeleteCandidate, "2020-06-01"))
	r := Registry{Knobs: knobs}
	got := r.CleanupDue("2027-01-10")
	if len(got) != 1 || got[0].Name != "ONLY" {
		t.Fatalf("only delete-candidate due, got %v", got)
	}
	for _, d := range []string{"", "not-a-date", "2027-13-01", "2027-02-30", "2027/01/10", "2027-1-1"} {
		if got := r.CleanupDue(d); got != nil {
			t.Errorf("bad date %q must yield nil, got %v", d, got)
		}
	}
	// Bad-deadline delete-candidate is skipped, good ones still returned.
	r2 := Registry{Knobs: []Knob{
		strictKnob("BADDL", DeleteCandidate, "2027-13-01"),
		strictKnob("BADDL2", DeleteCandidate, "garbage"),
		strictKnob("GOODDL", DeleteCandidate, "2027-01-01"),
	}}
	got2 := r2.CleanupDue("2027-01-10")
	if len(got2) != 1 || got2[0].Name != "GOODDL" {
		t.Fatalf("bad deadlines skipped, got %v", got2)
	}
	if got := (Registry{}).CleanupDue("2027-01-10"); len(got) != 0 {
		t.Fatalf("empty registry due=%v", got)
	}
}

func TestCleanupDueSortMutation(t *testing.T) {
	r := Registry{Knobs: []Knob{
		strictKnob("ZULU", DeleteCandidate, "2027-01-10"),
		strictKnob("ALPHA", DeleteCandidate, "2027-01-10"),
		strictKnob("MID", DeleteCandidate, "2027-01-05"),
		strictKnob("BETA", DeleteCandidate, "2027-01-10"),
		strictKnob("EARLY", DeleteCandidate, "2026-12-01"),
	}}
	got := r.CleanupDue("2027-02-01")
	names := []string{}
	for _, k := range got {
		names = append(names, k.Name)
	}
	want := []string{"EARLY", "MID", "ALPHA", "BETA", "ZULU"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("sort deadline-then-name = %v want %v", names, want)
	}
	// Input registry order untouched by sorting the result.
	if r.Knobs[0].Name != "ZULU" || r.Knobs[4].Name != "EARLY" {
		t.Fatalf("input mutated: %+v", r.Knobs)
	}
	// DeletableOn agrees with CleanupDue membership at the boundary.
	for _, k := range r.Knobs {
		if !k.DeletableOn("2027-02-01") {
			t.Errorf("%s should be deletable after deadline", k.Name)
		}
		if k.DeletableOn("2026-11-30") {
			t.Errorf("%s deletable before deadline", k.Name)
		}
	}
}
