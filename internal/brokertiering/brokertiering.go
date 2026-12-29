// Package brokertiering is the Go candidate for plan-5e89ab08:
// cred-broker git-proxy traffic S0 baseline -> S1 tiering -> S2 mirror -> S3 decision.
// Semantics mirror broker_tiering.py (package 8cde410f). Missing measurement
// is nil = unknown, never 0/PASS. Production green still needs new-server
// evidence (broker bytes/60m <1MB and below S0) via red-tests/plan-5e89ab08.py.
package brokertiering

type tierRule struct {
	limit  int64
	name   string
	action string
}

// Single source for tier+action: one lookup serves both Tier and Assess.
var tiers = [...]tierRule{
	{1_000_000, "ok", "allow"},
	{10_000_000, "warn", "stop_multiply"},
	{1<<63 - 1, "block", "stop_nonessential_alert"},
}

type Result struct {
	Tier      string   `json:"tier"`
	Action    string   `json:"action"`
	Stage     string   `json:"stage"`
	Green     bool     `json:"green"`
	BlockedBy []string `json:"blocked_by"`
}

// ruleFor returns the rule for a measurement; ok=false means unknown
// (missing or negative), which must never be treated as 0/PASS.
func ruleFor(bytes60m *int64) (tierRule, bool) {
	if bytes60m == nil || *bytes60m < 0 {
		return tierRule{}, false
	}
	for _, r := range tiers {
		if *bytes60m < r.limit {
			return r, true
		}
	}
	return tiers[len(tiers)-1], true // *bytes60m == max int64
}

func Tier(bytes60m *int64) string {
	if r, ok := ruleFor(bytes60m); ok {
		return r.name
	}
	return "unknown"
}

func Assess(baseline, current *int64, s1Tiering, s2Mirror bool, s3Decision string, s3Applied bool) Result {
	blocked := make([]string, 0, 6)
	hasBaseline := baseline != nil && *baseline != 0
	if !hasBaseline {
		blocked = append(blocked, "S0-baseline-missing")
	}
	if !s1Tiering {
		blocked = append(blocked, "S1-off")
	}
	if !s2Mirror {
		blocked = append(blocked, "S2-off")
	}
	switch {
	case s3Decision == "" || s3Decision == "pending":
		blocked = append(blocked, "S3-awaiting-decision")
	case !s3Applied:
		blocked = append(blocked, "S3-not-applied")
	}
	t, action := "unknown", "unknown"
	if r, ok := ruleFor(current); ok {
		t, action = r.name, r.action
	}
	if t != "ok" {
		blocked = append(blocked, "broker-bytes-tier="+t)
	}
	if hasBaseline && current != nil && *current >= *baseline {
		blocked = append(blocked, "no-reduction-vs-S0")
	}
	stage := "pre-S0"
	switch {
	case s3Applied:
		stage = "S3"
	case s2Mirror:
		stage = "S2"
	case s1Tiering:
		stage = "S1"
	case hasBaseline:
		stage = "S0"
	}
	return Result{Tier: t, Action: action, Stage: stage, Green: len(blocked) == 0, BlockedBy: blocked}
}
