package credbroker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuditWriteRedactsSecrets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	a, err := OpenAuditLog(path)
	if err != nil {
		t.Fatalf("OpenAuditLog: %v", err)
	}
	secret := "Zx9-placeholder-upstream-secret"
	a.AddSecret(secret)

	err = a.Write(Event{
		Actor: "lane", Event: "use.git", Entry: "git/test", TokenID: "abc123abc123",
		Trace: "tr-1", Op: OpPush, Scope: "refs/heads/fix/x", Decision: "allow", Result: "ok",
		GrantType: "merge", TargetRef: "refs/heads/beta",
		Detail: "secret=" + secret + " token=" + testToken +
			" url=https://user:pw@example.com/x repo=acme/demo",
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	s := string(raw)
	for _, banned := range []string{secret, testToken, "user:pw@", "password="} {
		if strings.Contains(s, banned) {
			t.Fatalf("audit contains %q:\n%s", banned, s)
		}
	}
	if !strings.Contains(s, `"token_id":"abc123abc123"`) {
		t.Fatalf("audit lost the token id:\n%s", s)
	}
	if !strings.Contains(s, `"grant_type":"merge"`) || !strings.Contains(s, `"target_ref":"refs/heads/beta"`) {
		t.Fatalf("audit lost the grant coordinate:\n%s", s)
	}
	if !strings.Contains(s, "[redacted]") {
		t.Fatalf("audit has no redaction marker:\n%s", s)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat audit: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("audit mode = %o, want 600", fi.Mode().Perm())
	}
}

func TestAuditSanitizePatterns(t *testing.T) {
	cases := []string{
		"ghp_0123456789abcdefghijklmnopqrstuvwx",
		"github_pat_11ABCDEFG0123456789_abcdefghijklmnop",
		"sk-abcdefghijklmnopqrstuv",
		"cnb_0123456789abcdef0123456789abcdef",
		"https://x-access-token:deadbeef@github.com/o/r",
	}
	for _, c := range cases {
		if got := Sanitize("prefix " + c + " suffix"); strings.Contains(got, c) {
			t.Fatalf("Sanitize left %q in %q", c, got)
		}
	}
	if got := Sanitize("cnb_0123456789abcdef0123456789abcdef"); got != "cnb_[redacted]" {
		t.Fatalf("CNB token prefix not preserved: %q", got)
	}
	if got := Sanitize("plain detail repo=acme/demo ref=refs/heads/fix/x"); got != "plain detail repo=acme/demo ref=refs/heads/fix/x" {
		t.Fatalf("Sanitize mangled a clean string: %q", got)
	}
}

func TestAuditOpenRefusesDirectory(t *testing.T) {
	if _, err := OpenAuditLog(t.TempDir()); err == nil {
		t.Fatal("expected an error when the audit path is a directory")
	}
}
