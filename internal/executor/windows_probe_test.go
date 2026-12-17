package executor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The Unicom Windows probe is executed on a real host by the main session; on
// Linux we can only lock the read-only/Gate0 contract and PS 5.1 syntax basics.
func TestWindowsProbeScriptContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "windows", "probe-unicom-win.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	for i, b := range raw {
		if b > 0x7f {
			t.Fatalf("probe script must stay ASCII for Windows PowerShell 5.1 (byte %d = 0x%x)", i, b)
		}
	}
	script := string(raw)
	checks := []string{
		"#Requires -Version 5.1",
		"hcss-ecs-47d5",
		"$MinFreeGB",
		"AvailableFreeSpace",
		"BLOCKED",
		"exit 2",
		"Get-CimInstance Win32_OperatingSystem",
		"$PSVersionTable.PSVersion",
		"OutputEncoding",
		"LongPathsEnabled",
		"node.exe",
		"pi.cmd",
		"config --global --get credential.helper",
		"credential_helper_present",
		"<redacted>",
		"credential.helper",
		`--get-regexp "^url\..*\.insteadof$"`,
		"core.autocrlf",
		"core.longpaths",
		"powercfg.exe /a",
		"HiberbootEnabled",
		"Get-ScheduledTask",
		"Get-Service",
		"bridge.token",
		"ProgramData",
		"USERPROFILE",
		"TEMP",
		"TMP",
		"TMPDIR",
		"System.Net.Dns",
		"System.Net.Sockets.TcpClient",
		"ConvertTo-Json",
	}
	for _, want := range checks {
		if !strings.Contains(script, want) {
			t.Fatalf("probe script missing %q", want)
		}
	}

	// Zero-write contract: reject filesystem, registry, service, task and
	// process mutation cmdlets. (New-Object is in-memory and allowed.)
	forbidden := []string{
		"Set-Content",
		"Add-Content",
		"Out-File",
		"Clear-Content",
		"New-Item",
		"Remove-Item",
		"Move-Item",
		"Copy-Item",
		"Rename-Item",
		"Set-ItemProperty",
		"New-ItemProperty",
		"Remove-ItemProperty",
		"Set-Acl",
		"Register-ScheduledTask",
		"Unregister-ScheduledTask",
		"Start-ScheduledTask",
		"Stop-ScheduledTask",
		"Set-ScheduledTask",
		"New-Service",
		"Set-Service",
		"Start-Service",
		"Stop-Service",
		"Start-Process",
		"Stop-Process",
		"Get-Content",
		"Set-ExecutionPolicy",
	}
	lower := strings.ToLower(script)
	for _, bad := range forbidden {
		if strings.Contains(lower, strings.ToLower(bad)) {
			t.Fatalf("probe script must be read-only, found forbidden %q", bad)
		}
	}

	// Never print or dereference secret-bearing variables/config.
	for _, secret := range []string{
		"$env:BRIDGE_TOKEN",
		"$env:BRIDGE_ENROLL_CODE",
		"credential.helper =",
		".helper =",
	} {
		if strings.Contains(script, secret) {
			t.Fatalf("probe script may leak secret material via %q", secret)
		}
	}

	// Gate0 must run before any host probing so a blocked host does no work.
	gateIdx := strings.Index(script, `if ($gateReasons.Count -gt 0)`)
	nodeIdx := strings.Index(script, `Get-ToolPath $n`)
	if gateIdx < 0 || nodeIdx < 0 || gateIdx > nodeIdx {
		t.Fatalf("Gate0 block must precede probe sections (gate=%d node=%d)", gateIdx, nodeIdx)
	}
	if strings.Contains(script, "\r\n") {
		t.Fatal("probe script should use LF line endings (ASCII, no BOM)")
	}
}
