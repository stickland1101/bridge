// Command cas-cred validates a CAS credential owner name.
package main

import (
	"fmt"
	"os"

	"github.com/stickland1101/bridge/internal/cascred"
)

func main() {
	if len(os.Args) != 2 || !cascred.ValidOwner(os.Args[1]) {
		fmt.Fprintln(os.Stderr, "usage: cas-cred session:<id>|person:<name>")
		os.Exit(2)
	}
	fmt.Println("ok", os.Args[1])
}
