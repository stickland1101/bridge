package channelhealth

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

// Shadow decision logging is observational only. It records what the
// classification layer would do across the temporary-member transfer chain
// (TEMP_MODEL -> subq -> STABLE_MODEL) without changing routing, breaker state,
// the configured chain, or the STABLE_MODEL binding.
//
// The real failover order stays config-driven and is still decided by Decide.
// This view exists so operators can see classification transfers before a
// behavior change is enabled.

// ShadowMember is one channel's classification snapshot in the shadow chain.
type ShadowMember struct {
	ID                  string         `json:"id"`
	Present             bool           `json:"present"`
	State               CircuitState   `json:"state"`
	Classification      Classification `json:"classification"`
	ConsecutiveFailures int            `json:"consecutive_failures"`
	TransferAfter       int            `json:"transfer_after"`
	Healthy             bool           `json:"healthy"`
	Reason              string         `json:"reason,omitempty"`
	ObservedPass        bool           `json:"observed_pass"`
	Quota               int            `json:"quota"`
}

// ShadowTransfer is one would-be edge between adjacent shadow members.
type ShadowTransfer struct {
	From               string         `json:"from"`
	To                 string         `json:"to"`
	FromClassification Classification `json:"from_classification"`
	WouldTransfer      bool           `json:"would_transfer"`
	Reason             string         `json:"reason,omitempty"`
}

// ShadowDecision is the logged shadow view. Shadow is always true and Applied
// is always false: no caller may treat this record as an executed decision.
type ShadowDecision struct {
	GeneratedAtMS      int64            `json:"generated_at_ms"`
	Class              TaskClass        `json:"class"`
	Chain              []string         `json:"chain"`
	Members            []ShadowMember   `json:"members"`
	Transfers          []ShadowTransfer `json:"transfers"`
	Selected           string           `json:"selected,omitempty"`
	StableModelBinding string           `json:"stable_model_binding,omitempty"`
	// CutoverExitAtMS is the fixed shadow exit. It is always at most
	// ShadowCutoverMax (24h) from GeneratedAtMS; a shadow run must cut
	// over or stop when it is reached.
	CutoverExitAtMS int64 `json:"cutover_exit_at_ms"`
	CutoverMaxMS    int64 `json:"cutover_max_ms"`
	Shadow          bool  `json:"shadow"`
	Applied         bool  `json:"applied"`
}

// ShadowCutoverMax is the hard ceiling for a shadow run: the logged cutover
// exit may never be more than 24h away.
const ShadowCutoverMax = 24 * time.Hour

// ShadowCutoverExit returns the fixed exit for a run anchored at first. A zero
// anchor starts at now, and a long window is clamped to 24h.
func ShadowCutoverExit(first, now time.Time) time.Time {
	if first.IsZero() {
		first = now
	}
	exit := first.Add(ShadowCutoverMax)
	if ceiling := now.Add(ShadowCutoverMax); exit.After(ceiling) {
		exit = ceiling
	}
	return exit.UTC()
}

// ShadowChainIDs returns the fixed diagnostic transfer chain for the temporary
// member layer: temporary member, then subq, then STABLE_MODEL.
func ShadowChainIDs() []string {
	return []string{TempModelID, "subq", StableModelID}
}

// BuildShadowDecision walks ShadowChainIDs and records each member's stored
// classification plus the would-be transfer edge to the next member. It is
// pure: it never writes state, probes a channel, or rewrites a binding.
func BuildShadowDecision(cfg *Config, st *StateFile, class TaskClass, now time.Time, lookup func(string) (string, bool)) ShadowDecision {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if lookup == nil {
		lookup = os.LookupEnv
	}
	if st == nil {
		st = newState()
	}
	d := ShadowDecision{
		GeneratedAtMS:   nowMS(now),
		Class:           class,
		Chain:           ShadowChainIDs(),
		CutoverExitAtMS: ShadowCutoverExit(time.Time{}, now).UnixMilli(),
		CutoverMaxMS:    ShadowCutoverMax.Milliseconds(),
		Shadow:          true,
		Applied:         false,
	}
	if cfg != nil {
		d.StableModelBinding = UsagePolicyFor(cfg).StableModelRef
	}
	byID := map[string]Channel{}
	if cfg != nil {
		for _, ch := range cfg.Channels {
			byID[ch.ID] = ch
		}
	}
	for _, id := range d.Chain {
		m := ShadowMember{
			ID: id, State: CircuitNoData, Classification: ClassNoData,
			Reason: "unknown_channel",
		}
		if ch, ok := byID[id]; ok {
			m.Present = true
			m.Reason = ""
			cst := st.Channels[id]
			if cst != nil {
				m.State = cst.State
				if m.State == "" {
					m.State = CircuitNoData
				}
				m.Classification = cst.Classification
				if m.Classification == "" {
					m.Classification = ClassNoData
				}
				m.ConsecutiveFailures = cst.ConsecutiveFailures
				m.ObservedPass = cst.ObservedPass
				m.Quota = cst.Quota
				if m.Classification != ClassOK {
					m.TransferAfter = failureThreshold(m.Classification)
				}
			}
			if cfg != nil {
				m.Healthy, m.Reason = HealthyForDecision(ch, cst, cfg, now, lookup)
			}
		}
		d.Members = append(d.Members, m)
		if m.Healthy && d.Selected == "" {
			d.Selected = id
		}
	}
	for i := 0; i+1 < len(d.Members); i++ {
		from, to := d.Members[i], d.Members[i+1]
		tr := ShadowTransfer{
			From: from.ID, To: to.ID,
			FromClassification: from.Classification,
			WouldTransfer:      !from.Healthy,
		}
		if tr.WouldTransfer {
			tr.Reason = from.Reason
			if tr.Reason == "" {
				tr.Reason = fmt.Sprintf("%s:%s", from.State, from.Classification)
			}
		} else {
			tr.Reason = "healthy_hold"
		}
		d.Transfers = append(d.Transfers, tr)
	}
	return d
}

// AppendShadowDecisionLog appends one JSON line to path under the same
// adjacent-file flock used for channel-health state. The log is created 0600
// and contains no credential values.
func AppendShadowDecisionLog(path string, d ShadowDecision) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("channel-health shadow log path empty")
	}
	d.Shadow = true
	d.Applied = false
	if d.CutoverMaxMS <= 0 || d.CutoverMaxMS > ShadowCutoverMax.Milliseconds() {
		d.CutoverMaxMS = ShadowCutoverMax.Milliseconds()
	}
	if d.CutoverExitAtMS <= 0 {
		d.CutoverExitAtMS = d.GeneratedAtMS + ShadowCutoverMax.Milliseconds()
	}
	if d.CutoverExitAtMS-d.GeneratedAtMS > ShadowCutoverMax.Milliseconds() {
		d.CutoverExitAtMS = d.GeneratedAtMS + ShadowCutoverMax.Milliseconds()
	}
	if d.Chain == nil {
		d.Chain = ShadowChainIDs()
	}
	line, err := json.Marshal(d)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	return withStateLock(path, func() error {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := f.Write(line); err != nil {
			return err
		}
		if err := f.Sync(); err != nil {
			return err
		}
		return os.Chmod(path, 0o600)
	})
}
