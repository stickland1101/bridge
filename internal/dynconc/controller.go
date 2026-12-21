package dynconc

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strings"
)

// Reason codes. They are stable machine-readable tokens: every number that
// moved the target, and every UNKNOWN that vetoed a raise, has one.
const (
	ReasonEscape          = "escape_switch"
	ReasonBreakerCooldown = "breaker_cooldown"
	ReasonMemHardFloor    = "mem_below_hard_floor"
	ReasonMemTight        = "mem_tight"
	ReasonBelowWatermark  = "below_watermark"
	ReasonLoadHigh        = "control_load_high"
	ReasonDFLow           = "control_df_low"
	ReasonLeaseRejected   = "lease_rejected"
	ReasonOOM             = "oom_signal"
	ReasonModel429        = "model_429"
	ReasonSpawnFailure    = "spawn_failure_rate"
	ReasonSpawnRising     = "spawn_success_rising"
	ReasonLongStop        = "long_stop_rate"
	ReasonLongStopRising  = "long_stop_rising"
	ReasonBacklogHeavy    = "backlog_heavy"
	ReasonBacklogNone     = "backlog_none"
	ReasonP0Waiting       = "p0_waiting"
	ReasonWaitTimeout     = "wait_timeout"
	ReasonSupplyHeadroom  = "supply_headroom"
	ReasonSupplyNoRoom    = "supply_no_headroom"
	ReasonSupplyUnknown   = "supply_unknown_no_raise"
	ReasonDemandUnknown   = "demand_unknown_hold"
	ReasonClampedUpper    = "clamped_upper"
	ReasonClampedLower    = "clamped_lower"
	ReasonNeedsUserOrder  = "needs_user_order"
	ReasonAIMDIncrease    = "aimd_increase"
	ReasonAIMDDecrease    = "aimd_decrease"
	ReasonBaselineRestore = "baseline_restore"
	ReasonNoSignal        = "no_signal_hold"
)

