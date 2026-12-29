package gitexec

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRunVersion(t *testing.T) {
	out, err := Run(context.Background(), "", nil, "", "--version")
	if err != nil || !strings.HasPrefix(out, "git version") {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestRunDirAndEnv(t *testing.T) {
	dir := t.TempDir()
	if _, err := Run(context.Background(), dir, nil, "", "init", "-q"); err != nil {
		t.Fatalf("init: %v", err)
	}
	out, err := Run(context.Background(), dir, []string{"GIT_CONFIG_NOSYSTEM=1"}, "",
		"rev-parse", "--is-inside-work-tree")
	if err != nil || out != "true" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestRunFailureKeepsOutput(t *testing.T) {
	out, err := Run(context.Background(), t.TempDir(), nil, "", "rev-parse", "HEAD")
	if err == nil || !strings.Contains(err.Error(), "git rev-parse HEAD:") {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

// Cmd with empty dir must leave Dir unset (inherit cwd), keep args verbatim
// after argv[0]="git", and leave Env/Stdin/Stdout/Stderr nil for the caller.
func TestCmdEmptyDir(t *testing.T) {
	cmd := Cmd(context.Background(), "", "rev-parse", "HEAD")
	if cmd.Dir != "" {
		t.Fatalf("Dir=%q, want empty", cmd.Dir)
	}
	if want := []string{"git", "rev-parse", "HEAD"}; !slices.Equal(cmd.Args, want) {
		t.Fatalf("Args=%q, want %q", cmd.Args, want)
	}
	if filepath.Base(cmd.Path) != "git" {
		t.Fatalf("Path=%q, want git binary", cmd.Path)
	}
	if cmd.Env != nil || cmd.Stdin != nil || cmd.Stdout != nil || cmd.Stderr != nil {
		t.Fatalf("Env=%v Stdin=%v Stdout=%v Stderr=%v, want all nil",
			cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr)
	}
}

// Cmd with non-empty dir must set Dir exactly; args (incl. spaces and empty
// strings) are preserved in order, never joined/split/dropped.
func TestCmdNonEmptyDirAndArgs(t *testing.T) {
	dir := t.TempDir()
	cmd := Cmd(context.Background(), dir, "config", "--get", "a b", "")
	if cmd.Dir != dir {
		t.Fatalf("Dir=%q, want %q", cmd.Dir, dir)
	}
	if want := []string{"git", "config", "--get", "a b", ""}; !slices.Equal(cmd.Args, want) {
		t.Fatalf("Args=%q, want %q", cmd.Args, want)
	}
	if cmd.Env != nil {
		t.Fatalf("Env=%v, want nil (inherit parent)", cmd.Env)
	}

	bare := Cmd(context.Background(), dir)
	if bare.Dir != dir || !slices.Equal(bare.Args, []string{"git"}) {
		t.Fatalf("no-args Dir=%q Args=%q", bare.Dir, bare.Args)
	}
}

// Run must feed stdin verbatim: hash-object hashes the exact bytes, so
// leading/trailing spaces and the trailing newline all change the result.
func TestRunStdinHashObject(t *testing.T) {
	cases := []struct{ stdin, want string }{
		{"hello\n", "ce013625030ba8dba906f756967f9e9ca394464a"},
		{"hello", "b6fc4c620b67d95f953a5c1c1230aaab5db5a1b0"},
		{"  hello  \n", "142d0961193f543a4e033052a126b6446cac25f6"},
		{"", "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"},
	}
	for _, tc := range cases {
		out, err := Run(context.Background(), t.TempDir(), nil, tc.stdin,
			"hash-object", "--stdin")
		if err != nil || out != tc.want {
			t.Fatalf("stdin=%q out=%q err=%v, want %q", tc.stdin, out, err, tc.want)
		}
	}
}

// Extra env must take effect AND be appended to (not replace) os.Environ:
// COUNT/KEY come only from the parent env, VALUE only from Run's env, and
// Run's VALUE must win over the parent's (append order).
func TestRunEnvEffectiveAndAppended(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "user.name")
	t.Setenv("GIT_CONFIG_VALUE_0", "parent")
	out, err := Run(context.Background(), t.TempDir(),
		[]string{"GIT_CONFIG_VALUE_0=child"}, "", "config", "user.name")
	if err != nil || out != "child" {
		t.Fatalf("out=%q err=%v, want child", out, err)
	}
}

// nil and empty env both inherit the parent environment unchanged.
func TestRunEnvNilAndEmptyInherit(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "user.name")
	t.Setenv("GIT_CONFIG_VALUE_0", "from-parent")
	for _, env := range [][]string{nil, {}} {
		out, err := Run(context.Background(), t.TempDir(), env, "",
			"config", "user.name")
		if err != nil || out != "from-parent" {
			t.Fatalf("env=%v out=%q err=%v, want from-parent", env, out, err)
		}
	}
}

// Success output is TrimSpace'd: surrounding spaces and the trailing
// newline go, inner spaces stay.
func TestRunSuccessTrims(t *testing.T) {
	env := []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=user.name",
		"GIT_CONFIG_VALUE_0=  spaced value  ",
	}
	out, err := Run(context.Background(), t.TempDir(), env, "", "config", "user.name")
	if err != nil || out != "spaced value" {
		t.Fatalf("out=%q err=%v, want %q", out, err, "spaced value")
	}
	if out != strings.TrimSpace(out) || strings.HasSuffix(out, "\n") {
		t.Fatalf("out=%q not trimmed", out)
	}
}

// Failure returns the RAW combined output (trailing newline intact) while
// the error is exactly "git <args joined>: <exit err>: <trimmed out>" and
// wraps the *exec.ExitError.
func TestRunFailureRawOutAndErrFormat(t *testing.T) {
	out, err := Run(context.Background(), t.TempDir(),
		[]string{"LC_ALL=C"}, "", "rev-parse", "HEAD")
	if err == nil {
		t.Fatalf("out=%q, want error", out)
	}
	if !strings.HasSuffix(out, "\n") || out == strings.TrimSpace(out) {
		t.Fatalf("out=%q, want raw output with trailing newline", out)
	}
	if !strings.Contains(out, "fatal:") {
		t.Fatalf("out=%q, want git fatal message", out)
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, "git rev-parse HEAD: exit status 128: ") {
		t.Fatalf("err=%q, want prefix %q", msg,
			"git rev-parse HEAD: exit status 128: ")
	}
	if !strings.HasSuffix(msg, strings.TrimSpace(out)) ||
		strings.HasSuffix(msg, "\n") {
		t.Fatalf("err=%q, want suffix trimmed out %q", msg, strings.TrimSpace(out))
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 128 {
		t.Fatalf("err=%v, want wrapped ExitError 128", err)
	}
}

// The context must actually bind the command: an already-cancelled ctx
// fails instead of running git to success.
func TestRunCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out, err := Run(ctx, "", nil, "", "--version")
	if err == nil || !strings.HasPrefix(err.Error(), "git --version: ") {
		t.Fatalf("out=%q err=%v, want cancelled git --version error", out, err)
	}
}

// A non-existent dir must fail (dir is really applied), with the same
// error format.
func TestRunBadDir(t *testing.T) {
	out, err := Run(context.Background(),
		filepath.Join(t.TempDir(), "does-not-exist"), nil, "", "--version")
	if err == nil || !strings.HasPrefix(err.Error(), "git --version: ") {
		t.Fatalf("out=%q err=%v, want bad-dir error", out, err)
	}
}
