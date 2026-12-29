// Package deletemerged judges Delete-merged arming and SLA breaches.
// Missing env passthrough means not armed (fail-closed).
package deletemerged

import "sort"

// Env is the passthrough state of the three delete-merged switches.
// Empty string means the variable was not passed through to the broker.
type Env struct {
	Gate         string // BRIDGE_CRED_BRANCH_DELETE_GATE
	True         string // BRIDGE_CRED_BRANCH_DELETE_TRUE
	DeleteMerged string // BRIDGE_CRED_DELETE_MERGED
}

// Branch is a merged branch awaiting deletion.
type Branch struct {
	Name     string
	AgeHours float64
}

// Result is the binary arming verdict plus SLA breaches.
type Result struct {
	Armed    bool
	Reason   string
	Breaches []string
}

var trueValues = map[string]bool{"1": true, "on": true, "true": true}

// Judge reports armed only when GATE=enforce, TRUE is armed and
// DELETE_MERGED is set and not "off". Missing passthrough is not armed.
func Judge(env Env, branches []Branch, slaHours float64) Result {
	armed := env.Gate == "enforce" && trueValues[env.True] &&
		env.DeleteMerged != "" && env.DeleteMerged != "off"
	reason := "not-armed: missing or disabled env passthrough"
	if armed {
		reason = "armed"
	}
	return Result{Armed: armed, Reason: reason, Breaches: breaches(branches, slaHours)}
}

func breaches(branches []Branch, slaHours float64) []string {
	var out []string
	for _, b := range branches {
		if b.AgeHours > slaHours {
			out = append(out, b.Name)
		}
	}
	sort.Strings(out)
	return out
}
