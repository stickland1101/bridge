// Command deploy-pointer is the production caller of internal/deployptr:
// building an image never moves the deploy pointer; only a gated flip
// (CI ok + digest pin + traffic/disk budgets, manual train A<->B) or a
// rollback to a pinned previous pointer does. It prints the resulting
// pointer as JSON and exits 0 on flip/rollback, 1 when a gate denies
// the move (pointer unchanged), 2 on usage errors.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/stickland1101/bridge/internal/deployptr"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

type result struct {
	SHA    string `json:"sha"`
	Digest string `json:"digest"`
	Train  string `json:"train"`
	Result string `json:"result"`
}

// pointerFlag registers the <prefix>-sha/-digest/-train flag triple and
// returns a reader for the pointer they describe.
func pointerFlag(fs *flag.FlagSet, prefix, what string) func() deployptr.Pointer {
	sha := fs.String(prefix+"-sha", "", what+" pointer sha")
	digest := fs.String(prefix+"-digest", "", what+" pointer digest")
	train := fs.String(prefix+"-train", "", what+" manual train A|B")
	return func() deployptr.Pointer {
		return deployptr.Pointer{SHA: *sha, Digest: *digest, Train: *train}
	}
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("deploy-pointer", flag.ContinueOnError)
	fs.SetOutput(stderr)
	mode := fs.String("mode", "flip", "flip|rollback")
	cur := pointerFlag(fs, "cur", "current")
	prev := pointerFlag(fs, "prev", "previous (rollback)")
	sha := fs.String("sha", "", "candidate sha (flip)")
	digest := fs.String("digest", "", "candidate digest pin sha256:... (flip)")
	ciOK := fs.Bool("ci-ok", false, "candidate CI green-gate ok")
	trafficOK := fs.Bool("traffic-ok", false, "daily traffic budget ok")
	diskOK := fs.Bool("disk-ok", false, "disk budget ok")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var p deployptr.Pointer
	var r string
	switch *mode {
	case "flip":
		p, r = deployptr.Flip(cur(), deployptr.Candidate{
			SHA: *sha, Digest: *digest, CIOk: *ciOK,
			TrafficOK: *trafficOK, DiskOK: *diskOK,
		})
	case "rollback":
		p, r = deployptr.Rollback(cur(), prev())
	default:
		fmt.Fprintf(stderr, "deploy-pointer: invalid mode %q (want flip|rollback)\n", *mode)
		return 2
	}
	b, _ := json.Marshal(result{SHA: p.SHA, Digest: p.Digest, Train: p.Train, Result: r})
	fmt.Fprintln(stdout, string(b))
	if r == "flipped" || r == "rolled_back" {
		return 0
	}
	return 1
}
