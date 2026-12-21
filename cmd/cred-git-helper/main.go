// Command cred-git-helper is the standalone git credential helper.
//
// The implementation lives in internal/credtools so that
// `bridge cred-git-helper` runs byte-identical code on a lane that only ever
// receives the single `bridge` binary. Keep this file thin.
package main

import (
	"os"

	"github.com/stickland1101/bridge/internal/credtools"
)

func main() {
	os.Exit(credtools.RunGitHelper(os.Args[1:], os.Getenv, os.Stdin, os.Stdout))
}
