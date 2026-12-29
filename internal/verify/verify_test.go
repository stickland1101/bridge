package verify

import "testing"

func TestVerifyAndShadow(t *testing.T) {
	r := NewRegistry()
	id1, d1 := r.Register("abc")
	id2, d2 := r.Register("abc")
	if id1 != id2 || d1 || !d2 {
		t.Fatalf("%s %s %v %v", id1, id2, d1, d2)
	}
	full := Evidence{RunSuccess: true, Manifest200: true, DigestMatch: true, L2: "l2", L3: "l3"}
	if Judge(full) != Deliverable {
		t.Fatal("deliverable")
	}
	miss := full
	miss.L3 = ""
	if Judge(miss) != Unverified {
		t.Fatal("missing unverified")
	}
	fail := full
	fail.ExplicitFail = true
	if Judge(fail) != Blocked {
		t.Fatal("blocked")
	}
	warn := full
	warn.Warn = true
	if Judge(warn) != Unverified {
		t.Fatal("warn downgrade")
	}
	var s Shadow
	for i := 0; i < 19; i++ {
		s.Record(false)
	}
	if s.Ready() {
		t.Fatal("19 not ready")
	}
	s.Record(false)
	if !s.Ready() {
		t.Fatal("20 fb0 ready")
	}
	s.Record(true)
	if s.Ready() {
		t.Fatal("false-block blocks")
	}
}
