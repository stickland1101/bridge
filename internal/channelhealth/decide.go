package channelhealth

import (
	"fmt"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/kit"
)

// Decision is the routing recommendation for one task class. It is pure
// output: this package never dispatches tasks or mutates the queue, and it
// never rewrites the STABLE_MODEL binding.
type Decision struct {
	GeneratedAt        string      `json:"generated_at"`
	GeneratedAtMS      int64       `json:"generated_at_ms"`
	Class              TaskClass   `json:"class"`
	Action             string      `json:"action"` // dispatch | no_dispatch
	Channel            string      `json:"channel,omitempty"`
	ChannelModel       string      `json:"channel_model,omitempty"`
	ChannelState       string      `json:"channel_state,omitempty"`
	Reason             string      `json:"reason"`
	Alert              bool        `json:"alert"`
	Degraded           bool        `json:"degraded"`
	StableModel        string      `json:"stable_model,omitempty"`
	StableModelBinding string      `json:"stable_model_binding,omitempty"`
	UsagePolicy        UsagePolicy `json:"usage_policy"`
	Chain              []string    `json:"chain"`
	Rejected           []string    `json:"rejected"`
	Alerts             []string    `json:"alerts,omitempty"`
	CooldownUntilMS    int64       `json:"cooldown_until_ms,omitempty"`
	CooldownUntil      string      `json:"cooldown_until,omitempty"`
	FreshnessTTLMS     int64       `json:"freshness_ttl_ms"`
}

func expandDecisionChain(cfg *Config, chain []string) []string {
	out := make([]string, 0, len(chain))
	seen := map[string]bool{}
	byID := make(map[string]bool, len(cfg.Channels))
	for _, ch := range cfg.Channels {
		byID[ch.ID] = true
	}
	appendUnique := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, token := range chain {
		if IsForbiddenModel(token) {
			appendUnique(token)
			continue
		}
		if byID[token] {
			appendUnique(token)
			continue
		}
		matched := false
		for _, ch := range cfg.Channels {
			if channelMatchesChainToken(token, ch) {
				appendUnique(ch.ID)
				matched = true
			}
		}
		if !matched {
			appendUnique(token)
		}
	}
	return out
}

func tempModelFailed(st *StateFile) bool {
	if st == nil {
		return false
	}
	cst := st.Channels[TempModelID]
	if cst == nil || cst.LastProbeAtMS == 0 {
		return false
	}
	if cst.State == CircuitOpen || cst.State == CircuitHalfOpen {
		return true
	}
	return cst.Classification != "" && cst.Classification != ClassOK && !cst.ObservedPass
}

func paidOrStable(ch Channel) bool {
	return ch.Paid || ch.ID == "DS" || ch.ID == StableModelID
}

