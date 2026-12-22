package branchcleanup

import (
	"fmt"
	"time"
)

// SLAState is the closed determination for one branch's age against its
// naming-class policy. Unknown is explicit and never treated as a pass.
type SLAState string

const (
	SLAExempt  SLAState = "exempt"  // class has no age SLA (integration/protected)
	SLAOK      SLAState = "ok"      // inside the warn window
	SLAWarn    SLAState = "warn"    // at/after warn, before max
	SLABreach  SLAState = "breach"  // at/after max
	SLAUnknown SLAState = "unknown" // no trustworthy age evidence
)

// SLARule is the age window for one naming class. Exempt classes ignore both
// durations.
type SLARule struct {
	WarnAfter time.Duration `json:"-"`
	MaxAge    time.Duration `json:"-"`
	Exempt    bool          `json:"exempt,omitempty"`
}

// SLAPolicy maps every member of the naming closed set to exactly one rule.
type SLAPolicy map[NameClass]SLARule

// DefaultSLAPolicy returns a fresh copy of the built-in windows. The values are
// policy estimates (no measured branch-lifetime data yet), registered in
// docs/lifecycle-registry.md and documented in docs/branch-naming-sla.md.
func DefaultSLAPolicy() SLAPolicy {
	return SLAPolicy{
		NameClassIntegration: {Exempt: true},
		NameClassProtected:   {Exempt: true},
		NameClassCheckpoint:  {WarnAfter: 24 * time.Hour, MaxAge: 72 * time.Hour},
		NameClassFix:         {WarnAfter: 7 * 24 * time.Hour, MaxAge: 14 * 24 * time.Hour},
		NameClassFeat:        {WarnAfter: 7 * 24 * time.Hour, MaxAge: 14 * 24 * time.Hour},
		NameClassInvestigate: {WarnAfter: 72 * time.Hour, MaxAge: 7 * 24 * time.Hour},
		NameClassCrawl:       {WarnAfter: 7 * 24 * time.Hour, MaxAge: 14 * 24 * time.Hour},
		NameClassUnknown:     {WarnAfter: 7 * 24 * time.Hour, MaxAge: 14 * 24 * time.Hour},
	}
}

// Validate proves the policy is exactly the closed set (no missing or extra
// class) and that every window is sane. Exempt rules need no window.
func (p SLAPolicy) Validate() error {
	if len(p) != len(nameClassOrder) {
		return fmt.Errorf("branch SLA policy: %d rules for %d closed-set classes", len(p), len(nameClassOrder))
	}
	for c := range p {
		if !IsNameClass(c) {
			return fmt.Errorf("branch SLA policy: class %q is not in the closed set", c)
		}
	}
	for _, c := range nameClassOrder {
		r, ok := p[c]
		if !ok {
			return fmt.Errorf("branch SLA policy: missing class %q", c)
		}
		if r.Exempt {
			continue
		}
		if r.WarnAfter < 0 {
			return fmt.Errorf("branch SLA policy: %s warn window is negative", c)
		}
		if r.MaxAge <= 0 || r.MaxAge < r.WarnAfter {
			return fmt.Errorf("branch SLA policy: %s max %s must be positive and >= warn %s", c, r.MaxAge, r.WarnAfter)
		}
	}
	return nil
}

// SLARuleEntry is the deterministic JSON form of one policy rule.
type SLARuleEntry struct {
	Class            NameClass `json:"class"`
	Exempt           bool      `json:"exempt,omitempty"`
	WarnAfterSeconds int64     `json:"warn_after_seconds,omitempty"`
	MaxAgeSeconds    int64     `json:"max_age_seconds,omitempty"`
}

// Entries returns the policy in closed-set order (stable JSON output).
func (p SLAPolicy) Entries() []SLARuleEntry {
	out := make([]SLARuleEntry, 0, len(nameClassOrder))
	for _, c := range nameClassOrder {
		r := p[c]
		e := SLARuleEntry{Class: c, Exempt: r.Exempt}
		if !r.Exempt {
			e.WarnAfterSeconds = int64(r.WarnAfter / time.Second)
			e.MaxAgeSeconds = int64(r.MaxAge / time.Second)
		}
		out = append(out, e)
	}
	return out
}

// SLAInput is one branch plus whatever last-commit evidence the caller has.
// A zero LastCommit means "not known" and is never guessed.
type SLAInput struct {
	Branch     string
	LastCommit time.Time
}

