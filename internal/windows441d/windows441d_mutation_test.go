package windows441d

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMutationStrictIntAndHelpers(t *testing.T) {
	ok := map[any]int64{int(-3): -3, int8(4): 4, int16(-5): -5, int32(6): 6, int64(-7): -7,
		uint(8): 8, uint32(9): 9, uint64(1 << 62): 1 << 62, json.Number("0"): 0, json.Number("-12"): -12}
	for in, want := range ok {
		if got, is := strictInt(in); !is || got != want { t.Errorf("strictInt(%#v)=%d,%v want %d,true", in, got, is, want) }
	}
	for _, in := range []any{uint64(1<<62 + 1), json.Number("-0"), json.Number("1.0"), json.Number("x"),
		true, false, 0.0, 1.0, "0", nil, []any{0}} {
		if _, is := strictInt(in); is { t.Errorf("strictInt(%#v) ok, want reject", in) }
	}
	repr := map[any]string{nil: "None", true: "True", false: "False", "a": "'a'", json.Number("7"): "7", 3: "3"}
	for in, want := range repr { if got := pyRepr(in); got != want { t.Errorf("pyRepr(%#v)=%q want %q", in, got, want) } }
	types := map[any]string{nil: "NoneType", true: "bool", "s": "str",
		1.5: "float", 2: "int", int64(2): "int"}
	if pyTypeName([]any{}) != "list" || pyTypeName(map[string]any{}) != "dict" { t.Error("pyTypeName containers") }
	for in, want := range types { if got := pyTypeName(in); got != want { t.Errorf("pyTypeName(%#v)=%q want %q", in, got, want) } }
	if got := pyTypeName(struct{}{}); got != "struct {}" { t.Errorf("pyTypeName struct=%q", got) }
	if got := notAnObject("contract", nil); got != "contract: not an object (NoneType)" { t.Error(got) }
	if got := sortedKeys(map[string]int{"b": 1, "a": 2, "c": 3}); !reflect.DeepEqual(got, []string{"a", "b", "c"}) { t.Error(got) }
	if got := sortedKeys(map[string]int{}); len(got) != 0 { t.Error(got) }
	for in, want := range map[any]bool{nil: false, true: true, false: false, "": false, "x": true,
		0: false, 1: true, -1: true, 0.0: true} {
		if got := truthy(in); got != want { t.Errorf("truthy(%#v)=%v want %v", in, got, want) }
	}
	if trimNum(48) != "48" || trimNum(1.5) != "1.5" || trimNum(-2) != "-2" { t.Error("trimNum") }
}

