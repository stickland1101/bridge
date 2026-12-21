package main

import (
	"context"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/remotepath"
)

func windowsTestHealth() client.Health {
	return client.Health{OS: "windows", ChildHome: `C:\work\.home`}
}

func TestWindowsMkdirTraceUsesWindowsCwd(t *testing.T) {
	h := windowsTestHealth()
	rules := map[string]string{"/home/collin/bridge": "/work/bridge"}
	cwd := remoteCwdForTarget(h, rules, "trace-1", "/tmp")
	if !remotepath.IsWindowsAbs(cwd) {
		t.Fatalf("cwd %q is not absolute Windows; serve resolvePath would return 403", cwd)
	}
	if strings.HasPrefix(cwd, "/tmp") {
		t.Fatalf("cwd still Linux /tmp: %q", cwd)
	}
	if cwd != `C:\work\lanes\trace-1\tmp` {
		t.Fatalf("cwd = %q", cwd)
	}

	var got client.ExecReq
	err := ensureRemoteDirWithExec(context.Background(), func(_ context.Context, req client.ExecReq, _ func(client.Event)) (int, error) {
		got = req
		return 0, nil
	}, cwd)
	if err != nil {
		t.Fatal(err)
	}
	if !remotepath.IsWindowsAbs(got.Cwd) {
		t.Fatalf("Exec cwd %q would be rejected by Windows serve (mkdir 403)", got.Cwd)
	}
	joined := strings.Join(got.Argv, " ")
	if strings.Contains(joined, "/bin/sh") || strings.Contains(joined, "/bin/") {
		t.Fatalf("Windows mkdir used a POSIX shell: %v", got.Argv)
	}
	if !strings.Contains(joined, cwd) {
		t.Fatalf("mkdir argv %v does not contain %q", got.Argv, cwd)
	}
}

func TestWindowsAdapterAndEnv(t *testing.T) {
	h := windowsTestHealth()
	rules := map[string]string{"/home/collin/bridge": "/work/bridge"}
	cmd, leading := adapterExecForTarget("/work/pi-acp-pkg.cjs", h, rules, "trace-1")
	if cmd != "node.exe" || len(leading) != 1 || leading[0] != `C:\work\pi-acp-pkg.cjs` {
		t.Fatalf("adapter = %q %v", cmd, leading)
	}
	env := envPairsForTarget(h, rules, "trace-1", []string{
		"PI_ACP_PI_COMMAND=/usr/local/bin/pi",
		"TMPDIR=/tmp",
		"FOO_DIR=/tmp/x",
		"HOME=/home/collin",
	})
	joined := strings.Join(env, "\n")
	for _, want := range []string{
		"PI_ACP_PI_COMMAND=pi.cmd",
		`TMPDIR=C:\work\lanes\trace-1\tmp`,
		`FOO_DIR=C:\work\lanes\trace-1\tmp\x`,
		`HOME=C:\work\.home`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("env missing %q in:\n%s", want, joined)
		}
	}
}

func TestManifestSpellingFromWindowsRoot(t *testing.T) {
	h := windowsTestHealth()
	if got := manifestSpelling(`C:\work\pi-acp-pkg.cjs`, h, nil); got != "/work/pi-acp-pkg.cjs" {
		t.Fatalf("got %q", got)
	}
	if got := manifestSpelling(`c:/WORK/sub/x`, h, nil); got != "/work/sub/x" {
		t.Fatalf("case-insensitive got %q", got)
	}
	if got := manifestSpelling(`/work/pi-acp-pkg.cjs`, h, nil); got != "/work/pi-acp-pkg.cjs" {
		t.Fatalf("linux spelling changed: %q", got)
	}
}
