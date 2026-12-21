package channelhealth

import (
	"fmt"
	"os"
	"time"
)

// ChannelHealth is one channel entry in the keeper-readable status JSON.
type ChannelHealth struct {
	ID                  string         `json:"id"`
	Provider            string         `json:"provider,omitempty"`
	Model               string         `json:"model,omitempty"`
	Paid                bool           `json:"paid"`
	State               CircuitState   `json:"state"`
	Healthy             bool           `json:"healthy"`
	Classification      Classification `json:"classification"`
	Fresh               bool           `json:"fresh"`
	Stale               bool           `json:"stale"`
	ConfigChanged       bool           `json:"config_changed,omitempty"`
	Unavailable         string         `json:"unavailable,omitempty"`
	LastProbeAtMS       int64          `json:"last_probe_at_ms,omitempty"`
	LastProbeAt         string         `json:"last_probe_at,omitempty"`
	AgeMS               int64          `json:"age_ms,omitempty"`
	AgeS                int64          `json:"age_s,omitempty"`
	LastOKAtMS          int64          `json:"last_ok_at_ms,omitempty"`
	LastOKAt            string         `json:"last_ok_at,omitempty"`
	CooldownUntilMS     int64          `json:"cooldown_until_ms,omitempty"`
	CooldownUntil       string         `json:"cooldown_until,omitempty"`
	ConsecutiveFailures int            `json:"consecutive_failures"`
	LastError           string         `json:"last_error,omitempty"`
	ConfigHash          string         `json:"config_hash,omitempty"`
	ObservedPass        bool           `json:"observed_pass"`
	Quota               int            `json:"quota"`
	LastEventPath       string         `json:"last_event_path,omitempty"`
}

// Summary counts status by health.
type Summary struct {
	Total     int `json:"total"`
	Healthy   int `json:"healthy"`
	Unhealthy int `json:"unhealthy"`
	NoData    int `json:"no_data"`
}

// Status is the JSON produced by `bridge channel-health status --json`.
// Missing entries are explicitly no_data, never healthy.
type Status struct {
	Version        int             `json:"version"`
	GeneratedAt    string          `json:"generated_at"`
	GeneratedAtMS  int64           `json:"generated_at_ms"`
	StatePath      string          `json:"state_path"`
	StateMissing   bool            `json:"state_missing"`
	FreshnessTTLS  int64           `json:"freshness_ttl_s"`
	FreshnessTTLMS int64           `json:"freshness_ttl_ms"`
	Channels       []ChannelHealth `json:"channels"`
	NoDataChannels []string        `json:"no_data_channels"`
	UsagePolicy    UsagePolicy     `json:"usage_policy"`
	Summary        Summary         `json:"summary"`
	Warnings       []string        `json:"warnings,omitempty"`
	Errors         []string        `json:"errors,omitempty"`
}

// StatusOptions allows clock/lookup injection for tests.
type StatusOptions struct {
	Now    func() time.Time
	Lookup func(string) (string, bool)
}

