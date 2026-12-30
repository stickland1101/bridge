// Command domainpoint judges a domains-to-temp244 evidence JSON file:
// exit 0 pass, 1 fail, 2 usage/read error.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/stickland1101/bridge/internal/domainpoint"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: domainpoint <evidence.json>")
		os.Exit(2)
	}
	raw, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	var e domainpoint.Evidence
	if err := json.Unmarshal(raw, &e); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	r := domainpoint.Judge(e)
	out, _ := json.Marshal(r)
	fmt.Println(string(out))
	if !r.OK {
		os.Exit(1)
	}
}
