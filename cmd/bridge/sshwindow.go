package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/stickland1101/bridge/internal/sshwindow"
)

type sshWindowInput struct {
	Manifest sshwindow.Manifest `json:"manifest"`
	Observed sshwindow.Observed `json:"observed"`
}

// sshWindowPlan: rc 0=READY/NOOP 1=BLOCKED.
func sshWindowPlan(in sshWindowInput) (sshwindow.PlanResult, int) {
	res := sshwindow.Plan(in.Manifest, in.Observed)
	if res.Verdict == "BLOCKED" {
		return res, 1
	}
	return res, 0
}

// cmdSSHWindow: bridge ssh-window plan --input FILE
func cmdSSHWindow(args []string) {
	if len(args) < 1 || args[0] != "plan" {
		fmt.Fprintln(os.Stderr, "usage: bridge ssh-window plan --input FILE")
		os.Exit(2)
	}
	var inputPath string
	for i := 1; i < len(args); i++ {
		if args[i] == "--input" && i+1 < len(args) {
			inputPath = args[i+1]
			i++
		}
	}
	data, err := os.ReadFile(inputPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ssh-window:", err)
		os.Exit(2)
	}
	var in sshWindowInput
	if err := json.Unmarshal(data, &in); err != nil {
		fmt.Fprintln(os.Stderr, "ssh-window:", err)
		os.Exit(2)
	}
	res, rc := sshWindowPlan(in)
	out, _ := json.Marshal(res)
	fmt.Println(string(out))
	os.Exit(rc)
}