func TestMutationExitAndCommand(t *testing.T) {
	meanings := map[int64]string{0: "success", 1: "generic error", 2: "misuse / file not found",
		5: "access denied", 9009: "command not found (cmd.exe)", 3: "non-zero exit (unclassified)", -1: "non-zero exit (unclassified)"}
	for code, want := range meanings {
		r := ClassifyExitCode(code)
		wantStatus := "error"; if code == 0 { wantStatus = "ok" }
		if r.Status != wantStatus || r.Code == nil || *r.Code != code || r.Meaning != want { t.Errorf("classify %d=%+v", code, r) }
		if ExitCodeOK(code) != (code == 0) { t.Errorf("ExitCodeOK %d", code) }
	}
	for _, bad := range []any{nil, true, 0.0, "0", json.Number("-0")} {
		r := ClassifyExitCode(bad)
		if r.Status != "unknown" || r.Code != nil || !strings.Contains(r.Meaning, "(UNKNOWN)") { t.Errorf("classify bad %#v=%+v", bad, r) }
	}
	cmds := []struct{ argv []string; want string }{
		{[]string{"a"}, "a"}, {[]string{"a", "b c"}, `a "b c"`}, {[]string{""}, `""`},
		{[]string{"a", ""}, `a ""`}, {[]string{`C:\Program Files\x`}, `"C:\Program Files\x"`},
		{[]string{`a"b`}, `"a\"b"`}, {[]string{`a\`}, `a\`}, {[]string{"a b\\"}, `"a b\\"`},
		{[]string{"a\tb"}, "\"a\tb\""}, {[]string{`a\\"b`}, `"a\\\\\"b"`},
	}
	for _, c := range cmds {
		got, err := BuildCommand(c.argv)
		if err != nil || got != c.want { t.Errorf("BuildCommand(%q)=%q,%v want %q", c.argv, got, err, c.want) }
	}
	for _, argv := range [][]string{nil, {}, {""}, {"a\x00b"}, {"", "x"}} {
		if _, err := BuildCommand(argv); err == nil { t.Errorf("BuildCommand(%q) want err", argv) }
	}
	if got, err := BuildCommandValue([]any{"a", "b c"}); err != nil || got != `a "b c"` { t.Error(got, err) }
	if got, err := BuildCommandValue([]string{"a"}); err != nil || got != "a" { t.Error(got, err) }
	for _, bad := range []any{"a", 1, nil, []any{}, []any{"a", 1}, []any{nil}} {
		if _, err := BuildCommandValue(bad); err == nil { t.Errorf("BuildCommandValue(%#v) want err", bad) }
	}
}

func TestMutationPathsMountProbe(t *testing.T) {
	paths := map[string]string{
		`c:\foo\bar`: `C:\foo\bar`, `C:/foo//bar/`: `C:\foo\bar`, `C:\`: `C:\`,
		`c:\.\foo\.`: `C:\foo`, `\\srv\share`: `\\srv\share`, `\\srv\share\`: `\\srv\share`,
		`\\srv\share\a\b`: `\\srv\share\a\b`, `\\srv\share\.`: `\\srv\share`,
	}
	for in, want := range paths {
		got, err := NormalizeWindowsPath(in)
		if err != nil || got != want { t.Errorf("Normalize(%q)=%q,%v want %q", in, got, err, want) }
		if !IsWindowsPath(in) { t.Errorf("IsWindowsPath(%q) false", in) }
	}
	for _, bad := range []string{`C:foo`, `\foo`, `foo\bar`, `C:\..\x`, `C:\a\..\x`,
		`\\..\share\x`, `\\.\share`, `\\srv\..`, `\\srv\.`, `\\srv`, "", `1:\x`} {
		if _, err := NormalizeWindowsPath(bad); err == nil { t.Errorf("Normalize(%q) want err", bad) }
	}
	if IsWindowsPath(1) || IsWindowsPath(nil) || IsWindowsPath(`C:foo`) { t.Error("IsWindowsPath rejects") }
	mounts := []struct{ drive, src string; want []string }{
		{"z", `C:\data`, []string{"subst", "Z:", `C:\data`}},
		{"Z:", `\\srv\share\dir`, []string{"net", "use", "Z:", `\\srv\share\dir`}},
		{"a:", `d:\x`, []string{"subst", "A:", `D:\x`}},
	}
	for _, m := range mounts {
		got, err := BuildMountCommand(m.drive, m.src)
		if err != nil || !reflect.DeepEqual(got, m.want) { t.Errorf("mount %q %q=%q,%v", m.drive, m.src, got, err) }
	}
	for _, bad := range [][2]string{{"", `C:\x`}, {"zz", `C:\x`}, {"1", `C:\x`}, {"Z::", `C:\x`},
		{"Z", `relative`}, {"Z", `C:\..\x`}} {
		if _, err := BuildMountCommand(bad[0], bad[1]); err == nil { t.Errorf("mount %q want err", bad) }
	}
	base := func() map[string]any { return map[string]any{"target": `Z:\x`, "mounted": true,
		"writable": true, "written": "s1", "readback": "s1"} }
	if r := EvaluateMountProbe(base()); r.Status != "pass" || len(r.Reasons) != 0 { t.Error(r) }
	if r := EvaluateMountProbe(nil); r.Status != "unknown" || len(r.Reasons) != 1 { t.Error(r) }
	for _, f := range probeRequired {
		p := base(); delete(p, f)
		if r := EvaluateMountProbe(p); r.Status != "unknown" || len(r.Reasons) != 1 ||
			!strings.Contains(r.Reasons[0], "missing "+f) { t.Errorf("probe missing %s=%+v", f, r) }
		p = base(); p[f] = nil
		if r := EvaluateMountProbe(p); r.Status != "unknown" { t.Errorf("probe nil %s", f) }
	}
	breaks := []struct{ k string; v any; reason string }{
		{"target", "relative", "target not Windows path"}, {"mounted", false, "not mounted"},
		{"mounted", 1, "not mounted"}, {"writable", false, "not writable"},
		{"written", "", "written sentinel empty"}, {"readback", "other", "readback !="},
	}
	for _, b := range breaks {
		p := base(); p[b.k] = b.v; if b.k == "written" { p["readback"] = "" }
		r := EvaluateMountProbe(p)
		if r.Status != "fail" || len(r.Reasons) != 1 || !strings.Contains(r.Reasons[0], b.reason) {
			t.Errorf("probe %s=%v => %+v", b.k, b.v, r) }
	}
	p := base(); p["written"] = 7; p["readback"] = 7
	if r := EvaluateMountProbe(p); r.Status != "fail" || len(r.Reasons) != 1 { t.Error(r) }
}

func TestMutationArtifact(t *testing.T) {
	sha := strings.Repeat("aB", 32)
	good := func() map[string]any { return map[string]any{"name": "app.EXE", "platform": "windows",
		"arch": "amd64", "sha256": sha, "size": 3} }
	for _, ext := range []string{".exe", ".zip", ".msi", ".dll", ".EXE", ".Zip"} {
		a := good(); a["name"] = "a" + ext
		if r := ValidateManifest(map[string]any{"artifacts": []any{a}}); !r.Valid || r.Checked != 1 { t.Errorf("ext %s %+v", ext, r) }
	}
	if r := ValidateManifest(nil); r.Valid || r.Checked != 0 || len(r.Errors) != 1 { t.Error(r) }
	for _, bad := range []any{nil, []any{}, "x", 1} {
		if r := ValidateManifest(map[string]any{"artifacts": bad}); r.Valid || len(r.Errors) != 1 { t.Errorf("arts %#v %+v", bad, r) }
	}
	if r := ValidateManifest(map[string]any{"artifacts": []map[string]any{good()}}); !r.Valid { t.Error(r) }
	if r := ValidateManifest(map[string]any{"artifacts": []any{"x"}}); r.Valid || r.Checked != 1 ||
		!strings.Contains(r.Errors[0], "artifacts[0]: not an object") { t.Error(r) }
	for _, f := range artifactRequired {
		a := good(); delete(a, f)
		r := ValidateManifest(map[string]any{"artifacts": []any{a}})
		if r.Valid || len(r.Errors) != 1 || !strings.Contains(r.Errors[0], "."+f+": missing") { t.Errorf("missing %s %+v", f, r) }
		a = good(); a[f] = nil
		if r := ValidateManifest(map[string]any{"artifacts": []any{a}}); len(r.Errors) != 1 { t.Errorf("nil %s %+v", f, r) }
	}
	bads := []struct{ k string; v any }{
		{"name", "a/b.exe"}, {"name", `a\b.exe`}, {"name", "a..exe"}, {"name", " a.exe"},
		{"name", "a.exe "}, {"name", ""}, {"name", 1}, {"name", "a.txt"}, {"name", ".exe"},
		{"name", "a."}, {"platform", "linux"}, {"platform", 1}, {"arch", "arm64"},
		{"sha256", strings.Repeat("g", 64)}, {"sha256", strings.Repeat("a", 63)},
		{"sha256", strings.Repeat("a", 65)}, {"sha256", 1},
		{"size", 0}, {"size", -1}, {"size", true}, {"size", 3.0}, {"size", "3"},
	}
	for _, b := range bads {
		a := good(); a[b.k] = b.v
		if r := ValidateManifest(map[string]any{"artifacts": []any{a}}); r.Valid || len(r.Errors) == 0 {
			t.Errorf("artifact %s=%#v valid", b.k, b.v) }
	}
	a1, a2 := good(), good(); a2["name"] = "APP.exe"
	if r := ValidateManifest(map[string]any{"artifacts": []any{a1, a2}}); r.Valid || r.Checked != 2 ||
		len(r.Errors) != 1 || !strings.Contains(r.Errors[0], "duplicate of artifacts[0]") { t.Error(r) }
	data := []byte("abc"); sum := sha256.Sum256(data)
	art := map[string]any{"size": 3, "sha256": strings.ToUpper(hex.EncodeToString(sum[:]))}
	if r := VerifyBytes(art, data); !r.Valid || r.Checked != 1 || len(r.Errors) != 0 { t.Error(r) }
	if r := VerifyBytes(nil, data); r.Valid || len(r.Errors) != 1 { t.Error(r) }
	if r := VerifyBytes(art, nil); r.Valid || len(r.Errors) != 1 { t.Error(r) }
	empty := sha256.Sum256([]byte{})
	if r := VerifyBytes(map[string]any{"size": 0, "sha256": hex.EncodeToString(empty[:])}, []byte{}); r.Valid { t.Error("size0 must fail", r) }
	for _, badArt := range []map[string]any{
		{"size": 2, "sha256": hex.EncodeToString(sum[:])},
		{"size": 3, "sha256": strings.Repeat("0", 64)},
		{"size": true, "sha256": hex.EncodeToString(sum[:])},
		{"size": 3, "sha256": 1}, {},
	} {
		if r := VerifyBytes(badArt, data); r.Valid || len(r.Errors) == 0 { t.Errorf("verify %+v", badArt) }
	}
	both := VerifyBytes(map[string]any{"size": 9, "sha256": "x"}, data)
	if len(both.Errors) != 2 { t.Error(both) }
}

func TestMutationXPlatform(t *testing.T) {
	for in, want := range map[any]string{" WIN ": "windows", "win32/x": "windows", `windows\amd64`: "windows",
		"linux-gnu": "unknown", "Darwin 24": "darwin", "mac": "darwin", "  ": "unknown", 1: "unknown", true: "unknown"} {
		if got := NormalizeOSValue(in); got != want { t.Errorf("NormalizeOS(%#v)=%q want %q", in, got, want) }
	}
	if NormalizeOS("osx") != "darwin" { t.Error("NormalizeOS") }
	win := CapabilityDeclaration("windows")
	if !win.Supported || win.Platform != "windows" || win.Capabilities["shell"] != "powershell" ||
		win.Capabilities["fallback_shell"] != "cmd.exe" || win.Capabilities["executable_suffix"] != ".exe" ||
		win.Capabilities["path_list_separator"] != ";" || win.Contract["process"] != "job-object" ||
		win.Contract["service"] != "scm" || win.Contract["path"] != "windows" { t.Error(win) }
	lin := CapabilityDeclaration("linux")
	if lin.Capabilities["service_manager"] != "systemd" || lin.Contract["process"] != "process-group" ||
		lin.Capabilities["process_model"] != "process-group+pdeathsig" { t.Error(lin) }
	dar := CapabilityDeclaration("darwin")
	if dar.Capabilities["service_manager"] != "launchd" || dar.Contract["process"] != "process-group" { t.Error(dar) }
	for _, d := range []Declaration{lin, dar} {
		if d.Capabilities["shell"] != "sh" || d.Capabilities["path_style"] != "posix" ||
			d.Capabilities["executable_suffix"] != "" || d.Capabilities["path_list_separator"] != ":" { t.Error(d) }
	}
	unk := CapabilityDeclaration("plan9")
	if unk.Supported || unk.Platform != "unknown" || len(unk.Capabilities) != 0 ||
		unk.Contract["platform"] != "UNKNOWN" || !strings.Contains(unk.Reason, "fail-closed") { t.Error(unk) }
	if got := contractAliases("windows", "service"); !reflect.DeepEqual(got, []string{"sc", "scm", "windows-service"}) { t.Error(got) }
	if got := contractAliases("linux", "process"); !reflect.DeepEqual(got, []string{"process-group", "process-group+pdeathsig"}) { t.Error(got) }
	if got := contractAliases("darwin", "service"); !reflect.DeepEqual(got, []string{"launchctl", "launchd"}) { t.Error(got) }
	// contract validation exact paths
	valid := map[string]any{"platform": "windows", "path": "windows", "process": "job_object", "service": "SC"}
	if errs := ValidateContract(valid); len(errs) != 0 { t.Error(errs) }
	if errs := ValidateContract(nil); len(errs) != 1 || !strings.Contains(errs[0], "not an object") { t.Error(errs) }
	for _, k := range contractKeys {
		c := map[string]any{"platform": "linux", "path": "posix", "process": "process-group", "service": "systemd"}
		c[k] = " UNKNOWN "
		if errs := ValidateContract(c); len(errs) != 1 || !strings.Contains(errs[0], "contract."+k) { t.Errorf("contract unknown %s %v", k, errs) }
		c[k] = 1
		if errs := ValidateContract(c); len(errs) != 1 { t.Errorf("contract nonstr %s %v", k, errs) }
	}
	badPlat := map[string]any{"platform": "plan9", "path": "posix", "process": "x", "service": "y"}
	if errs := ValidateContract(badPlat); len(errs) != 1 || !strings.Contains(errs[0], "unsupported") { t.Error(errs) }
	mismatch := map[string]any{"platform": "linux", "path": "windows", "process": "job-object", "service": "scm"}
	if errs := ValidateContract(mismatch); len(errs) != 3 { t.Error(errs) }
	// gates
	allPass := map[string]any{}; for _, g := range gateOrder { allPass[g] = "pass" }
	if errs := ValidateGates(allPass); len(errs) != 0 { t.Error(errs) }
	if errs := ValidateGates(nil); len(errs) != 1 { t.Error(errs) }
	g2 := map[string]any{}; for k, v := range allPass { g2[k] = v }; g2["G3"] = "fail"; g2["G9"] = "pass"; g2["G0"] = "pass"
	errs := ValidateGates(g2)
	if len(errs) != 3 || !strings.Contains(errs[0], "gates.G3") ||
		!strings.Contains(errs[1], "gates.G0: unknown") || !strings.Contains(errs[2], "gates.G9: unknown") { t.Error(errs) }
	if errs := ValidateGates(map[string]any{}); len(errs) != 6 { t.Error(errs) }
	// parseTS layouts + rejection
	for _, s := range []string{"2026-12-28T12:00:00Z", "2026-12-28T12:00:00.5Z", "2026-12-28T12:00:00",
		"2026-12-28T12:00:00.5", "2026-12-28 12:00:00", "2026-12-28", "2026-12-28T12:00:00+08:00"} {
		if _, err := parseTS(s); err != nil { t.Errorf("parseTS %q %v", s, err) }
	}
	if _, err := parseTS("nope"); err == nil { t.Error("parseTS reject") }
	if ts, err := parseTS("2026-12-28"); err != nil || ts.Day() != 28 || ts.Month() != 12 { t.Error(ts, err) }
}

func TestMutationEvidenceBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	mk := func(over map[string]any) map[string]any { return syntheticEvidence(over) }
	if r := ValidateEvidence(mk(nil), now); !r.OK || len(r.Errors) != 0 || len(r.Checks) != 7 { t.Error(r) }
	if r := ValidateEvidence(nil, now); r.OK || len(r.Errors) != 1 { t.Error(r) }
	// age boundaries: -1h and +48h inclusive, beyond fails
	for ts, want := range map[string]bool{
		"2026-12-28T13:00:00Z": true, "2026-12-28T13:00:01Z": false,
		"2026-12-26T12:00:00Z": true, "2026-12-26T11:59:59Z": false,
		"bad": false, "2026-12-28T12:00:00Z": true} {
		r := ValidateEvidence(mk(map[string]any{"collected_at": ts}), now)
		if r.Checks["collected_at_fresh"] != want { t.Errorf("age %s checks=%v", ts, r.Checks) }
	}
	// sha alias paths
	if r := ValidateEvidence(mk(map[string]any{"payload_sha256": nil, "payload_sha": PayloadSHA256}), now); !r.Checks["payload_sha"] { t.Error(r) }
	if r := ValidateEvidence(mk(map[string]any{"payload_sha": PayloadSHA256}), now); !r.Checks["payload_sha"] { t.Error(r) }
	if r := ValidateEvidence(mk(map[string]any{"payload_sha": strings.Repeat("0", 64)}), now); r.Checks["payload_sha"] { t.Error(r) }
	if r := ValidateEvidence(mk(map[string]any{"payload_sha256": strings.Repeat("0", 64)}), now); r.Checks["payload_sha"] { t.Error(r) }
	// each check flipped individually
	flips := []struct{ over map[string]any; check string }{
		{map[string]any{"source_host": "1.2.3.4"}, "source_host"},
		{map[string]any{"unicom_enabled": false}, "unicom_enabled"},
		{map[string]any{"unicom_enabled": 1}, "unicom_enabled"},
		{map[string]any{"true_session_rows": 0}, "true_session_rows"},
		{map[string]any{"true_session_rows": true}, "true_session_rows"},
		{map[string]any{"true_session_rows": 2}, ""},
		{map[string]any{"gates": nil}, "gates_g1_g6"},
		{map[string]any{"contract": nil}, "contract_no_unknown_consistent"},
	}
	for _, f := range flips {
		r := ValidateEvidence(mk(f.over), now)
		if f.check == "" { if !r.OK { t.Error(r) }; continue }
		if r.OK || r.Checks[f.check] { t.Errorf("flip %v => %+v", f.over, r) }
	}
	// opts overrides
	r := ValidateEvidenceOpts(mk(map[string]any{"source_host": "h"}), now, "h", 0.5)
	if !r.Checks["source_host"] || r.Checks["collected_at_fresh"] { t.Error(r) }
}

func TestMutationCLI(t *testing.T) {
	run := func(args ...string) (int, string) {
		var buf bytes.Buffer; rc := RunCLI(args, &buf); return rc, buf.String()
	}
	if rc, out := run(); rc != 2 || !strings.Contains(out, "usage:") { t.Error(rc, out) }
	if rc, _ := run("bogus"); rc != 2 { t.Error(rc) }
	if rc, out := run("capability"); rc != 2 || !strings.Contains(out, "--os") { t.Error(rc, out) }
	if rc, out := run("capability", "--os", "windows"); rc != 0 || !strings.Contains(out, `"supported": true`) { t.Error(rc, out) }
	if rc, out := run("capability", "--os", "plan9"); rc != 1 || !strings.Contains(out, `"supported": false`) { t.Error(rc, out) }
	if rc, out := run("capability", "--os"); rc != 2 { t.Error(rc, out) }
	if rc, out := run("gates"); rc != 0 || !strings.Contains(out, `"G1"`) || !strings.Contains(out, `"G6"`) { t.Error(rc, out) }
	if rc, _ := run("validate-evidence"); rc != 2 { t.Error(rc) }
	if rc, out := run("validate-evidence", filepath.Join(t.TempDir(), "nope.json")); rc != 2 ||
		!strings.Contains(out, "unreadable evidence") { t.Error(rc, out) }
	if rc, _ := run("artifact-check"); rc != 2 { t.Error(rc) }
	if rc, _ := run("artifact-check", "a", "b"); rc != 2 { t.Error(rc) }
	if rc, out := run("artifact-check", filepath.Join(t.TempDir(), "nope.json")); rc != 2 ||
		!strings.Contains(out, "manifest file missing") { t.Error(rc, out) }
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json"); os.WriteFile(bad, []byte("{nope"), 0o644)
	if rc, out := run("artifact-check", bad); rc != 2 || !strings.Contains(out, "unparseable") { t.Error(rc, out) }
	if rc, out := run("validate-evidence", bad); rc != 2 || !strings.Contains(out, "unreadable") { t.Error(rc, out) }
	good := filepath.Join(dir, "m.json")
	os.WriteFile(good, []byte(`{"artifacts":[{"name":"a.exe","platform":"windows","arch":"amd64","sha256":"`+
		strings.Repeat("a", 64)+`","size":3}]}`), 0o644)
	if rc, out := run("artifact-check", good); rc != 0 || !strings.Contains(out, `"valid": true`) ||
		!strings.Contains(out, `"checked": 1`) { t.Error(rc, out) }
	inv := filepath.Join(dir, "i.json"); os.WriteFile(inv, []byte(`{"artifacts":[]}`), 0o644)
	if rc, out := run("artifact-check", inv); rc != 1 || !strings.Contains(out, `"valid": false`) { t.Error(rc, out) }
	// evidence via CLI with --now good/bad
	ev := syntheticEvidence(nil); raw, _ := json.Marshal(ev)
	evf := filepath.Join(dir, "ev.json"); os.WriteFile(evf, raw, 0o644)
	if rc, out := run("validate-evidence", evf, "--now", "2026-12-28T12:00:00Z"); rc != 0 ||
		!strings.Contains(out, `"ok": true`) { t.Error(rc, out) }
	if rc, _ := run("validate-evidence", evf, "--now", "junk"); rc != 2 { t.Error(rc) }
	evBad := syntheticEvidence(map[string]any{"true_session_rows": 0}); raw, _ = json.Marshal(evBad)
	os.WriteFile(evf, raw, 0o644)
	if rc, out := run("validate-evidence", evf, "--now", "2026-12-28T12:00:00Z"); rc != 1 ||
		!strings.Contains(out, `"ok": false`) { t.Error(rc, out) }
	// emit marshal-error path
	var buf bytes.Buffer
	if rc := emit(&buf, make(chan int), 0); rc != 2 || !strings.Contains(buf.String(), `"ok": false`) { t.Error(rc, buf.String()) }
}
