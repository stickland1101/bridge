package main

import "testing"

// S4 wiring: production caller decides via sandboxgate.Check.
func TestSandboxgateDecide(t *testing.T) {
	cases := []struct {
		in   sandboxgateInput
		want string
		rc   int
	}{
		{sandboxgateInput{HarnessSrc: "same-source", Declared: []string{"net"}, Requested: []string{"net"}}, "ALLOW", 0},
		{sandboxgateInput{HarnessSrc: "vendored", Declared: []string{"net"}, Requested: []string{"net"}}, "DENY_SOURCE", 1},
		{sandboxgateInput{HarnessSrc: "same-source", Declared: []string{"net"}, Requested: []string{"fs"}}, "REASK_ESCALATION:fs", 2},
		{sandboxgateInput{HarnessSrc: "same-source", Declared: []string{"net"}, Requested: []string{"fs"}, Approved: true}, "ALLOW", 0},
	}
	for _, c := range cases {
		got, rc := sandboxgateDecide(c.in)
		if got != c.want || rc != c.rc {
			t.Errorf("sandboxgateDecide(%+v)=(%s,%d) want (%s,%d)", c.in, got, rc, c.want, c.rc)
		}
	}
}
