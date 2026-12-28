package xplatform549a

// Mirrors blue-1903 test_xplatform.py (16 tests) and test_impl.py
// (15 tests) case-for-case. Synthetic fixtures only exercise the
// validators; they are not evidence unicom is enabled and make no
// true-session claim (local results never count as green).

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

func syntheticEvidence(over map[string]any) map[string]any {
	contract := map[string]any{}
	for k, v := range CapabilityDeclaration("windows").Contract {
		contract[k] = v
	}
	gates := map[string]any{}
	for _, g := range gateOrder {
		gates[g] = "pass"
	}
	ev := map[string]any{
		"source_host":       ExpectedSourceHost,
		"collected_at":      "2026-12-28T11:00:00Z",
		"payload_sha256":    PayloadSHA256,
		"gates":             gates,
		"contract":          contract,
		"unicom_enabled":    true,
		"true_session_rows": 1,
	}
	for k, v := range over {
		ev[k] = v
	}
	return ev
}

func TestNormalizeAliases(t *testing.T) {
	cases := map[any]string{
		"win32": "windows", "Windows/amd64": "windows", "linux": "linux",
		"macOS": "darwin", "osx": "darwin", "freebsd": "unknown",
		"": "unknown", nil: "unknown",
	}
	for in, want := range cases {
		if got := NormalizeOSValue(in); got != want {
			t.Errorf("NormalizeOSValue(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestKnownPlatformsFullContract(t *testing.T) {
	for _, osName := range []string{"windows", "linux", "darwin"} {
		decl := CapabilityDeclaration(osName)
		if !decl.Supported || decl.Platform != osName || len(decl.Capabilities) == 0 {
			t.Errorf("%s: bad declaration %+v", osName, decl)
		}
		contract := map[string]any{}
		for k, v := range decl.Contract {
			contract[k] = v
		}
		if errs := ValidateContract(contract); len(errs) != 0 {
			t.Errorf("%s: contract errors %v", osName, errs)
		}
	}
	win := CapabilityDeclaration("windows").Contract
	lin := CapabilityDeclaration("linux").Contract
	mac := CapabilityDeclaration("darwin").Contract
	if win["path"] != "windows" || lin["path"] != "posix" ||
		mac["service"] != "launchd" || lin["service"] != "systemd" ||
		win["service"] != "scm" {
		t.Errorf("platform contracts differ wrongly: %v %v %v", win, lin, mac)
	}
}

func TestUnknownFailClosedAndIsolation(t *testing.T) {
	decl := CapabilityDeclaration("plan9")
	if decl.Supported || len(decl.Capabilities) != 0 {
		t.Errorf("unknown must grant nothing: %+v", decl)
	}
	contract := map[string]any{}
	for k, v := range decl.Contract {
		if v != "UNKNOWN" {
			t.Errorf("unknown contract %s = %q", k, v)
		}
		contract[k] = v
	}
	if len(ValidateContract(contract)) == 0 {
		t.Error("UNKNOWN contract must be rejected")
	}
	// Blue-step isolation: polluting a returned declaration must not stick.
	for _, osName := range []string{"linux", "windows", "darwin"} {
		d := CapabilityDeclaration(osName)
		d.Capabilities["signals"] = append(d.Capabilities["signals"].([]string), "POLLUTED")
		d.Capabilities["shell"] = "POLLUTED"
		d.Contract["service"] = "POLLUTED"
		fresh := CapabilityDeclaration(osName)
		for _, s := range fresh.Capabilities["signals"].([]string) {
			if s == "POLLUTED" {
				t.Errorf("%s: signals polluted", osName)
			}
		}
		if fresh.Capabilities["shell"] == "POLLUTED" || fresh.Contract["service"] == "POLLUTED" {
			t.Errorf("%s: declaration polluted", osName)
		}
	}
}

func TestContractRejectionsAndAliases(t *testing.T) {
	for _, bad := range []any{"UNKNOWN", "unknown", "", nil, "  "} {
		c := map[string]any{"platform": "linux", "path": bad,
			"process": "process-group", "service": "systemd"}
		if len(ValidateContract(c)) == 0 {
			t.Errorf("path=%v must be rejected", bad)
		}
	}
	c := map[string]any{"platform": "windows", "path": "posix",
		"process": "job-object", "service": "scm"}
	if !strings.Contains(strings.Join(ValidateContract(c), " "), "path") {
		t.Error("windows+posix must name path")
	}
	c = map[string]any{"platform": "darwin", "path": "posix",
		"process": "process-group", "service": "systemd"}
	if !strings.Contains(strings.Join(ValidateContract(c), " "), "service") {
		t.Error("darwin+systemd must name service")
	}
	c = map[string]any{"platform": "windows/amd64", "path": "windows",
		"process": "job-object", "service": "windows-service"}
	if errs := ValidateContract(c); len(errs) != 0 {
		t.Errorf("aliases must be accepted: %v", errs)
	}
}

func TestGates(t *testing.T) {
	all := map[string]any{}
	for _, g := range gateOrder {
		all[g] = "pass"
	}
	if errs := ValidateGates(all); len(errs) != 0 {
		t.Errorf("all pass: %v", errs)
	}
	if len(ValidateGates(map[string]any{"G1": "pass"})) == 0 {
		t.Error("missing gates must fail")
	}
	extra := map[string]any{}
	for k, v := range all {
		extra[k] = v
	}
	extra["G7"] = "pass"
	if !strings.Contains(strings.Join(ValidateGates(extra), " "), "G7") {
		t.Error("extra gate must be named")
	}
	extra = map[string]any{}
	for k, v := range all {
		extra[k] = v
	}
	extra["G3"] = "UNKNOWN"
	if !strings.Contains(strings.Join(ValidateGates(extra), " "), "G3") {
		t.Error("non-pass gate must be named")
	}
	if len(ValidateGates(nil)) == 0 {
		t.Error("nil gates must fail")
	}
}

func TestEvidence(t *testing.T) {
	// Validator-logic fixture only; not a claim about the real host.
	r := ValidateEvidence(syntheticEvidence(nil), testNow)
	if !r.OK || len(r.Errors) != 0 {
		t.Errorf("synthetic complete must validate: %+v", r)
	}
	r = ValidateEvidence(syntheticEvidence(map[string]any{
		"unicom_enabled": false, "true_session_rows": 0}), testNow)
	if r.OK || r.Checks["unicom_enabled"] || r.Checks["true_session_rows"] {
		t.Errorf("disabled+zero rows must fail: %+v", r)
	}
	r = ValidateEvidence(syntheticEvidence(map[string]any{"source_host": "1.2.3.4"}), testNow)
	if r.Checks["source_host"] {
		t.Error("wrong host must fail")
	}
	r = ValidateEvidence(syntheticEvidence(map[string]any{
		"collected_at": "2026-12-20T11:00:00Z"}), testNow)
	if r.Checks["collected_at_fresh"] {
		t.Error("stale evidence must fail")
	}
	r = ValidateEvidence(syntheticEvidence(map[string]any{
		"payload_sha256": strings.Repeat("0", 64)}), testNow)
	if r.Checks["payload_sha"] {
		t.Error("wrong payload sha must fail")
	}
	r = ValidateEvidence(syntheticEvidence(map[string]any{
		"collected_at": "not-a-date"}), testNow)
	if r.Checks["collected_at_fresh"] {
		t.Error("unparsable collected_at must fail")
	}
	ev := syntheticEvidence(nil)
	ev["payload_sha"] = ev["payload_sha256"]
	delete(ev, "payload_sha256")
	if !ValidateEvidence(ev, testNow).Checks["payload_sha"] {
		t.Error("payload_sha alias must be accepted")
	}
	ev["payload_sha256"] = strings.Repeat("0", 64)
	if ValidateEvidence(ev, testNow).Checks["payload_sha"] {
		t.Error("payload sha alias conflict must fail")
	}
	r = ValidateEvidence(syntheticEvidence(map[string]any{
		"true_session_rows": true}), testNow)
	if r.Checks["true_session_rows"] {
		t.Error("bool rows must be rejected")
	}
	r = ValidateEvidence(syntheticEvidence(map[string]any{
		"unicom_enabled": "yes"}), testNow)
	if r.Checks["unicom_enabled"] {
		t.Error("non-bool enabled must be rejected")
	}
}

func TestCLI(t *testing.T) {
	var buf bytes.Buffer
	if rc := RunCLI([]string{"capability", "--os", "darwin"}, &buf); rc != 0 {
		t.Fatalf("capability darwin rc=%d", rc)
	}
	var decl Declaration
	if err := json.Unmarshal(buf.Bytes(), &decl); err != nil || decl.Contract["service"] != "launchd" {
		t.Errorf("capability darwin: %v %+v", err, decl)
	}
	buf.Reset()
	if rc := RunCLI([]string{"capability", "--os", "plan9"}, &buf); rc != 1 {
		t.Errorf("capability plan9 rc=%d, want 1", rc)
	}
	buf.Reset()
	if rc := RunCLI([]string{"gates"}, &buf); rc != 0 {
		t.Errorf("gates rc=%d", rc)
	}
	var gates map[string]string
	if err := json.Unmarshal(buf.Bytes(), &gates); err != nil || len(gates) != 6 {
		t.Errorf("gates listing: %v %v", err, gates)
	}
}

// --- plan-441dc359 mirrors ---

var testData = []byte("MZ-fake-windows-binary")

func goodArtifact() map[string]any {
	sum := sha256.Sum256(testData)
	return map[string]any{
		"name": "bridge-agent.exe", "platform": "windows", "arch": "amd64",
		"sha256": hex.EncodeToString(sum[:]), "size": len(testData),
	}
}

func manifestOf(arts ...map[string]any) map[string]any {
	list := make([]any, len(arts))
	for i, a := range arts {
		list[i] = a
	}
	return map[string]any{"artifacts": list}
}

func withField(base map[string]any, key string, value any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	out[key] = value
	return out
}

func TestArtifactManifest(t *testing.T) {
	r := ValidateManifest(manifestOf(goodArtifact()))
	if !r.Valid || r.Checked != 1 || len(r.Errors) != 0 {
		t.Errorf("good manifest: %+v", r)
	}
	for _, bad := range []map[string]any{
		withField(goodArtifact(), "platform", "linux"),
		withField(goodArtifact(), "arch", "arm64"),
		withField(goodArtifact(), "platform", nil),
		withField(goodArtifact(), "arch", ""),
	} {
		if ValidateManifest(manifestOf(bad)).Valid {
			t.Errorf("must reject %v", bad)
		}
	}
	for _, bad := range []any{"xyz", strings.Repeat("a", 63),
		strings.Repeat("g", 64), "", nil, 123} {
		if ValidateManifest(manifestOf(withField(goodArtifact(), "sha256", bad))).Valid {
			t.Errorf("sha256 %v must be rejected", bad)
		}
	}
	upper := withField(goodArtifact(), "sha256",
		strings.ToUpper(goodArtifact()["sha256"].(string)))
	if !ValidateManifest(manifestOf(upper)).Valid {
		t.Error("uppercase sha256 must be accepted")
	}
	for _, bad := range []any{0, -1, nil, "12", true, 1.5} {
		if ValidateManifest(manifestOf(withField(goodArtifact(), "size", bad))).Valid {
			t.Errorf("size %v must be rejected", bad)
		}
	}
	for _, bad := range []any{"", "noext", "agent.tar.gz", "../agent.exe",
		"dir/agent.exe", `dir\agent.exe`, "agent.exe ", ".exe", nil} {
		if ValidateManifest(manifestOf(withField(goodArtifact(), "name", bad))).Valid {
			t.Errorf("name %v must be rejected", bad)
		}
	}
	for _, ok := range []string{"a.exe", "a.zip", "a.msi", "a.dll", "Bridge-Agent_1.2.exe"} {
		if !ValidateManifest(manifestOf(withField(goodArtifact(), "name", ok))).Valid {
			t.Errorf("name %q must be accepted", ok)
		}
	}
	noSHA := goodArtifact()
	delete(noSHA, "sha256")
	for _, bad := range []map[string]any{
		nil, {}, {"artifacts": []any{}}, {"artifacts": "x"},
		{"artifacts": []any{nil}}, manifestOf(noSHA),
	} {
		if ValidateManifest(bad).Valid {
			t.Errorf("manifest %v must be rejected", bad)
		}
	}
	if ValidateManifest(manifestOf(goodArtifact(), goodArtifact())).Valid {
		t.Error("duplicate names must be rejected")
	}
	dup := withField(goodArtifact(), "name", "BRIDGE-AGENT.EXE")
	if ValidateManifest(manifestOf(goodArtifact(), dup)).Valid {
		t.Error("case-insensitive duplicates must be rejected")
	}
	noSize := goodArtifact()
	delete(noSize, "size")
	r = ValidateManifest(manifestOf(noSize))
	if !strings.Contains(strings.Join(r.Errors, " "), "size") {
		t.Errorf("errors must name the field: %v", r.Errors)
	}
}

func TestVerifyBytes(t *testing.T) {
	if !VerifyBytes(goodArtifact(), testData).Valid {
		t.Error("matching bytes must verify")
	}
	if VerifyBytes(goodArtifact(), []byte("tampered!")).Valid {
		t.Error("tampered bytes must fail")
	}
	if VerifyBytes(withField(goodArtifact(), "size", 999), testData).Valid {
		t.Error("size mismatch must fail")
	}
	if VerifyBytes(goodArtifact(), nil).Valid {
		t.Error("missing data is UNKNOWN, never pass")
	}
	// Blue-step holes: size=False/True must not pass via == 0/1.
	emptySum := sha256.Sum256([]byte{})
	art := map[string]any{"size": false, "sha256": hex.EncodeToString(emptySum[:])}
	if VerifyBytes(art, []byte{}).Valid {
		t.Error("size=false with empty data must fail")
	}
	oneSum := sha256.Sum256([]byte("x"))
	art = map[string]any{"size": true, "sha256": hex.EncodeToString(oneSum[:])}
	if VerifyBytes(art, []byte("x")).Valid {
		t.Error("size=true with 1 byte must fail")
	}
}

func TestBuildCommand(t *testing.T) {
	cases := []struct {
		argv []string
		want string
	}{
		{[]string{"agent.exe", "--check"}, "agent.exe --check"},
		{[]string{`C:\Program Files\agent.exe`, "a b"},
			`"C:\Program Files\agent.exe" "a b"`},
		{[]string{"a", `say "hi"`, ""}, `a "say \"hi\"" ""`},
	}
	for _, c := range cases {
		got, err := BuildCommand(c.argv)
		if err != nil || got != c.want {
			t.Errorf("BuildCommand(%v) = %q, %v; want %q", c.argv, got, err, c.want)
		}
	}
	for _, bad := range []any{
		[]any{}, nil, []any{""}, []any{"a\x00b"}, []any{123}, "agent.exe",
	} {
		if _, err := BuildCommandValue(bad); err == nil {
			t.Errorf("BuildCommandValue(%v) must fail", bad)
		}
	}
}

func TestExitCodeClassify(t *testing.T) {
	if ClassifyExitCode(0).Status != "ok" || !ExitCodeOK(0) {
		t.Error("strict int 0 must be ok")
	}
	if ClassifyExitCode(1).Status != "error" {
		t.Error("1 must be error")
	}
	r := ClassifyExitCode(9009)
	if r.Status != "error" || !strings.Contains(strings.ToLower(r.Meaning), "not found") {
		t.Errorf("9009: %+v", r)
	}
	for _, unk := range []any{nil, "0", true, false, 1.0, 0.0} {
		r := ClassifyExitCode(unk)
		if r.Status != "unknown" || r.Code != nil || ExitCodeOK(unk) {
			t.Errorf("exit %v must be unknown with nil code: %+v", unk, r)
		}
	}
}

func TestWindowsPathAndMount(t *testing.T) {
	for _, ok := range []string{`C:\work\agent`, "D:/work/agent", `\\server\share\dir`} {
		if !IsWindowsPath(ok) {
			t.Errorf("%q must be a windows path", ok)
		}
	}
	for _, bad := range []any{"", "/usr/local", "relative/path", `C:work`, nil, `1:\x`} {
		if IsWindowsPath(bad) {
			t.Errorf("%v must not be a windows path", bad)
		}
	}
	if got, err := NormalizeWindowsPath("c:/work//agent/"); err != nil || got != `C:\work\agent` {
		t.Errorf("normalize drive: %q %v", got, err)
	}
	if got, err := NormalizeWindowsPath(`\\server\share\a\\b`); err != nil || got != `\\server\share\a\b` {
		t.Errorf("normalize UNC: %q %v", got, err)
	}
	if _, err := NormalizeWindowsPath("/etc/passwd"); err == nil {
		t.Error("posix path must fail normalization")
	}
	cmd, err := BuildMountCommand("X:", `C:\mnt\work`)
	if err != nil || strings.Join(cmd, " ") != `subst X: C:\mnt\work` {
		t.Errorf("subst mount: %v %v", cmd, err)
	}
	cmd, err = BuildMountCommand("x", `\\srv\share`)
	if err != nil || strings.Join(cmd, " ") != `net use X: \\srv\share` {
		t.Errorf("net use mount: %v %v", cmd, err)
	}
	for _, bad := range [][2]string{
		{"1:", `C:\x`}, {"XY:", `C:\x`}, {"X:", "/linux/path"}, {"X:", ""},
	} {
		if _, err := BuildMountCommand(bad[0], bad[1]); err == nil {
			t.Errorf("mount %v must fail", bad)
		}
	}
}

func TestMountProbe(t *testing.T) {
	ok := map[string]any{"target": `X:\work`, "mounted": true,
		"writable": true, "written": "sentinel-1", "readback": "sentinel-1"}
	if EvaluateMountProbe(ok).Status != "pass" {
		t.Error("complete matching probe must pass")
	}
	for key, value := range map[string]any{
		"readback": "other", "mounted": false,
		"writable": false, "target": "/mnt/work",
	} {
		p := map[string]any{}
		for k, v := range ok {
			p[k] = v
		}
		p[key] = value
		if EvaluateMountProbe(p).Status != "fail" {
			t.Errorf("probe %s=%v must fail", key, value)
		}
	}
	for _, missing := range probeRequired {
		p := map[string]any{}
		for k, v := range ok {
			if k != missing {
				p[k] = v
			}
		}
		if EvaluateMountProbe(p).Status != "unknown" {
			t.Errorf("probe missing %s must be unknown", missing)
		}
	}
	if EvaluateMountProbe(nil).Status != "unknown" {
		t.Error("nil probe must be unknown")
	}
}

// TestSmoke exercises the CLI end-to-end on temp files (the smoke
// entry point: go test -run TestSmoke -v). Local only, not green:
// unicom disabled, no true session row.
func TestSmoke(t *testing.T) {
	dir := t.TempDir()
	manifestPath := filepath.Join(dir, "manifest.json")
	raw, _ := json.Marshal(manifestOf(goodArtifact()))
	if err := os.WriteFile(manifestPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if rc := RunCLI([]string{"artifact-check", manifestPath}, &buf); rc != 0 {
		t.Errorf("artifact-check good rc=%d out=%s", rc, buf.String())
	}
	buf.Reset()
	if rc := RunCLI([]string{"artifact-check", filepath.Join(dir, "nope.json")}, &buf); rc != 2 {
		t.Errorf("artifact-check missing rc=%d, want 2", rc)
	}
	ev := syntheticEvidence(map[string]any{
		"unicom_enabled": false, "true_session_rows": 0})
	raw, _ = json.Marshal(ev)
	evPath := filepath.Join(dir, "evidence.json")
	if err := os.WriteFile(evPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	rc := RunCLI([]string{"validate-evidence", evPath,
		"--now", "2026-12-28T12:00:00Z"}, &buf)
	if rc != 1 {
		t.Errorf("validate-evidence disabled rc=%d, want 1: %s", rc, buf.String())
	}
}
