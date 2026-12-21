package credgate

import (
	"os"
	"testing"
)

func TestDefaultEnvFileDirWindows(t *testing.T) {
	got := defaultEnvFileDir("windows", func(k string) string {
		if k == "SystemDrive" {
			return "D:"
		}
		return ""
	})
	if got != `D:\work\.acp-env` {
		t.Fatalf("got %q", got)
	}
	if got := defaultEnvFileDir("linux", func(string) string { return "" }); got != "/tmp/.acp-env" {
		t.Fatalf("linux got %q", got)
	}
}

func TestEnvFilePermOK(t *testing.T) {
	if !envFilePermOK("windows", os.FileMode(0o666)) {
		t.Fatal("windows synthesized mode must be accepted")
	}
	if envFilePermOK("linux", os.FileMode(0o644)) {
		t.Fatal("linux world-readable env file must be rejected")
	}
	if !envFilePermOK("linux", os.FileMode(0o600)) {
		t.Fatal("0600 must be accepted")
	}
}

func TestEnvFileFromWindowsWrapperArgv(t *testing.T) {
	argv := []string{
		`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`,
		"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-File", `C:\work\.acp-env\acp-t1.ps1`, `/work/.acp-env/acp-t1.env`, "node.exe",
	}
	if got := envFileFromArgv(argv); got != "/work/.acp-env/acp-t1.env" {
		t.Fatalf("got %q", got)
	}
}
