// Command redkind: keeper freeze-gate caller for redkind.Classify.
// Usage: <test output> | redkind -rc <exit code>
package main

import (
	"os"

	"github.com/stickland1101/bridge/internal/redkind"
)

func main() {
	os.Exit(redkind.RunCLI(os.Args[1:], os.Stdin, os.Stdout))
}
