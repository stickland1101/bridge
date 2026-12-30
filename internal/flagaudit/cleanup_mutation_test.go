package flagaudit

import "testing"

// Mutation-hardening for CleanupDue/ValidateStrict/Validate/Counts/
// DeletableOn (PR#333 impl merged into this branch; main cleanup_test.go
// is the frozen red test, this file only adds assertions).

func TestValidateMissingFields(t *testing.T) {
	base := Knob{Name: "x", Verdict: KeepConfig, Owner: "o", Exit: "e", Deadline: "2026-12-29"}
	if err := (Registry{Knobs: []Knob{base}}).Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mut := range []func(*Knob){
		func(k *Knob) { k.Name = "" },
		func(k *Knob) { k.Owner = "" },
		func(k *Knob) { k.Exit = "" },
		func(k *Knob) { k.Deadline = "" },
	} {
		k := base
		mut(&k)
		if err := (Registry{Knobs: []Knob{k}}).Validate(); err == nil {
			t.Fatalf("missing field accepted: %+v", k)
		}
		if err := (Registry{Knobs: []Knob{k}}).ValidateStrict(); err == nil {
			t.Fatalf("strict missing field accepted: %+v", k)
		}
	}
	dup := Registry{Knobs: []Knob{base, base}}
	if err := dup.Validate(); err == nil {
		t.Fatal("duplicate accepted")
	}
	other := base
	other.Name = "y"
	if err := (Registry{Knobs: []Knob{base, other}}).Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestDeletableOnMatrix(t *testing.T) {
	k := Knob{Name: "x", Verdict: DeleteCandidate, Deadline: "2026-12-29"}
	if k.DeletableOn("2026-12-28") {
		t.Fatal("before deadline deletable")
	}
	if !k.DeletableOn("2026-12-29") || !k.DeletableOn("2026-12-30") {
		t.Fatal("on/after deadline not deletable")
	}
	for _, v := range []Verdict{KeepConfig, KeepTuning, RegisterFlag, Adjudicate} {
		k.Verdict = v
		if k.DeletableOn("2027-01-01") {
			t.Fatalf("%s deletable", v)
		}
	}
}

func TestCountsExact(t *testing.T) {
	c := reg().Counts()
	if len(c) != 2 || c[DeleteCandidate] != 4 || c[KeepConfig] != 1 {
		t.Fatalf("counts=%v", c)
	}
	if got := (Registry{}).Counts(); len(got) != 0 {
		t.Fatalf("empty counts=%v", got)
	}
}

func TestCleanupDueSortAndFilter(t *testing.T) {
	r := Registry{Knobs: []Knob{
		{Name: "z", Verdict: DeleteCandidate, Owner: "o", Exit: "e", Deadline: "2026-12-29"},
		{Name: "y", Verdict: DeleteCandidate, Owner: "o", Exit: "e", Deadline: "2026-12-29"},
		{Name: "w", Verdict: DeleteCandidate, Owner: "o", Exit: "e", Deadline: "2026-12-30"},
		{Name: "v", Verdict: Adjudicate, Owner: "o", Exit: "e", Deadline: "2026-01-01"},
	}}
	due := r.CleanupDue("2026-12-29")
	if len(due) != 2 || due[0].Name != "y" || due[1].Name != "z" {
		t.Fatalf("due=%v", due)
	}
	due = r.CleanupDue("2026-12-30")
	if len(due) != 3 || due[2].Name != "w" {
		t.Fatalf("due30=%v", due)
	}
	if got := r.CleanupDue("2026-12-28"); len(got) != 0 {
		t.Fatalf("early=%v", got)
	}
}
