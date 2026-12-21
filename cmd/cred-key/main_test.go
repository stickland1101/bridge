package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// buildCLI builds the real binary once per test binary run: the argv/stdin
// guarantees are only meaningful if the shipped binary enforces them.
func buildCLI(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not in PATH; skipping CLI integration test")
	}
	bin := filepath.Join(t.TempDir(), "cred-key")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

type cliEnv struct {
	t       *testing.T
	bin     string
	dir     string
	store   string
	keyFile string
}

func newCLIEnv(t *testing.T) *cliEnv {
	t.Helper()
	bin := buildCLI(t)
	dir := t.TempDir()
	e := &cliEnv{t: t, bin: bin, dir: dir,
		store: filepath.Join(dir, "state"), keyFile: filepath.Join(dir, "master.key")}
	if err := os.MkdirAll(e.store, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := e.run(nil, "init-key", "-key-file", e.keyFile); err != nil {
		t.Fatalf("init-key: %v\n%s", err, out)
	}
	fi, err := os.Stat(e.keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("master key mode = %04o", fi.Mode().Perm())
	}
	return e
}

func (e *cliEnv) run(stdin []byte, args ...string) (string, error) {
	e.t.Helper()
	cmd := exec.Command(e.bin, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (e *cliEnv) importArgs(name, kind string, extra ...string) []string {
	args := []string{"import", "-store", e.store, "-key-file", e.keyFile, "-name", name, "-kind", kind}
	return append(args, extra...)
}

func TestCLIImportListRotateDelete(t *testing.T) {
	e := newCLIEnv(t)
	const secret = "ghs_cli_fake_0123456789abcdefghij"

	// A value is refused as an argv flag: there is no -secret flag at all.
	if out, err := e.run(nil, append(e.importArgs("git/github", "git"), "-secret", secret)...); err == nil {
		t.Fatalf("-secret was accepted as a flag: %s", out)
	}

	// stdin import.
	out, err := e.run([]byte(secret+"\n"), e.importArgs("git/github", "git",
		"-username", "x-access-token", "-upstream", "https://github.com",
		"-ops", "fetch,push", "-repos", "acme/demo", "-refs", "refs/heads/fix/*")...)
	if err != nil {
		t.Fatalf("import: %v\n%s", err, out)
	}
	if strings.Contains(out, secret) {
		t.Fatal("import printed the value")
	}
	var entry struct {
		Name    string `json:"name"`
		Version int    `json:"version"`
	}
	if err := json.Unmarshal([]byte(out), &entry); err != nil {
		t.Fatalf("import output is not JSON: %s", out)
	}
	if entry.Name != "git/github" || entry.Version != 1 {
		t.Fatalf("entry = %+v", entry)
	}

	// The store on disk has no plaintext and is 0600.
	raw, err := os.ReadFile(filepath.Join(e.store, "keys.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(secret)) {
		t.Fatal("keys.json contains the plaintext value")
	}
	audit, _ := os.ReadFile(filepath.Join(e.store, "audit.jsonl"))
	if bytes.Contains(audit, []byte(secret)) {
		t.Fatal("audit.jsonl contains the plaintext value")
	}

	// list: metadata only.
	out, err = e.run(nil, "list", "-store", e.store, "-key-file", e.keyFile)
	if err != nil {
		t.Fatalf("list: %v\n%s", err, out)
	}
	if !strings.Contains(out, "git/github") || strings.Contains(out, secret) {
		t.Fatalf("list output = %q", out)
	}

	// show: metadata only, and it never contains a secret field.
	out, err = e.run(nil, "show", "-store", e.store, "-key-file", e.keyFile, "-name", "git/github")
	if err != nil {
		t.Fatalf("show: %v\n%s", err, out)
	}
	if strings.Contains(out, secret) || strings.Contains(out, `"secret"`) {
		t.Fatalf("show output leaks: %q", out)
	}

	// duplicate without update
	if out, err := e.run([]byte(secret+"\n"), e.importArgs("git/github", "git")...); err == nil {
		t.Fatalf("duplicate import succeeded: %s", out)
	}

	// update bumps the version
	out, err = e.run([]byte(secret+"v2\n"), e.importArgs("git/github", "git", "-ops", "fetch", "-repos", "acme/demo")...)
	if err == nil {
		t.Fatalf("duplicate import succeeded: %s", out)
	}
	out, err = e.run([]byte(secret+"v2\n"), append([]string{"update", "-store", e.store, "-key-file", e.keyFile, "-name", "git/github", "-kind", "git", "-ops", "fetch", "-repos", "acme/demo"}, "-expires", "90d")...)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, out)
	}
	out, err = e.run([]byte(secret+"v3\n"), append(e.importArgs("git/github", "git", "-ops", "fetch", "-repos", "acme/demo"), "-name2")...)
	if err == nil {
		t.Fatalf("unknown flag accepted: %s", out)
	}

	// rotate
	out, err = e.run([]byte("ghs_cli_rotated_0123456789abcdef\n"), "rotate", "-store", e.store, "-key-file", e.keyFile, "-name", "git/github")
	if err != nil {
		t.Fatalf("rotate: %v\n%s", err, out)
	}
	if strings.Contains(out, "ghs_cli_rotated") {
		t.Fatal("rotate printed the value")
	}
	raw, _ = os.ReadFile(filepath.Join(e.store, "keys.json"))
	if bytes.Contains(raw, []byte(secret)) {
		t.Fatal("pre-rotation value still in keys.json")
	}

	// delete, then a second delete fails
	if out, err := e.run(nil, "delete", "-store", e.store, "-key-file", e.keyFile, "-name", "git/github"); err != nil {
		t.Fatalf("delete: %v\n%s", err, out)
	}
	if out, err := e.run(nil, "delete", "-store", e.store, "-key-file", e.keyFile, "-name", "git/github"); err == nil {
		t.Fatalf("second delete succeeded: %s", out)
	}
}

func TestCLIStdinAndFileGuards(t *testing.T) {
	e := newCLIEnv(t)
	const secret = "sk-cli_fake_0123456789abcdefgh"

	// -in from a 0600 file works...
	inPath := filepath.Join(e.dir, "value.txt")
	if err := os.WriteFile(inPath, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := e.run(nil, e.importArgs("ai/openai", "ai", "-models", "gpt-4o*", "-in", inPath)...); err != nil {
		t.Fatalf("import -in: %v\n%s", err, out)
	}
	// ...but a group-readable file is refused.
	loose := filepath.Join(e.dir, "loose.txt")
	if err := os.WriteFile(loose, []byte(secret), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := e.run(nil, e.importArgs("ai/other", "ai", "-models", "gpt-4o*", "-in", loose)...); err == nil {
		t.Fatalf("0644 -in accepted: %s", out)
	}
	// Empty stdin is refused.
	if out, err := e.run([]byte("\n"), e.importArgs("api/x", "api", "-ops", "POST", "-hosts", "api.example.com/v1")...); err == nil {
		t.Fatalf("empty stdin accepted: %s", out)
	}
	// Multi-line stdin is refused.
	if out, err := e.run([]byte("a\nb\n"), e.importArgs("api/y", "api", "-ops", "POST", "-hosts", "api.example.com/v1")...); err == nil {
		t.Fatalf("multi-line stdin accepted: %s", out)
	}
	// A wrong master key is refused instead of silently re-keying.
	other := filepath.Join(e.dir, "other.key")
	if out, err := e.run(nil, "init-key", "-key-file", other); err != nil {
		t.Fatalf("init-key other: %v\n%s", err, out)
	}
	if out, err := e.run(nil, "list", "-store", e.store, "-key-file", other); err == nil {
		t.Fatalf("list with the wrong master key succeeded: %s", out)
	}
	// init-key never overwrites an existing key.
	if out, err := e.run(nil, "init-key", "-key-file", e.keyFile); err == nil {
		t.Fatalf("init-key overwrote an existing key: %s", out)
	}
}

func TestCLIMigrateStaged(t *testing.T) {
	e := newCLIEnv(t)
	const secret = "ghp_CLImigrate0123456789abcdefghij"
	stagedDir := filepath.Join(e.dir, "gitcred-stage")
	if err := os.MkdirAll(stagedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(stagedDir, ".git-credentials")
	line := "https://x-access-token:" + secret + "@github.com\n"
	if err := os.WriteFile(staged, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(e.dir, "home")
	_ = os.MkdirAll(home, 0o700)
	if err := os.WriteFile(filepath.Join(home, ".git-credentials"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	// Report-only first: the copy list is produced, nothing is deleted.
	out, err := e.run(nil, "migrate-staged", "-store", e.store, "-key-file", e.keyFile,
		"-staged", staged, "-name", "git/github", "-search-roots", e.dir)
	if err != nil {
		t.Fatalf("migrate report-only: %v\n%s", err, out)
	}
	if strings.Contains(out, secret) {
		t.Fatal("migrate printed the value")
	}
	if _, err := os.Lstat(staged); err != nil {
		t.Fatalf("report-only run deleted the staged file: %v", err)
	}

	// With a delete root, both copies go.
	out, err = e.run(nil, "migrate-staged", "-store", e.store, "-key-file", e.keyFile,
		"-staged", staged, "-name", "git/github2", "-search-roots", e.dir, "-delete-roots", e.dir)
	if err != nil {
		t.Fatalf("migrate delete: %v\n%s", err, out)
	}
	if _, err := os.Lstat(staged); !os.IsNotExist(err) {
		t.Fatalf("staged file survived: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(home, ".git-credentials")); !os.IsNotExist(err) {
		t.Fatalf("home copy survived: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(e.store, "keys.json"))
	if bytes.Contains(raw, []byte(secret)) {
		t.Fatal("keys.json contains the migrated plaintext")
	}
	// The migrated entry is listed.
	out, err = e.run(nil, "list", "-store", e.store, "-key-file", e.keyFile)
	if err != nil || !strings.Contains(out, "git/github2") {
		t.Fatalf("list after migrate = %q, %v", out, err)
	}
}
