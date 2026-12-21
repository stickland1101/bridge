// Package telemetry defines the read-only executor memory telemetry contract.
//
// The wire shape deliberately uses nullable fields: a missing or unreadable
// value is represented by null/omitted, never by a fabricated zero.  Synthetic
// estimates (for example an est_mb workload hint) carry an explicit source and
// synthetic flag and are never promoted to measured MemTotal/MemAvailable.
package telemetry

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	// SourceMeasured is a real executor /v1/health measurement.
	SourceMeasured = "measured"
	// SourceSynthetic is an estimate; Synthetic is true and measured fields
	// must remain nil unless separately measured.
	SourceSynthetic = "synthetic"
	// SourceLegacy is a best-effort read of an old health payload with no
	// telemetry timestamp/capture contract.
	SourceLegacy = "legacy"
	// SourceProviderStatus is provider-status JSON (possibly estimated).
	SourceProviderStatus = "provider_status"
	// SourceMissing is an absent/empty telemetry observation.
	SourceMissing = "missing"
)

// DefaultStaleAfter is the read-side freshness window for executor telemetry.
// Staleness is always evaluated against a caller-supplied clock; it is not
// persisted because the same snapshot becomes stale as time passes.
const DefaultStaleAfter = 2 * time.Minute

// Snapshot is one executor telemetry observation. Pointer fields preserve the
// distinction between "not reported/unknown" (nil -> JSON null) and a real
// zero (for example load1=0 or acp_sessions=0).
type Snapshot struct {
	Backend        string   `json:"backend,omitempty"`
	CapturedAtMS   *int64   `json:"captured_at_ms"`
	Source         string   `json:"source"`
	Synthetic      bool     `json:"synthetic,omitempty"`
	MemTotalMB     *int64   `json:"mem_total_mb"`
	MemAvailMB     *int64   `json:"mem_avail_mb"`
	Load1          *float64 `json:"load1"`
	ACPSessions    *int64   `json:"acp_sessions"`
	EstimatedMemMB *int64   `json:"estimated_mem_mb,omitempty"`
	// 帧口径（旧执行端不报，omitempty 保持兼容）：内存来源、PSI、每核负载、
	// boot_id。指针字段沿用“缺失≠0”的约定。
	MemSource         string   `json:"mem_source,omitempty"`
	PressureSome10    *float64 `json:"pressure_some10,omitempty"`
	PressureFull10    *float64 `json:"pressure_full10,omitempty"`
	PressureCPUSome10 *float64 `json:"pressure_cpu_some10,omitempty"`
	PressureCPUFull10 *float64 `json:"pressure_cpu_full10,omitempty"`
	LoadPerCPU        *float64 `json:"load_per_cpu,omitempty"`
	BootID            string   `json:"boot_id,omitempty"`
}

// View is a read-only dash/placement projection with staleness derived at the
// requested clock. It is informational only and never feeds scheduling.
type View struct {
	Backend           string   `json:"backend,omitempty"`
	CapturedAtMS      *int64   `json:"captured_at_ms"`
	AgeS              *int64   `json:"age_s,omitempty"`
	Stale             bool     `json:"stale"`
	StaleReason       string   `json:"stale_reason,omitempty"`
	Source            string   `json:"source"`
	Synthetic         bool     `json:"synthetic,omitempty"`
	Complete          bool     `json:"complete"`
	MemTotalMB        *int64   `json:"mem_total_mb"`
	MemAvailMB        *int64   `json:"mem_avail_mb"`
	Load1             *float64 `json:"load1"`
	ACPSessions       *int64   `json:"acp_sessions"`
	EstimatedMemMB    *int64   `json:"estimated_mem_mb,omitempty"`
	MemPct            *float64 `json:"mem_pct,omitempty"`
	MemSource         string   `json:"mem_source,omitempty"`
	PressureSome10    *float64 `json:"pressure_some10,omitempty"`
	PressureFull10    *float64 `json:"pressure_full10,omitempty"`
	PressureCPUSome10 *float64 `json:"pressure_cpu_some10,omitempty"`
	PressureCPUFull10 *float64 `json:"pressure_cpu_full10,omitempty"`
	LoadPerCPU        *float64 `json:"load_per_cpu,omitempty"`
	BootID            string   `json:"boot_id,omitempty"`
}

