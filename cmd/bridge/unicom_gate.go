package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/stickland1101/bridge/internal/unicomgate"
)

// unicomEnableVerdict is the production caller for the unicom enable gate;
// audit line carries the true-row keyword unicom_enable_ok.
func unicomGateJudge(p unicomgate.Probe) (string, bool) {
	v := unicomgate.JudgeUnicomEnable(p)
	return unicomgate.AuditLine(v), v.OK
}

func unicomEnableVerdict(p unicomgate.Probe) string {
	line, _ := unicomGateJudge(p)
	return line
}

type unicomGateInput struct {
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	Env          string `json:"env"`
	ShellOK      bool   `json:"shell_ok"`
	PathsOK      bool   `json:"paths_ok"`
	ProcessOK    bool   `json:"process_ok"`
	ServiceOK    bool   `json:"service_ok"`
	WhitelistOK  bool   `json:"whitelist_ok"`
	CanaryOK     bool   `json:"canary_ok"`
	Owner        string `json:"owner"`
	Handle       string `json:"handle"`
	DeadlineUnix int64  `json:"deadline_unix"`
	NowUnix      int64  `json:"now_unix"`
}

func (in unicomGateInput) probe() unicomgate.Probe {
	return unicomgate.Probe{
		OS: in.OS, Arch: in.Arch, Env: in.Env,
		ShellOK: in.ShellOK, PathsOK: in.PathsOK, ProcessOK: in.ProcessOK,
		ServiceOK: in.ServiceOK, WhitelistOK: in.WhitelistOK, CanaryOK: in.CanaryOK,
		Owner: in.Owner, Handle: in.Handle,
		DeadlineUnix: in.DeadlineUnix, NowUnix: in.NowUnix,
	}
}

// runUnicomGate: bridge unicom-gate [--input FILE]
// No input = empty probe (disabled state): prints
// unicom_enable_ok=false with blockers, rc1. Full passing probe:
// unicom_enable_ok=true rc0. Usage/unreadable/bad JSON: rc2.
// Judging only; never enables unicom by itself.
func runUnicomGate(args []string, out io.Writer) int {
	var probe unicomgate.Probe
	switch {
	case len(args) == 0:
		// empty probe: disabled state
	case len(args) == 2 && args[0] == "--input":
		data, err := os.ReadFile(args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, "unicom-gate:", err)
			return 2
		}
		var in unicomGateInput
		if err := json.Unmarshal(data, &in); err != nil {
			fmt.Fprintln(os.Stderr, "unicom-gate:", err)
			return 2
		}
		probe = in.probe()
	default:
		fmt.Fprintln(os.Stderr, "usage: bridge unicom-gate [--input FILE]")
		return 2
	}
	line, ok := unicomGateJudge(probe)
	fmt.Fprintln(out, line)
	if ok {
		return 0
	}
	return 1
}

// cmdUnicomGate is the main dispatch entry for bridge unicom-gate.
func cmdUnicomGate(args []string) {
	os.Exit(runUnicomGate(args, os.Stdout))
}
