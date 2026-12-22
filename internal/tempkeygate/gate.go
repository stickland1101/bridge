// Package tempkeygate decides when a pooled temporary key stops receiving new
// work (isolation) or leaves the pool entirely (removal). It is deliberately
// pure: callers own the DB/config/keystore mutations, so the same decision can
// run in shadow (log only) or apply mode.
//
// Two safety rules are part of the contract:
//   - in-flight work is never killed: a removal with live leases is downgraded
//     to retire/deferred and only the last release makes it removable;
//   - shadow records always carry a cutover exit that is at most 24h away, so
//     a shadow run cannot silently extend forever.
package tempkeygate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/channelhealth"
	"github.com/stickland1101/bridge/internal/fslock"
)

const (
	DefaultTTL                 = 24 * time.Hour
	DefaultIsolationGrace      = time.Hour
	DefaultProbeFailureLimit   = 3
	DefaultAuthFailureLimit    = 1
	DefaultQuotaFailureLimit   = 2
	DefaultQualityFailureLimit = 2
	DefaultMaxShadowWindow     = 24 * time.Hour

	// HardMaxShadowWindow is the non-negotiable ceiling from the S3 contract.
	HardMaxShadowWindow = 24 * time.Hour

	StatePooled   = "pooled"
	StateIsolated = "isolated"
	StateRetiring = "retiring"
)

type Action string

const (
	ActionHold    Action = "hold"
	ActionIsolate Action = "isolate"
	ActionRemove  Action = "remove"
	ActionRetire  Action = "retire"
)

const (
	ReasonHealthy          = "healthy"
	ReasonTTLExpired       = "ttl_expired"
	ReasonAuthDisabled     = "auth_disabled"
	ReasonQuotaExhausted   = "quota_exhausted"
	ReasonProbeFailures    = "probe_consecutive_failures"
	ReasonQualityIsolated  = "quality_isolated"
	ReasonIsolationGrace   = "isolation_grace_expired"
	ReasonRetiring         = "retiring"
	ReasonRetireDrained    = "retire_drained"
	ReasonInFlightDeferred = "in_flight_deferred"
)

// Entry is one pool row plus the gate evidence. Secret material never enters
// this struct.
type Entry struct {
	Name                string
	EntryRef            string
	Provider            string
	CreatedAtMS         int64
	UpdatedAtMS         int64
	ExpiresAtMS         int64
	State               string
	Classification      channelhealth.Classification
	ConsecutiveFailures int
	QualityFailures     int
	IsolatedAtMS        int64
	IsolateReason       string
	LastFailureAtMS     int64
	RetireAtMS          int64
	InFlight            int
}

// Policy bounds the gate. Zero values fall back to the defaults; MaxShadow is
// always clamped to HardMaxShadowWindow.
type Policy struct {
	TTL                 time.Duration
	IsolationGrace      time.Duration
	ProbeFailureLimit   int
	AuthFailureLimit    int
	QuotaFailureLimit   int
	QualityFailureLimit int
	Shadow              bool
	MaxShadow           time.Duration
}

func DefaultPolicy() Policy {
	return Policy{
		TTL: DefaultTTL, IsolationGrace: DefaultIsolationGrace,
		ProbeFailureLimit:   DefaultProbeFailureLimit,
		AuthFailureLimit:    DefaultAuthFailureLimit,
		QuotaFailureLimit:   DefaultQuotaFailureLimit,
		QualityFailureLimit: DefaultQualityFailureLimit,
		Shadow:              true,
		MaxShadow:           DefaultMaxShadowWindow,
	}
}

