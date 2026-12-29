package sessionguard

import "regexp"

var secretRe = regexp.MustCompile(`(?i)(api[_-]?key|token|password|secret|authorization|cookie)(\s*[:=]\s*|\s+)([^\s"',}]+)`)
var bearerRe = regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9._~+/=-]+`)

func Redact(s string) string {
	s = bearerRe.ReplaceAllString(s, "Bearer [REDACTED]")
	return secretRe.ReplaceAllString(s, "$1$2[REDACTED]")
}

func ShouldWIPPush(dirtyFiles, threshold int, elapsedMin, periodMin int) bool {
	if threshold > 0 && dirtyFiles >= threshold {
		return true
	}
	return periodMin > 0 && elapsedMin >= periodMin && dirtyFiles > 0
}

func WatchdogTimeout(elapsedSec, limitSec int) bool {
	return limitSec > 0 && elapsedSec > limitSec
}
