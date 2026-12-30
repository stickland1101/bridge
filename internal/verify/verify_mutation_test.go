package verify

import "testing"

func TestJudgeMutationEachField(t *testing.T) {
	full := Evidence{RunSuccess: true, Manifest200: true, DigestMatch: true, L2: "l2", L3: "l3"}
	if Judge(full) != Deliverable {
		t.Fatal("full deliverable")
	}
	mutants := []func(*Evidence){
		func(e *Evidence) { e.RunSuccess = false },
		func(e *Evidence) { e.Manifest200 = false },
		func(e *Evidence) { e.DigestMatch = false },
		func(e *Evidence) { e.L2 = "" },
		func(e *Evidence) { e.L3 = "" },
		func(e *Evidence) { e.Warn = true },
	}
	for i, m := range mutants {
		e := full
		m(&e)
		if Judge(e) != Unverified {
			t.Fatalf("mutant %d must be unverified, got %s", i, Judge(e))
		}
	}
	e := full
	e.ExplicitFail, e.Warn = true, true
	if Judge(e) != Blocked {
		t.Fatal("explicit fail beats warn")
	}
	if Judge(Evidence{ExplicitFail: true}) != Blocked {
		t.Fatal("explicit fail alone blocked")
	}
	if Judge(Evidence{}) != Unverified {
		t.Fatal("empty evidence unverified")
	}
}

func TestRegistryAndShadowMutation(t *testing.T) {
	r := NewRegistry()
	idA, dupA := r.Register("a")
	idB, dupB := r.Register("b")
	if dupA || dupB || idA == idB || len(idA) != 64 {
		t.Fatalf("distinct: %s %s %v %v", idA, idB, dupA, dupB)
	}
	if id, dup := r.Register("a"); id != idA || !dup {
		t.Fatalf("dup a: %s %v", id, dup)
	}
	var s Shadow
	s.Record(true)
	if s.Samples != 1 || s.FalseBlock != 1 {
		t.Fatalf("record true exact: %+v", s)
	}
	s.Record(false)
	if s.Samples != 2 || s.FalseBlock != 1 {
		t.Fatalf("record false exact: %+v", s)
	}
	if (Shadow{Samples: 20, FalseBlock: 0}).Ready() != true {
		t.Fatal("20/0 ready")
	}
	if (Shadow{Samples: 19, FalseBlock: 0}).Ready() {
		t.Fatal("19/0 not ready")
	}
	if (Shadow{Samples: 20, FalseBlock: 1}).Ready() {
		t.Fatal("20/1 not ready")
	}
	if !(Shadow{Samples: 21, FalseBlock: 0}).Ready() {
		t.Fatal("21/0 ready")
	}
}
