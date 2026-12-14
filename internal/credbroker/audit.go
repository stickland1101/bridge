package credbroker

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Event is one audit row. Field names follow the design doc §2.4. Every field
// is a scalar string: no nested request data can sneak in.
type Event struct {
	TS       string `json:"ts"`
	Actor    string `json:"actor"`
	Event    string `json:"event"`
	Entry    string `json:"entry,omitempty"`
	Kind     string `json:"kind,omitempty"`
	TokenID  string `json:"token_id,omitempty"`
	Trace    string `json:"trace,omitempty"`
	Session  string `json:"session,omitempty"`
	Lane     string `json:"lane,omitempty"`
	Backend  string `json:"backend,omitempty"`
	Lease    string `json:"lease,omitempty"`
	Op       string `json:"op,omitempty"`
	Scope    string `json:"scope,omitempty"`
	Decision string `json:"decision,omitempty"`
	Code     string `json:"code,omitempty"`
	Result   string `json:"result,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// tokenPattern catches a plaintext capability token anywhere we are about to
// write. Tokens must only ever appear as their sha256 prefix.
var tokenPattern = regexp.MustCompile(`(?:cbt|cbk|cba)_[A-Za-z0-9_-]{8,}`)

// secretishPattern catches classic credential shapes that must never reach the
// audit file even if a caller passes them in Detail.
var secretishPattern = regexp.MustCompile(`(?i)(ghp_[A-Za-z0-9]{20,}|ghs_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-[A-Za-z0-9]{16,}|x-access-token:[^ @]+|://[^/@\s]+:[^/@\s]+@)`)

// pemPrivateKeyPattern catches a PEM block even if a caller accidentally puts
// one in Detail. The block is multi-line, so this runs before the line-wise
// generic patterns.
var pemPrivateKeyPattern = regexp.MustCompile(`(?s)-----BEGIN [^-]*PRIVATE KEY-----.*?-----END [^-]*PRIVATE KEY-----`)

// Sanitize removes anything that could carry a credential out of an audit
// field: plaintext capability tokens, credential-looking literals and
// URL userinfo. It is applied to every field, so a bug elsewhere cannot turn
// the audit log into a leak.
func Sanitize(s string) string {
	if s == "" {
		return s
	}
	s = pemPrivateKeyPattern.ReplaceAllString(s, "[redacted-private-key]")
	s = tokenPattern.ReplaceAllString(s, "cbt_[redacted]")
	s = secretishPattern.ReplaceAllString(s, "[redacted]")
	return s
}

// AuditLog is an append-only JSONL file (0600). Write failures are returned to
// the caller: the data plane treats them as fail-closed, because "no account of
// the use" is worse than "no use".
type AuditLog struct {
	mu      sync.Mutex
	path    string
	secrets []string // exact credential values to scrub; never written
}

func OpenAuditLog(path string) (*AuditLog, error) {
	if path == "" {
		return &AuditLog{}, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("cred-broker: audit dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("cred-broker: open audit log: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("cred-broker: close audit log: %w", err)
	}
	return &AuditLog{path: path}, nil
}

// AddSecret registers a credential value to be scrubbed from every audit row.
// The value is kept in memory only for redaction; it is never written.
func (a *AuditLog) AddSecret(v string) {
	v = strings.TrimSpace(v)
	if v == "" || len(v) < 8 {
		return
	}
	a.mu.Lock()
	for _, existing := range a.secrets {
		if existing == v {
			a.mu.Unlock()
			return
		}
	}
	a.secrets = append(a.secrets, v)
	a.mu.Unlock()
}

// Write appends one row. It is safe for concurrent use.
func (a *AuditLog) Write(ev Event) error {
	if a == nil {
		return nil
	}
	if ev.TS == "" {
		ev.TS = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if ev.Actor == "" {
		ev.Actor = "lane"
	}
	ev.Entry = a.clean(ev.Entry)
	ev.Kind = a.clean(ev.Kind)
	ev.TokenID = a.clean(ev.TokenID)
	ev.Trace = a.clean(ev.Trace)
	ev.Session = a.clean(ev.Session)
	ev.Lane = a.clean(ev.Lane)
	ev.Backend = a.clean(ev.Backend)
	ev.Lease = a.clean(ev.Lease)
	ev.Op = a.clean(ev.Op)
	ev.Scope = a.clean(ev.Scope)
	ev.Code = a.clean(ev.Code)
	ev.Detail = a.clean(ev.Detail)
	ev.Event = a.clean(ev.Event)
	ev.Decision = a.clean(ev.Decision)
	ev.Result = a.clean(ev.Result)

	raw, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("cred-broker: marshal audit row: %w", err)
	}
	raw = append(raw, '\n')

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.path == "" {
		return nil
	}
	f, err := os.OpenFile(a.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("cred-broker: open audit log: %w", err)
	}
	defer f.Close()
	if _, err := f.Write(raw); err != nil {
		return fmt.Errorf("cred-broker: write audit row: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("cred-broker: sync audit row: %w", err)
	}
	return nil
}

// clean applies exact-secret scrubbing first (a credential may contain
// characters the regexes do not know about), then the generic sanitizers.
func (a *AuditLog) clean(s string) string {
	if s == "" {
		return s
	}
	a.mu.Lock()
	secrets := append([]string(nil), a.secrets...)
	a.mu.Unlock()
	for _, sec := range secrets {
		s = strings.ReplaceAll(s, sec, "[redacted]")
	}
	return Sanitize(s)
}