// Normalized fills defaults and enforces the 24h shadow ceiling.
func (p Policy) Normalized() Policy {
	if p.TTL <= 0 {
		p.TTL = DefaultTTL
	}
	if p.IsolationGrace < 0 {
		p.IsolationGrace = DefaultIsolationGrace
	}
	if p.ProbeFailureLimit <= 0 {
		p.ProbeFailureLimit = DefaultProbeFailureLimit
	}
	if p.AuthFailureLimit <= 0 {
		p.AuthFailureLimit = DefaultAuthFailureLimit
	}
	if p.QuotaFailureLimit <= 0 {
		p.QuotaFailureLimit = DefaultQuotaFailureLimit
	}
	if p.QualityFailureLimit <= 0 {
		p.QualityFailureLimit = DefaultQualityFailureLimit
	}
	if p.MaxShadow <= 0 || p.MaxShadow > HardMaxShadowWindow {
		p.MaxShadow = HardMaxShadowWindow
	}
	return p
}

// Decision is the would-be gate action for one entry. Shadow decisions keep
// the would-be Action but are never applied by the caller.
type Decision struct {
	Name             string `json:"name"`
	EntryRef         string `json:"entry_ref,omitempty"`
	Provider         string `json:"provider,omitempty"`
	Action           Action `json:"action"`
	Reason           string `json:"reason"`
	Shadow           bool   `json:"shadow"`
	Applied          bool   `json:"applied"`
	Deferred         bool   `json:"deferred,omitempty"`
	InFlight         int    `json:"in_flight,omitempty"`
	GeneratedAtMS    int64  `json:"generated_at_ms"`
	ExpiresAtMS      int64  `json:"expires_at_ms,omitempty"`
	IsolationUntilMS int64  `json:"isolation_until_ms,omitempty"`
	CutoverExitAtMS  int64  `json:"cutover_exit_at_ms"`
}

// Evaluate is the pure gate function. Order matters: an explicit retire or an
// already-isolated row wins over TTL, then TTL, then classification evidence.
func Evaluate(e Entry, p Policy, now time.Time) Decision {
	p = p.Normalized()
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	nowMS := now.UnixMilli()
	d := Decision{
		Name: e.Name, EntryRef: e.EntryRef, Provider: e.Provider,
		GeneratedAtMS: nowMS, Shadow: p.Shadow,
		CutoverExitAtMS: ShadowCutoverExitMS(0, nowMS, p.MaxShadow),
	}
	expires := e.ExpiresAtMS
	if expires <= 0 {
		base := e.CreatedAtMS
		if base <= 0 {
			base = e.UpdatedAtMS
		}
		if base > 0 {
			expires = base + p.TTL.Milliseconds()
		}
	}
	d.ExpiresAtMS = expires

	if e.State == StateRetiring || e.RetireAtMS > 0 {
		return finalize(d, ActionRemove, e.InFlight, p, ReasonRetiring)
	}
	if e.IsolatedAtMS > 0 || e.State == StateIsolated {
		iso := e.IsolatedAtMS
		if iso <= 0 {
			iso = e.UpdatedAtMS
		}
		d.IsolationUntilMS = iso + p.IsolationGrace.Milliseconds()
		if p.IsolationGrace <= 0 || nowMS >= d.IsolationUntilMS {
			return finalize(d, ActionRemove, e.InFlight, p, ReasonIsolationGrace)
		}
		reason := e.IsolateReason
		if reason == "" {
			reason = "isolated"
		}
		d.Action, d.Reason = ActionHold, "isolated:"+reason
		return d
	}
	if expires > 0 && nowMS >= expires {
		return finalize(d, ActionRemove, e.InFlight, p, ReasonTTLExpired)
	}

	switch e.Classification {
	case channelhealth.ClassAuthDisabled:
		if e.ConsecutiveFailures >= p.AuthFailureLimit {
			return finalize(d, ActionIsolate, e.InFlight, p, ReasonAuthDisabled)
		}
	case channelhealth.ClassRateLimited:
		if e.ConsecutiveFailures >= p.QuotaFailureLimit {
			return finalize(d, ActionIsolate, e.InFlight, p, ReasonQuotaExhausted)
		}
	case channelhealth.ClassMalformed, channelhealth.ClassForbidden:
		if e.QualityFailures >= p.QualityFailureLimit {
			return finalize(d, ActionIsolate, e.InFlight, p, ReasonQualityIsolated)
		}
	}
	if e.ConsecutiveFailures >= p.ProbeFailureLimit {
		return finalize(d, ActionRemove, e.InFlight, p, ReasonProbeFailures)
	}
	if e.QualityFailures >= p.QualityFailureLimit {
		return finalize(d, ActionIsolate, e.InFlight, p, ReasonQualityIsolated)
	}

	d.Action, d.Reason = ActionHold, ReasonHealthy
	if e.Classification != "" && e.Classification != channelhealth.ClassOK {
		d.Reason = "below_threshold:" + string(e.Classification)
	}
	return d
}

