package credtools

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// EnvWindowTruth is the escape hatch for the credential-window projection.
// Default is on. off/0/false/no makes `cred-lease status` inert: it performs no
// broker read and prints only {"status":"disabled"}.
const EnvWindowTruth = "BRIDGE_CRED_WINDOW_TRUTH"

// Projection statuses. A status is a summary; stale/inconsistent/unknown keep
// the concrete reasons so a caller never has to treat a missing number as 0.
const (
	WindowOK           = "ok"
	WindowStale        = "stale"
	WindowInconsistent = "inconsistent"
	WindowUnknown      = "unknown"
	WindowDisabled     = "disabled"
)

const (
	// WindowExpiresAheadTolerance is how far an observed EXPIRES may be ahead
	// of the broker's value before it is inconsistent rather than clock skew.
	WindowExpiresAheadTolerance = time.Minute
	// WindowExpiresBehindTolerance is how far an observed EXPIRES may lag
	// before it is stale. EXPIRES slides on renewal, so a snapshot is expected
	// to trail by up to one renew interval.
	WindowExpiresBehindTolerance = 15 * time.Minute
)

// Window is the known/unknown projection of EXPIRES, MAX_EXPIRES and
// renew_count. A nil pointer is UNKNOWN and is omitted from JSON; it is never
// synthesized as the zero time or the number 0. A non-nil pointer to 0 is a
// real observed value (renew_count=0 is valid on a fresh capability).
type Window struct {
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	MaxExpiresAt *time.Time `json:"max_expires_at,omitempty"`
	RenewCount   *int       `json:"renew_count,omitempty"`
}

// KnownTime returns nil for the zero time (UNKNOWN) and a UTC pointer
// otherwise. It is the only constructor callers should use for wire times.
func KnownTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// KnownInt returns a pointer to a real integer, including 0.
func KnownInt(n int) *int {
	v := n
	return &v
}

// WindowFrom builds a window from broker metadata. renewKnown distinguishes a
// real renew_count=0 from an absent count (e.g. an env snapshot that does not
// carry the key).
func WindowFrom(expiresAt, maxExpiresAt time.Time, renewCount int, renewKnown bool) Window {
	w := Window{
		ExpiresAt:    KnownTime(expiresAt),
		MaxExpiresAt: KnownTime(maxExpiresAt),
	}
	if renewKnown {
		w.RenewCount = KnownInt(renewCount)
	}
	return w
}

