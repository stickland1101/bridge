package main

import (
	"fmt"
	"time"

	"github.com/stickland1101/bridge/internal/taskshadow"
)

// shadowExitDeadline is the bridge-tdd-4 adjudication gate for every
// registered shadow surface: promoted/deleted verdict or deletion.
var shadowExitDeadline = time.Date(2027, 1, 3, 23, 59, 0, 0, time.UTC)

// shadowSurfaceSeed registers the bridge-tdd-4 shadow surfaces for the
// exit judge. Verdicts stay "shadow" with zero samples until each surface
// is adjudicated promoted/deleted with evidence; the probe must block,
// never pass, while adjudication is outstanding.
func shadowSurfaceSeed() []taskshadow.SurfaceExit {
	entries := make([]taskshadow.SurfaceExit, 0, len(taskshadow.RequiredShadowSurfaces))
	for _, name := range taskshadow.RequiredShadowSurfaces {
		entries = append(entries, taskshadow.SurfaceExit{
			Name: name, Verdict: "shadow", Owner: "7c3a8578",
			Threshold: 20, Deadline: shadowExitDeadline,
		})
	}
	return entries
}

// shadowExitProbeReport is the production entry for the shadow exit gate:
// `bridge flag-audit shadow-exit-probe` prints the machine-readable verdict,
// with the sample gap derived from the seed instead of restated literals.
func shadowExitProbeReport(now time.Time) string {
	seed := shadowSurfaceSeed()
	ok, line := shadowSurfacesExit(seed, now)
	return fmt.Sprintf("shadow-exit-probe surfaces=%d samples=%d/%d deadline=%s %s ok=%v",
		len(seed), seed[0].Samples, seed[0].Threshold, shadowExitDeadline.Format("2006-01-02"), line, ok)
}
