package sandboxgate

import "testing"

// S1 happy / S2 boundary / S3 error / S5 regression: frozen scenarios.
func TestCheck(t *testing.T) {
	cases := []struct {
		src      string
		decl     []string
		req      []string
		approved bool
		want     string
	}{
		{"same-source", []string{"net"}, []string{"net"}, false, "ALLOW"},
		{"same-source", nil, nil, false, "ALLOW"},
		{"same-source", []string{"net", "fs"}, []string{"fs", "net"}, false, "ALLOW"},
		{"other", []string{"net"}, []string{"net"}, false, "DENY_SOURCE"},
		{"", nil, nil, false, "DENY_SOURCE"},
		{"Same-Source", nil, nil, false, "DENY_SOURCE"},
		{"same-source", []string{"net"}, []string{"net", "fs"}, false, "REASK_ESCALATION:fs"},
		{"same-source", nil, []string{"fs"}, false, "REASK_ESCALATION:fs"},
		{"same-source", []string{"net"}, []string{"fs", "gpu"}, false, "REASK_ESCALATION:fs"},
		{"same-source", []string{"net"}, []string{"net", "fs"}, true, "ALLOW"},
		{"other", nil, []string{"fs"}, true, "DENY_SOURCE"},
	}
	for _, c := range cases {
		if got := Check(c.src, c.decl, c.req, c.approved); got != c.want {
			t.Errorf("Check(%q,%v,%v,%v)=%s want %s", c.src, c.decl, c.req, c.approved, got, c.want)
		}
	}
}
