// Command flaky-rigor is the production caller of internal/flakyrigor:
// count3 verdict / seeded shuffle / Sleep lint / quarantine 14d bound.
//
// Exit codes: 0 clean/stable-pass/active, 1 flaky/stable-fail/sleep-hit/
// quarantine-expired, 2 unknown/usage (never silent pass).
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/flakyrigor"
)

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout)) }

// emit prints one verdict line and returns its exit code (blue: single
// exit path, no per-branch Fprintln+return pairs to drift apart).
func emit(stdout io.Writer, line string, rc int) int {
	fmt.Fprintln(stdout, line)
	return rc
}

func flagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func run(args []string, stdin io.Reader, stdout io.Writer) int {
	if len(args) == 0 {
		return emit(stdout, "usage: flaky-rigor verdict|shuffle|sleep-lint|quarantine", 2)
	}
	switch args[0] {
	case "verdict":
		if len(args) != 2 {
			return emit(stdout, "unknown", 2)
		}
		v, rc := flakyrigor.ParseVerdict(args[1])
		return emit(stdout, v, rc)
	case "shuffle":
		fs := flagSet("shuffle")
		n := fs.Int("n", 0, "count")
		seed := fs.Int64("seed", 1, "seed")
		if fs.Parse(args[1:]) != nil || *n < 0 {
			return 2
		}
		parts := make([]string, 0, *n)
		for _, i := range flakyrigor.ShuffleOrder(*n, *seed) {
			parts = append(parts, strconv.Itoa(i))
		}
		return emit(stdout, strings.Join(parts, " "), 0)
	case "sleep-lint":
		src, err := io.ReadAll(stdin)
		if err != nil {
			return emit(stdout, "sleep-lint=unknown", 2)
		}
		if flakyrigor.SleepLint(string(src)) {
			return emit(stdout, "sleep-lint=hit", 1)
		}
		return emit(stdout, "sleep-lint=clean", 0)
	case "quarantine":
		fs := flagSet("quarantine")
		since := fs.String("since", "", "RFC3339")
		now := fs.String("now", "", "RFC3339")
		if fs.Parse(args[1:]) != nil {
			return emit(stdout, "quarantine=unknown", 2)
		}
		s, err1 := time.Parse(time.RFC3339, *since)
		t, err2 := time.Parse(time.RFC3339, *now)
		if err1 != nil || err2 != nil {
			return emit(stdout, "quarantine=unknown", 2)
		}
		if flakyrigor.QuarantineExpired(s, t) {
			return emit(stdout, "quarantine=expired", 1)
		}
		return emit(stdout, "quarantine=active", 0)
	default:
		return emit(stdout, "usage: flaky-rigor verdict|shuffle|sleep-lint|quarantine", 2)
	}
}
