// Package auditredact removes credential values from JSONL audit rows and
// produces a value-free rotation list.
//
// It is deliberately independent from the broker's own audit writer: the file
// this tool targets (sync-interface/audit.log) is produced by another process,
// so the redaction has to work retroactively and on rows this repository did
// not author. Only fingerprints (sha256 prefix, byte length, field path, line
// range and count) are emitted; the redacted value is never returned, printed
// or logged.
package auditredact

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const Placeholder = "[redacted]"

// Finding is one distinct redacted value. It intentionally contains no value:
// ValueSHA256 is a one-way fingerprint and Bytes is its length.
type Finding struct {
	Path        string `json:"path"`
	Reason      string `json:"reason"`
	ValueSHA256 string `json:"value_sha256"`
	Bytes       int    `json:"bytes"`
	FirstLine   int    `json:"first_line"`
	LastLine    int    `json:"last_line"`
	Count       int    `json:"count"`
}

// Report is the machine-readable result of a scrub. It never includes a
// credential value.
type Report struct {
	Lines    int       `json:"lines"`
	Redacted int       `json:"redacted"`
	Findings []Finding `json:"rotation"`
}

var tokenPatterns = []struct {
	re     *regexp.Regexp
	reason string
}{
	{regexp.MustCompile(`(?:cbt|cbk|cba|cnb)_[A-Za-z0-9_-]{8,}`), "capability-token"},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}\b`), "github-token"},
	{regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}\b`), "github-pat"},
	{regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{16,}\b`), "gitlab-token"},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`), "jwt"},
	{regexp.MustCompile(`(?i)\b(?:sk|pk)-[A-Za-z0-9]{16,}\b`), "api-key"},
	{regexp.MustCompile(`(?i)://[^/@\s:]+:[^/@\s]+@`), "url-userinfo"},
}

var kvSecret = regexp.MustCompile(`(?i)(^|[?&;,\s])([A-Za-z0-9_.-]*(?:token|secret|password|passwd|pat|api[_-]?key|access[_-]?key|private[_-]?key|credential|authorization|bearer)[A-Za-z0-9_.-]*)(\s*[:=]\s*)([^&;,\s]+)`)

// SecretFlag reports whether an argv flag name conventionally carries a
// credential. It deliberately requires a full flag name: a random path such as
// --keyboard-layout is not treated as a secret.
func SecretFlag(flag string) bool {
	f := strings.ToLower(strings.TrimLeft(strings.TrimSpace(flag), "-"))
	if i := strings.IndexByte(f, '='); i >= 0 {
		f = f[:i]
	}
	switch f {
	case "token", "access-token", "auth-token", "api-token", "refresh-token",
		"client-secret", "secret", "password", "passwd", "pat",
		"api-key", "apikey", "api_key", "access-key", "secret-key",
		"private-key", "authorization", "credential", "credentials",
		"bearer", "cnb-token", "gh-token", "github-token":
		return true
	}
	return strings.HasSuffix(f, "-token") || strings.HasSuffix(f, "_token") ||
		strings.HasSuffix(f, "-secret") || strings.HasSuffix(f, "_secret") ||
		strings.HasSuffix(f, "-password") || strings.HasSuffix(f, "_password")
}

func fingerprint(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])[:12]
}

// RedactValue replaces all recognizable credential literals and URL userinfo.
// It never returns the original value in the reason or the report.
func RedactValue(s string) (string, string, bool) {
	out := s
	reason := ""
	for _, p := range tokenPatterns {
		if p.re.MatchString(out) {
			out = p.re.ReplaceAllString(out, Placeholder)
			if reason == "" {
				reason = p.reason
			} else {
				reason += "+" + p.reason
			}
		}
	}
	if kvSecret.MatchString(out) {
		out = kvSecret.ReplaceAllString(out, `${1}${2}${3}`+Placeholder)
		if reason == "" {
			reason = "kv-secret"
		} else if !strings.Contains(reason, "kv-secret") {
			reason += "+kv-secret"
		}
	}
	return out, reason, out != s
}

// RedactArgv redacts credential-bearing argv elements without destroying
// ordinary forensics (repo names, refs and git SHAs stay readable).
func RedactArgv(argv []string) (out []string, reasons []string, changed bool) {
	out = append([]string(nil), argv...)
	reasons = make([]string, len(argv))
	for i := 0; i < len(out); i++ {
		v := out[i]
		// --flag=value / -flag=value
		if j := strings.IndexByte(v, '='); j > 0 && strings.HasPrefix(v, "-") {
			flag := v[:j]
			if SecretFlag(flag) {
				out[i] = flag + "=" + Placeholder
				reasons[i] = "argv-flag:" + strings.ToLower(strings.TrimLeft(flag, "-"))
				changed = true
				continue
			}
		}
		// --flag VALUE
		if strings.HasPrefix(v, "-") && !strings.Contains(v, "=") && SecretFlag(v) {
			reasons[i] = "argv-flag:" + strings.ToLower(strings.TrimLeft(v, "-"))
			if i+1 < len(out) && !strings.HasPrefix(out[i+1], "-") {
				out[i+1] = Placeholder
				reasons[i+1] = reasons[i]
				changed = true
			}
		}
		red, why, ok := RedactValue(out[i])
		if ok {
			out[i] = red
			if reasons[i] == "" {
				reasons[i] = why
			} else if why != "" {
				reasons[i] += "+" + why
			}
			changed = true
		}
	}
	return out, reasons, changed
}

