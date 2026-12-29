package sandboxgate

import "testing"

func TestCheck(t *testing.T) {
	cases := []struct{src string; decl, req []string; ok bool; want string}{
		{"same-source", []string{"net"}, []string{"net"}, false, "ALLOW"},
		{"other", []string{"net"}, []string{"net"}, false, "DENY_SOURCE"},
		{"", nil, nil, false, "DENY_SOURCE"},
		{"same-source", []string{"net"}, []string{"net", "fs"}, false, "REASK_ESCALATION:fs"},
		{"same-source", []string{"net"}, []string{"net", "fs"}, true, "ALLOW"},
	}
	for _, c := range cases {
		if got := Check(c.src, c.decl, c.req, c.ok); got != c.want {
			t.Errorf("Check(%q)=%s want %s", c.src, got, c.want)
		}
	}
}
