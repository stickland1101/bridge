package brokertiering

import "testing"

func p(v int64) *int64 { return &v }

// Mirrors frozen test_broker_tiering.py 8/8 (then_hash 42661d6c...).
func TestTierBoundaries(t *testing.T) {
	cases := []struct {
		in   *int64
		want string
	}{{p(0), "ok"}, {p(999_999), "ok"}, {p(1_000_000), "warn"}, {p(9_999_999), "warn"},
		{p(10_000_000), "block"}, {nil, "unknown"}, {p(-1), "unknown"}}
	for _, c := range cases {
		if got := Tier(c.in); got != c.want {
			t.Errorf("Tier(%v)=%s want %s", c.in, got, c.want)
		}
	}
}

func TestAssess(t *testing.T) {
	if r := Assess(p(50_000_000), p(500_000), true, true, "approved", true); r.Action != "allow" || !r.Green || r.Stage != "S3" || r.Tier != "ok" || len(r.BlockedBy) != 0 {
		t.Errorf("all-green: %+v", r)
	}
	if r := Assess(p(50_000_000), p(5_000_000), true, true, "approved", true); r.Action != "stop_multiply" {
		t.Errorf("warn action: %+v", r)
	}
	if r := Assess(p(50_000_000), p(50_000_000), true, true, "approved", true); r.Action != "stop_nonessential_alert" {
		t.Errorf("block action: %+v", r)
	}
	if r := Assess(p(50_000_000), nil, true, true, "approved", true); r.Action != "unknown" || r.Green {
		t.Errorf("unknown must not pass: %+v", r)
	}
	if Assess(nil, p(0), true, true, "approved", true).Green {
		t.Error("missing S0 baseline must not be green")
	}
	if Assess(p(500_000), p(500_000), true, true, "approved", true).Green {
		t.Error("no reduction vs S0 must not be green")
	}
	r := Assess(p(50_000_000), p(500_000), true, true, "pending", false)
	if r.Green || r.Stage != "S2" {
		t.Errorf("S3 pending: %+v", r)
	}
	found := false
	for _, b := range r.BlockedBy {
		found = found || b == "S3-awaiting-decision"
	}
	if !found {
		t.Errorf("S3 pending blocked_by: %+v", r)
	}
}
