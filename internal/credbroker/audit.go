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
	TS      string `json:"ts"`
	Actor   string `json:"actor"`
	Event   string `json:"event"`
	Entry   string `json:"entry,omitempty"`
	Kind    string `json:"kind,omitempty"`
	TokenID string `json:"token_id,omitempty"`
	Trace   string `json:"trace,omitempty"`
	Session string `json:"session,omitempty"`
	Lane    string `json:"lane,omitempty"`
	Backend string `json:"backend,omitempty"`
	Lease   string `json:"lease,omitempty"`
	Op      string `json:"op,omitempty"`
	Scope   string `json:"scope,omitempty"`
	// GrantType/TargetRef record the policy coordinate that authorized (or was
	// requested for) an operation: "standard" for ordinary grants, "merge" for
	// an explicit merge binding, plus the bound integration ref when present.
	GrantType string `json:"grant_type,omitempty"`
	TargetRef string `json:"target_ref,omitempty"`
	Decision  string `json:"decision,omitempty"`
	Code      string `json:"code,omitempty"`
	Result    string `json:"result,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Repo      string `json:"repo,omitempty"`
	Ref       string `json:"ref,omitempty"`
	// BytesIn/BytesOut are the lane-facing HTTP body bytes of a git
	// exchange (request body in, response body out). They are set on the
	// post-transfer traffic row, never on authorization rows.
	BytesIn  int64 `json:"bytes_in,omitempty"`
	BytesOut int64 `json:"bytes_out,omitempty"`
	// ExpiresAt is the upstream installation-token expiry for direct-fetch
	// exchange audit rows (RFC3339 UTC); never the token value.
	ExpiresAt string `json:"expires_at,omitempty"`
	// Fingerprint is the keystore entry fingerprint hash (value-derived key
	// metadata, not the secret) for direct-fetch exchange audit rows.
	Fingerprint string `json:"fingerprint,omitempty"`
}

// AuditSink is the unified-DB transition hook. The JSONL file remains the
// legacy audit trail while configured; the sink receives the same sanitized
// event row for cred_events (and buffers locally when the DB is unreachable).
type AuditSink interface {
	WriteAuditEvent(Event) error
}

// tokenPattern catches a plaintext capability token anywhere we are about to
// write. Tokens must only ever appear as their sha256 prefix.
var tokenPattern = regexp.MustCompile(`(cbt|cbk|cba|cnb)_[A-Za-z0-9_-]{8,}`)

// secretishPattern catches classic credential shapes that must never reach the
// audit file even if a caller passes them in Detail.
var secretishPattern = regexp.MustCompile(`(?i)(ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-[A-Za-z0-9]{16,}|x-access-token:[^ @]+|://[^/@\s]+:[^/@\s]+@)`)

// Sanitize removes anything that could carry a credential out of an audit
// field: plaintext capability tokens, credential-looking literals and
// URL userinfo. It is applied to every field, so a bug elsewhere cannot turn
// the audit log into a leak.
func Sanitize(s string) string {
	if s == "" {
		return s
	}
	s = tokenPattern.ReplaceAllString(s, "${1}_[redacted]")
	s = secretishPattern.ReplaceAllString(s, "[redacted]")
	return s
}

// AuditLog is an append-only JSONL file (0600). Write failures are returned to
// the caller: the data plane treats them as fail-closed, because "no account of
// the use" is worse than "no use".
type AuditLog struct {
	mu      sync.Mutex
	path    string
	fileOn  bool
	fileSet bool
	sink    AuditSink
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
	return &AuditLog{path: path, fileOn: true}, nil
}

// SetSink attaches the unified cred_events sink. Safe to call before serving.
func (a *AuditLog) SetSink(s AuditSink) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.sink = s
	a.mu.Unlock()
}

