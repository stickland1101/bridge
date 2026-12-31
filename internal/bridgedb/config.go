package bridgedb

// Phase-1 rollout switches. The unified DB is opt-in: a component keeps its
// legacy JSON/SQLite path authoritative unless an environment switch below
// explicitly enables a dual-write/read role. Empty switches mean "legacy only".

import (
	"context"
	"fmt"
	"os"
	"strings"
)

const (
	// EnableEnv is a comma-separated domain allowlist: relay,lane_queue or all.
	EnableEnv = "BRIDGE_DB_ENABLE"
	// ModeEnv accepts embedded (default/phase 1) or service (not implemented
	// in phase 1; callers keep the legacy path).
	ModeEnv = "BRIDGE_DB_MODE"
	// DualWriteEnv=1 enables all domains, mirroring the design's global flag.
	DualWriteEnv = "BRIDGE_DB_DUAL_WRITE"
	// WriteEnv disables writes with 0/false/off even when a domain is enabled.
	WriteEnv = "BRIDGE_DB_WRITE"
	// ReadEnv is a comma-separated reader allowlist:
	// relay,lane_queue,components,leases,sessions,events,all.
	ReadEnv = "BRIDGE_DB_READ"
)

// EnabledFor reports whether a domain should dual-write into the unified DB.
// BRIDGE_DB_ENABLE wins when set; otherwise BRIDGE_DB_DUAL_WRITE or an explicit
// BRIDGE_DB path opts the domain in. This keeps all existing deployments
// byte-for-byte unchanged until an operator sets one of those variables.
func EnabledFor(domain string) bool {
	if v := strings.TrimSpace(os.Getenv(EnableEnv)); v != "" {
		return domainListed(v, domain)
	}
	if strings.EqualFold(strings.TrimSpace(domain), "backpressure") {
		// trunk-gate-12: backpressure writer is default-ON in code, not
		// only in compose. Production deploy recreates dash with
		// `docker run` copying the old container env (compose is not
		// involved), so a compose-only default never lands and
		// metrics_samples stays empty. An explicit BRIDGE_DB_ENABLE
		// list above still wins (e.g. =off rolls back).
		return true
	}
	if truthy(os.Getenv(DualWriteEnv)) {
		return true
	}
	return strings.TrimSpace(os.Getenv(DefaultPathEnv)) != ""
}

// WriteEnabledFor is EnabledFor plus the emergency write kill switch.
func WriteEnabledFor(domain string) bool {
	if !EnabledFor(domain) {
		return false
	}
	v := strings.TrimSpace(os.Getenv(WriteEnv))
	if v == "" {
		return true
	}
	if isOff(v) {
		return false
	}
	return domainListed(v, domain)
}

// ReadRequestedFor reports whether a component should try unified reads.
// BRIDGE_DB_READ is authoritative when set; otherwise an explicit BRIDGE_DB
// path or an enabled write domain opts reads in. Readers still fall back to
// the legacy file/DB on any error or empty unified state.
func ReadRequestedFor(domain string) bool {
	if v := strings.TrimSpace(os.Getenv(ReadEnv)); v != "" {
		return domainListed(v, domain)
	}
	return strings.TrimSpace(os.Getenv(DefaultPathEnv)) != "" || EnabledFor(domain)
}

// ReadEnabledFor applies an explicit (possibly flag-supplied) reader allowlist.
// An empty list means "read enabled when a path was configured"; the caller
// only invokes this after checking the path.
func ReadEnabledFor(list, domain string) bool {
	list = strings.TrimSpace(list)
	if list == "" {
		return true
	}
	if isOff(list) {
		return false
	}
	return domainListed(list, domain)
}

// ConfiguredPath returns the unified DB path when this component should either
// write or read it, and "" when phase-1 integration is fully disabled.
func ConfiguredPath(domain string) string {
	if strings.EqualFold(strings.TrimSpace(os.Getenv(ModeEnv)), "service") {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(domain), "dash") {
		// dash reads both the lane/relay mirrors and the dash collection
		// tables written by `bridge db collect-dash`. Any requested domain
		// points it at the same default DB the collector writes.
		for _, d := range []string{"lane_queue", "relay", "components", "leases", "sessions", "events"} {
			if EnabledFor(d) || ReadRequestedFor(d) {
				return DefaultPath()
			}
		}
		return ""
	}
	if EnabledFor(domain) || ReadRequestedFor(domain) {
		return DefaultPath()
	}
	return ""
}

// WriteConfiguredPath is ConfiguredPath restricted to opt-in writers. A
// read-only flag (BRIDGE_DB_READ=relay) must never cause relay/laneq to open a
// writer handle or create the unified DB file.
func WriteConfiguredPath(domain string) string {
	if strings.EqualFold(strings.TrimSpace(os.Getenv(ModeEnv)), "service") {
		return ""
	}
	if WriteEnabledFor(domain) {
		return DefaultPath()
	}
	return ""
}

// OpenConfigured opens the embedded unified DB for a write-capable component.
// A service-mode configuration is deliberately unsupported in phase 1; callers
// receive an error and must keep the legacy path (degraded mode).
func OpenConfigured(ctx context.Context, opts Options, domain string) (*Store, error) {
	if !WriteEnabledFor(domain) {
		return nil, nil
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv(ModeEnv)), "service") {
		return nil, fmt.Errorf("%w: BRIDGE_DB_MODE=service is not implemented in phase 1", ErrUnsupported)
	}
	if opts.Path == "" {
		opts.Path = DefaultPath()
	}
	return Open(ctx, opts)
}

func domainListed(list, domain string) bool {
	for _, raw := range strings.Split(list, ",") {
		v := strings.ToLower(strings.TrimSpace(raw))
		switch v {
		case "", "off", "none", "false", "0", "no", "disabled":
			continue
		case "all", "*", "1", "true", "on", "yes", "dash":
			return true
		}
		switch strings.ToLower(domain) {
		case "lane_queue", "laneq", "queue":
			if v == "laneq" || v == "lane_queue" || v == "lane-queue" || v == "lanequeue" || v == "queue" {
				return true
			}
		case "relay":
			if v == "relay" || v == "relaygroups" || v == "relay-groups" {
				return true
			}
		case "provider_status":
			if v == "provider_status" || v == "provider-status" || v == "provider" ||
				v == "providers" || v == "provider-status.d" {
				return true
			}
		}
		if v == strings.ToLower(domain) {
			return true
		}
	}
	return false
}

func truthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "on", "yes", "all", "*":
		return true
	}
	return false
}

func isOff(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0", "false", "off", "none", "no", "disabled":
		return true
	}
	return false
}
