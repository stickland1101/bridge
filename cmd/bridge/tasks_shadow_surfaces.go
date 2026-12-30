package main

import (
	"time"

	"github.com/stickland1101/bridge/internal/taskshadow"
)

// shadowSurfacesExit is the production caller for the bridge-tdd-4 shadow
// layer exit gate (caller/InstaBox/trunk/laneqshadow surfaces).
func shadowSurfacesExit(entries []taskshadow.SurfaceExit, now time.Time) (bool, string) {
	ok, blockers := taskshadow.JudgeSurfacesExit(entries, now)
	return ok, taskshadow.ShadowExitAuditLine(ok, blockers)
}