// NewMeasured builds a measured snapshot without turning unavailable values
// into zero. totalOK/availOK/loadOK/sessionsOK indicate presence explicitly.
func NewMeasured(backend string, capturedAtMS int64, totalMB int64, totalOK bool, availMB int64, availOK bool, load1 float64, loadOK bool, acpSessions int64, sessionsOK bool) Snapshot {
	s := Snapshot{Backend: strings.TrimSpace(backend), Source: SourceMeasured}
	if capturedAtMS > 0 {
		ts := capturedAtMS
		s.CapturedAtMS = &ts
	}
	if totalOK && totalMB >= 0 {
		v := totalMB
		s.MemTotalMB = &v
	}
	if availOK && availMB >= 0 {
		v := availMB
		s.MemAvailMB = &v
	}
	if loadOK && load1 >= 0 {
		v := load1
		s.Load1 = &v
	}
	if sessionsOK && acpSessions >= 0 {
		v := acpSessions
		s.ACPSessions = &v
	}
	return s
}

// SyntheticFromEstimate records an explicit workload estimate (est_mb). It
// never populates MemTotal/MemAvail and is always marked synthetic.
func SyntheticFromEstimate(backend string, capturedAtMS int64, estMB int64) Snapshot {
	s := Snapshot{Backend: strings.TrimSpace(backend), Source: SourceSynthetic, Synthetic: true}
	if capturedAtMS > 0 {
		ts := capturedAtMS
		s.CapturedAtMS = &ts
	}
	if estMB > 0 {
		v := estMB
		s.EstimatedMemMB = &v
	}
	return s
}

// Missing returns an explicitly absent observation.
func Missing(backend string) Snapshot {
	return Snapshot{Backend: strings.TrimSpace(backend), Source: SourceMissing}
}

// Normalize canonicalizes source names, enforces the missing-not-zero and
// synthetic rules, and clears invalid pointer values.
func Normalize(s Snapshot) Snapshot {
	s.Backend = strings.TrimSpace(s.Backend)
	s.Source = normalizeSource(s.Source)
	if s.CapturedAtMS != nil && *s.CapturedAtMS <= 0 {
		s.CapturedAtMS = nil
	}
	if s.MemTotalMB != nil && *s.MemTotalMB < 0 {
		s.MemTotalMB = nil
	}
	if s.MemAvailMB != nil && *s.MemAvailMB < 0 {
		s.MemAvailMB = nil
	}
	if s.Load1 != nil && *s.Load1 < 0 {
		s.Load1 = nil
	}
	for _, p := range []**float64{&s.PressureSome10, &s.PressureFull10, &s.PressureCPUSome10, &s.PressureCPUFull10, &s.LoadPerCPU} {
		if *p != nil && **p < 0 {
			*p = nil
		}
	}
	if s.ACPSessions != nil && *s.ACPSessions < 0 {
		s.ACPSessions = nil
	}
	if s.EstimatedMemMB != nil && *s.EstimatedMemMB <= 0 {
		s.EstimatedMemMB = nil
	}
	if s.EstimatedMemMB != nil {
		s.Synthetic = true
	}
	if s.Synthetic {
		s.Source = SourceSynthetic
	}
	if s.Source == "" {
		switch {
		case s.Synthetic || s.EstimatedMemMB != nil:
			s.Source = SourceSynthetic
		case s.MemTotalMB != nil || s.MemAvailMB != nil || s.Load1 != nil || s.ACPSessions != nil:
			s.Source = SourceMeasured
		default:
			s.Source = SourceMissing
		}
	}
	return s
}

