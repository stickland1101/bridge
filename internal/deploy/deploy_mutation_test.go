package deploy

import (
	"strings"
	"testing"
)

func TestValidateMutationBoundaries(t *testing.T) {
	d := "sha256:" + strings.Repeat("a", 64)
	r := "sha256:" + strings.Repeat("b", 64)
	ok := Plan{SHA: "abcdef1234", Tag: "abcdef1", Digest: d, Rollback: r, TrafficGB: 10, DiskPct: 70}
	if err := Validate(ok); err != nil {
		t.Fatalf("boundary 10GB/70%% must pass: %v", err)
	}
	cases := []struct {
		mutate func(*Plan)
		msg    string
	}{
		{func(p *Plan) { p.TrafficGB = 10.0001 }, "traffic"},
		{func(p *Plan) { p.DiskPct = 70.0001 }, "disk"},
		{func(p *Plan) { p.SHA = "abcdef"; p.Tag = "abcdef" }, "tag"},
		{func(p *Plan) { p.Tag = "abcdef2" }, "tag"},
		{func(p *Plan) { p.Tag = "abcdef12" }, "tag"},
		{func(p *Plan) { p.Digest = "sha256:" + strings.Repeat("A", 64) }, "digest"},
		{func(p *Plan) { p.Digest = "sha256:" + strings.Repeat("a", 63) }, "digest"},
		{func(p *Plan) { p.Digest = "sha256:" + strings.Repeat("a", 65) }, "digest"},
		{func(p *Plan) { p.Rollback = "sha256:" + strings.Repeat("g", 64) }, "rollback"},
		{func(p *Plan) { p.SHA = ""; p.Tag = "" }, "tag"},
	}
	for i, tc := range cases {
		p := ok
		tc.mutate(&p)
		err := Validate(p)
		if err == nil || !strings.Contains(err.Error(), tc.msg) {
			t.Fatalf("case %d want %q error, got %v", i, tc.msg, err)
		}
	}
	p := ok
	p.SHA, p.Tag = "abcdef1", "abcdef1"
	if err := Validate(p); err != nil {
		t.Fatalf("sha len exactly 7 must pass: %v", err)
	}
	p = ok
	p.TrafficGB, p.DiskPct = 0, 0
	if err := Validate(p); err != nil {
		t.Fatalf("zero budgets must pass: %v", err)
	}
}
