package main

import (
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/unicomgate"
)

func TestUnicomEnableVerdictWiring(t *testing.T) {
	line := unicomEnableVerdict(unicomgate.Probe{OS:"windows",Arch:"amd64",Env:"native",ShellOK:true,PathsOK:true,ProcessOK:true,ServiceOK:true,WhitelistOK:true,CanaryOK:true,Owner:"ops",DeadlineUnix:2000,NowUnix:1000,Handle:"h"})
	if !strings.Contains(line, "unicom_enable_ok=true") { t.Fatalf("S4 wiring %s", line) }
}
