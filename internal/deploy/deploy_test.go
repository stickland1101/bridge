package deploy

import (
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	p := Plan{SHA: "0b7538e038ce", Tag: "0b7538e", Digest: "sha256:" + strings.Repeat("a", 64), Rollback: "sha256:" + strings.Repeat("b", 64), TrafficGB: 2.5, DiskPct: 32}
	if err := Validate(p); err != nil {
		t.Fatal(err)
	}
	q := p
	q.Digest = "latest"
	if Validate(q) == nil {
		t.Fatal("digest pin")
	}
	q = p
	q.Tag = "sha-0b7538e"
	if Validate(q) == nil {
		t.Fatal("tag sha7")
	}
	q = p
	q.TrafficGB = 11
	if Validate(q) == nil {
		t.Fatal("traffic budget")
	}
	q = p
	q.DiskPct = 71
	if Validate(q) == nil {
		t.Fatal("disk budget")
	}
	q = p
	q.Rollback = ""
	if Validate(q) == nil {
		t.Fatal("rollback required")
	}
}
