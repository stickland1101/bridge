package main

// Regression guards for the control-plane deployment wiring of a2a-server
// (ROOTFIX-A2AFIX, 2026-12-02).
//
// Background: cmd/a2a-server made -bearer-token-file and -acp-command mandatory
// (auth.go newBearerGuard, main.go), but the repo's compose entry did not pass
// them, so every deployment from the repo crash-looped. These tests pin the
// three pieces together:
//   - deploy/docker/compose.control.yml still passes the token file, the ACP
//     adapter and its env file;
//   - deploy/docker/Dockerfile control stage still ships the adapter (copied
//     from the executor stage, same pinned release) plus the glibc mounts the
//     bun/glibc binary needs at runtime;
//   - deploy/docker/entrypoint-a2a-server.sh gives an actionable error when the
//     token file is missing instead of exiting silently, and appends the
//     defaults when docker run is used without a command.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	composePath  = "../../deploy/docker/compose.control.yml"
	dockerfile   = "../../deploy/docker/Dockerfile"
	entrypointSh = "../../deploy/docker/entrypoint-a2a-server.sh"
)

func mustRead(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

// serviceBlock returns the lines of one compose service (2-space indent key)
// up to the next 2-space top-level key.
func serviceBlock(t *testing.T, src, name string) string {
	t.Helper()
	lines := strings.Split(src, "\n")
	start := -1
	for i, line := range lines {
		if line == "  "+name+":" {
			start = i
			continue
		}
		if start >= 0 && strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && strings.HasSuffix(line, ":") {
			return strings.Join(lines[start:i], "\n")
		}
	}
	if start < 0 {
		t.Fatalf("compose service %q not found", name)
	}
	return strings.Join(lines[start:], "\n")
}

func TestControlComposePassesA2ARequiredFlags(t *testing.T) {
	block := serviceBlock(t, mustRead(t, composePath), "a2a-server")

	wants := []string{
		// Mandatory since the a2a-server hardening: without these the process
		// exits and Docker restart-loops.
		"-bearer-token-file /home/bridge/.local/state/bridge/a2a/bearer-token",
		"-acp-command /opt/bridge/acp-bun/claude-agent-acp",
		"-acp-env-file /home/bridge/.local/state/bridge/a2a/acp.env",
		// Writable scratch workspace under the rw state volume (rootfs is read_only).
		"-cwd /home/bridge/.local/state/bridge/a2a/work",
		// glibc loader + libs for the bun-compiled adapter, like mcp-relay.
		"/lib64:/lib64:ro",
		"/lib/x86_64-linux-gnu:/lib/x86_64-linux-gnu:ro",
		"/etc/ld.so.cache:/etc/ld.so.cache:ro",
		// The adapter env file lives in the state volume.
		"/home/collin/.local/state/bridge:/home/bridge/.local/state/bridge:rw",
	}
	for _, want := range wants {
		if !strings.Contains(block, want) {
			t.Errorf("a2a-server service is missing %q (deploy would crash-loop or lose the adapter)", want)
		}
	}
	// Secrets must never be inlined into the compose file.
	for _, banned := range []string{"-bearer-token ", "ANTHROPIC_AUTH_TOKEN"} {
		if strings.Contains(block, banned) {
			t.Errorf("a2a-server service must not inline secrets (%q)", banned)
		}
	}
}

func TestControlImageShipsACPServerAdapter(t *testing.T) {
	src := mustRead(t, dockerfile)
	idx := strings.Index(src, "AS control")
	if idx < 0 {
		t.Fatal("Dockerfile: control stage not found")
	}
	control := src[idx:]
	copyLine := "COPY --from=executor /opt/bridge/acp-bun /opt/bridge/acp-bun"
	if !strings.Contains(control, copyLine) {
		t.Errorf("control stage must ship the ACP adapter: missing %q", copyLine)
	}
	if !strings.Contains(control, "test -x /opt/bridge/acp-bun/claude-agent-acp") {
		t.Error("control stage should fail the build if the adapter is not executable")
	}
}

func TestEntrypointShellSyntax(t *testing.T) {
	cmd := exec.Command("sh", "-n", entrypointSh)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sh -n %s: %v\n%s", entrypointSh, err, out)
	}
}

// entrypointEnv builds a clean environment for the script: no inherited A2A_*
// settings, a throwaway HOME, and a fake server binary that records its argv.
func entrypointEnv(t *testing.T) (env []string, argvFile string, fakeBin string) {
	t.Helper()
	dir := t.TempDir()
	argvFile = filepath.Join(dir, "argv")
	fakeBin = filepath.Join(dir, "fake-a2a-server")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$A2A_TEST_ARGV\"\n"
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake server: %v", err)
	}
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"A2A_SERVER_BIN=" + fakeBin,
		"A2A_TEST_ARGV=" + argvFile,
	}
	return env, argvFile, fakeBin
}

func runEntrypoint(t *testing.T, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{entrypointSh}, args...)...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func readArgv(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("fake server was not invoked (argv file missing): %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

func hasPair(args []string, flag, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return true
		}
	}
	return false
}

