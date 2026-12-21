// Package transcriptredact removes broker capability material and URL
// userinfo from transcript lines before they are written to durable storage.
//
// The patterns are intentionally structural: a URL keeps its scheme and host,
// a capability token keeps its recognisable prefix, and only the secret part
// becomes [redacted]. Replaced text never contains quotes, backslashes or
// newlines, so redacting a JSONL line cannot break its JSON structure.
//
// No original value is ever returned, logged or counted: Stats only carries
// reason names and counts.
package transcriptredact

import (
	"bufio"
	"io"
	"regexp"
	"strings"
)

// Placeholder is the only replacement text used by this package.
const Placeholder = "[redacted]"

type pattern struct {
	re     *regexp.Regexp
	reason string
	repl   string
}

// Order matters: userinfo and the broker capability path are removed before
// generic token shapes, so a URL is never left with a dangling secret segment.
var patterns = []pattern{
	// https://user:pass@host/... -> https://[redacted]@host/...
	{regexp.MustCompile(`(?i)(https?://)[^/@\s]+@`), "url-userinfo", `${1}` + Placeholder + `@`},
	// Broker capability plane: /v1/cred/... and /v1/git/... keep the host and
	// the plane name, drop everything after it.
	{regexp.MustCompile(`(/v1/(?:cred|git))(?:/[^\s"'\\]*)?`), "broker-capability-path", `${1}/` + Placeholder},
	// x-access-token:<secret> (git over HTTP basic auth helper shape).
	{regexp.MustCompile(`(?i)(x-access-token\s*[:=]\s*)[^\s"',}]+`), "x-access-token", `${1}` + Placeholder},
	// Authorization: Bearer/Basic/Token <secret>.
	{regexp.MustCompile(`(?i)(authorization\s*[:=]\s*)(bearer|basic|token)\s+[^\s"',}]+`), "authorization", `${1}${2} ` + Placeholder},
	// Plain bearer text.
	{regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`), "bearer", `${1}` + Placeholder},
	// Capability tokens: cbt_/cbk_/cba_/cnb_<secret>.
	{regexp.MustCompile(`\b(cbt|cbk|cba|cnb)_[A-Za-z0-9_-]{8,}`), "capability-token", `${1}_` + Placeholder},
}

// RedactLine redacts one line and returns it together with the distinct
// reasons that fired. The trailing newline, field order and all other bytes are
// preserved.
func RedactLine(line []byte) ([]byte, []string) {
	out := string(line)
	var reasons []string
	seen := map[string]bool{}
	for _, p := range patterns {
		if !p.re.MatchString(out) {
			continue
		}
		out = p.re.ReplaceAllString(out, p.repl)
		if !seen[p.reason] {
			seen[p.reason] = true
			reasons = append(reasons, p.reason)
		}
	}
	if len(reasons) == 0 {
		return line, nil
	}
	return []byte(out), reasons
}

// Stats is a value-free redaction summary safe to write to a status file.
type Stats struct {
	Lines    int            `json:"lines"`
	Redacted int            `json:"redacted"`
	Reasons  map[string]int `json:"reasons,omitempty"`
	BytesIn  int64          `json:"bytes_in"`
	BytesOut int64          `json:"bytes_out"`
}

// RedactReader streams r through the redactor into w. It never buffers the
// whole input and never stops at an arbitrary line length (transcripts contain
// very large tool outputs).
func RedactReader(r io.Reader, w io.Writer) (Stats, error) {
	st := Stats{Reasons: map[string]int{}}
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			st.BytesIn += int64(len(line))
			out, reasons := RedactLine(line)
			for _, reason := range reasons {
				st.Reasons[reason]++
			}
			if len(reasons) > 0 {
				st.Redacted++
			}
			if _, werr := w.Write(out); werr != nil {
				return st, werr
			}
			st.BytesOut += int64(len(out))
			st.Lines++
		}
		if err == io.EOF {
			return st, nil
		}
		if err != nil {
			return st, err
		}
	}
}

// RedactString is the in-memory convenience form used by callers that already
// hold one field.
func RedactString(s string) (string, []string) {
	out, reasons := RedactLine([]byte(s))
	if len(reasons) == 0 {
		return s, nil
	}
	return strings.TrimSuffix(string(out), "\n"), reasons
}
