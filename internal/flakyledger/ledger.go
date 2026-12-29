package flakyledger

import "time"

// Entry is a registered flaky test in quarantine.
type Entry struct {
	Name      string
	ExpiresAt time.Time
}

// Ledger decides CI verdicts for retried tests.
type Ledger struct{ Entries map[string]Entry }

// Verdict: unregistered retry-green is red; registered unexpired quarantine is green; expired is red.
func (l Ledger) Verdict(name string, firstPass, retryPass bool, now time.Time) bool {
	if firstPass {
		return true
	}
	if !retryPass {
		return false
	}
	e, ok := l.Entries[name]
	return ok && now.Before(e.ExpiresAt)
}
