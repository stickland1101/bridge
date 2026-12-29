package flakyledger

import "time"

// Entry is a registered flaky test in quarantine.
type Entry struct {
	Name      string
	ExpiresAt time.Time
}

// Ledger decides CI verdicts: unregistered or expired retry-green is red.
type Ledger struct{ Entries map[string]Entry }

func (l Ledger) Verdict(name string, firstPass, retryPass bool, now time.Time) bool {
	e, ok := l.Entries[name]
	return firstPass || (retryPass && ok && now.Before(e.ExpiresAt))
}
