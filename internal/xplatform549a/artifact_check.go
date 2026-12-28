package xplatform549a

// plan-441dc359 release-CI Windows artifact manifest check, ported
// from blue-1903 win441d/impl/artifact_check.py (single table-driven
// rules). Local validation passing is not a release-CI true row;
// missing fields are errors (UNKNOWN is never filled with 0).

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

var allowedExt = []string{".exe", ".zip", ".msi", ".dll"}

func filenameOK(v any) bool {
	s, ok := v.(string)
	return ok && s != "" && s == strings.TrimSpace(s) &&
		!strings.Contains(s, "/") && !strings.Contains(s, "\\") &&
		!strings.Contains(s, "..")
}

// sizeOK is the single size predicate shared by the manifest rules
// and VerifyBytes: strict int > 0 (bool never passes via == 0/1).
func sizeOK(v any) bool {
	n, ok := strictInt(v)
	return ok && n > 0
}

func extensionOK(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	i := strings.LastIndex(s, ".")
	if i <= 0 {
		return false
	}
	ext := "." + strings.ToLower(s[i+1:])
	for _, a := range allowedExt {
		if ext == a {
			return true
		}
	}
	return false
}

var sha256Re = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// Single rule table: (field, predicate, expectation). The validator
// has one loop and no per-field branches; new field rules add a row.
type artifactRule struct {
	field  string
	pred   func(any) bool
	expect string
}

var artifactRules = []artifactRule{
	{"name", filenameOK, "bare filename, no path separators/'..'"},
	{"name", extensionOK, "extension in ['.exe', '.zip', '.msi', '.dll']"},
	{"platform", func(v any) bool { return v == "windows" }, "'windows'"},
	{"arch", func(v any) bool { return v == "amd64" }, "'amd64'"},
	{"sha256", func(v any) bool {
		s, ok := v.(string)
		return ok && sha256Re.MatchString(s)
	}, "64 hex chars"},
	{"size", sizeOK, "int > 0"},
}

var artifactRequired = func() []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range artifactRules {
		if !seen[r.field] {
			seen[r.field] = true
			out = append(out, r.field)
		}
	}
	return out
}()

// Result mirrors the Python Result(valid, errors, checked).
type Result struct {
	Valid   bool     `json:"valid"`
	Errors  []string `json:"errors"`
	Checked int      `json:"checked"`
}

func checkArtifact(a map[string]any, idx int) []string {
	p := fmt.Sprintf("artifacts[%d]", idx)
	if a == nil {
		return []string{fmt.Sprintf("%s: not an object", p)}
	}
	missing := map[string]bool{}
	var errors []string
	for _, f := range artifactRequired {
		if v, ok := a[f]; !ok || v == nil {
			missing[f] = true
			errors = append(errors, fmt.Sprintf("%s.%s: missing", p, f))
		}
	}
	for _, r := range artifactRules {
		if !missing[r.field] && !r.pred(a[r.field]) {
			errors = append(errors, fmt.Sprintf("%s.%s: expected %s, got %s",
				p, r.field, r.expect, pyRepr(a[r.field])))
		}
	}
	return errors
}

// ValidateManifest checks a manifest {"artifacts":[{name,platform,
// arch,sha256,size}, ...]}: non-empty list, every field passes the
// rule table, filenames unique case-insensitively.
func ValidateManifest(manifest map[string]any) Result {
	if manifest == nil {
		return Result{Valid: false,
			Errors: []string{"manifest: not an object (UNKNOWN)"}}
	}
	arts := artifactList(manifest["artifacts"])
	if len(arts) == 0 {
		return Result{Valid: false,
			Errors: []string{"manifest.artifacts: missing or empty (UNKNOWN)"}}
	}
	errors := []string{}
	seen := map[string]int{}
	for i, a := range arts { // single pass: field check + dedup
		errors = append(errors, checkArtifact(a, i)...)
		if a != nil {
			if name, ok := a["name"].(string); ok {
				key := strings.ToLower(name)
				if prev, dup := seen[key]; dup {
					errors = append(errors, fmt.Sprintf(
						"artifacts[%d].name: duplicate of artifacts[%d] (case-insensitive)",
						i, prev))
				} else {
					seen[key] = i
				}
			}
		}
	}
	return Result{Valid: len(errors) == 0, Errors: errors, Checked: len(arts)}
}

// artifactList accepts the JSON shape []any of objects (non-object
// entries become nil, reported per-artifact) and []map[string]any.
func artifactList(v any) []map[string]any {
	switch list := v.(type) {
	case []map[string]any:
		return list
	case []any:
		out := make([]map[string]any, len(list))
		for i, item := range list {
			out[i], _ = item.(map[string]any)
		}
		return out
	default:
		return nil
	}
}

// VerifyBytes reconciles artifact bytes against manifest sha256/size;
// missing data is UNKNOWN and never passes. A nil data slice means
// missing; an empty non-nil slice is real (zero-length) data.
func VerifyBytes(artifact map[string]any, data []byte) Result {
	if artifact == nil || data == nil {
		return Result{Valid: false,
			Errors: []string{"verify: artifact/data missing (UNKNOWN)"}}
	}
	sum := sha256.Sum256(data)
	size, sizeIsInt := strictInt(artifact["size"])
	shaStr, shaIsStr := artifact["sha256"].(string)
	table := []struct {
		ok     bool
		reason string
	}{
		{sizeOK(artifact["size"]) && sizeIsInt && size == int64(len(data)),
			fmt.Sprintf("size: manifest %s != actual %d",
				pyRepr(artifact["size"]), len(data))},
		{shaIsStr && strings.ToLower(shaStr) == hex.EncodeToString(sum[:]),
			"sha256: mismatch with actual bytes"},
	}
	errors := []string{}
	for _, row := range table {
		if !row.ok {
			errors = append(errors, row.reason)
		}
	}
	return Result{Valid: len(errors) == 0, Errors: errors, Checked: 1}
}
