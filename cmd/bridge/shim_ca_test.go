package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestRemoteEnvArgv(t *testing.T) {
	t.Setenv("NODE_OPTIONS", "--max-old-space-size=128")
	t.Setenv("UV_THREADPOOL_SIZE", "2")
	got := remoteEnvArgv([]string{"pi", "--mode", "rpc"}, "")
	want := []string{
		"/bin/sh", "-c",
		"export NODE_OPTIONS='--max-old-space-size=128'; export UV_THREADPOOL_SIZE='2'; " + caShellScript,
		"sh",
		"pi", "--mode", "rpc",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("remoteEnvArgv = %#v, want %#v", got, want)
	}
}

func TestRemoteEnvArgvNoNodeTuning(t *testing.T) {
	t.Setenv("NODE_OPTIONS", "")
	t.Setenv("UV_THREADPOOL_SIZE", "")
	got := remoteEnvArgv([]string{"pi", "--mode", "rpc"}, "")
	want := []string{
		"/bin/sh", "-c", caShellScript, "sh",
		"pi", "--mode", "rpc",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("remoteEnvArgv = %#v, want %#v", got, want)
	}
}

// 会话专属 TMPDIR：session 启动路径没有 extra env 注入点，只能靠 wrapper。
func TestRemoteEnvArgvSessionTmp(t *testing.T) {
	t.Setenv("NODE_OPTIONS", "")
	t.Setenv("UV_THREADPOOL_SIZE", "")
	got := remoteEnvArgv([]string{"pi", "--mode", "rpc"}, "/x/sessions")
	want := "if mkdir -p '/x/sessions/tmp' 2>/dev/null; then export TMPDIR='/x/sessions/tmp'; " +
		"else printf '%s\\n' 'bridge-session-tmp: mkdir failed for /x/sessions/tmp; TMPDIR stays default' >&2; fi; " + caShellScript
	if len(got) != 7 || got[0] != "/bin/sh" || got[1] != "-c" || got[2] != want || got[3] != "sh" {
		t.Fatalf("remoteEnvArgv = %#v, want script %q", got, want)
	}
	if !reflect.DeepEqual(got[4:], []string{"pi", "--mode", "rpc"}) {
		t.Fatalf("argv 未原样透传: %#v", got)
	}
}

func TestRemoteEnvArgvSessionTmpEscapes(t *testing.T) {
	t.Setenv("NODE_OPTIONS", "")
	t.Setenv("UV_THREADPOOL_SIZE", "")
	got := remoteEnvArgv([]string{"pi"}, "/x/it's sessions")
	script := got[2]
	if !strings.Contains(script, "mkdir -p '/x/it'\\''s sessions/tmp'") {
		t.Fatalf("mkdir 路径未转义: %q", script)
	}
	if !strings.Contains(script, "export TMPDIR='/x/it'\\''s sessions/tmp'") {
		t.Fatalf("TMPDIR 未转义: %q", script)
	}
}

func TestCAShellScriptMentionsSystemBundles(t *testing.T) {
	for _, p := range []string{
		"/etc/ssl/certs/ca-certificates.crt",
		"/etc/ssl/cert.pem",
		"/etc/pki/tls/certs/ca-bundle.crt",
	} {
		if !strings.Contains(caShellScript, p) {
			t.Fatalf("caShellScript missing %s", p)
		}
	}
	if !strings.Contains(caShellScript, "NODE_EXTRA_CA_CERTS") || !strings.Contains(caShellScript, "SSL_CERT_FILE") {
		t.Fatalf("caShellScript missing CA env: %s", caShellScript)
	}
}