// Decide computes one shadow decision and the next cross-tick state. It is a
// pure function: no I/O, no dispatch, no lane mutation.
func Decide(obs Observation, pol Policy, st State, nowMS int64) (Decision, State) {
	pol = pol.Normalize()
	if nowMS <= 0 {
		nowMS = obs.AtMS
	}
	old := st.Target
	if old <= 0 {
		old = pol.Baseline
	}
	old = maxInt(old, pol.Lower())
	breaker := st.Breaker
	if breaker.State == "" {
		breaker.State = "closed"
	}
	if breaker.UntilMS > 0 && nowMS >= breaker.UntilMS && breaker.State == "open" {
		breaker.State = "half_open"
	}

	reasons := make([]string, 0, 8)
	target := old
	action := "hold"

	if pol.Escape {
		target = EscapeTarget
		reasons = append(reasons, ReasonEscape)
		action = "escape"
		breaker = BreakerState{State: "closed"}
	} else {
		critical := criticalSignals(obs, pol, st, &reasons)
		switch {
		case critical:
			step := int(math.Ceil(float64(old) * pol.AIMDDecreaseFactor))
			if step < pol.AIMDDecreaseMin {
				step = pol.AIMDDecreaseMin
			}
			target = maxInt(pol.Lower(), old-step)
			breaker = BreakerState{
				State: "open", Level: target,
				UntilMS: nowMS + int64(pol.CooldownS)*1000,
			}
			reasons = append(reasons, ReasonAIMDDecrease)
			action = "decrease"
		case breaker.State == "open" && nowMS < breaker.UntilMS:
			if breaker.Level > 0 {
				target = minInt(old, breaker.Level)
			} else {
				target = old
			}
			reasons = append(reasons, ReasonBreakerCooldown)
			action = "hold"
		default:
			if breaker.State == "half_open" {
				breaker = BreakerState{State: "closed"}
			}
			heavy := demandHeavy(obs, pol, &reasons)
			noBacklog := demandQuiet(obs, pol)
			headroom := supplyHeadroom(obs, pol)
			switch {
			case heavy && headroom:
				target = old + pol.AIMDIncrease
				reasons = append(reasons, ReasonSupplyHeadroom, ReasonAIMDIncrease)
				action = "increase"
			case heavy && !headroom:
				if !obs.Supply.Known || obs.Supply.Status == StatusStale || obs.Supply.Status == StatusUnknown {
					reasons = append(reasons, ReasonSupplyUnknown)
				} else {
					reasons = append(reasons, ReasonSupplyNoRoom)
				}
				action = "hold"
			case noBacklog:
				target = pol.Baseline
				reasons = append(reasons, ReasonBacklogNone, ReasonBaselineRestore)
				action = "baseline"
			case !obs.Demand.Known:
				reasons = append(reasons, ReasonDemandUnknown)
				action = "hold"
			default:
				reasons = append(reasons, ReasonNoSignal)
				action = "hold"
			}
		}
	}

	// A raise is never justified by UNKNOWN/stale evidence. This is the
	// "stale telemetry does not pretend headroom" contract.
	if target > old {
		veto := false
		if !obs.Supply.Known || obs.Supply.Status == StatusStale || obs.Supply.Status == StatusUnknown {
			veto = true
			reasons = append(reasons, ReasonSupplyUnknown)
		}
		if !obs.Demand.Known {
			veto = true
			reasons = append(reasons, ReasonDemandUnknown)
		}
		if veto {
			target = old
			action = "hold"
		}
	}

	if !obs.Demand.Known {
		if len(obs.Demand.MissingSources) > 0 {
			appendSourceReasons(&reasons, "demand_source_unknown", obs.Demand.MissingSources)
		} else if obs.Demand.Source != "" && obs.Demand.Source != SourceUnknown {
			reasons = append(reasons, "demand_source_stale:"+obs.Demand.Source)
		}
	}
	if (!obs.Supply.Known || obs.Supply.Status == StatusStale || obs.Supply.Status == StatusUnknown) &&
		len(obs.Supply.MissingSources) > 0 {
		appendSourceReasons(&reasons, "supply_source_unknown", obs.Supply.MissingSources)
	}

	desired := target
	clamped := pol.Clamp(desired)
	if clamped < desired {
		// Only an explicitly configured measured hard limit may truncate.
		reasons = append(reasons, ReasonClampedUpper)
	} else if clamped > desired {
		reasons = append(reasons, ReasonClampedLower)
	}
	if wm := pol.Watermark(); wm > 0 && clamped < wm {
		// A water mark is a warning; it never truncates or forces a fill.
		reasons = append(reasons, ReasonBelowWatermark)
	}
	needsOrder := pol.HasUpper() && desired > pol.Upper()
	if needsOrder {
		reasons = append(reasons, ReasonNeedsUserOrder)
	}

	canary := minInt(pol.CanaryReserve, clamped)
	remaining := clamped - canary
	backtest := minInt(pol.BacktestShare, remaining)
	lane := remaining - backtest

	modelPlan := modelSuggestions(obs.Inflight, pol)
	summary := inputSummary(obs, pol, old, desired, clamped)
	dec := Decision{
		TickID:         tickID(nowMS, summary),
		AtMS:           nowMS,
		Mode:           "shadow",
		OldTarget:      old,
		Desired:        desired,
		Clamped:        clamped,
		Applied:        false,
		Action:         action,
		ReasonCodes:    dedupeStrings(reasons),
		Breaker:        breaker,
		InputSummary:   summary,
		LaneSlots:      lane,
		BacktestSlots:  backtest,
		CanaryReserved: canary,
		ModelPlan:      modelPlan,
		NeedsUserOrder: needsOrder,
		DispatchHold:   obs.Control.MemAvailableMB != nil && *obs.Control.MemAvailableMB < pol.MemHardFloorMB,
		PolicyRevision: pol.Revision,
	}
	next := State{
		Target:       clamped,
		Breaker:      breaker,
		LastSpawnOK:  st.LastSpawnOK,
		LastLongStop: st.LastLongStop,
		Last429:      st.Last429,
		UpdatedAtMS:  nowMS,
	}
	if obs.Inflight.SpawnSuccessRate != nil {
		v := *obs.Inflight.SpawnSuccessRate
		next.LastSpawnOK = &v
	}
	if obs.Inflight.LongStopRate != nil {
		v := *obs.Inflight.LongStopRate
		next.LastLongStop = &v
	}
	if obs.Inflight.Model429 != nil {
		v := *obs.Inflight.Model429
		next.Last429 = &v
	}
	return dec, next
}

