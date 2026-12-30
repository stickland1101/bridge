// Command mainred is the production caller for the main-red sentinel:
// it reads Evidence JSON from stdin and prints the Decision JSON.
// Exit 0 = queue open or revert ordered, 2 = escalate (queue frozen).
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/stickland1101/bridge/internal/mainred"
)

func main() {
	b, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	d, err := mainred.EvaluateJSON(b)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	out, _ := json.Marshal(d)
	fmt.Println(string(out))
	fmt.Fprintln(os.Stderr, d.TrueRow)
	if d.Action == "escalate" {
		os.Exit(2)
	}
}
