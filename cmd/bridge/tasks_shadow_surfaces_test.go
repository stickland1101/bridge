package main

import (
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/taskshadow"
)

// S4 wiring: production caller in cmd/bridge reaches the judge
func TestShadowSurfacesExitCaller(t *testing.T) {
	now := time.Unix(1800000000, 0)
	dl := now.Add(time.Hour)
	entries := []taskshadow.SurfaceExit{
		{Name: "caller", Verdict: "deleted", Owner: "o", Deadline: dl},
		{Name: "instabox", Verdict: "deleted", Owner: "o", Deadline: dl},
		{Name: "trunk", Verdict: "deleted", Owner: "o", Deadline: dl},
		{Name: "laneqshadow", Verdict: "deleted", Owner: "o", Deadline: dl},
	}
	ok, line := shadowSurfacesExit(entries, now)
	if !ok || line == "" {
		t.Fatalf("ok=%v line=%q", ok, line)
	}
	if ok, _ := shadowSurfacesExit(nil, now); ok {
		t.Fatal("nil must not pass")
	}
}