func finalize(d Decision, action Action, inFlight int, p Policy, reason string) Decision {
	d.Action, d.Reason, d.InFlight = action, reason, inFlight
	if action == ActionRemove && inFlight > 0 {
		d.Action = ActionRetire
		d.Deferred = true
		d.Reason = reason + ":" + ReasonInFlightDeferred
	}
	return d
}

// ShadowCutoverExitMS returns the fixed shadow exit. firstMS anchors the run;
// a zero firstMS anchors at now. The result is always within max of now.
func ShadowCutoverExitMS(firstMS, nowMS int64, max time.Duration) int64 {
	if max <= 0 || max > HardMaxShadowWindow {
		max = HardMaxShadowWindow
	}
	if firstMS <= 0 {
		firstMS = nowMS
	}
	exit := firstMS + max.Milliseconds()
	if ceiling := nowMS + max.Milliseconds(); exit > ceiling {
		exit = ceiling
	}
	return exit
}

// ShadowOverdue reports whether a shadow run that started at firstMS has
// reached its 24h-scale exit and must cut over or stop.
func ShadowOverdue(firstMS, nowMS int64, max time.Duration) bool {
	if firstMS <= 0 {
		return false
	}
	if max <= 0 || max > HardMaxShadowWindow {
		max = HardMaxShadowWindow
	}
	return nowMS >= firstMS+max.Milliseconds()
}

// ShadowRecord is the append-only shadow log line. It is always observational.
type ShadowRecord struct {
	GeneratedAtMS   int64      `json:"generated_at_ms"`
	CutoverExitAtMS int64      `json:"cutover_exit_at_ms"`
	CutoverMaxMS    int64      `json:"cutover_max_ms"`
	CutoverOverdue  bool       `json:"cutover_overdue"`
	Shadow          bool       `json:"shadow"`
	Applied         bool       `json:"applied"`
	Decisions       []Decision `json:"decisions"`
}

// BuildShadowRecord derives a record and clamps its exit to the 24h ceiling.
func BuildShadowRecord(decisions []Decision, firstMS, nowMS int64, max time.Duration) ShadowRecord {
	if max <= 0 || max > HardMaxShadowWindow {
		max = HardMaxShadowWindow
	}
	exit := ShadowCutoverExitMS(firstMS, nowMS, max)
	out := make([]Decision, len(decisions))
	copy(out, decisions)
	for i := range out {
		out[i].Shadow = true
		out[i].Applied = false
		out[i].CutoverExitAtMS = exit
	}
	return ShadowRecord{
		GeneratedAtMS: nowMS, CutoverExitAtMS: exit,
		CutoverMaxMS:   max.Milliseconds(),
		CutoverOverdue: ShadowOverdue(firstMS, nowMS, max),
		Shadow:         true, Applied: false, Decisions: out,
	}
}

