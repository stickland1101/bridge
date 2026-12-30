package main

import (
	"bytes"
	"strings"
	"testing"
)

// S1 happy / S4 wiring: CLI is the production caller of internal/flakyrigor.
func TestRunVerdictCount3(t *testing.T) {
	cases := []struct {
		args string
		want string
		rc   int
	}{
		{"pass,pass,pass", "stable-pass", 0},
		{"pass,fail,pass", "flaky", 1},
		{"fail,fail,fail", "stable-fail", 1},
		{"pass,pass", "unknown", 2}, // S2 boundary: count<3 never judged
		{"pass,bogus,pass", "unknown", 2},
	}
	for _, c := range cases {
		var out bytes.Buffer
		rc := run([]string{"verdict", c.args}, strings.NewReader(""), &out)
		if rc != c.rc || strings.TrimSpace(out.String()) != c.want {
			t.Fatalf("verdict %s = rc%d %q want rc%d %s", c.args, rc, out.String(), c.rc, c.want)
		}
	}
}

func TestRunShuffleSeeded(t *testing.T) {
	var a, b bytes.Buffer
	if rc := run([]string{"shuffle", "-n", "10", "-seed", "42"}, strings.NewReader(""), &a); rc != 0 {
		t.Fatalf("shuffle rc=%d out=%q", rc, a.String())
	}
	if rc := run([]string{"shuffle", "-n", "10", "-seed", "42"}, strings.NewReader(""), &b); rc != 0 {
		t.Fatalf("shuffle2 rc=%d", rc)
	}
	if a.String() != b.String() {
		t.Fatalf("seed not reproducible: %q vs %q", a.String(), b.String())
	}
	seen := map[string]bool{}
	for _, f := range strings.Fields(a.String()) {
		seen[f] = true
	}
	if len(seen) != 10 {
		t.Fatalf("not permutation: %q", a.String())
	}
	// S2 boundary: n=0 empty, n<0 rejected.
	var out bytes.Buffer
	if rc := run([]string{"shuffle", "-n", "0", "-seed", "1"}, strings.NewReader(""), &out); rc != 0 || strings.TrimSpace(out.String()) != "" {
		t.Fatalf("shuffle n=0 rc=%d out=%q", rc, out.String())
	}
	if rc := run([]string{"shuffle", "-n", "-1"}, strings.NewReader(""), &out); rc != 2 {
		t.Fatalf("shuffle n=-1 rc=%d want 2", rc)
	}
}

func TestRunSleepLint(t *testing.T) {
	var out bytes.Buffer
	rc := run([]string{"sleep-lint"}, strings.NewReader("time.Sleep(time.Second)\n"), &out)
	if rc != 1 || strings.TrimSpace(out.String()) != "sleep-lint=hit" {
		t.Fatalf("sleep-lint hit rc=%d out=%q", rc, out.String())
	}
	out.Reset()
	rc = run([]string{"sleep-lint"}, strings.NewReader("<-time.After(time.Second)\n"), &out)
	if rc != 0 || strings.TrimSpace(out.String()) != "sleep-lint=clean" {
		t.Fatalf("sleep-lint clean rc=%d out=%q", rc, out.String())
	}
}

// S3 error + quarantine bounded 14d.
func TestRunQuarantineBounded(t *testing.T) {
	cases := []struct {
		since, now, want string
		rc               int
	}{
		{"2026-12-01T00:00:00Z", "2026-12-14T00:00:00Z", "quarantine=active", 0},
		{"2026-12-01T00:00:00Z", "2026-12-16T00:00:00Z", "quarantine=expired", 1},
		{"bogus", "2026-12-16T00:00:00Z", "quarantine=unknown", 2},
	}
	for _, c := range cases {
		var out bytes.Buffer
		rc := run([]string{"quarantine", "-since", c.since, "-now", c.now}, strings.NewReader(""), &out)
		if rc != c.rc || strings.TrimSpace(out.String()) != c.want {
			t.Fatalf("quarantine %s..%s rc=%d out=%q want rc%d %s", c.since, c.now, rc, out.String(), c.rc, c.want)
		}
	}
}

// S5 regression: unknown subcommand is usage error, never silent pass.
func TestRunUsage(t *testing.T) {
	var out bytes.Buffer
	if rc := run([]string{"nope"}, strings.NewReader(""), &out); rc != 2 {
		t.Fatalf("usage rc=%d want 2", rc)
	}
	if rc := run(nil, strings.NewReader(""), &out); rc != 2 {
		t.Fatalf("empty rc=%d want 2", rc)
	}
}
