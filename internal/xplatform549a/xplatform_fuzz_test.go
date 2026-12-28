package xplatform549a

// Fuzz class (test-writing.md selection matrix: change_kind=parser,
// required unit+fuzz+regression). This is the previously missing
// class for plan-549a5946: existing coverage was unit (candidate_test.go,
// mirroring blue-1903 test_xplatform.py) + regression differential;
// no fuzz/property target existed. Evidence JSON is untrusted input,
// so the parser row applies.
//
// Scenario table (derived from the Python blue baseline CLI contract,
// not from this implementation):
//   Given a validate-evidence file whose bytes are not exactly one
//         JSON document (trailing garbage, a second document,
//         truncation, empty), When the CLI runs, Then rc=2
//         (unreadable), matching Python json.loads raising.
//   Given exactly one JSON object, When the CLI runs, Then rc=0 iff
//         ValidateEvidence ok, else rc=1; stdout is one JSON document.
//   Boundary: trailing whitespace only is still one document (rc by
//         validation, not 2). Counterexample seed: valid object +
//         " garbage" must not be judged on the first object alone.
//   Given any OS spelling string, When normalized/declared, Then the
//         result is windows|linux|darwin|unknown, normalization is
//         idempotent, unknown grants no capabilities and an all-UNKNOWN
//         contract, and a supported declaration's contract validates
//         and is mutation-isolated.
//   Given any four contract face strings, When validated, Then no
//         panic, and acceptance implies a known platform with no
//         empty/UNKNOWN face.
//
// Local fuzz passes are not green for the row: unicom stays disabled,
// no true session row is claimed.

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var fuzzNow = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

// strictSingleObject is the spec oracle: bytes must be exactly one
// JSON document (Python json.loads semantics) and that document an
// object. Returns (obj, isSingleDoc, isObject).
func strictSingleObject(raw []byte) (map[string]any, bool, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false, false
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, false, false
	}
	obj, ok := v.(map[string]any)
	return obj, true, ok
}

func FuzzEvidenceJSON(f *testing.F) {
	seeds := []string{
		`{"unicom_enabled":false,"true_session_rows":0}`,
		`{"unicom_enabled":false} garbage`,        // trailing garbage: rc must be 2
		`{"unicom_enabled":false} {"x":1}`,        // second document: rc must be 2
		"{\"unicom_enabled\":false}  \n\t ",       // trailing whitespace: one doc
		``,                                        // empty: rc 2
		`null`, `[]`, `123`, `"evidence"`, `true`, // single non-object doc
		`{`, `{"a":}`, `{"true_session_rows":true}`,
		`{"true_session_rows":1e3,"unicom_enabled":true}`,
		`{"true_session_rows":99999999999999999999999}`,
		`{"source_host":"8.221.108.244","collected_at":"2026-12-28T11:00:00Z"}`,
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		path := filepath.Join(t.TempDir(), "evidence.json")
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		rc := RunCLI([]string{"validate-evidence", path,
			"--now", "2026-12-28T12:00:00Z"}, &buf)
		if rc < 0 || rc > 2 {
			t.Fatalf("rc=%d outside {0,1,2} for %q", rc, raw)
		}
		// stdout must be exactly one JSON document.
		dec := json.NewDecoder(bytes.NewReader(buf.Bytes()))
		var out any
		if err := dec.Decode(&out); err != nil {
			t.Fatalf("stdout not JSON for %q: %v (%q)", raw, err, buf.String())
		}
		var extra any
		if err := dec.Decode(&extra); err != io.EOF {
			t.Fatalf("stdout not a single JSON document for %q: %q", raw, buf.String())
		}
		obj, single, isObj := strictSingleObject(raw)
		switch {
		case !single:
			if rc != 2 {
				t.Fatalf("not one JSON document but rc=%d, want 2, input %q out %q",
					rc, raw, buf.String())
			}
		case isObj:
			want := 1
			if ValidateEvidence(obj, fuzzNow).OK {
				want = 0
			}
			if rc != want {
				t.Fatalf("single object rc=%d, want %d, input %q out %q",
					rc, want, raw, buf.String())
			}
		default:
			// Single non-object document: Python baseline rc=1,
			// Go candidate rc=2 (pre-existing wording/rc divergence
			// for this shape); either fail-closed rc is accepted
			// here, rc=0 never is.
			if rc == 0 {
				t.Fatalf("non-object evidence accepted, input %q", raw)
			}
		}
	})
}

func FuzzNormalizeOS(f *testing.F) {
	for _, s := range []string{
		"windows", "WIN32", "Windows/amd64", "linux", "macOS", "osx",
		"plan9", "", "  ", "UNKNOWN", "win\\32", "darwin/arm64",
		"\x00windows", "windows\x00", "ｗｉｎｄｏｗｓ",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		got := NormalizeOS(raw)
		switch got {
		case "windows", "linux", "darwin", "unknown":
		default:
			t.Fatalf("NormalizeOS(%q)=%q outside closed set", raw, got)
		}
		if again := NormalizeOS(got); again != got {
			t.Fatalf("not idempotent: NormalizeOS(%q)=%q then %q", raw, got, again)
		}
		decl := CapabilityDeclaration(raw)
		if got == "unknown" {
			if decl.Supported || len(decl.Capabilities) != 0 {
				t.Fatalf("unknown must grant nothing: %q -> %+v", raw, decl)
			}
			for k, v := range decl.Contract {
				if v != "UNKNOWN" {
					t.Fatalf("unknown contract %s=%q, want UNKNOWN", k, v)
				}
			}
			return
		}
		if !decl.Supported || decl.Platform != got {
			t.Fatalf("supported mismatch: %q -> %+v", raw, decl)
		}
		contract := map[string]any{}
		for k, v := range decl.Contract {
			contract[k] = v
		}
		if errs := ValidateContract(contract); len(errs) != 0 {
			t.Fatalf("own contract rejected for %q: %v", raw, errs)
		}
		// Mutation isolation (blue-step property, any spelling).
		decl.Capabilities["shell"] = "POLLUTED"
		decl.Contract["service"] = "POLLUTED"
		fresh := CapabilityDeclaration(raw)
		if fresh.Capabilities["shell"] == "POLLUTED" ||
			fresh.Contract["service"] == "POLLUTED" {
			t.Fatalf("declaration polluted for %q", raw)
		}
	})
}

func FuzzValidateContract(f *testing.F) {
	f.Add("linux", "posix", "process-group", "systemd")
	f.Add("windows", "posix", "job-object", "scm")
	f.Add("macOS", "posix", "process-group", "launchctl")
	f.Add("UNKNOWN", "UNKNOWN", "UNKNOWN", "UNKNOWN")
	f.Add("", "", "", "")
	f.Fuzz(func(t *testing.T, platform, path, process, service string) {
		contract := map[string]any{
			"platform": platform, "path": path,
			"process": process, "service": service,
		}
		errs := ValidateContract(contract) // must never panic
		if len(errs) != 0 {
			return
		}
		if NormalizeOS(platform) == "unknown" {
			t.Fatalf("accepted unknown platform %q", platform)
		}
		for _, face := range []string{path, process, service} {
			if strings.TrimSpace(face) == "" ||
				strings.EqualFold(strings.TrimSpace(face), "UNKNOWN") {
				t.Fatalf("accepted empty/UNKNOWN face in %v", contract)
			}
		}
	})
}