// AppendShadowLog appends one JSON line under an adjacent-file flock. It
// refuses a record whose cutover exit is more than 24h away.
func AppendShadowLog(path string, rec ShadowRecord) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("temp-key gate shadow log path empty")
	}
	rec.Shadow, rec.Applied = true, false
	if rec.CutoverExitAtMS-rec.GeneratedAtMS > HardMaxShadowWindow.Milliseconds() {
		return fmt.Errorf("temp-key gate shadow cutover exit exceeds 24h")
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := fslock.Lock(lock, true); err != nil {
		return err
	}
	defer fslock.Unlock(lock)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(line); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// ReadShadowStartMS reads only the first JSONL record to recover the shadow
// anchor after a restart. A missing/empty log returns 0.
func ReadShadowStartMS(path string) int64 {
	f, err := os.Open(strings.TrimSpace(path))
	if err != nil {
		return 0
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	var first struct {
		GeneratedAtMS int64 `json:"generated_at_ms"`
	}
	if err := dec.Decode(&first); err != nil {
		return 0
	}
	return first.GeneratedAtMS
}

// Lease is one in-flight use of a temp key. Release is idempotent.
type Lease struct {
	gate *Gate
	name string
	once sync.Once
}

func (l *Lease) Release() {
	if l == nil || l.gate == nil {
		return
	}
	l.once.Do(func() { l.gate.release(l.name) })
}

// Gate owns the process-local in-flight counts and the shadow anchor.
type Gate struct {
	mu              sync.Mutex
	policy          Policy
	now             func() time.Time
	inflight        map[string]int
	firstShadowAtMS int64
}

func NewGate(p Policy) *Gate {
	return &Gate{
		policy: p.Normalized(), now: func() time.Time { return time.Now().UTC() },
		inflight: map[string]int{},
	}
}

func (g *Gate) Policy() Policy {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.policy
}

// Acquire takes one in-flight lease. The caller must Release it when the
// request finishes; a gate sweep will not remove the key while it is held.
func (g *Gate) Acquire(name string) *Lease {
	name = strings.TrimSpace(name)
	if g == nil || name == "" {
		return &Lease{}
	}
	g.mu.Lock()
	g.inflight[name]++
	g.mu.Unlock()
	return &Lease{gate: g, name: name}
}

func (g *Gate) release(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.inflight[name] <= 1 {
		delete(g.inflight, name)
		return
	}
	g.inflight[name]--
}

func (g *Gate) InFlight(name string) int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.inflight[strings.TrimSpace(name)]
}

// NoteShadowStart keeps the earliest shadow timestamp as the run anchor.
func (g *Gate) NoteShadowStart(ms int64) {
	if g == nil || ms <= 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.firstShadowAtMS == 0 || ms < g.firstShadowAtMS {
		g.firstShadowAtMS = ms
	}
}

func (g *Gate) FirstShadowAtMS() int64 {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.firstShadowAtMS
}

func (g *Gate) Plan(entries []Entry) []Decision {
	return g.PlanAt(entries, g.now())
}

// PlanAt evaluates entries with the live in-flight counts and shadow anchor.
func (g *Gate) PlanAt(entries []Entry, now time.Time) []Decision {
	p := g.Policy()
	now = now.UTC()
	nowMS := now.UnixMilli()
	g.mu.Lock()
	if p.Shadow && g.firstShadowAtMS == 0 {
		g.firstShadowAtMS = nowMS
	}
	first := g.firstShadowAtMS
	counts := make(map[string]int, len(g.inflight))
	for k, v := range g.inflight {
		counts[k] = v
	}
	g.mu.Unlock()

	out := make([]Decision, 0, len(entries))
	for _, e := range entries {
		if counts[e.Name] > e.InFlight {
			e.InFlight = counts[e.Name]
		}
		d := Evaluate(e, p, now)
		d.CutoverExitAtMS = ShadowCutoverExitMS(first, nowMS, p.MaxShadow)
		out = append(out, d)
	}
	return out
}

// ShadowRecord builds the loggable view for decisions at now.
func (g *Gate) ShadowRecord(decisions []Decision, now time.Time) ShadowRecord {
	p := g.Policy()
	return BuildShadowRecord(decisions, g.FirstShadowAtMS(), now.UTC().UnixMilli(), p.MaxShadow)
}