// WindowProjection is the read-only single-source view. Truth fields are
// flattened; observed (the mutable ledger/env snapshot) is nested so the two
// sources can never be confused.
type WindowProjection struct {
	Status       string     `json:"status"`
	Source       string     `json:"source"`
	CapabilityID string     `json:"capability_id,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	MaxExpiresAt *time.Time `json:"max_expires_at,omitempty"`
	RenewCount   *int       `json:"renew_count,omitempty"`
	Observed     *Window    `json:"observed,omitempty"`
	Stale        []string   `json:"stale,omitempty"`
	Inconsistent []string   `json:"inconsistent,omitempty"`
	Unknown      []string   `json:"unknown,omitempty"`
	Problems     []string   `json:"observed_problems,omitempty"`
	Detail       string     `json:"detail,omitempty"`
}

// ProjectWindow compares broker truth with an optional observed snapshot. The
// truth side is authoritative; observed values can only mark it stale or
// inconsistent, never replace it. MAX_EXPIRES is immutable, so any difference
// is significant; EXPIRES slides, so it uses a tolerance.
func ProjectWindow(truth Window, observed *Window) WindowProjection {
	p := WindowProjection{
		Source:       "broker:/v1/capability/self",
		ExpiresAt:    truth.ExpiresAt,
		MaxExpiresAt: truth.MaxExpiresAt,
		RenewCount:   truth.RenewCount,
		Observed:     observed,
	}
	if truth.ExpiresAt == nil {
		p.Unknown = append(p.Unknown, "expires_at")
	}
	if truth.MaxExpiresAt == nil {
		p.Unknown = append(p.Unknown, "max_expires_at")
	}
	if truth.RenewCount == nil {
		p.Unknown = append(p.Unknown, "renew_count")
	}
	if truth.ExpiresAt != nil && truth.MaxExpiresAt != nil && truth.ExpiresAt.After(*truth.MaxExpiresAt) {
		p.Inconsistent = append(p.Inconsistent, "expires_at_after_max_expires_at")
	}
	if truth.RenewCount != nil && *truth.RenewCount < 0 {
		p.Inconsistent = append(p.Inconsistent, "renew_count_negative")
	}

	if observed != nil {
		switch {
		case observed.MaxExpiresAt == nil:
			p.Unknown = append(p.Unknown, "observed.max_expires_at")
		case truth.MaxExpiresAt != nil:
			if observed.MaxExpiresAt.Before(*truth.MaxExpiresAt) {
				p.Stale = append(p.Stale, "observed.max_expires_at_behind")
			} else if observed.MaxExpiresAt.After(*truth.MaxExpiresAt) {
				p.Inconsistent = append(p.Inconsistent, "observed.max_expires_at_ahead")
			}
		}
		if observed.ExpiresAt == nil {
			p.Unknown = append(p.Unknown, "observed.expires_at")
		} else if truth.ExpiresAt != nil {
			if observed.ExpiresAt.After(truth.ExpiresAt.Add(WindowExpiresAheadTolerance)) {
				p.Inconsistent = append(p.Inconsistent, "observed.expires_at_ahead")
			} else if observed.ExpiresAt.Before(truth.ExpiresAt.Add(-WindowExpiresBehindTolerance)) {
				p.Stale = append(p.Stale, "observed.expires_at_behind")
			}
		}
		if observed.RenewCount != nil && truth.RenewCount != nil && *observed.RenewCount != *truth.RenewCount {
			if *observed.RenewCount < *truth.RenewCount {
				p.Stale = append(p.Stale, "observed.renew_count_behind")
			} else {
				p.Inconsistent = append(p.Inconsistent, "observed.renew_count_ahead")
			}
		}
	}

	switch {
	case len(p.Inconsistent) > 0:
		p.Status = WindowInconsistent
	case len(p.Unknown) > 0:
		p.Status = WindowUnknown
	case len(p.Stale) > 0:
		p.Status = WindowStale
	default:
		p.Status = WindowOK
	}
	return p
}

// WindowExitCode maps a projection status to a process code. UNKNOWN is not 0:
// a caller that cannot distinguish it from success would keep a stale window.
func WindowExitCode(status string) int {
	switch status {
	case WindowOK, WindowDisabled:
		return 0
	case WindowStale, WindowInconsistent:
		return 1
	case WindowUnknown:
		return 3
	default:
		return 3
	}
}

// WindowTruthEnabled reads the escape hatch. Only an explicit off value
// disables the broker read.
func WindowTruthEnabled(getenv func(string) string) bool {
	switch strings.ToLower(strings.TrimSpace(getenv(EnvWindowTruth))) {
	case "off", "0", "false", "no":
		return false
	default:
		return true
	}
}

// ParseWindowSnapshot parses a mutable ledger snapshot: either KEY=VALUE env
// lines (export/quotes accepted) or a flat JSON object. Only the three window
// keys are ever retained; a token or any other credential key is ignored by
// construction and never echoed.
func ParseWindowSnapshot(raw []byte) (Window, []string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return parseWindowJSON(trimmed)
	}
	return parseWindowEnv(raw)
}

func parseWindowEnv(raw []byte) (Window, []string) {
	var w Window
	var problems []string
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 4096), 256<<10)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if len(val) >= 2 && (val[0] == '\'' && val[len(val)-1] == '\'' || val[0] == '"' && val[len(val)-1] == '"') {
			val = val[1 : len(val)-1]
		}
		applyWindowKey(key, val, &w, &problems)
	}
	if err := sc.Err(); err != nil {
		problems = append(problems, "snapshot_read_error")
	}
	return w, problems
}

func parseWindowJSON(raw []byte) (Window, []string) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return Window{}, []string{"snapshot_json_invalid"}
	}
	var w Window
	var problems []string
	for k, v := range m {
		var s string
		if err := json.Unmarshal(v, &s); err == nil {
			applyWindowKey(k, s, &w, &problems)
			continue
		}
		var n json.Number
		if err := json.Unmarshal(v, &n); err == nil {
			applyWindowKey(k, n.String(), &w, &problems)
		}
	}
	return w, problems
}

func applyWindowKey(key, val string, w *Window, problems *[]string) {
	switch strings.ToUpper(strings.TrimSpace(key)) {
	case "BRIDGE_CRED_EXPIRES", "EXPIRES_AT", "EXPIRES_AT_MS":
		w.ExpiresAt = parseWindowTime(val, "expires_at", problems)
	case "BRIDGE_CRED_MAX_EXPIRES", "MAX_EXPIRES_AT", "MAX_EXPIRES_AT_MS":
		w.MaxExpiresAt = parseWindowTime(val, "max_expires_at", problems)
	case "BRIDGE_CRED_RENEW_COUNT", "RENEW_COUNT":
		n, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || n < 0 {
			*problems = append(*problems, "renew_count_unparseable")
			return
		}
		w.RenewCount = KnownInt(n)
	}
}

func parseWindowTime(raw, label string, problems *[]string) *time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		*problems = append(*problems, label+":empty")
		return nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		if t.IsZero() || t.Year() <= 1 {
			*problems = append(*problems, label+":zero_treated_as_unknown")
			return nil
		}
		return KnownTime(t)
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if n <= 0 {
			*problems = append(*problems, label+":zero_treated_as_unknown")
			return nil
		}
		// Epoch ms when the value is clearly milliseconds; seconds otherwise.
		if n > 1_000_000_000_000 {
			return KnownTime(time.UnixMilli(n))
		}
		return KnownTime(time.Unix(n, 0))
	}
	*problems = append(*problems, label+":unparseable")
	return nil
}

// WindowSummary is a short, value-free line for logs.
func WindowSummary(p WindowProjection) string {
	parts := []string{"status=" + p.Status}
	if len(p.Unknown) > 0 {
		parts = append(parts, "unknown="+strings.Join(p.Unknown, ","))
	}
	if len(p.Stale) > 0 {
		parts = append(parts, "stale="+strings.Join(p.Stale, ","))
	}
	if len(p.Inconsistent) > 0 {
		parts = append(parts, "inconsistent="+strings.Join(p.Inconsistent, ","))
	}
	return strings.Join(parts, " ")
}
