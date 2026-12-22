package main

// Thin disposable installer entrypoint for the cred-direct canary R2 gate.
// It calls the real credtools.RunInstall path without building the full bridge
// binary; the gate only needs the gitconfig rewrite output.
import (
	"os"

	"github.com/stickland1101/bridge/internal/credtools"
)

func main() {
	os.Exit(credtools.RunInstall(os.Args[1:], os.Stdout, os.Stderr))
}