// criticalSignals appends every alarm reason and reports whether any fired.
func criticalSignals(obs Observation, pol Policy, st State, reasons *[]string) bool {
	critical := false
	if obs.Control.MemAvailableMB != nil {
		mb := *obs.Control.MemAvailableMB
		if mb < pol.MemHardFloorMB {
			critical = true
			*reasons = append(*reasons, ReasonMemHardFloor)
		}
	}
	if pol.OOMDecrease && obs.Signals.OOM {
		critical = true
		*reasons = append(*reasons, ReasonOOM)
	}
	if obs.Inflight.Model429 != nil && *obs.Inflight.Model429 > 0 {
		if pol.Model429Decrease {
			critical = true
			*reasons = append(*reasons, ReasonModel429)
		}
	}
	if obs.Inflight.SpawnSuccessRate != nil {
		rate := *obs.Inflight.SpawnSuccessRate
		if rate < pol.SpawnSuccessFloor {
			critical = true
			*reasons = append(*reasons, ReasonSpawnFailure)
		}
		if st.LastSpawnOK != nil && *st.LastSpawnOK-rate >= pol.SpawnSuccessRise {
			critical = true
			*reasons = append(*reasons, ReasonSpawnRising)
		}
	}
	if obs.Inflight.LongStopRate != nil {
		rate := *obs.Inflight.LongStopRate
		if rate > pol.LongStopCeiling {
			critical = true
			*reasons = append(*reasons, ReasonLongStop)
		}
		if st.LastLongStop != nil && rate-*st.LastLongStop >= pol.LongStopRise {
			critical = true
			*reasons = append(*reasons, ReasonLongStopRising)
		}
	}
	// Control-plane load and disk are measured hard limits, not estimates.
	// Prefer the control-plane reading and fall back to the supply average.
	load := obs.Control.Load1
	if load == nil {
		load = obs.Supply.AvgLoad1
	}
	if load != nil && obs.Supply.TotalCPUCores != nil && *obs.Supply.TotalCPUCores > 0 {
		if *load/float64(*obs.Supply.TotalCPUCores) >= pol.MaxLoadPerCPU {
			critical = true
			*reasons = append(*reasons, ReasonLoadHigh)
		}
	}
	if obs.Control.DFFreeBytes != nil && pol.DFFreeFloorMB > 0 {
		if *obs.Control.DFFreeBytes < pol.DFFreeFloorMB<<20 {
			critical = true
			*reasons = append(*reasons, ReasonDFLow)
		}
	}
	for _, ex := range obs.Supply.Executors {
		ls := strings.ToLower(ex.LeaseStatus)
		if strings.Contains(ls, "reject") || strings.Contains(ls, "denied") || strings.Contains(ls, "oom") {
			critical = true
			*reasons = append(*reasons, ReasonLeaseRejected)
			break
		}
	}
	return critical
}

// demandHeavy reports whether backlog, P0 or wait timeout justifies raising.
func demandHeavy(obs Observation, pol Policy, reasons *[]string) bool {
	if !obs.Demand.Known {
		return false
	}
	heavy := false
	if obs.Demand.Ready != nil && *obs.Demand.Ready >= pol.BacklogHigh {
		heavy = true
		*reasons = append(*reasons, ReasonBacklogHeavy)
	}
	if obs.Demand.P0 != nil && *obs.Demand.P0 > 0 {
		heavy = true
		*reasons = append(*reasons, ReasonP0Waiting)
	}
	if obs.Demand.HeadWaitS != nil && *obs.Demand.HeadWaitS >= float64(pol.WaitTimeoutS) {
		heavy = true
		*reasons = append(*reasons, ReasonWaitTimeout)
	}
	return heavy
}

// demandQuiet is true only for a known, genuinely empty backlog. An UNKNOWN
// source is not quiet: it holds the target instead of restoring baseline.
func demandQuiet(obs Observation, pol Policy) bool {
	if !obs.Demand.Known || obs.Demand.Ready == nil {
		return false
	}
	if *obs.Demand.Ready > pol.BacklogLow {
		return false
	}
	if obs.Demand.P0 != nil && *obs.Demand.P0 > 0 {
		return false
	}
	return true
}

// supplyHeadroom requires fresh, measured supply: stale rows keep last-known
// numbers but are not headroom.
func supplyHeadroom(obs Observation, pol Policy) bool {
	if !obs.Supply.Known || !obs.Supply.HeadroomKnown {
		return false
	}
	if obs.Supply.Status == StatusStale || obs.Supply.Status == StatusUnknown {
		return false
	}
	if obs.Control.MemAvailableMB == nil || *obs.Control.MemAvailableMB < pol.MemReserveMB {
		return false
	}
	if obs.Supply.TotalMemAvailMB != nil && *obs.Supply.TotalMemAvailMB < pol.MemReserveMB {
		return false
	}
	if obs.Supply.TotalCPUCores != nil && *obs.Supply.TotalCPUCores > 0 && obs.Supply.AvgLoad1 != nil {
		if *obs.Supply.AvgLoad1/float64(*obs.Supply.TotalCPUCores) >= pol.MaxLoadPerCPU {
			return false
		}
	}
	return true
}

