package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/stickland1101/bridge/internal/sandboxgate"
)

type sandboxgateInput struct {
	HarnessSrc string   `json:"harness_src"`
	Declared   []string `json:"declared"`
	Requested  []string `json:"requested"`
	Approved   bool     `json:"approved"`
}

// sandboxgateDecide: rc 0=ALLOW 1=DENY_SOURCE 2=REASK_ESCALATION。
func sandboxgateDecide(in sandboxgateInput) (string, int) {
	verdict := sandboxgate.Check(in.HarnessSrc, in.Declared, in.Requested, in.Approved)
	switch {
	case verdict == "ALLOW":
		return verdict, 0
	case verdict == "DENY_SOURCE":
		return verdict, 1
	default:
		return verdict, 2
	}
}

// cmdSandboxgate: bridge sandboxgate check --input FILE，输出 JSON verdict。
func cmdSandboxgate(args []string) {
	if len(args) < 1 || args[0] != "check" {
		fmt.Fprintln(os.Stderr, "usage: bridge sandboxgate check --input FILE")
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
		fmt.Fprintln(os.Stderr, "sandboxgate:", err)
		os.Exit(2)
	}
	var in sandboxgateInput
	if err := json.Unmarshal(data, &in); err != nil {
		fmt.Fprintln(os.Stderr, "sandboxgate:", err)
		os.Exit(2)
	}
	verdict, rc := sandboxgateDecide(in)
	out, _ := json.Marshal(map[string]any{"verdict": verdict, "capability_gate": "sandboxgate"})
	fmt.Println(string(out))
	os.Exit(rc)
}
