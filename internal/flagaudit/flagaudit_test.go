package flagaudit

import "testing"

// S1: every knob must carry owner+exit+deadline; missing any = invalid.
func TestValidateRequiresOwnerExitDeadline(t *testing.T) {
	r := Registry{Knobs: []Knob{{Name: "INTAKE_SHADOW", Verdict: DeleteCandidate, Deadline: "2027-01-03"}}}
	if err := r.Validate(); err == nil {
		t.Fatal("missing owner/exit must fail")
	}
	r.Knobs[0].Owner = "flag-owner"
	r.Knobs[0].Exit = "promote-or-delete at gate"
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
}

// S2: delete_now is gated: shadow candidates not deletable before gate date.
func TestDeleteNowGate(t *testing.T) {
	k := Knob{Name: "INTAKE_SHADOW", Verdict: DeleteCandidate, Deadline: "2027-01-03", Owner: "o", Exit: "e"}
	if k.DeletableOn("2026-12-28") {
		t.Fatal("before gate must not delete")
	}
	if !k.DeletableOn("2027-01-03") {
		t.Fatal("at gate deletable")
	}
	keep := Knob{Name: "X_PATH", Verdict: KeepConfig, Deadline: "2027-01-03", Owner: "o", Exit: "e"}
	if keep.DeletableOn("2027-06-01") {
		t.Fatal("keep-config never deletable via gate")
	}
}

// S3: duplicate names invalid; counts by verdict.
func TestDupAndCounts(t *testing.T) {
	r := Registry{Knobs: []Knob{
		{Name: "A", Verdict: KeepConfig, Owner: "o", Exit: "e", Deadline: "2027-01-10"},
		{Name: "A", Verdict: KeepConfig, Owner: "o", Exit: "e", Deadline: "2027-01-10"},
	}}
	if err := r.Validate(); err == nil {
		t.Fatal("dup must fail")
	}
	r.Knobs[1].Name = "B"
	r.Knobs[1].Verdict = Adjudicate
	if c := r.Counts(); c[KeepConfig] != 1 || c[Adjudicate] != 1 {
		t.Fatalf("counts %v", c)
	}
}

// S4 (mutation hardening): each required field independently enforced.
func TestValidateEachFieldRequired(t *testing.T) {
	full := Knob{Name: "X", Verdict: KeepConfig, Owner: "o", Exit: "e", Deadline: "2027-01-10"}
	for _, mutate := range []func(*Knob){
		func(k *Knob) { k.Name = "" },
		func(k *Knob) { k.Owner = "" },
		func(k *Knob) { k.Exit = "" },
		func(k *Knob) { k.Deadline = "" },
	} {
		k := full
		mutate(&k)
		if err := (Registry{Knobs: []Knob{k}}).Validate(); err == nil {
			t.Fatalf("missing field must fail: %+v", k)
		}
	}
	if c := (Registry{}).Counts(); len(c) != 0 {
		t.Fatal("empty registry counts empty", c)
	}
	reg := Knob{Name: "M", Verdict: RegisterFlag, Owner: "o", Exit: "e", Deadline: "2027-01-10"}
	if reg.DeletableOn("2027-06-01") {
		t.Fatal("register-flag never deletable via shadow gate")
	}
}
