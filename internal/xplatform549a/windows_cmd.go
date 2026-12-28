package xplatform549a

// plan-441dc359 Windows command construction / exit-code / flexible
// mount read-write judgement, ported from blue-1903
// win441d/impl/windows_cmd.py. Pure logic: executes nothing, does not
// enable unicom (disabled). Missing input -> status unknown (UNKNOWN
// is never filled with 0).

import (
	"fmt"
	"regexp"
	"strings"
)

// Exit meanings single table: code -> meaning; status derives solely
// from rc == 0 and is not stored in the table.
var exitMeanings = map[int64]string{
	0:    "success",
	1:    "generic error",
	2:    "misuse / file not found",
	5:    "access denied",
	9009: "command not found (cmd.exe)",
}

// ExitResult mirrors {"status","code","meaning"}; Code is nil for
// unknown so a downstream code == 0 check cannot be fooled by a
// False / 0.0 echo.
type ExitResult struct {
	Status  string `json:"status"`
	Code    *int64 `json:"code"`
	Meaning string `json:"meaning"`
}

// ClassifyExitCode classifies a raw exit-code value. Only a strict
// int is classified; bool/float/string/missing -> unknown.
func ClassifyExitCode(rc any) ExitResult {
	code, ok := strictInt(rc)
	if !ok {
		return ExitResult{Status: "unknown", Code: nil,
			Meaning: fmt.Sprintf("exit code missing/not int: %s (UNKNOWN)", pyRepr(rc))}
	}
	meaning, known := exitMeanings[code]
	if !known {
		meaning = "non-zero exit (unclassified)"
	}
	status := "error"
	if code == 0 {
		status = "ok"
	}
	return ExitResult{Status: status, Code: &code, Meaning: meaning}
}

// ExitCodeOK is the single evidence-gate criterion: only strict int
// 0 is ok; False/0.0/"0"/nil are all rejected.
func ExitCodeOK(rc any) bool {
	return ClassifyExitCode(rc).Status == "ok"
}

// BuildCommand renders argv as a cmd.exe command string (MSVC
// quoting). It does not execute anything.
func BuildCommand(argv []string) (string, error) {
	if len(argv) == 0 {
		return "", fmt.Errorf("argv must be a non-empty list")
	}
	for _, a := range argv {
		if strings.ContainsRune(a, '\x00') {
			return "", fmt.Errorf("argv item contains NUL")
		}
	}
	if argv[0] == "" {
		return "", fmt.Errorf("argv[0] empty")
	}
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = quoteArg(a)
	}
	return strings.Join(quoted, " "), nil
}

// BuildCommandValue is BuildCommand for untyped input (JSON-shaped),
// mirroring the Python type checks: a bare string, non-list, empty
// list, or non-string item is rejected.
func BuildCommandValue(argv any) (string, error) {
	switch v := argv.(type) {
	case []string:
		return BuildCommand(v)
	case []any:
		if len(v) == 0 {
			return "", fmt.Errorf("argv must be a non-empty list")
		}
		items := make([]string, len(v))
		for i, item := range v {
			s, ok := item.(string)
			if !ok {
				return "", fmt.Errorf("argv item not str: %s", pyRepr(item))
			}
			items[i] = s
		}
		return BuildCommand(items)
	default:
		return "", fmt.Errorf("argv must be a non-empty list")
	}
}

// MSVC rule: backslashes before a quote are doubled; without quotes
// backslashes stay literal (paths like C:\Program Files\...).
func quoteArg(a string) string {
	if a != "" && !strings.ContainsAny(a, " \t\"") {
		return a
	}
	var b strings.Builder
	b.WriteByte('"')
	backslashes := 0
	for _, c := range a {
		switch c {
		case '\\':
			backslashes++
		case '"':
			b.WriteString(strings.Repeat("\\", backslashes*2+1))
			b.WriteByte('"')
			backslashes = 0
		default:
			b.WriteString(strings.Repeat("\\", backslashes))
			b.WriteRune(c)
			backslashes = 0
		}
	}
	b.WriteString(strings.Repeat("\\", backslashes*2))
	b.WriteByte('"')
	return b.String()
}

var (
	driveRe       = regexp.MustCompile(`(?s)^([A-Za-z]):[\\/](.*)$`)
	uncRe         = regexp.MustCompile(`(?s)^\\\\([^\\/]+)[\\/]([^\\/]+)(?:[\\/](.*))?$`)
	sepRe         = regexp.MustCompile(`[\\/]+`)
	driveLetterRe = regexp.MustCompile(`^[A-Za-z]$`)
)

