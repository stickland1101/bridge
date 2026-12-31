package redkind

import (
	"bytes"
	"strings"
	"testing"
)

// S4 wiring: CLI caller reads test output on stdin, prints one redkind line.
// Exit codes: 0=freezable assertion, 1=classified not freezable, 2=unknown.
func TestRunCLI(t *testing.T) {
	cases := []struct {
		name string
		args []string
		in   string
		code int
		want string
	}{
		{"S1 assertion freezable", []string{"-rc", "1"}, "--- FAIL: TestGate expected 1 got 0", 0, "redkind kind=assertion freezable=true"},
		{"S1 compile", []string{"-rc", "1"}, "x.go:3: undefined: Foo", 1, "redkind kind=compile freezable=false"},
		{"S1 env", []string{"-rc", "1"}, "dial tcp: connection refused", 1, "redkind kind=env freezable=false"},
		{"S2 empty rc137", []string{"-rc", "137"}, "", 2, "redkind kind=unknown freezable=false"},
		{"S3 bad flag", []string{"-rc", "abc"}, "x", 2, "redkind kind=unknown"},
		{"S5 green rc0", []string{"-rc", "0"}, "ok pkg", 1, "redkind kind=green freezable=false"},
	}
	for _, c := range cases {
		var out bytes.Buffer
		code := RunCLI(c.args, strings.NewReader(c.in), &out)
		if code != c.code || !strings.Contains(out.String(), c.want) {
			t.Errorf("%s: code=%d out=%q want code=%d contains %q", c.name, code, out.String(), c.code, c.want)
		}
	}
}
