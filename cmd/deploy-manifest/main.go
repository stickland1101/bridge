// Command deploy-manifest reads/writes/validates the shared deploy manifest
// schema and runs the read-only precheck.
package main

import (
	"os"

	"github.com/stickland1101/bridge/internal/deploymanifest"
)

func main() {
	os.Exit(deploymanifest.Run(os.Args[1:], os.Stdout, os.Stderr))
}
