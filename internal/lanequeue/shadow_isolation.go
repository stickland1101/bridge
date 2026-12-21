package lanequeue

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ShadowIsolation describes the state paths a laneq process is about to use.
// In shadow mode a 2xx dispatch only validates/accounts; it must never be
// allowed to touch the shared production queue, dispatch ledger or unified
// database through implicit defaults. Callers must therefore make isolation
// explicit before opening any file.
type ShadowIsolation struct {
	Mode            string
	QueuePath       string
	QueueExplicit   bool
	LedgerPath      string
	LedgerExplicit  bool
	UnifiedPath     string
	UnifiedExplicit bool
}

// ValidateShadowQueueIsolation is the fail-closed shadow queue isolation
// guard for `laneq serve`: shadow mode requires explicit, non-production
// queue/ledger paths, and any enabled unified DB write must be isolated too.
func ValidateShadowQueueIsolation(o ShadowIsolation) error {
	if !shadowMode(o.Mode) {
		return nil
	}
	var bad []string
	if !o.QueueExplicit {
		bad = append(bad, "BRIDGE_LANE_QUEUE/-db not explicit")
	}
	if strings.TrimSpace(o.QueuePath) == "" || productionStatePath(o.QueuePath) {
		bad = append(bad, "queue path is production/shared")
	}
	if !o.LedgerExplicit {
		bad = append(bad, "BRIDGE_DISPATCH_LEDGER/-ledger not explicit")
	}
	if strings.TrimSpace(o.LedgerPath) == "" || productionStatePath(o.LedgerPath) {
		bad = append(bad, "dispatch ledger path is production/shared")
	}
	if strings.TrimSpace(o.UnifiedPath) != "" {
		if !o.UnifiedExplicit {
			bad = append(bad, "BRIDGE_DB write not explicit")
		}
		if productionStatePath(o.UnifiedPath) {
			bad = append(bad, "unified DB path is production/shared")
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("shadow queue isolation guard: refusing shared/default state (%s); set isolated BRIDGE_LANE_QUEUE, BRIDGE_DISPATCH_LEDGER and isolated BRIDGE_DB (or disable unified writes)", strings.Join(bad, "; "))
	}
	return nil
}

// ValidateShadowSinkIsolation is the fail-closed shadow queue isolation guard
// for `laneq sink`: shadow accounting must use an explicit isolated sink
// ledger rather than the shared production ledger.
func ValidateShadowSinkIsolation(mode, ledgerPath string, ledgerExplicit bool) error {
	if !shadowMode(mode) {
		return nil
	}
	var bad []string
	if !ledgerExplicit {
		bad = append(bad, "BRIDGE_LANE_SINK_LEDGER not explicit")
	}
	if strings.TrimSpace(ledgerPath) == "" || productionStatePath(ledgerPath) {
		bad = append(bad, "sink ledger path is production/shared")
	}
	if len(bad) > 0 {
		return fmt.Errorf("shadow queue isolation guard: refusing shared/default sink ledger (%s); set isolated BRIDGE_LANE_SINK_LEDGER", strings.Join(bad, "; "))
	}
	return nil
}

func shadowMode(mode string) bool {
	m := strings.ToLower(strings.TrimSpace(mode))
	return m == "" || m == "shadow"
}

func productionStatePath(path string) bool {
	p := strings.TrimSpace(path)
	if p == "" {
		return true
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	for _, prefix := range []string{
		"/home/collin/.local/state/bridge",
		"/home/bridge/.local/state/bridge",
		"/root/.local/state/bridge",
		"/tmp/bridge-state",
	} {
		if abs == prefix || strings.HasPrefix(abs, prefix+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// ShadowModeFromEnv returns the effective sink mode used by shadow-guard
// callers (unset defaults to the safe shadow mode).
func ShadowModeFromEnv() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_LANE_SINK_MODE")); v != "" {
		return v
	}
	return "shadow"
}
