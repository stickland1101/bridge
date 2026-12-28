// Command routing-gate is the wiring caller for routinggate.Judge:
// reads evidence JSON file, prints verdict, exits with Judge rc.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/routinggate"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Println("usage: routing-gate <evidence.json>")
		os.Exit(2)
	}
	b, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Println("UNVERIFIED rc=2 evidence unreadable:", err)
		os.Exit(2)
	}
	var ev routinggate.Evidence
	if err := json.Unmarshal(b, &ev); err != nil {
		fmt.Println("UNVERIFIED rc=2 evidence malformed:", err)
		os.Exit(2)
	}
	rc, msg := routinggate.Judge(ev, time.Now().UnixMilli())
	fmt.Printf("%s rc=%d\n", msg, rc)
	os.Exit(rc)
}