// modelSuggestions is advice only: subq official 10, DS2 hard 2, overflow to
// the fill channel only when the primary has no headroom.
func modelSuggestions(in InflightMetrics, pol Policy) []ModelSuggestion {
	limits := []struct {
		name  string
		limit int
	}{
		{"subq", pol.SubqLimit},
		{"DS2", pol.DS2Limit},
	}
	out := make([]ModelSuggestion, 0, len(limits))
	for _, l := range limits {
		inflight := in.ModelInflight[l.name]
		free := l.limit - inflight
		if free < 0 {
			free = 0
		}
		s := ModelSuggestion{Channel: l.name, Limit: l.limit, Inflight: inflight, Free: free}
		switch {
		case free > 0:
			s.Action = "accept"
		case l.name == "subq":
			s.Action = "overflow_to_fill"
			s.Reason = "subq_at_official_limit"
		default:
			s.Action = "hold"
			s.Reason = "hard_limit"
		}
		out = append(out, s)
	}
	return out
}

func inputSummary(obs Observation, pol Policy, old, desired, clamped int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "supply=%s known=%t headroom=%t exec=%d", obs.Supply.Status, obs.Supply.Known, obs.Supply.HeadroomKnown, len(obs.Supply.Executors))
	if obs.Supply.TotalMemAvailMB != nil {
		fmt.Fprintf(&b, " mem_avail=%dMB", *obs.Supply.TotalMemAvailMB)
	} else {
		b.WriteString(" mem_avail=UNKNOWN")
	}
	if obs.Supply.AvgLoad1 != nil {
		fmt.Fprintf(&b, " load=%.2f", *obs.Supply.AvgLoad1)
	}
	if obs.Supply.Running != nil {
		fmt.Fprintf(&b, " running=%d", *obs.Supply.Running)
	}
	if obs.Demand.Known && obs.Demand.Ready != nil {
		fmt.Fprintf(&b, " ready=%d src=%s", *obs.Demand.Ready, obs.Demand.Source)
		if obs.Demand.P0 != nil {
			fmt.Fprintf(&b, " p0=%d", *obs.Demand.P0)
		}
		if obs.Demand.HeadWaitS != nil {
			fmt.Fprintf(&b, " head_wait=%.0fs", *obs.Demand.HeadWaitS)
		}
	} else {
		b.WriteString(" ready=UNKNOWN src=")
		b.WriteString(obs.Demand.Source)
	}
	if obs.Inflight.Live != nil {
		fmt.Fprintf(&b, " live=%d", *obs.Inflight.Live)
	}
	if obs.Inflight.SpawnSuccessRate != nil {
		fmt.Fprintf(&b, " spawn=%.2f", *obs.Inflight.SpawnSuccessRate)
	}
	if obs.Inflight.SpawnLatencyMS != nil {
		fmt.Fprintf(&b, " spawn_ms=%.0f", *obs.Inflight.SpawnLatencyMS)
	}
	if obs.Inflight.Model429 != nil {
		fmt.Fprintf(&b, " 429=%d", *obs.Inflight.Model429)
	}
	if obs.Control.MemAvailableMB != nil {
		fmt.Fprintf(&b, " mem=%dMB", *obs.Control.MemAvailableMB)
	} else {
		b.WriteString(" mem=UNKNOWN")
	}
	if obs.Control.DFFreeBytes != nil {
		fmt.Fprintf(&b, " df=%.1fGiB", float64(*obs.Control.DFFreeBytes)/float64(1<<30))
	}
	capText := "unlimited"
	if pol.HasUpper() {
		capText = fmt.Sprint(pol.Upper())
	}
	fmt.Fprintf(&b, " old=%d desired=%d clamped=%d watermark=%d cap=%s", old, desired, clamped, pol.Watermark(), capText)
	return b.String()
}

func tickID(atMS int64, summary string) string {
	sum := sha256.Sum256([]byte(summary))
	return fmt.Sprintf("dyn-%d-%s", atMS, hex.EncodeToString(sum[:6]))
}

// appendSourceReasons names missing sources in the decision log, bounded so a
// broken directory cannot grow reason codes without limit.
func appendSourceReasons(reasons *[]string, prefix string, names []string) {
	for i, n := range names {
		if i >= 3 {
			return
		}
		if n == "" {
			continue
		}
		*reasons = append(*reasons, prefix+":"+n)
	}
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// HasReason reports whether a decision contains a reason code.
func HasReason(d Decision, code string) bool {
	for _, r := range d.ReasonCodes {
		if r == code {
			return true
		}
	}
	return false
}
