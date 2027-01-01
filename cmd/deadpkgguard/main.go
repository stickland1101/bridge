package main

import (
	"fmt"
	"os"

	"github.com/stickland1101/bridge/internal/deadpkgguard"
)

func main() {
	for _, d := range deadpkgguard.Deleted {
		fmt.Println(d)
	}
	for _, f := range deadpkgguard.DeletedFiles {
		fmt.Println(f)
	}
	if len(os.Args) > 1 && (deadpkgguard.IsDeleted(os.Args[1]) || deadpkgguard.IsDeletedFile(os.Args[1])) {
		os.Exit(1)
	}
}