// Decide applies the finalized channel-health failover rules for class:
//   - subq is the main/primary channel for p0, normal and volume.
//   - Transfer chain order: subq > TEMP_MODEL (only after observation PASS and
//     quota > 0) > openrouter/free > gemini-lite family > hy family > claude
//     family > minimax.
//   - STABLE_MODEL is the stable fallback variable for P0/normal when the
//     chain is exhausted; its binding is never rewritten by failover. Volume
//     never falls back to paid channels (including STABLE_MODEL).
//   - Forbidden families (deepseek-v4.1-flash-1214, gpt, apimoor) are rejected
//     in code even if injected manually.
//   - 401/402 auth failures transfer after one confirmation; 429/503 and other
//     transient failures transfer after two consecutive failures (state layer).
func Decide(cfg *Config, st *StateFile, class TaskClass, now time.Time, lookup func(string) (string, bool)) Decision {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if lookup == nil {
		lookup = os.LookupEnv
	}
	if st == nil {
		st = newState()
	}
	now = now.UTC()
	dec := Decision{
		GeneratedAt:   now.Format(time.RFC3339Nano),
		GeneratedAtMS: nowMS(now),
		Class:         class,
		Action:        "no_dispatch",
		Rejected:      []string{},
		Chain:         []string{},
	}
	if cfg == nil {
		dec.Reason = "nil_config"
		dec.Alert = true
		return dec
	}
	dec.FreshnessTTLMS = (time.Duration(cfg.FreshnessS) * time.Second).Milliseconds()
	if dec.FreshnessTTLMS <= 0 {
		dec.FreshnessTTLMS = DefaultFreshness.Milliseconds()
	}
	policy := UsagePolicyFor(cfg)
	dec.StableModel = StableModelID
	dec.StableModelBinding = policy.StableModelRef
	dec.UsagePolicy = policy

	chain, ok := cfg.Chains[string(class)]
	if !ok || len(chain) == 0 {
		dec.Reason = "unknown_task_class"
		dec.Alert = true
		dec.Alerts = append(dec.Alerts, fmt.Sprintf("unknown task class %q", class))
		return dec
	}
	expanded := expandDecisionChain(cfg, chain)
	dec.Chain = append(dec.Chain, expanded...)
	byID := make(map[string]Channel, len(cfg.Channels))
	for _, ch := range cfg.Channels {
		byID[ch.ID] = ch
	}
	var suppressedPaid bool
	var selected *Channel
	var selectedState *ChannelState
	stableFallback := false
	for _, id := range expanded {
		if IsForbiddenModel(id) {
			dec.Rejected = append(dec.Rejected, id+":forbidden_model")
			dec.Alert = true
			dec.Alerts = append(dec.Alerts, fmt.Sprintf("forbidden identifier/model %s rejected from chain", id))
			continue
		}
		ch, exists := byID[id]
		if !exists {
			dec.Rejected = append(dec.Rejected, id+":unknown_channel")
			continue
		}
		if IsForbiddenChannel(ch) {
			dec.Rejected = append(dec.Rejected, id+":forbidden_model")
			dec.Alert = true
			dec.Alerts = append(dec.Alerts, fmt.Sprintf("forbidden identifier/model in channel %s rejected", id))
			continue
		}
		if class == TaskVolume && paidOrStable(ch) {
			suppressedPaid = true
			dec.Rejected = append(dec.Rejected, id+":paid_fallback_suppressed")
			continue
		}
		cst := st.Channels[ch.ID]
		healthy, why := HealthyForDecision(ch, cst, cfg, now, lookup)
		if !healthy {
			dec.Rejected = append(dec.Rejected, id+":"+why)
			continue
		}
		chCopy := ch
		selected = &chCopy
		selectedState = cst
		break
	}

	// STABLE_MODEL final fallback (never for volume and never mutation of the
	// configured binding). If STABLE_MODEL was already in the chain it was
	// evaluated above; do not evaluate it twice.
	if selected == nil && class != TaskVolume {
		if stableCh, ok := byID[StableModelID]; ok && !IsForbiddenChannel(stableCh) && !kit.ContainsString(expanded, StableModelID) {
			cst := st.Channels[StableModelID]
			if healthy, why := HealthyForDecision(stableCh, cst, cfg, now, lookup); healthy {
				chCopy := stableCh
				selected = &chCopy
				selectedState = cst
				stableFallback = true
			} else {
				dec.Rejected = append(dec.Rejected, StableModelID+":"+why)
			}
		}
	}

	if selected == nil {
		switch class {
		case TaskVolume:
			for _, ch := range cfg.Channels {
				if paidOrStable(ch) {
					suppressedPaid = true
					tag := ch.ID + ":paid_fallback_suppressed"
					if !kit.ContainsString(dec.Rejected, tag) {
						dec.Rejected = append(dec.Rejected, tag)
					}
				}
			}
			dec.Reason = "volume_no_healthy_free_channel"
			if suppressedPaid {
				dec.Reason = "volume_no_healthy_free_channel_paid_suppressed"
			}
			dec.Alert = true
			dec.Alerts = append(dec.Alerts, "volume task not dispatched; paid fallback suppressed")
		case TaskP0:
			dec.Reason = "p0_no_healthy_channel"
			dec.Alert = true
			dec.Alerts = append(dec.Alerts, "P0 task has no healthy channel")
		default:
			dec.Reason = "no_healthy_channel"
			dec.Alert = true
		}
		return dec
	}

	dec.Action = "dispatch"
	dec.Channel = selected.ID
	dec.ChannelModel = selected.CanonicalModelRef()
	dec.ChannelState = string(selectedState.State)
	dec.CooldownUntilMS = selectedState.CooldownUntilMS
	dec.CooldownUntil = msToISO(selectedState.CooldownUntilMS)
	if stableFallback {
		dec.Degraded = true
		dec.Reason = "stable_model_fallback"
		if class == TaskP0 {
			dec.Alert = true
			dec.Alerts = append(dec.Alerts, "P0 task degraded to STABLE_MODEL stable fallback")
		}
		return dec
	}
	primary := ""
	if len(expanded) > 0 {
		primary = expanded[0]
	}
	switch class {
	case TaskP0:
		if selected.ID == primary {
			dec.Reason = "p0_primary_ok"
		} else {
			dec.Degraded = true
			dec.Alert = true
			dec.Reason = "p0_primary_unhealthy_degraded_to_" + selected.ID
			dec.Alerts = append(dec.Alerts, fmt.Sprintf("P0 degraded from %s to %s", primary, selected.ID))
		}
	case TaskNormal:
		if selected.ID == "subq" && tempModelFailed(st) {
			dec.Degraded = true
			dec.Reason = "temp_model_failed_fallback_subq"
		} else if selected.ID == primary {
			dec.Reason = "normal_primary_ok"
		} else {
			dec.Degraded = true
			dec.Reason = "normal_fallback_" + selected.ID
		}
	case TaskVolume:
		if selected.ID == primary {
			dec.Reason = "volume_primary_ok"
		} else {
			dec.Degraded = true
			dec.Reason = "volume_fallback_" + selected.ID
		}
	default:
		dec.Reason = "dispatch_fallback_" + selected.ID
	}
	return dec
}

func kit.ContainsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