type collector struct {
	report *Report
	byKey  map[string]*Finding
}

func newCollector() *collector {
	return &collector{report: &Report{}, byKey: map[string]*Finding{}}
}

func (c *collector) add(path, reason, value string, line int) {
	if value == "" || value == Placeholder {
		return
	}
	sha := fingerprint(value)
	key := path + "\x00" + reason + "\x00" + sha
	f, ok := c.byKey[key]
	if !ok {
		f = &Finding{Path: path, Reason: reason, ValueSHA256: sha,
			Bytes: len([]byte(value)), FirstLine: line, LastLine: line, Count: 1}
		c.byKey[key] = f
	} else {
		f.Count++
		f.LastLine = line
	}
	c.report.Redacted++
}

func (c *collector) finish() {
	c.report.Findings = c.report.Findings[:0]
	for _, f := range c.byKey {
		c.report.Findings = append(c.report.Findings, *f)
	}
	sort.Slice(c.report.Findings, func(i, j int) bool {
		a, b := c.report.Findings[i], c.report.Findings[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		if a.FirstLine != b.FirstLine {
			return a.FirstLine < b.FirstLine
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.ValueSHA256 < b.ValueSHA256
	})
}

// redactAny walks a decoded JSON value. path is a stable, value-free location.
func (c *collector) redactAny(v any, path string, line int) any {
	switch x := v.(type) {
	case string:
		if strings.HasSuffix(path, "].argv") || strings.Contains(path, ".argv") {
			// handled by redactArgv for whole arrays; keep a scalar fallback
		}
		red, why, ok := RedactValue(x)
		if ok {
			c.add(path, why, x, line)
			return red
		}
		return x
	case []any:
		isArgv := strings.HasSuffix(path, ".argv") || path == "argv"
		if isArgv {
			vals := make([]string, len(x))
			for i, e := range x {
				if s, ok := e.(string); ok {
					vals[i] = s
				}
			}
			red, reasons, changed := RedactArgv(vals)
			if changed {
				for i := range red {
					if red[i] != vals[i] {
						c.add(fmt.Sprintf("%s[%d]", path, i), reasons[i], vals[i], line)
						x[i] = red[i]
					}
				}
			}
		}
		for i := range x {
			if !isArgv {
				x[i] = c.redactAny(x[i], fmt.Sprintf("%s[%d]", path, i), line)
			}
		}
		return x
	case map[string]any:
		for k, e := range x {
			x[k] = c.redactAny(e, path+"."+k, line)
		}
		return x
	default:
		return v
	}
}

// RedactLine redacts one JSONL row and records findings. A non-JSON line is
// still scrubbed textually so a malformed producer cannot bypass the filter.
func RedactLine(line []byte, lineNo int, c *collector) []byte {
	trim := bytes.TrimSuffix(line, []byte("\n"))
	var v any
	dec := json.NewDecoder(bytes.NewReader(trim))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		out, why, ok := RedactValue(string(trim))
		if ok {
			c.add("$text", why, string(trim), lineNo)
		}
		if ok {
			return append([]byte(out), '\n')
		}
		return line
	}
	v = c.redactAny(v, "$", lineNo)
	b, err := json.Marshal(v)
	if err != nil {
		out, why, ok := RedactValue(string(trim))
		if ok {
			c.add("$text", why, string(trim), lineNo)
		}
		return append([]byte(out), '\n')
	}
	return append(b, '\n')
}

// Scrub reads JSONL from r and writes the redacted rows to w. It returns a
// report whose Findings are value-free. maxLine is the scanner buffer limit.
func Scrub(r io.Reader, w io.Writer, maxLine int) (Report, error) {
	if maxLine <= 0 {
		maxLine = 16 << 20
	}
	c := newCollector()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxLine)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := append([]byte(nil), sc.Bytes()...)
		line = append(line, '\n')
		out := RedactLine(line, lineNo, c)
		if _, err := w.Write(out); err != nil {
			return Report{}, err
		}
	}
	if err := sc.Err(); err != nil {
		return Report{}, err
	}
	c.report.Lines = lineNo
	c.finish()
	return *c.report, nil
}

// ScrubFile rewrites path atomically when write is true. The temporary file is
// created in the same directory with mode 0600, fsynced, and renamed over the
// original; on any error the original is untouched.
func ScrubFile(path string, write bool) (Report, error) {
	in, err := os.Open(path)
	if err != nil {
		return Report{}, fmt.Errorf("auditredact: open input: %w", err)
	}
	defer in.Close()
	if !write {
		return Scrub(in, io.Discard, 0)
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".auditredact-*.tmp")
	if err != nil {
		return Report{}, fmt.Errorf("auditredact: create temp: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return Report{}, fmt.Errorf("auditredact: chmod temp: %w", err)
	}
	rep, err := Scrub(in, tmp, 0)
	if err != nil {
		_ = tmp.Close()
		return Report{}, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return Report{}, fmt.Errorf("auditredact: sync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return Report{}, fmt.Errorf("auditredact: close temp: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return Report{}, fmt.Errorf("auditredact: replace input: %w", err)
	}
	return rep, nil
}