func normalizeSource(src string) string {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case SourceMeasured, "measure", "probe", "health":
		return SourceMeasured
	case SourceSynthetic, "estimated", "estimate", "est", "est_mb":
		return SourceSynthetic
	case SourceLegacy, "old":
		return SourceLegacy
	case SourceProviderStatus, "provider", "provider-status":
		return SourceProviderStatus
	case SourceMissing, "unavailable", "unknown", "empty", "null":
		return SourceMissing
	default:
		return ""
	}
}

// Evaluate derives freshness/staleness for a snapshot at now. A missing
// timestamp is stale with stale_reason="missing_timestamp"; a completely
// absent snapshot is stale with stale_reason="missing".
func Evaluate(s Snapshot, now time.Time, staleAfter time.Duration) View {
	s = Normalize(s)
	if staleAfter <= 0 {
		staleAfter = DefaultStaleAfter
	}
	v := View{
		Backend: s.Backend, CapturedAtMS: s.CapturedAtMS, Source: s.Source,
		Synthetic: s.Synthetic, MemTotalMB: s.MemTotalMB, MemAvailMB: s.MemAvailMB,
		Load1: s.Load1, ACPSessions: s.ACPSessions, EstimatedMemMB: s.EstimatedMemMB,
		MemSource: s.MemSource, PressureSome10: s.PressureSome10, PressureFull10: s.PressureFull10,
		PressureCPUSome10: s.PressureCPUSome10, PressureCPUFull10: s.PressureCPUFull10,
		LoadPerCPU: s.LoadPerCPU, BootID: s.BootID,
		Complete: s.Source == SourceMeasured && !s.Synthetic &&
			s.CapturedAtMS != nil && s.MemTotalMB != nil && s.MemAvailMB != nil &&
			s.Load1 != nil && s.ACPSessions != nil,
	}
	if s.Source == SourceMissing {
		v.Stale = true
		v.StaleReason = "missing"
		return v
	}
	if s.CapturedAtMS == nil {
		v.Stale = true
		v.StaleReason = "missing_timestamp"
		return v
	}
	age := now.Sub(time.UnixMilli(*s.CapturedAtMS))
	if age < 0 {
		age = 0
	}
	ageS := int64(age / time.Second)
	v.AgeS = &ageS
	if age > staleAfter {
		v.Stale = true
		v.StaleReason = "age_exceeded"
	}
	return v
}

type healthWire struct {
	Name        string          `json:"name"`
	Telemetry   json.RawMessage `json:"telemetry"`
	MemTotalMB  *int64          `json:"mem_total_mb"`
	MemAvailMB  *int64          `json:"mem_avail_mb"`
	Load1       *float64        `json:"load1"`
	Sessions    *int64          `json:"sessions"`
	ACPSessions *int64          `json:"acp_sessions"`
	MemPct      *float64        `json:"mem_pct"`
	EstMB       *int64          `json:"est_mb"`
	TelemetryTS *int64          `json:"telemetry_ts"`
	Synthetic   *bool           `json:"synthetic"`
}

type snapshotWire struct {
	Backend           string   `json:"backend"`
	CapturedAtMS      *int64   `json:"captured_at_ms"`
	TelemetryTS       *int64   `json:"telemetry_ts"`
	Source            string   `json:"source"`
	Synthetic         bool     `json:"synthetic"`
	MemTotalMB        *int64   `json:"mem_total_mb"`
	MemAvailMB        *int64   `json:"mem_avail_mb"`
	Load1             *float64 `json:"load1"`
	ACPSessions       *int64   `json:"acp_sessions"`
	Sessions          *int64   `json:"sessions"`
	EstimatedMemMB    *int64   `json:"estimated_mem_mb"`
	EstMB             *int64   `json:"est_mb"`
	MemSource         string   `json:"mem_source"`
	PressureSome10    *float64 `json:"pressure_some10"`
	PressureFull10    *float64 `json:"pressure_full10"`
	PressureCPUSome10 *float64 `json:"pressure_cpu_some10"`
	PressureCPUFull10 *float64 `json:"pressure_cpu_full10"`
	LoadPerCPU        *float64 `json:"load_per_cpu"`
	BootID            string   `json:"boot_id"`
}

