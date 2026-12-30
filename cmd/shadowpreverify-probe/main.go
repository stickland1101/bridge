// Command shadowpreverify-probe is the production caller for the
// shadow-clone pre-verify gate: it reads one record as JSON flags and
// exits 0 only when the candidate may enter the merge window.
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/shadowpreverify"
)

func run(candidate, head, status string, rc int, hasRC bool, verifiedAt, now time.Time) (shadowpreverify.Decision, int) {
	rec := &shadowpreverify.Record{CandidateID: candidate, HeadSHA: head, Status: status, VerifiedAt: verifiedAt}
	if hasRC {
		rec.CloneSmokeRC = &rc
	}
	d := shadowpreverify.Decide(now, head, rec)
	return d, exitCode(d)
}

func main() {
	candidate := flag.String("candidate", "", "candidate id")
	head := flag.String("head", "", "candidate head sha")
	status := flag.String("status", "", "green|red")
	rc := flag.Int("rc", -1, "clone smoke rc (-1 = not recorded)")
	verified := flag.String("verified-at", "", "RFC3339 verify time")
	flag.Parse()
	var verifiedAt time.Time
	if *verified != "" {
		t, err := time.Parse(time.RFC3339, *verified)
		if err != nil {
			fmt.Fprintln(os.Stderr, "bad verified-at:", err)
			os.Exit(2)
		}
		verifiedAt = t
	}
	d, code := run(*candidate, *head, *status, *rc, *rc >= 0, verifiedAt, time.Now().UTC())
	fmt.Println(formatDecision(d))
	os.Exit(code)
}

func formatDecision(d shadowpreverify.Decision) string {
	return fmt.Sprintf("admit=%v refresh=%v reason=%s", d.Admit, d.Refresh, d.Reason)
}

func exitCode(d shadowpreverify.Decision) int {
	if d.Admit {
		return 0
	}
	return 2
}
