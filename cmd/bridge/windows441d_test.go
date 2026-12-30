package main

import (
	"bytes"
	"strings"
	"testing"
)

// S4 wiring: production caller `bridge windows441d` delegates to
// internal/windows441d.RunCLI with rc passthrough (0 ok / 1 invalid /
// 2 usage), so the package has a live caller and survives deadpkgguard.
func TestWindows441dRun(t *testing.T) {
	cases := []struct {
		name string
		args []string
		rc   int
		want string
	}{
		{"happy gates", []string{"gates"}, 0, "G1"},
		{"happy capability windows", []string{"capability", "--os", "windows"}, 0, `"supported": true`},
		{"boundary capability unsupported", []string{"capability", "--os", "plan9"}, 1, `"supported": false`},
		{"error no args", nil, 2, "usage: windows441d"},
		{"error unknown command", []string{"bogus"}, 2, "unknown command"},
		{"error capability missing os", []string{"capability"}, 2, "usage: windows441d capability"},
	}
	for _, c := range cases {
		var buf bytes.Buffer
		if rc := windows441dRun(c.args, &buf); rc != c.rc {
			t.Errorf("%s: rc=%d want %d out=%s", c.name, rc, c.rc, buf.String())
		}
		if !strings.Contains(buf.String(), c.want) {
			t.Errorf("%s: out=%q want contains %q", c.name, buf.String(), c.want)
		}
	}
}
