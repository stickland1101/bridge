// Command relaygate judges Windows/unicom G0-G6 evidence JSON, prints
// the report JSON, and exits 0 unless the verdict is NO_GO_DISABLED
// (rc1) or the evidence is missing/malformed (rc2 UNVERIFIED). It never
// enables the executor; unicom stays disabled and out of supply until
// G0 (user order) plus all gates pass and a backends readback confirms.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/stickland1101/bridge/internal/relaygate"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) != 1 {
		fmt.Println("UNVERIFIED rc=2 usage: relaygate <evidence.json>")
		return 2
	}
	f, err := os.Open(args[0])
	if err != nil {
		fmt.Println("UNVERIFIED rc=2 evidence unreadable:", err)
		return 2
	}
	defer f.Close()
	ev, err := relaygate.DecodeEvidence(f)
	if err != nil {
		fmt.Println("UNVERIFIED rc=2 evidence malformed:", err)
		return 2
	}
	report := relaygate.Evaluate(ev)
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		fmt.Println("UNVERIFIED rc=2 report encode:", err)
		return 2
	}
	if report.State == relaygate.StateNoGo {
		return 1
	}
	return 0
}
