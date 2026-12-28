package redkind

import "testing"

func TestClassify(t *testing.T) {
	cases := []struct {
		out  string
		rc   int
		kind string
		frz  bool
	}{
		{"--- FAIL: TestGate (0.00s)\n gate_test.go:12: expected 1 got 0", 1, "assertion", true},
		{"AssertionError: assert 2 == 3", 1, "assertion", true},
		{"RED rc=1 fails=['kinds-covered']", 1, "assertion", true},
		{"./x.go:3: undefined: Reconcile\nFAIL pkg [build failed]", 1, "compile", false},
		{"SyntaxError: invalid syntax", 1, "compile", false},
		{"error TS2304: Cannot find name 'foo'", 2, "compile", false},
		{"open /tmp/x: no such file or directory", 1, "env", false},
		{"ModuleNotFoundError: No module named 'yaml'", 1, "env", false},
		{"dial tcp 127.0.0.1:8790: connection refused", 1, "env", false},
		{"ok pkg 0.12s", 0, "green", false},
		{"something odd happened", 1, "unknown", false},
		{"", 137, "unknown", false},
	}
	for _, c := range cases {
		r := Classify(c.out, c.rc)
		if r.Kind != c.kind || r.Freezable != c.frz {
			t.Errorf("Classify(%q,%d)=%+v want %s/%v", c.out, c.rc, r, c.kind, c.frz)
		}
	}
}
