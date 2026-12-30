package deployptr

import "testing"

func ok() Candidate { return Candidate{SHA: "abc", Digest: "sha256:deadbeef", CIOk: true, TrafficOK: true, DiskOK: true} }

func TestFlip(t *testing.T) {
	cur := Pointer{SHA: "old", Digest: "sha256:00", Train: "A"}
	p, r := Flip(cur, ok())
	if r != "flipped" || p.SHA != "abc" || p.Train != "B" || p.Digest != "sha256:deadbeef" {
		t.Fatalf("%+v %s", p, r)
	}
	p2, _ := Flip(p, Candidate{SHA: "def", Digest: "sha256:11", CIOk: true, TrafficOK: true, DiskOK: true})
	if p2.Train != "A" {
		t.Fatalf("train %s", p2.Train)
	}
	// unknown train starts A
	p3, _ := Flip(Pointer{}, ok())
	if p3.Train != "A" {
		t.Fatalf("train %s", p3.Train)
	}
}
func TestFlipGates(t *testing.T) {
	cur := Pointer{SHA: "old", Digest: "sha256:00", Train: "B"}
	cases := []struct {
		mut  func(*Candidate)
		want string
	}{
		{func(c *Candidate) { c.SHA = "" }, "missing_sha"},
		{func(c *Candidate) { c.Digest = "" }, "missing_digest_pin"},
		{func(c *Candidate) { c.Digest = "sha256:" }, "missing_digest_pin"},
		{func(c *Candidate) { c.Digest = "latest" }, "missing_digest_pin"},
		{func(c *Candidate) { c.CIOk = false }, "ci_not_ok"},
		{func(c *Candidate) { c.TrafficOK = false }, "traffic_budget"},
		{func(c *Candidate) { c.DiskOK = false }, "disk_budget"},
		{func(c *Candidate) { c.SHA = "old"; c.Digest = "sha256:00" }, "noop_same_pointer"},
	}
	for _, tc := range cases {
		c := ok()
		tc.mut(&c)
		p, r := Flip(cur, c)
		if r != tc.want || p != cur {
			t.Fatalf("want %s got %s %+v", tc.want, r, p)
		}
	}
	// same SHA different digest flips
	c := ok(); c.SHA = "old"
	if _, r := Flip(cur, c); r != "flipped" { t.Fatal(r) }
	c = ok(); c.Digest = "sha256:00"
	if _, r := Flip(cur, c); r != "flipped" { t.Fatal(r) }
}
func TestNextTrain(t *testing.T) {
	if NextTrain("A") != "B" || NextTrain("B") != "A" || NextTrain("") != "A" || NextTrain("X") != "A" {
		t.Fatal("train")
	}
}
func TestRollback(t *testing.T) {
	cur := Pointer{SHA: "new", Digest: "sha256:11", Train: "B"}
	prev := Pointer{SHA: "old", Digest: "sha256:00", Train: "A"}
	p, r := Rollback(cur, prev)
	if r != "rolled_back" || p != prev { t.Fatalf("%+v %s", p, r) }
	for _, bad := range []Pointer{{}, {SHA: "old"}, {SHA: "old", Digest: "sha256:"}, {SHA: "new", Digest: "sha256:00"}} {
		p, r := Rollback(cur, bad)
		if p != cur || r == "rolled_back" { t.Fatalf("%+v %s", p, r) }
	}
	if _, r := Rollback(cur, Pointer{SHA: "new", Digest: "sha256:99"}); r != "noop_same_pointer" { t.Fatal(r) }
}

func TestMutationKillers(t *testing.T) {
	cur := Pointer{SHA: "old", Digest: "sha256:00", Train: "B"}
	// 1-char digest is exactly at valid boundary (len == prefix+1)
	c := ok(); c.Digest = "sha256:a"
	if p, r := Flip(cur, c); r != "flipped" || p.Digest != "sha256:a" || p.Train != "A" { t.Fatalf("%+v %s", p, r) }
	// prefix must be at start, exact case, with colon
	for _, d := range []string{"xsha256:abc", "SHA256:abc", "sha256abc", "sha256", " sha256:abc"} {
		c = ok(); c.Digest = d
		if p, r := Flip(cur, c); r != "missing_digest_pin" || p != cur { t.Fatalf("%q %+v %s", d, p, r) }
	}
	// gate priority: earlier gate wins when several bad
	c = Candidate{}
	if _, r := Flip(cur, c); r != "missing_sha" { t.Fatal(r) }
	c = Candidate{SHA: "x"}
	if _, r := Flip(cur, c); r != "missing_digest_pin" { t.Fatal(r) }
	c = Candidate{SHA: "x", Digest: "sha256:a"}
	if _, r := Flip(cur, c); r != "ci_not_ok" { t.Fatal(r) }
	c.CIOk = true
	if _, r := Flip(cur, c); r != "traffic_budget" { t.Fatal(r) }
	c.TrafficOK = true
	if _, r := Flip(cur, c); r != "disk_budget" { t.Fatal(r) }
	c.DiskOK = true
	if _, r := Flip(cur, c); r != "flipped" { t.Fatal(r) }
	// unknown train -> A, whitespace SHA is non-empty
	c = ok(); c.SHA = " "
	if p, r := Flip(Pointer{Train: "X"}, c); r != "flipped" || p.Train != "A" || p.SHA != " " { t.Fatalf("%+v %s", p, r) }
	// rollback: empty SHA with valid digest, invalid prefix, 1-char digest valid
	if p, r := Rollback(cur, Pointer{Digest: "sha256:a"}); r != "prev_not_pinned" || p != cur { t.Fatalf("%+v %s", p, r) }
	if p, r := Rollback(cur, Pointer{SHA: "prev", Digest: "latest"}); r != "prev_not_pinned" || p != cur { t.Fatalf("%+v %s", p, r) }
	prev := Pointer{SHA: "prev", Digest: "sha256:a", Train: "A"}
	if p, r := Rollback(cur, prev); r != "rolled_back" || p != prev { t.Fatalf("%+v %s", p, r) }
	if p, r := Rollback(Pointer{}, prev); r != "rolled_back" || p != prev { t.Fatalf("%+v %s", p, r) }
	// rollback priority: unpinned beats noop; same SHA+digest noop
	if _, r := Rollback(cur, Pointer{SHA: "old", Digest: ""}); r != "prev_not_pinned" { t.Fatal(r) }
	if _, r := Rollback(cur, cur); r != "noop_same_pointer" { t.Fatal(r) }
	if NextTrain("a") != "A" || NextTrain("AB") != "A" { t.Fatal("train exact") }
}