// IsWindowsPath reports whether p is an absolute Windows path
// (drive-letter or UNC).
func IsWindowsPath(p any) bool {
	s, ok := p.(string)
	return ok && (driveRe.MatchString(s) || uncRe.MatchString(s))
}

// NormalizeWindowsPath canonicalizes separators and drive-letter
// case; ".." segments are rejected.
func NormalizeWindowsPath(p string) (string, error) {
	if !IsWindowsPath(p) {
		return "", fmt.Errorf("not an absolute Windows path: %s", pyRepr(p))
	}
	var root, rest string
	isDrive := false
	if m := driveRe.FindStringSubmatch(p); m != nil {
		isDrive = true
		root = strings.ToUpper(m[1]) + ":\\"
		rest = m[2]
	} else {
		u := uncRe.FindStringSubmatch(p)
		// UNC server/share are path segments too: fuzz found
		// \\0\.. keeping a ".." share segment (owner2348).
		if u[1] == ".." || u[1] == "." || u[2] == ".." || u[2] == "." {
			return "", fmt.Errorf("path contains '..': %s", pyRepr(p))
		}
		root = "\\\\" + u[1] + "\\" + u[2] + "\\"
		rest = u[3]
	}
	var parts []string
	for _, seg := range sepRe.Split(rest, -1) {
		if seg != "" && seg != "." {
			parts = append(parts, seg)
		}
	}
	for _, seg := range parts {
		if seg == ".." {
			return "", fmt.Errorf("path contains '..': %s", pyRepr(p))
		}
	}
	if len(parts) > 0 {
		return root + strings.Join(parts, "\\"), nil
	}
	if isDrive {
		return root, nil // C:\ keeps the slash; \\srv\share does not
	}
	return strings.TrimRight(root, "\\"), nil
}

// BuildMountCommand builds (does not run) a flexible-mount command:
// local directory -> subst, UNC -> net use.
func BuildMountCommand(drive, source string) ([]string, error) {
	d := drive
	if strings.HasSuffix(d, ":") {
		d = d[:len(d)-1]
	}
	if !driveLetterRe.MatchString(d) {
		return nil, fmt.Errorf("invalid drive letter: %s", pyRepr(drive))
	}
	if !IsWindowsPath(source) {
		return nil, fmt.Errorf("mount source not absolute Windows path: %s", pyRepr(source))
	}
	src, err := NormalizeWindowsPath(source)
	if err != nil {
		return nil, err
	}
	head := []string{"subst"}
	if strings.HasPrefix(src, "\\\\") {
		head = []string{"net", "use"}
	}
	return append(head, strings.ToUpper(d)+":", src), nil
}

var probeRequired = []string{"target", "mounted", "writable", "written", "readback"}

// ProbeResult mirrors {"status","reasons"}.
type ProbeResult struct {
	Status  string   `json:"status"`
	Reasons []string `json:"reasons"`
}

// EvaluateMountProbe judges a mount read/write readback probe
// {target,mounted,writable,written,readback}: any missing field ->
// unknown; all present and readback matches -> pass; else fail.
func EvaluateMountProbe(probe map[string]any) ProbeResult {
	if probe == nil {
		return ProbeResult{Status: "unknown", Reasons: []string{"probe missing (UNKNOWN)"}}
	}
	var missing []string
	for _, f := range probeRequired {
		if v, ok := probe[f]; !ok || v == nil {
			missing = append(missing, fmt.Sprintf("missing %s (UNKNOWN)", f))
		}
	}
	if len(missing) > 0 {
		return ProbeResult{Status: "unknown", Reasons: missing}
	}
	written, writtenIsStr := probe["written"].(string)
	table := []struct {
		ok     bool
		reason string
	}{
		{IsWindowsPath(probe["target"]),
			fmt.Sprintf("target not Windows path: %s", pyRepr(probe["target"]))},
		{probe["mounted"] == true, "not mounted"},
		{probe["writable"] == true, "not writable"},
		{writtenIsStr && written != "", "written sentinel empty"},
		{probe["readback"] == probe["written"], "readback != written sentinel"},
	}
	reasons := []string{}
	for _, row := range table {
		if !row.ok {
			reasons = append(reasons, row.reason)
		}
	}
	status := "pass"
	if len(reasons) > 0 {
		status = "fail"
	}
	return ProbeResult{Status: status, Reasons: reasons}
}
