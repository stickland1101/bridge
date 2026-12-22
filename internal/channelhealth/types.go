// Package channelhealth implements an independent model-channel health probe,
// circuit breaker and failover decision layer for bridge.
//
// It is intentionally decoupled from the lane queue/dispatcher and from the
// credential keystore: it only consumes channel definitions containing
// credential environment references, never secret values, and persists its
// own state file via atomic replace. Keeper and future queue integration read
// the JSON status/decision APIs through `bridge channel-health`.
package channelhealth

import (
	"time"

	"github.com/stickland1101/bridge/internal/errclass"
)

// TaskClass is the task-level routing class consumed by Decide.
type TaskClass string

const (
	TaskP0     TaskClass = "p0"
	TaskNormal TaskClass = "normal"
	TaskVolume TaskClass = "volume"
)

// Classification is the normalized result of probing one channel.
type Classification string

const (
	ClassOK           Classification = "ok"
	ClassAuthDisabled Classification = "auth_disabled"
	ClassRateLimited  Classification = "rate_limited"
	ClassUpstreamDown Classification = "upstream_down"
	ClassTimeout      Classification = "timeout"
	ClassMalformed    Classification = "malformed"
	ClassBadRequest   Classification = "bad_request"
	ClassNoData       Classification = "no_data"
	ClassForbidden    Classification = "forbidden"
)

// CircuitState is the persisted per-channel breaker state.
type CircuitState string

const (
	CircuitClosed   CircuitState = "closed"
	CircuitOpen     CircuitState = "open"
	CircuitHalfOpen CircuitState = "half_open"
	CircuitNoData   CircuitState = "no_data"
)

const (
	// ForbiddenModel must never enter the failover chain (code-level refusal,
	// including when it appears in configuration). The full family name lives
	// in errclass so bare version substrings cannot false-kill other models.
	ForbiddenModel = errclass.DeadModel1214

	// StableModelID is the stable fallback variable channel. Its binding is
	// owned by the user and is never rewritten by failover.
	StableModelID         = "STABLE_MODEL"
	DefaultStableProvider = "gptload"
	DefaultStableModel    = "deepseek-v4.1-flash"
	DefaultStableModelRef = "gptload/deepseek-v4.1-flash"

	// TempModelID is the temporary placeholder variable. It only enters the
	// transfer chain after observation PASS (quota 1); failures reset quota to 0.
	TempModelID = "TEMP_MODEL"

	// StableModel in-flight usage policy: 0 means no self-imposed cap.
	DefaultStableInFlightMin = 0
	DefaultStableInFlightMax = 0
	DefaultStableHardCap     = 0

	DefaultFreshness     = 5 * time.Minute
	DefaultAuthCooldown  = 6 * time.Hour
	MinAuthCooldown      = 6 * time.Hour
	DefaultShortCooldown = 30 * time.Second
	DefaultMaxCooldown   = 15 * time.Minute
	DefaultProbeTimeout  = 20 * time.Second
	DefaultLaneID        = "channel-health"
	DefaultStateFileName = "channel-health.json"

	// Gateway conventions found in this repository (internal/agents/config.go):
	// User-Agent pi/1.0 and a fixed x-opencode-session UUID header.
	DefaultUserAgent     = "pi/1.0"
	DefaultSessionHeader = "x-opencode-session"
	DefaultSessionID     = "00000000-0000-4000-8000-000000000001"
)

// ResolvedChannel holds the non-secret, resolved request binding for a
// channel. APIKey is transient and must never be marshaled or logged.
type ResolvedChannel struct {
	ID            string
	Provider      string
	BaseURL       string
	Model         string
	APIKey        string
	UserAgent     string
	SessionHeader string
	SessionID     string
	Paid          bool
}

// CanonicalModelRef returns provider/model when provider is present and not
// already prefixed.
func (c Channel) CanonicalModelRef() string {
	p := trimSpace(c.Provider)
	m := trimSpace(c.Model)
	if p != "" && m != "" && !hasPrefixFold(m, p+"/") {
		return p + "/" + m
	}
	return m
}