func TestEntrypointMissingTokenFileIsActionable(t *testing.T) {
	env, _, fake := entrypointEnv(t)
	token := filepath.Join(t.TempDir(), "a2a", "bearer-token")
	out, err := runEntrypoint(t, env,
		"-acp-command", fake,
		"-bearer-token-file", token,
		"-acp-env-file", filepath.Join(t.TempDir(), "acp.env"),
	)
	if err == nil {
		t.Fatalf("entrypoint exited 0 with a missing token file; output:\n%s", out)
	}
	for _, want := range []string{"bearer token 文件不存在", token, "secrets.token_urlsafe", "compose.control.yml up -d a2a-server"} {
		if !strings.Contains(out, want) {
			t.Errorf("error output missing %q:\n%s", want, out)
		}
	}
}

func TestEntrypointTokenFileWithoutValueIsActionable(t *testing.T) {
	env, _, fake := entrypointEnv(t)
	token := filepath.Join(t.TempDir(), "bearer-token")
	if err := os.WriteFile(token, []byte("# comment only\n\n   \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runEntrypoint(t, env,
		"-acp-command", fake,
		"-bearer-token-file", token,
		"-acp-env-file", filepath.Join(t.TempDir(), "acp.env"),
	)
	if err == nil {
		t.Fatalf("entrypoint exited 0 with an empty token file; output:\n%s", out)
	}
	if !strings.Contains(out, "没有有效 token") {
		t.Errorf("error output should explain the token file has no value:\n%s", out)
	}
}

func TestEntrypointRejectsMissingACPAdapter(t *testing.T) {
	env, _, _ := entrypointEnv(t)
	token := filepath.Join(t.TempDir(), "bearer-token")
	if err := os.WriteFile(token, []byte("secret-token-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runEntrypoint(t, env,
		"-acp-command", filepath.Join(t.TempDir(), "no-such-adapter"),
		"-bearer-token-file", token,
		"-acp-env-file", filepath.Join(t.TempDir(), "acp.env"),
	)
	if err == nil {
		t.Fatalf("entrypoint exited 0 with a missing ACP adapter; output:\n%s", out)
	}
	if !strings.Contains(out, "ACP adapter 不可执行") {
		t.Errorf("error output should name the missing ACP adapter:\n%s", out)
	}
}

func TestEntrypointCreatesEmptyACPEnvWhenMissing(t *testing.T) {
	env, argvFile, fake := entrypointEnv(t)
	dir := t.TempDir()
	token := filepath.Join(dir, "bearer-token")
	acpEnv := filepath.Join(dir, "a2a", "acp.env")
	if err := os.WriteFile(token, []byte("secret-token-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runEntrypoint(t, env,
		"-acp-command", fake,
		"-bearer-token-file", token,
		"-acp-env-file", acpEnv,
	)
	if err != nil {
		t.Fatalf("entrypoint failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "WARNING: ACP adapter env 文件不存在") {
		t.Errorf("missing acp env file should produce a loud warning:\n%s", out)
	}
	info, statErr := os.Stat(acpEnv)
	if statErr != nil {
		t.Fatalf("entrypoint should create the acp env file so the service can start: %v", statErr)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("created acp env mode = %o, want 600", got)
	}
	args := readArgv(t, argvFile)
	for _, pair := range [][2]string{
		{"-acp-command", fake},
		{"-bearer-token-file", token},
		{"-acp-env-file", acpEnv},
	} {
		if !hasPair(args, pair[0], pair[1]) {
			t.Errorf("argv missing %s %s: %v", pair[0], pair[1], args)
		}
	}
	if strings.Contains(strings.Join(args, " "), "secret-token-value") {
		t.Error("token value leaked into adapter argv")
	}
	if strings.Contains(out, "secret-token-value") {
		t.Error("token value leaked into entrypoint logs")
	}
}

func TestEntrypointFillsDefaultsWithoutCommand(t *testing.T) {
	env, argvFile, fake := entrypointEnv(t)
	dir := t.TempDir()
	token := filepath.Join(dir, "bearer-token")
	acpEnv := filepath.Join(dir, "acp.env")
	key := filepath.Join(dir, "signing.key")
	if err := os.WriteFile(token, []byte("secret-token-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(acpEnv, []byte("DISABLE_TELEMETRY=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("throwaway-signing-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env = append(env,
		"A2A_BEARER_TOKEN_FILE="+token,
		"A2A_ACP_COMMAND="+fake,
		"A2A_ACP_ENV_FILE="+acpEnv,
		"A2A_SIGNING_KEY_FILE="+key,
	)
	out, err := runEntrypoint(t, env) // no compose command: docker run path
	if err != nil {
		t.Fatalf("entrypoint with defaults failed: %v\n%s", err, out)
	}
	args := readArgv(t, argvFile)
	for _, pair := range [][2]string{
		{"-addr", "127.0.0.1:18993"},
		{"-backend", "claude"},
		{"-bearer-token-file", token},
		{"-acp-command", fake},
		{"-acp-env-file", acpEnv},
		{"-file-store-signing-key-file", key},
	} {
		if !hasPair(args, pair[0], pair[1]) {
			t.Errorf("argv missing %s %s: %v", pair[0], pair[1], args)
		}
	}
}
