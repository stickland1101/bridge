package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/flakyledger"
)

// flakyProbeReport is the production caller for flakyledger (ci-2):
// registered quarantine retry-green passes; unregistered or expired
// retry-green is red, never silent pass. L2 surface for
// `bridge flag-audit flaky-probe` on the deployed binary.
func flakyProbeReport() string {
	now := time.Now()
	led := flakyledger.Ledger{Entries: map[string]flakyledger.Entry{
		"registered": {Name: "registered", ExpiresAt: now.Add(24 * time.Hour)},
		"expired":    {Name: "expired", ExpiresAt: now.Add(-time.Hour)},
	}}
	cases := []struct {
		label              string
		name               string
		firstPass, retryOK bool
	}{
		{"registered_retry", "registered", false, true},
		{"unregistered_retry", "unregistered", false, true},
		{"expired_retry", "expired", false, true},
		{"first_pass", "unregistered", true, false},
	}
	parts := make([]string, 0, len(cases)+2)
	parts = append(parts, "flaky-probe")
	for _, c := range cases {
		word := "red"
		if led.Verdict(c.name, c.firstPass, c.retryOK, now) {
			word = "pass"
		}
		parts = append(parts, fmt.Sprintf("%s=%s", c.label, word))
	}
	return strings.Join(append(parts, "ledger=flakyledger"), " ")
}
