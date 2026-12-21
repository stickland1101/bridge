package auditredact

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	fakeCBT = "cbt_0123456789abcdef0123456789abcdef"
	fakeCNB = "cnb_0123456789abcdef0123456789abcdef"
	fakePAT = "ghp_0123456789abcdefghijklmnopqrstuvwx"
)

func TestRedactArgvFlagAndShape(t *testing.T) {
	argv := []string{
		"git", "clone", "https://cnb.cool/acme/demo.git",
		"--token", fakeCNB, "--password=" + fakePAT,
		"https://user:pass@example.com/x",
		"refs/heads/fix/normal",
	}
	out, reasons, changed := RedactArgv(argv)
	if !changed {
		t.Fatal("expected changes")
	}
	s := strings.Join(out, " ")
	for _, banned := range []string{fakeCNB, fakePAT, "user:pass@"} {
		if strings.Contains(s, banned) {
			t.Fatalf("argv leaked %q: %s", banned, s)
		}
	}
	if !strings.Contains(s, "https://cnb.cool/acme/demo.git") {
		t.Fatalf("non-secret remote was lost: %s", s)
	}
	if !strings.Contains(s, "refs/heads/fix/normal") {
		t.Fatalf("non-secret ref was lost: %s", s)
	}
	if reasons[4] == "" || reasons[5] == "" {
		t.Fatalf("missing reasons: %v", reasons)
	}
}

func TestRedactJSONLinePreservesShapeAndFingerprintsOnly(t *testing.T) {
	line := []byte(`{"ts":"2026-12-16T00:00:00Z","argv":["tool","--token",` +
		`"` + fakeCBT + `","--password=` + fakePAT + `","repo=acme/demo"],` +
		`"detail":"Authorization: Bearer ` + fakeCNB + `"}` + "\n")
	c := newCollector()
	out := RedactLine(line, 7, c)
	s := string(out)
	for _, banned := range []string{fakeCBT, fakePAT, fakeCNB} {
		if strings.Contains(s, banned) {
			t.Fatalf("line leaked %q: %s", banned, s)
		}
	}
	var decoded map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out), &decoded); err != nil {
		t.Fatalf("redacted line is not JSON: %v (%s)", err, s)
	}
	if decoded["ts"] != "2026-12-16T00:00:00Z" {
		t.Fatalf("non-secret field changed: %#v", decoded["ts"])
	}
	c.finish()
	if len(c.report.Findings) != 3 {
		t.Fatalf("findings = %d, want 3: %+v", len(c.report.Findings), c.report.Findings)
	}
	for _, f := range c.report.Findings {
		if f.ValueSHA256 == "" || len(f.ValueSHA256) != 12 || f.Bytes == 0 || f.Count != 1 || f.FirstLine != 7 {
			t.Fatalf("bad finding: %+v", f)
		}
	}
	raw, _ := json.Marshal(c.report)
	for _, banned := range []string{fakeCBT, fakePAT, fakeCNB} {
		if strings.Contains(string(raw), banned) {
			t.Fatalf("report leaked %q: %s", banned, raw)
		}
	}
}

func TestScrubAggregatesRotationAndIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	line := []byte(`{"argv":["git","push","--token","` + fakeCNB + `","origin","refs/heads/fix/x"]}` + "\n")
	if err := os.WriteFile(path, append(append([]byte{}, line...), line...), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := ScrubFile(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Lines != 2 || rep.Redacted != 2 || len(rep.Findings) != 1 {
		t.Fatalf("report = %+v", rep)
	}
	f := rep.Findings[0]
	if f.Count != 2 || f.FirstLine != 1 || f.LastLine != 2 || f.Path != "$.argv[3]" {
		t.Fatalf("finding = %+v", f)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", fi.Mode().Perm())
	}
	raw, _ := os.ReadFile(path)
	if bytes.Contains(raw, []byte(fakeCNB)) {
		t.Fatal("scrubbed file still contains the value")
	}
	rep2, err := ScrubFile(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Redacted != 0 {
		t.Fatalf("second scrub was not idempotent: %+v", rep2)
	}
}

func TestMalformedLineIsScrubbedTextually(t *testing.T) {
	var out bytes.Buffer
	rep, err := Scrub(strings.NewReader("not json token="+fakeCBT+"\n"), &out, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Redacted == 0 || strings.Contains(out.String(), fakeCBT) {
		t.Fatalf("malformed line not scrubbed: %q", out.String())
	}
}
