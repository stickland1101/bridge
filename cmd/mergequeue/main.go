// Command mergequeue is the thin CLI caller of internal/mergequeue:
// enqueue branches and list queue order (head = single writer).
package main

import (
	"fmt"
	"os"

	"github.com/stickland1101/bridge/internal/mergequeue"
)

func main() {
	q := mergequeue.New()
	args := os.Args[1:]
	for i := 0; i+1 < len(args); i += 2 {
		if args[i] == "enqueue" {
			sha := ""
			if i+2 < len(args) {
				sha = args[i+2]
				i++
			}
			fmt.Printf("enqueue %s accepted=%v\n", args[i+1], q.Enqueue(args[i+1], sha))
		}
	}
	for _, e := range q.List() {
		fmt.Printf("%s %s parked=%v writer=%v\n", e.Branch, e.HeadSHA, e.Parked, q.CanWrite(e.Branch))
	}
}
