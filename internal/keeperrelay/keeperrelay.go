// Package keeperrelay validates the slim keeper relay contract
// (keeper-relay-slim): after D2 shadow zero-diff, D3 keeper only
// relays — one exec, send SEND packets (dispatch stays in Muse),
// copy REPORT verbatim. No judging/spawn/ssh/deploy/merge/table
// edits in the keeper body. Rollback = restore keeper local judging.
package keeperrelay

import (
	"fmt"
	"strings"
)

// Required relay actions that must remain in the keeper body.
var required = []string{"exec", "SEND", "REPORT"}

// Forbidden judging/execution tokens (lowercase substring match).
var forbidden = []string{
	"spawn", "subagent", "ssh", "部署", "deploy", "merge",
	"判读", "verdict", "task-table", "修代码",
}

type BodyResult struct {
	Slim       bool
	Violations []string
}

func ValidateBody(body string) BodyResult {
	var v []string
	lower := strings.ToLower(body)
	for _, req := range required {
		if !strings.Contains(body, req) && !strings.Contains(lower, strings.ToLower(req)) {
			v = append(v, "missing:"+req)
		}
	}
	for _, bad := range forbidden {
		if strings.Contains(lower, bad) {
			v = append(v, "forbidden:"+bad)
		}
	}
	return BodyResult{Slim: len(v) == 0, Violations: v}
}

// Round is one keeper tick's observable output.
type Round struct {
	Sends  []string
	Report string
}

// Shadow is the D2 comparison of legacy vs relay round.
// Collected=false means not measured: never claim diff_count=0.
type Shadow struct {
	DiffCount int
	Collected bool
}

func CompareRound(legacy, relay Round) Shadow {
	count := func(xs []string) map[string]int {
		m := map[string]int{}
		for _, x := range xs {
			m[x]++
		}
		return m
	}
	a, b := count(legacy.Sends), count(relay.Sends)
	diff := 0
	for k, n := range a {
		if d := n - b[k]; d > 0 {
			diff += d
		}
	}
	for k, n := range b {
		if d := n - a[k]; d > 0 {
			diff += d
		}
	}
	if legacy.Report != relay.Report {
		diff++
	}
	return Shadow{DiffCount: diff, Collected: true}
}

func (s Shadow) ZeroDiff() bool { return s.Collected && s.DiffCount == 0 }

func (s Shadow) Line() string {
	if !s.Collected {
		return "keeper_relay_shadow_diff state=not_collected"
	}
	return fmt.Sprintf("keeper_relay_shadow_diff diff_count=%d", s.DiffCount)
}

type Decision struct {
	Cutover  bool
	Rollback bool
	State    string // not_collected | d2_shadow | d3_relay
}

// DecideCutover: D3 only after >=min collected zero-diff rounds;
// any diff rolls back to keeper local judging.
func DecideCutover(rounds []Shadow, min int) Decision {
	if len(rounds) == 0 {
		return Decision{State: "not_collected"}
	}
	for _, r := range rounds {
		if !r.Collected {
			return Decision{State: "not_collected"}
		}
		if r.DiffCount != 0 {
			return Decision{Rollback: true, State: "d2_shadow"}
		}
	}
	if min <= 0 || len(rounds) < min {
		return Decision{State: "d2_shadow"}
	}
	return Decision{Cutover: true, State: "d3_relay"}
}
