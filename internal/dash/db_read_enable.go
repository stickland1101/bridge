package dash

import (
	"os"
	"strings"
	"time"
)

// DB read cutover switches. The cutover flag is deliberately default OFF:
// shadow observations must finish their 7-day window (2026-12-21 through
// 2026-12-28) before any dashboard domain switches from legacy files to
// bridge.db. BRIDGE_DASH_DB_READ_DISABLED is the rollback escape and always
// wins over the enable flag/env.
const (
	DashDBReadEnableEnv    = "BRIDGE_DASH_DB_READ_ENABLE"
	DashDBReadDisabledEnv  = "BRIDGE_DASH_DB_READ_DISABLED"
	DashDBReadCutoverStart = DBReadShadowReviewDate // 2026-12-28
)

func dashEnvTruthy(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// DashDBReadCutoverStatus resolves whether the explicit dash DB-read switch
// is active at now. It returns the reason so startup logs and acceptance
// checks can distinguish default-off, shadow-window, rollback, and enabled.
func DashDBReadCutoverStatus(explicit bool, now time.Time) (bool, string) {
	if dashEnvTruthy(DashDBReadDisabledEnv) {
		return false, "rollback_disabled"
	}
	if !explicit && !dashEnvTruthy(DashDBReadEnableEnv) {
		return false, "default_off"
	}
	review, err := time.Parse("2006-01-02", DashDBReadCutoverStart)
	if err != nil {
		return false, "invalid_review_date"
	}
	if now.UTC().Before(review) {
		return false, "shadow_window_until_" + DashDBReadCutoverStart
	}
	return true, "enabled"
}

func (c *Collector) dashDBReadCutoverEnabled() bool {
	enabled, _ := DashDBReadCutoverStatus(c.cfg.DashDBReadEnable, dashDBReadNow())
	return enabled
}

func isDashDBReadDomain(domain string) bool {
	switch domain {
	case "components", "leases", "sessions", "events":
		return true
	default:
		return false
	}
}