// SetFileEnabled switches the legacy JSONL audit file on/off. Dual-write is
// the default; once dash reads the unified DB, operators turn the file off via
// config/env (BRIDGE_CRED_AUDIT_JSONL=off) without changing code paths.
func (a *AuditLog) SetFileEnabled(on bool) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.fileOn = on
	a.fileSet = true
	a.mu.Unlock()
}

// FileEnabled reports whether JSONL audit writes are active.
func (a *AuditLog) FileEnabled() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.fileSet {
		return a.path != ""
	}
	return a.fileOn
}

// Writable reports whether at least one audit destination (legacy JSONL file
// or the unified cred_events sink) can accept a row. Callers use it as the
// audit gate before a mutation: a nil log or a log with both destinations off
// is not writable, and "no account of the use" must fail closed.
func (a *AuditLog) Writable() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// Mirror Write exactly: a configured file only counts when it is on and has
	// a path, otherwise the row would silently go nowhere.
	fileOn := a.fileOn && (a.fileSet || a.path != "")
	return fileOn || a.sink != nil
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

// prepareAuditEvent fills defaults and scrubs every field. Callers hold no
// audit lock while cleaning; clean snapshots registered secrets itself.
func (a *AuditLog) prepareAuditEvent(ev Event) Event {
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
	ev.GrantType = a.clean(ev.GrantType)
	ev.TargetRef = a.clean(ev.TargetRef)
	ev.Code = a.clean(ev.Code)
	ev.Detail = a.clean(ev.Detail)
	ev.Event = a.clean(ev.Event)
	ev.Decision = a.clean(ev.Decision)
	ev.Result = a.clean(ev.Result)
	ev.Repo = a.clean(ev.Repo)
	ev.Ref = a.clean(ev.Ref)
	return ev
}

func (a *AuditLog) appendAuditFile(path string, ev Event) error {
	raw, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("cred-broker: marshal audit row: %w", err)
	}
	raw = append(raw, '\n')
	a.mu.Lock()
	defer a.mu.Unlock()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("cred-broker: open audit log: %w", err)
	}
	if _, err = f.Write(raw); err != nil {
		_ = f.Close()
		return fmt.Errorf("cred-broker: write audit row: %w", err)
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("cred-broker: sync audit row: %w", err)
	}
	if cerr := f.Close(); cerr != nil {
		return fmt.Errorf("cred-broker: close audit row: %w", cerr)
	}
	return nil
}

// Write appends one row. It is safe for concurrent use.
func (a *AuditLog) Write(ev Event) error {
	if a == nil {
		return nil
	}
	ev = a.prepareAuditEvent(ev)

	a.mu.Lock()
	fileOn := a.fileOn && (a.fileSet || a.path != "")
	path := a.path
	sink := a.sink
	a.mu.Unlock()

	var fileErr, sinkErr error
	if fileOn && path != "" {
		fileErr = a.appendAuditFile(path, ev)
	}
	if sink != nil {
		sinkErr = sink.WriteAuditEvent(ev)
	}
	// Dual-write semantics: the JSONL file and the unified sink are two copies
	// of the same audit row. While at least one copy succeeded the row is
	// accounted for; fail closed only when every configured copy failed.
	if !fileOn && sink == nil {
		return nil
	}
	if sink == nil {
		return fileErr
	}
	if !fileOn || path == "" {
		return sinkErr
	}
	if fileErr != nil && sinkErr != nil {
		return fmt.Errorf("%v; %w", fileErr, sinkErr)
	}
	return nil
}

// WriteFileOnly appends one scrubbed row to the transition JSONL file without
// touching the unified sink. DB-transactional keystore writes use it so the
// same mutation is not audited twice in cred_events.
func (a *AuditLog) WriteFileOnly(ev Event) error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	fileOn := a.fileOn && (a.fileSet || a.path != "")
	path := a.path
	a.mu.Unlock()
	if !fileOn || path == "" {
		return nil
	}
	ev = a.prepareAuditEvent(ev)
	return a.appendAuditFile(path, ev)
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
