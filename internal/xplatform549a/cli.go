package xplatform549a

// Unified CLI harness mirroring the two Python CLIs:
//   capability --os <os>          (xplatform.py, rc 0 supported / 1 not)
//   gates                         (xplatform.py, rc 0)
//   validate-evidence <file> [--now <iso>]   (rc 0 ok / 1 invalid / 2 unreadable)
//   artifact-check <manifest.json>           (rc 0 valid / 1 invalid / 2 unknown)
// One JSON document on stdout. JSON is decoded with UseNumber so
// strict-int checks keep rejecting bool/float spellings.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

func emit(w io.Writer, payload any, rc int) int {
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		fmt.Fprintf(w, "{\"ok\": false, \"errors\": [%q]}\n", err.Error())
		return 2
	}
	fmt.Fprintln(w, string(data))
	return rc
}

func readJSONObject(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return nil, err
	}
	// Exactly one JSON document: trailing garbage or a second
	// document is unreadable (Python json.loads raises), never
	// judged on the first object alone. Trailing whitespace is fine.
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			err = fmt.Errorf("trailing data after JSON document")
		}
		return nil, err
	}
	return obj, nil
}


// flagValue returns the last value of --name in args[from:], or "".
func flagValue(args []string, from int, name string) string {
	v := ""
	for i := from; i+1 < len(args); i++ {
		if args[i] == name {
			v = args[i+1]
		}
	}
	return v
}

func emitErr(w io.Writer, key string, msg string, rc int) int {
	return emit(w, map[string]any{key: false, "errors": []string{msg}}, rc)
}

// RunCLI runs one CLI invocation and returns its exit code.
func RunCLI(args []string, stdout io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stdout, "usage: candidate <capability|gates|validate-evidence|artifact-check> ...")
		return 2
	}
	switch args[0] {
	case "capability":
		osName := flagValue(args, 1, "--os")
		if osName == "" {
			fmt.Fprintln(stdout, "usage: candidate capability --os <os>")
			return 2
		}
		decl := CapabilityDeclaration(osName)
		if decl.Supported {
			return emit(stdout, decl, 0)
		}
		return emit(stdout, decl, 1)
	case "gates":
		return emit(stdout, Gates, 0)
	case "validate-evidence":
		if len(args) < 2 {
			fmt.Fprintln(stdout, "usage: candidate validate-evidence <file> [--now <iso>]")
			return 2
		}
		ev, err := readJSONObject(args[1])
		if err != nil {
			return emitErr(stdout, "ok", fmt.Sprintf("unreadable evidence: %v", err), 2)
		}
		var now time.Time
		if v := flagValue(args, 2, "--now"); v != "" {
			parsed, perr := parseTS(v)
			if perr != nil {
				return emitErr(stdout, "ok", fmt.Sprintf("unreadable evidence: %v", perr), 2)
			}
			now = parsed
		}
		result := ValidateEvidence(ev, now)
		if result.OK {
			return emit(stdout, result, 0)
		}
		return emit(stdout, result, 1)
	case "artifact-check":
		if len(args) != 2 {
			fmt.Fprintln(stdout, "usage: candidate artifact-check <manifest.json>")
			return 2
		}
		if _, err := os.Stat(args[1]); err != nil {
			return emit(stdout, map[string]any{
				"valid": false, "status": "unknown",
				"errors": []string{"manifest file missing"},
			}, 2)
		}
		manifest, err := readJSONObject(args[1])
		if err != nil {
			return emit(stdout, map[string]any{
				"valid": false, "status": "unknown",
				"errors": []string{fmt.Sprintf("unparseable: %v", err)},
			}, 2)
		}
		r := ValidateManifest(manifest)
		rc := 1
		if r.Valid {
			rc = 0
		}
		return emit(stdout, map[string]any{
			"valid": r.Valid, "checked": r.Checked, "errors": r.Errors,
		}, rc)
	default:
		fmt.Fprintf(stdout, "usage: unknown command %q\n", args[0])
		return 2
	}
}
