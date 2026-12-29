package tasks

import "testing"

func TestAdvance(t *testing.T) {
	r := Row{ID: "a", State: Ready, Owner: "o", Deadline: "2026-12-30T00:00:00Z"}
	r2, err := Advance(r, "h1")
	if err != nil || r2.Round != 1 || r2.State != Running {
		t.Fatalf("%+v %v", r2, err)
	}
	r3, _ := Advance(r2, "h1")
	if r3.Round != 1 {
		t.Fatalf("carryover counted %+v", r3)
	}
	r4, _ := Advance(r3, "h2")
	r5, _ := Advance(r4, "h3")
	r6, _ := Advance(r5, "h4")
	if r6.State != Blocked {
		t.Fatalf("round>3 %+v", r6)
	}
	d := Row{ID: "b", State: Deliverable, Owner: "o", Deadline: "2026-12-30T00:00:00Z"}
	d2, _ := Advance(d, "hx")
	if d2.State != Deliverable {
		t.Fatalf("terminal revived %+v", d2)
	}
	if _, err := Advance(Row{ID: "c", State: Ready}, "h"); err == nil {
		t.Fatal("owner/deadline required")
	}
}