// BuildStatus derives per-channel health with freshness timestamps. A missing
// state file is empty state: all channels are no_data and not healthy.
func BuildStatus(cfg *Config, statePath string, opts StatusOptions) (Status, error) {
	if cfg == nil {
		return Status{}, fmt.Errorf("nil channel-health config")
	}
	if statePath == "" {
		statePath = cfg.EffectiveStatePath()
	}
	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}
	lookup := opts.Lookup
	if lookup == nil {
		lookup = os.LookupEnv
	}
	nowMs := nowMS(now)
	ttl := time.Duration(cfg.FreshnessS) * time.Second
	if ttl <= 0 {
		ttl = DefaultFreshness
	}
	status := Status{
		Version:        stateVersion,
		GeneratedAt:    now.Format(time.RFC3339Nano),
		GeneratedAtMS:  nowMs,
		StatePath:      statePath,
		FreshnessTTLS:  int64(ttl / time.Second),
		FreshnessTTLMS: ttl.Milliseconds(),
		Channels:       make([]ChannelHealth, 0, len(cfg.Channels)),
		UsagePolicy:    UsagePolicyFor(cfg),
	}
	if _, err := os.Stat(statePath); err != nil {
		if os.IsNotExist(err) {
			status.StateMissing = true
		} else {
			status.Errors = append(status.Errors, err.Error())
		}
	}
	st, err := LoadState(statePath)
	if err != nil {
		status.Errors = append(status.Errors, err.Error())
	}
	for i := range cfg.Channels {
		ch := cfg.Channels[i]
		entry := ChannelHealth{
			ID: ch.ID, Provider: ch.Provider, Model: ch.CanonicalModelRef(),
			Paid: ch.Paid || ch.ID == "DS" || ch.ID == StableModelID, State: CircuitNoData,
			Classification: ClassNoData, ConsecutiveFailures: 0,
		}
		if IsForbiddenChannel(ch) {
			entry.Classification = ClassForbidden
			entry.Unavailable = "forbidden_model"
			entry.LastError = "forbidden_model"
			status.Channels = append(status.Channels, entry)
			status.NoDataChannels = append(status.NoDataChannels, ch.ID)
			status.Summary.Total++
			status.Summary.NoData++
			status.Summary.Unhealthy++
			continue
		}
		if _, rerr := ResolveChannel(ch, lookup); rerr != nil {
			entry.Unavailable = rerr.Error()
			entry.LastError = "binding_unresolved"
			status.Channels = append(status.Channels, entry)
			status.NoDataChannels = append(status.NoDataChannels, ch.ID)
			status.Summary.Total++
			status.Summary.NoData++
			status.Summary.Unhealthy++
			continue
		}
		cst := st.Channels[ch.ID]
		if cst == nil || cst.LastProbeAtMS == 0 {
			entry.LastError = "missing_state"
			status.Channels = append(status.Channels, entry)
			status.NoDataChannels = append(status.NoDataChannels, ch.ID)
			status.Summary.Total++
			status.Summary.NoData++
			status.Summary.Unhealthy++
			continue
		}
		hash := ChannelConfigHash(ch, lookup)
		entry.LastProbeAtMS = cst.LastProbeAtMS
		entry.LastProbeAt = msToISO(cst.LastProbeAtMS)
		entry.LastOKAtMS = cst.LastOKAtMS
		entry.LastOKAt = msToISO(cst.LastOKAtMS)
		entry.CooldownUntilMS = cst.CooldownUntilMS
		entry.CooldownUntil = msToISO(cst.CooldownUntilMS)
		entry.LastError = cst.LastError
		entry.ConfigHash = cst.ConfigHash
		entry.LastEventPath = cst.LastEventPath
		entry.ConsecutiveFailures = cst.ConsecutiveFailures
		entry.ObservedPass = cst.ObservedPass
		entry.Quota = cst.Quota
		if cst.ConfigHash != "" && cst.ConfigHash != hash {
			entry.State = CircuitNoData
			entry.Classification = ClassNoData
			entry.ConfigChanged = true
			entry.Stale = true
			entry.LastError = "config_changed_requires_probe"
			status.Channels = append(status.Channels, entry)
			status.NoDataChannels = append(status.NoDataChannels, ch.ID)
			status.Summary.Total++
			status.Summary.NoData++
			status.Summary.Unhealthy++
			continue
		}
		ageMs := nowMs - cst.LastProbeAtMS
		if ageMs < 0 {
			ageMs = 0
		}
		entry.AgeMS = ageMs
		entry.AgeS = ageMs / 1000
		entry.Fresh = ageMs <= ttl.Milliseconds()
		entry.Stale = !entry.Fresh
		entry.State = cst.State
		if entry.State == "" {
			entry.State = CircuitNoData
		}
		entry.Classification = cst.Classification
		if entry.Classification == "" {
			entry.Classification = ClassNoData
		}
		entry.Healthy = entry.State == CircuitClosed && entry.Fresh &&
			channelObservationReady(ch, cst) &&
			(cst.Classification == ClassOK ||
				(cst.ConsecutiveFailures > 0 && cst.ConsecutiveFailures < failureThreshold(cst.Classification) && cst.CooldownUntilMS == 0))
		status.Channels = append(status.Channels, entry)
		status.Summary.Total++
		if entry.Healthy {
			status.Summary.Healthy++
		} else {
			status.Summary.Unhealthy++
		}
		if entry.State == CircuitNoData || entry.Classification == ClassNoData {
			status.NoDataChannels = append(status.NoDataChannels, ch.ID)
			status.Summary.NoData++
		}
	}
	if status.NoDataChannels == nil {
		status.NoDataChannels = []string{}
	}
	return status, err
}

func channelObservationReady(ch Channel, cst *ChannelState) bool {
	if !RequiresObservation(ch) {
		return true
	}
	return cst != nil && cst.ObservedPass && cst.Quota > 0
}

// HealthyForDecision checks whether a channel's stored status can be used for
// routing at time now: observation gate for placeholders, transient failure
// count below threshold, closed+fresh+matching config hash and resolvable
// binding.
func HealthyForDecision(ch Channel, cst *ChannelState, cfg *Config, now time.Time, lookup func(string) (string, bool)) (bool, string) {
	if cst == nil || cst.LastProbeAtMS == 0 {
		return false, "no_data"
	}
	if !channelObservationReady(ch, cst) {
		return false, "placeholder_not_observed_quota_zero"
	}
	hash := ChannelConfigHash(ch, lookup)
	if cst.ConfigHash != "" && cst.ConfigHash != hash {
		return false, "config_changed"
	}
	ttl := time.Duration(cfg.FreshnessS) * time.Second
	if ttl <= 0 {
		ttl = DefaultFreshness
	}
	age := nowMS(now) - cst.LastProbeAtMS
	if age < 0 {
		age = 0
	}
	if age > ttl.Milliseconds() {
		return false, "stale"
	}
	if cst.State != CircuitClosed {
		return false, fmt.Sprintf("%s:%s", cst.State, cst.Classification)
	}
	if cst.Classification != ClassOK {
		if !(cst.ConsecutiveFailures > 0 && cst.ConsecutiveFailures < failureThreshold(cst.Classification) && cst.CooldownUntilMS == 0) {
			return false, fmt.Sprintf("%s:%s", cst.State, cst.Classification)
		}
	}
	if _, err := ResolveChannel(ch, lookup); err != nil {
		return false, "binding_unresolved"
	}
	return true, ""
}
