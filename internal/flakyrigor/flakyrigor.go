// Package flakyrigor: flaky治理 count3/shuffle/Sleep lint/quarantine有界.
package flakyrigor

import (
	"math/rand"
	"regexp"
	"time"
)

const quarantineBound = 14 * 24 * time.Hour

// Verdict of repeated runs.
func Verdict(results []bool) string {
	if len(results) < 3 {
		return "unknown"
	}
	pass := 0
	for _, r := range results {
		if r {
			pass++
		}
	}
	switch {
	case pass > 0 && pass < len(results):
		return "flaky"
	case pass == 0:
		return "stable-fail"
	default:
		return "stable-pass"
	}
}

// ShuffleOrder deterministic shuffle by seed.
func ShuffleOrder(n int, seed int64) []int {
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	rand.New(rand.NewSource(seed)).Shuffle(n, func(i, j int) { idx[i], idx[j] = idx[j], idx[i] })
	return idx
}

var sleepRe = regexp.MustCompile(`time\.Sleep\s*\(`)

// SleepLint reports lines using time.Sleep in tests.
func SleepLint(src string) bool { return sleepRe.MatchString(src) }

// Quarantine bounded 14d.
func QuarantineExpired(since, now time.Time) bool {
	return now.Sub(since) > quarantineBound
}