// SLADetermination is the machine-readable naming + SLA outcome.
type SLADetermination struct {
	Branch           string    `json:"branch"`
	Ref              string    `json:"ref"`
	Class            NameClass `json:"class"`
	NamingOK         bool      `json:"naming_ok"`
	Protected        bool      `json:"protected,omitempty"`
	Integration      bool      `json:"integration,omitempty"`
	LastCommitUnix   int64     `json:"last_commit_unix,omitempty"`
	HasAge           bool      `json:"has_age"`
	AgeSeconds       int64     `json:"age_seconds,omitempty"`
	Status           SLAState  `json:"sla_status"`
	WarnAfterSeconds int64     `json:"warn_after_seconds,omitempty"`
	MaxAgeSeconds    int64     `json:"max_age_seconds,omitempty"`
	Action           string    `json:"action"`
	Reason           string    `json:"reason,omitempty"`
}

// DetermineSLA applies the policy to one branch. Branch names and the policy
// are validated: bad input is an error, not an unknown determination.
func DetermineSLA(in SLAInput, now time.Time, policy SLAPolicy) (SLADetermination, error) {
	if err := policy.Validate(); err != nil {
		return SLADetermination{}, err
	}
	bn, err := ClassifyBranchName(in.Branch)
	if err != nil {
		return SLADetermination{}, err
	}
	rule := policy[bn.Class]
	det := SLADetermination{
		Branch:      bn.Branch,
		Ref:         bn.Ref,
		Class:       bn.Class,
		NamingOK:    bn.Class != NameClassUnknown,
		Protected:   bn.Protected,
		Integration: bn.Integration,
		Status:      SLAUnknown,
		Action:      "supply-last-commit-evidence",
	}
	if !rule.Exempt {
		det.WarnAfterSeconds = int64(rule.WarnAfter / time.Second)
		det.MaxAgeSeconds = int64(rule.MaxAge / time.Second)
	}
	if in.LastCommit.IsZero() {
		det.Reason = "missing last-commit evidence"
		if rule.Exempt {
			det.Status, det.Action = SLAExempt, "none"
		}
		return det, nil
	}
	det.LastCommitUnix = in.LastCommit.Unix()
	if in.LastCommit.After(now) {
		det.Reason = "last-commit is in the future (clock skew)"
		if rule.Exempt {
			det.Status, det.Action = SLAExempt, "none"
		}
		return det, nil
	}
	age := now.Sub(in.LastCommit)
	det.HasAge = true
	det.AgeSeconds = int64(age / time.Second)
	switch {
	case rule.Exempt:
		det.Status, det.Action = SLAExempt, "none"
	case age >= rule.MaxAge:
		det.Status, det.Action = SLABreach, "cleanup-review"
	case age >= rule.WarnAfter:
		det.Status, det.Action = SLAWarn, "notify-owner"
	default:
		det.Status, det.Action = SLAOK, "none"
	}
	return det, nil
}

// DetermineAll preserves input order and stops on the first invalid input.
func DetermineAll(inputs []SLAInput, now time.Time, policy SLAPolicy) ([]SLADetermination, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	out := make([]SLADetermination, 0, len(inputs))
	for _, in := range inputs {
		det, err := DetermineSLA(in, now, policy)
		if err != nil {
			return nil, err
		}
		out = append(out, det)
	}
	return out, nil
}

// SLASummary is the aggregate used by the CLI and report.
type SLASummary struct {
	Total            int `json:"total"`
	Exempt           int `json:"exempt"`
	OK               int `json:"ok"`
	Warn             int `json:"warn"`
	Breach           int `json:"breach"`
	Unknown          int `json:"unknown"`
	NamingViolations int `json:"naming_violations"`
}

// SummarizeSLA counts determinations by state. Naming violations are counted
// independently of the SLA state.
func SummarizeSLA(dets []SLADetermination) SLASummary {
	var s SLASummary
	for _, d := range dets {
		s.Total++
		switch d.Status {
		case SLAExempt:
			s.Exempt++
		case SLAOK:
			s.OK++
		case SLAWarn:
			s.Warn++
		case SLABreach:
			s.Breach++
		case SLAUnknown:
			s.Unknown++
		}
		if !d.NamingOK {
			s.NamingViolations++
		}
	}
	return s
}
