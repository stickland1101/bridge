// Command ancestor-pin is the thin production caller of
// internal/ancestorpin (trunk gate #10): verify a candidate's ancestors
// contain the pinned baseline, or pin/hold the baseline. Exit 0 PASS,
// 1 FAIL, 2 UNKNOWN.
package main

import (
	"os"

	"github.com/stickland1101/bridge/internal/ancestorpin"
)

func main() { os.Exit(ancestorpin.Run(os.Args[1:], os.Stdout)) }
