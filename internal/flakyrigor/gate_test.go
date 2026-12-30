package flakyrigor

import "testing"

// S1 happy + S2 boundary count<3 + S3 error bad token + S5 regression:
// unknown never judged, flaky never stable.
func TestParseVerdict(t *testing.T) {
	cases := []struct {
		in   string
		want string
		rc   int
	}{
		{"pass,pass,pass", "stable-pass", 0},
		{"pass,fail,pass", "flaky", 1},
		{"fail,fail,fail", "stable-fail", 1},
		{"pass,pass", "unknown", 2},
		{"", "unknown", 2},
		{"pass,bogus,pass", "unknown", 2},
		{"pass, fail, pass, pass", "flaky", 1},
	}
	for _, c := range cases {
		got, rc := ParseVerdict(c.in)
		if got != c.want || rc != c.rc {
			t.Fatalf("ParseVerdict(%q)=%s,%d want %s,%d", c.in, got, rc, c.want, c.rc)
		}
	}
}
