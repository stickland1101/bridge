package main

import (
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/sshwindow"
)

func TestSSHWindowPlanCaller(t *testing.T) {
	in := sshWindowInput{Manifest: sshwindow.Manifest{
		WindowID: "w1", Host: "h", SingleWriter: true,
		Writes: []sshwindow.Write{{Path: "/opt/x", SHA256: strings.Repeat("a", 64), Mode: "0644", Size: 1}},
		Budget: sshwindow.Budget{TrafficCapBytes: 10, DiskFreeBytes: 100},
	}}
	res, rc := sshWindowPlan(in)
	if rc != 0 || res.Verdict != "READY" || res.SSHConnections != 1 {
		t.Fatalf("res=%+v rc=%d", res, rc)
	}
	in.Manifest.SingleWriter = false
	res, rc = sshWindowPlan(in)
	if rc != 1 || res.Verdict != "BLOCKED" {
		t.Fatalf("res=%+v rc=%d", res, rc)
	}
}
