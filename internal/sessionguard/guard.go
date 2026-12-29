package sessionguard

import "regexp"

var secretRe = regexp.MustCompile(`(?i)(api[_-]?key|token|password|secret|authorization|cookie|bearer)(\s*[:=]\s*|\s+)((?:Bearer\s+)?[^\s"',}]+)`)

func Redact(s string) string {
	return secretRe.ReplaceAllString(s, "$1$2[REDACTED]")
}

// reached reports whether value meets a positive limit; a non-positive limit disables the check.
func reached(value, limit int) bool {
	return limit > 0 && value >= limit
}

func ShouldWIPPush(dirtyFiles, threshold, elapsedMin, periodMin int) bool {
	return dirtyFiles > 0 && (reached(dirtyFiles, threshold) || reached(elapsedMin, periodMin))
}

func WatchdogTimeout(elapsedSec, limitSec int) bool {
	return limitSec > 0 && elapsedSec > limitSec
}