// ParseHealthJSON parses one /v1/health body into the telemetry snapshot.
// New backends carry a nested "telemetry" object with captured_at_ms. Old
// backends fall back to top-level fields, are marked SourceLegacy and remain
// stale-by-missing-timestamp (never pretending to be fresh).
func ParseHealthJSON(backend string, raw []byte) (Snapshot, error) {
	backend = strings.TrimSpace(backend)
	if len(strings.TrimSpace(string(raw))) == 0 {
		return Missing(backend), nil
	}
	var hw healthWire
	if err := json.Unmarshal(raw, &hw); err != nil {
		return Missing(backend), fmt.Errorf("telemetry: decode health: %w", err)
	}
	if backend == "" {
		backend = strings.TrimSpace(hw.Name)
	}

	nested := strings.TrimSpace(string(hw.Telemetry))
	if nested != "" && nested != "null" {
		var sw snapshotWire
		if err := json.Unmarshal(hw.Telemetry, &sw); err != nil {
			return Missing(backend), fmt.Errorf("telemetry: decode nested snapshot: %w", err)
		}
		capAt := sw.CapturedAtMS
		if capAt == nil {
			capAt = sw.TelemetryTS
		}
		sessions := sw.ACPSessions
		if sessions == nil {
			sessions = sw.Sessions
		}
		est := sw.EstimatedMemMB
		if est == nil {
			est = sw.EstMB
		}
		s := Snapshot{
			Backend: backend, CapturedAtMS: capAt, Source: sw.Source,
			Synthetic: sw.Synthetic, MemTotalMB: sw.MemTotalMB,
			MemAvailMB: sw.MemAvailMB, Load1: sw.Load1,
			ACPSessions: sessions, EstimatedMemMB: est,
			MemSource: sw.MemSource, PressureSome10: sw.PressureSome10, PressureFull10: sw.PressureFull10,
			PressureCPUSome10: sw.PressureCPUSome10, PressureCPUFull10: sw.PressureCPUFull10,
			LoadPerCPU: sw.LoadPerCPU, BootID: sw.BootID,
		}
		return Normalize(s), nil
	}

	// Legacy fallback: top-level health fields have no capture timestamp and
	// no explicit presence contract, so the result stays legacy + stale.
	// Old health backends emitted 0 for unreadable memory with no presence
	// contract; treat non-positive legacy memory values as missing. New
	// nested telemetry preserves explicit zero values.
	legacyTotal, legacyAvail := hw.MemTotalMB, hw.MemAvailMB
	if legacyTotal != nil && *legacyTotal <= 0 {
		legacyTotal = nil
	}
	if legacyAvail != nil && *legacyAvail <= 0 {
		legacyAvail = nil
	}
	s := Snapshot{
		Backend: backend, Source: SourceLegacy,
		MemTotalMB: legacyTotal, MemAvailMB: legacyAvail,
		Load1: hw.Load1, ACPSessions: hw.ACPSessions,
		EstimatedMemMB: hw.EstMB,
	}
	if s.ACPSessions == nil {
		s.ACPSessions = hw.Sessions
	}
	if hw.TelemetryTS != nil {
		s.CapturedAtMS = hw.TelemetryTS
	}
	if hw.Synthetic != nil {
		s.Synthetic = *hw.Synthetic
	}
	// A top-level mem_pct is not raw memory; only carry it into a synthetic
	// provider-status snapshot when no raw fields exist.
	if s.MemTotalMB == nil && s.MemAvailMB == nil && hw.MemPct != nil {
		s.Source = SourceSynthetic
		s.Synthetic = true
	}
	s = Normalize(s)
	if s.Source == SourceMeasured {
		// A legacy top-level payload without an explicit timestamp must not
		// become measured/fresh.
		s.Source = SourceLegacy
	}
	if s.MemTotalMB == nil && s.MemAvailMB == nil && s.Load1 == nil &&
		s.ACPSessions == nil && s.EstimatedMemMB == nil {
		s.Source = SourceMissing
	}
	return s, nil
}
