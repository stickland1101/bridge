// Command installer is a tiny drill-only entrypoint for credtools.RunInstall.
// It lets the stdlib-only rollback drill exercise the real flag-off/flag-on
// gitconfig rewrite without building or invoking the full bridge binary.
package main

import (
	"os"

	"github.com/stickland1101/bridge/internal/credtools"
)

func main() {
	os.Exit(credtools.RunInstall(os.Args[1:], os.Stdout, os.Stderr))
}
