package harnessadapter

import (
	"bytes"
	"strings"
	"testing"
)

// S1 happy / acceptance: stdin prompt -> stdout carries a
// harnessadapter/native-echo line and exit code 0.
func TestRunCLIAcceptanceNativeEcho(t *testing.T) {
	var out bytes.Buffer
	code := RunCLI(nil, strings.NewReader("ping\n"), &out)
	if code != 0 {
		t.Fatalf("exit=%d out=%q", code, out.String())
	}
	if !strings.Contains(out.String(), "harnessadapter/native-echo") {
		t.Fatalf("missing native-echo line: %q", out.String())
	}
	if !strings.Contains(out.String(), "ping") {
		t.Fatalf("prompt not echoed: %q", out.String())
	}
	if strings.Contains(out.String(), "acp-echo") {
		t.Fatalf("ACP must not run when native succeeds: %q", out.String())
	}
}

// S4 wiring / integration: native failure falls back to ACP and
// the unified event stream is source-stamped acp-echo.
func TestRunCLIIntegrationNativeFailFallsBackToACP(t *testing.T) {
	var out bytes.Buffer
	code := RunCLI([]string{"-native-fail"}, strings.NewReader("hello\n"), &out)
	if code != 0 {
		t.Fatalf("exit=%d out=%q", code, out.String())
	}
	if !strings.Contains(out.String(), "harnessadapter/acp-echo") {
		t.Fatalf("missing acp-echo fallback line: %q", out.String())
	}
	if !strings.Contains(out.String(), "hello") {
		t.Fatalf("prompt not echoed by ACP: %q", out.String())
	}
	if strings.Contains(out.String(), "native-echo") {
		t.Fatalf("failed native must emit no event: %q", out.String())
	}
}

// S2 boundary: empty / whitespace-only stdin is rejected, no echo.
func TestRunCLIEmptyPromptRejected(t *testing.T) {
	for _, in := range []string{"", "  \n\t\n"} {
		var out bytes.Buffer
		if code := RunCLI(nil, strings.NewReader(in), &out); code == 0 {
			t.Fatalf("empty prompt %q must fail, out=%q", in, out.String())
		}
		if strings.Contains(out.String(), "-echo") {
			t.Fatalf("empty prompt must not echo: %q", out.String())
		}
	}
}

// S3 error: unknown flag is rejected with a non-zero exit.
func TestRunCLIUnknownFlagRejected(t *testing.T) {
	var out bytes.Buffer
	if code := RunCLI([]string{"-no-such-flag"}, strings.NewReader("ping\n"), &out); code == 0 {
		t.Fatalf("unknown flag must fail, out=%q", out.String())
	}
}

// S5 regression: unified stream ends with a done event from the
// adapter actually used, for both native and ACP paths.
func TestRunCLIDoneEventFromUsedAdapter(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "harnessadapter/native-echo done"},
		{[]string{"-native-fail"}, "harnessadapter/acp-echo done"},
	} {
		var out bytes.Buffer
		if code := RunCLI(tc.args, strings.NewReader("x\n"), &out); code != 0 {
			t.Fatalf("args=%v exit=%d out=%q", tc.args, code, out.String())
		}
		if !strings.Contains(out.String(), tc.want) {
			t.Fatalf("args=%v missing %q in %q", tc.args, tc.want, out.String())
		}
	}
}
