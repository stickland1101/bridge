// Command harnessadapter runs the HarnessAdapter contract from
// the shell: stdin prompt in, unified source-stamped event
// stream out (native-echo first, acp-echo fallback).
package main

import (
	"os"

	"github.com/stickland1101/bridge/internal/harnessadapter"
)

func main() {
	os.Exit(harnessadapter.RunCLI(os.Args[1:], os.Stdin, os.Stdout))
}
