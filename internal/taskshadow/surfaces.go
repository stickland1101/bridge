package taskshadow

import (
	"fmt"
	"strings"
	"time"
)

// RequiredShadowSurfaces are the shadow surfaces that must each reach a
// promoted/deleted verdict before the shadow layer may exit (bridge-tdd-4).
var RequiredShadowSurfaces = []string{"caller", "instabox", "trunk", "laneqshadow"}

// SurfaceExit is one shadow surface's exit evidence. Missing evidence is a
// blocker, never a zero-value pass.
type SurfaceExit struct {
	Name       string
	Verdict    string // promoted | deleted | shadow
	Owner      string
	TrueRow    string
	Samples    int
	Threshold  int
	FalseBlock int
	Deadline   time.Time
}

var surfaceRules = []struct {
	bad    func(string, SurfaceExit) string
	always bool
}{
	{func(n string, e SurfaceExit) string {
		if strings.TrimSpace(e.Owner) == "" {
			return n + ":owner_unset"
		}
		return ""
	}, true},
	{func(n string, e SurfaceExit) string {
		if e.Deadline.IsZero() {
			return n + ":deadline_unset"
		}
		return ""
	}, true},
	{func(n string, e SurfaceExit) string {
		if e.Threshold < 1 {
			return fmt.Sprintf("%s:threshold=%d", n, e.Threshold)
		}
		if e.Samples < e.Threshold {
			return fmt.Sprintf("%s:samples=%d<%d", n, e.Samples, e.Threshold)
		}
		return ""
	}, false},
	{func(n string, e SurfaceExit) string {
		if e.FalseBlock != 0 {
			return fmt.Sprintf("%s:false_block=%d", n, e.FalseBlock)
		}
		return ""
	}, false},
	{func(n string, e SurfaceExit) string {
		if strings.TrimSpace(e.TrueRow) == "" {
			return n + ":true_row_missing"
		}
		return ""
	}, false},
}

// JudgeSurfacesExit is pure; now must be supplied. Promoted surfaces need
// samples>=threshold>=1, zero false blocks and a true-row handle; deleted
// surfaces are exempt from sample/true-row evidence (exit by deletion).
func JudgeSurfacesExit(entries []SurfaceExit, now time.Time) (bool, []string) {
	var blockers []string
	if now.IsZero() {
		blockers = append(blockers, "now_unset")
	}
	byName := map[string]SurfaceExit{}
	for _, e := range entries {
		name := strings.TrimSpace(e.Name)
		if _, dup := byName[name]; dup {
			blockers = append(blockers, name+":duplicate")
			continue
		}
		byName[name] = e
	}
	required := map[string]bool{}
	for _, name := range RequiredShadowSurfaces {
		required[name] = true
		e, ok := byName[name]
		if !ok {
			blockers = append(blockers, name+":missing")
			continue
		}
		if e.Verdict != "promoted" && e.Verdict != "deleted" {
			blockers = append(blockers, name+":verdict="+e.Verdict)
		}
		for _, r := range surfaceRules {
			if r.always || e.Verdict == "promoted" {
				if b := r.bad(name, e); b != "" {
					blockers = append(blockers, b)
				}
			}
		}
	}
	for _, e := range entries {
		if name := strings.TrimSpace(e.Name); !required[name] {
			blockers = append(blockers, name+":unknown_surface")
		}
	}
	return len(blockers) == 0, blockers
}

// ShadowExitAuditLine is the L3 true-row keyword line for the exit verdict.
func ShadowExitAuditLine(ok bool, blockers []string) string {
	return fmt.Sprintf("shadow_exit_ok=%v blockers=%s", ok, strings.Join(blockers, ","))
}
