package tasks

import "testing"

func TestAdvanceMutationBoundaries(t *testing.T) {
	dl := "2026-12-30T00:00:00Z"
	if _, err := Advance(Row{State: Ready, Deadline: dl}, "h"); err == nil || err.Error() != "owner required" {
		t.Fatalf("owner err: %v", err)
	}
	if _, err := Advance(Row{State: Ready, Owner: "o", Deadline: "2026-12-30"}, "h"); err == nil || err.Error() != "deadline RFC3339 required" {
		t.Fatalf("deadline err: %v", err)
	}
	for _, s := range []State{Deliverable, Blocked, Unverified} {
		r := Row{State: s, Owner: "o", Deadline: dl, Round: 2, Handles: []string{"h1"}}
		out, err := Advance(r, "h2")
		if err != nil || out.State != s || out.Round != 2 || len(out.Handles) != 1 {
			t.Fatalf("terminal %s must not advance: %+v %v", s, out, err)
		}
	}
	r := Row{State: Ready, Owner: "o", Deadline: dl}
	out, err := Advance(r, "")
	if err != nil || out.Round != 0 || out.State != Ready || len(out.Handles) != 0 {
		t.Fatalf("empty handle no-op: %+v %v", out, err)
	}
	// Round exactly 3 stays Running, 4 blocks.
	cur := r
	for i, h := range []string{"h1", "h2", "h3"} {
		cur, err = Advance(cur, h)
		if err != nil || cur.Round != i+1 || cur.State != Running {
			t.Fatalf("round %d: %+v %v", i+1, cur, err)
		}
	}
	if len(cur.Handles) != 3 || cur.Handles[2] != "h3" {
		t.Fatalf("handles: %+v", cur.Handles)
	}
	cur, _ = Advance(cur, "h4")
	if cur.Round != 4 || cur.State != Blocked {
		t.Fatalf("round 4 blocked: %+v", cur)
	}
	// Returned handles must be a copy.
	src := Row{State: Ready, Owner: "o", Deadline: dl, Handles: []string{"h1"}}
	dst, _ := Advance(src, "h2")
	dst.Handles[0] = "mutated"
	if src.Handles[0] != "h1" {
		t.Fatal("handles slice must be copied")
	}
	// Duplicate handle does not count even mid-run.
	dup, _ := Advance(src, "h1")
	if dup.Round != 0 || len(dup.Handles) != 1 {
		t.Fatalf("dup handle: %+v", dup)
	}
}
