package windows441d

// plan-441dc359 fuzz class (change_kind=parser: untrusted manifest /
// exit-code / Windows-path input). Scenario table (frozen Then):
// Given arbitrary malformed input, When parsed/classified, Then no
// panic, unknown stays fail-closed (never ok), a valid verdict never
// carries errors, and normalization is idempotent. Local only, not
// green: unicom disabled, no true session row.

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func FuzzNormalizeWindowsPath(f *testing.F) {
	for _, s := range []string{
		`C:\work\agent`, "c:/work//agent/", `\\srv\share\a\b`,
		`C:\..\etc`, "/etc/passwd", "", `C:work`, `\\srv`, "C:\\",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, p string) {
		out, err := NormalizeWindowsPath(p)
		if err != nil {
			return
		}
		if !IsWindowsPath(out) {
			t.Fatalf("normalized %q -> %q not a windows path", p, out)
		}
		for _, seg := range strings.Split(out, `\`) {
			if seg == ".." {
				t.Fatalf("normalized %q -> %q keeps .. segment", p, out)
			}
		}
		again, err := NormalizeWindowsPath(out)
		if err != nil || again != out {
			t.Fatalf("not idempotent: %q -> %q -> %q (%v)", p, out, again, err)
		}
	})
}

func FuzzBuildCommandArg(f *testing.F) {
	for _, s := range []string{
		"agent.exe", `C:\Program Files\agent.exe`, `say "hi"`, "", "a b", `a\`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, arg string) {
		got, err := BuildCommand([]string{arg})
		wantErr := arg == "" || strings.ContainsRune(arg, '\x00')
		if wantErr && err == nil {
			t.Fatalf("BuildCommand(%q) = %q, want error", arg, got)
		}
		if !wantErr && (err != nil || got == "") {
			t.Fatalf("BuildCommand(%q) = %q, %v; want non-empty", arg, got, err)
		}
	})
}

// FuzzManifestAndExitCodeJSON feeds arbitrary JSON (decoded with
// UseNumber, mirroring cli.go) to the manifest validator, byte
// verifier and exit-code classifier.
func FuzzManifestAndExitCodeJSON(f *testing.F) {
	for _, s := range []string{
		`{"artifacts":[{"name":"a.exe","platform":"windows","arch":"amd64","sha256":"` +
			strings.Repeat("a", 64) + `","size":3}]}`,
		`{"artifacts":[{"name":"a.exe","platform":"windows","arch":"amd64","sha256":"x","size":false}]}`,
		`{"artifacts":[]}`, `null`, `0`, `false`, `0.0`, `"0"`, `9009`,
		`{"size":true,"sha256":"` + strings.Repeat("b", 64) + `"}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return // malformed JSON is the CLI layer's rc=2, not here
		}
		// Exit code: only a strict JSON integer 0 may be ok; bool /
		// float / string lookalikes must stay unknown with nil code.
		if ExitCodeOK(v) {
			n, isNum := v.(json.Number)
			if !isNum || n.String() != "0" {
				t.Fatalf("ExitCodeOK(%#v) true for non-strict-0", v)
			}
		}
		if r := ClassifyExitCode(v); r.Status == "unknown" && r.Code != nil {
			t.Fatalf("unknown exit %#v echoes code %d", v, *r.Code)
		}
		m, isMap := v.(map[string]any)
		if !isMap {
			return
		}
		if r := ValidateManifest(m); r.Valid && (r.Checked < 1 || len(r.Errors) != 0) {
			t.Fatalf("valid manifest with checked=%d errors=%v", r.Checked, r.Errors)
		} else if !r.Valid && len(r.Errors) == 0 {
			t.Fatalf("invalid manifest %v without errors", m)
		}
		if r := VerifyBytes(m, []byte("abc")); r.Valid {
			// Valid implies strict-int size == len(data); bool size
			// must never reach here via == 0/1.
			if _, ok := strictInt(m["size"]); !ok {
				t.Fatalf("VerifyBytes valid with non-strict size %#v", m["size"])
			}
		}
	})
}
