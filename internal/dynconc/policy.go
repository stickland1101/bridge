package dynconc

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Policy is hot-reloadable controller policy persisted in bridge.db. All
// thresholds are configurable; none of them encode a machine lifetime,
// per-machine slot count, or a capacity guess.
type Policy struct {
	Revision int `json:"revision"`

	// Baseline is a setpoint, not a ceiling. Min/UserMin are low-water
	// marks that only raise a warning; HardMax/UserMax are measured hard
	// limits where 0 means unlimited and a positive value is an explicit
	// external/deployment limit (never an invented slot count).
	Baseline int `json:"baseline"`
	Min      int `json:"min"`
	HardMax  int `json:"hard_max"`
	UserMin  int `json:"user_min"`
	UserMax  int `json:"user_max"`

	// AIMD. Decrease is multiplicative (fast), increase additive (slow).
	AIMDIncrease       int     `json:"aimd_increase"`
	AIMDDecreaseFactor float64 `json:"aimd_decrease_factor"`
	AIMDDecreaseMin    int     `json:"aimd_decrease_min"`
	CooldownS          int     `json:"cooldown_s"`

	// Demand thresholds.
	BacklogHigh  int `json:"backlog_high"`
	BacklogLow   int `json:"backlog_low"`
	P0Priority   int `json:"p0_priority"`
	WaitTimeoutS int `json:"wait_timeout_s"`

	// Resource thresholds. MemHardFloorMB is the user's stop-dispatch line;
	// DFFreeFloorMB is the measured control-plane disk floor (0 disables the
	// check, it is not a slot cap).
	MemHardFloorMB int64   `json:"mem_hard_floor_mb"`
	MemReserveMB   int64   `json:"mem_reserve_mb"`
	MaxLoadPerCPU  float64 `json:"max_load_per_cpu"`
	DFFreeFloorMB  int64   `json:"df_free_floor_mb"`

	// Freshness.
	StaleAfterS int `json:"stale_after_s"`
	QueueFreshS int `json:"queue_fresh_s"`

	// Signal thresholds.
	SpawnSuccessFloor float64 `json:"spawn_success_floor"`
	SpawnSuccessRise  float64 `json:"spawn_success_rise"`
	LongStopCeiling   float64 `json:"long_stop_ceiling"`
	LongStopRise      float64 `json:"long_stop_rise"`
	OOMDecrease       bool    `json:"oom_decrease"`
	Model429Decrease  bool    `json:"model_429_decrease"`

	// Logical pools. Canary is a hard reserve that is never lent out.
	CanaryReserve int `json:"canary_reserve"`
	BacktestShare int `json:"backtest_share"`

	// Model channel limits are external contract limits, not bridge invented
	// caps: subq is the provider's official 10, DS2 is the deployment's hard 2.
	SubqLimit int `json:"subq_limit"`
	DS2Limit  int `json:"ds2_limit"`

	// QueueTruth selects the ready source: auto|on|off. auto trusts the queue
	// only when it is fresh or has rows; an empty stale DB falls through.
	QueueTruth string `json:"queue_truth"`

	// Escape returns to the fixed 13 setpoint and ignores metrics.
	Escape bool `json:"escape"`
	// Shadow records decisions without applying them.
	Shadow bool `json:"shadow"`
}

// DefaultPolicy is the v1 controller policy: 13 baseline, 8 as a low-water
// warning (not a floor), no default hard cap (0 = unlimited), AIMD 1 up / 25%
// down, 120s breaker, 100MB hard memory floor.
func DefaultPolicy() Policy {
	return Policy{
		Revision: 1,
		Baseline: 13, Min: 8, HardMax: 0, UserMin: 0, UserMax: 0,
		AIMDIncrease: 1, AIMDDecreaseFactor: 0.25, AIMDDecreaseMin: 2, CooldownS: 120,
		BacklogHigh: 4, BacklogLow: 0, P0Priority: 1000, WaitTimeoutS: 600,
		MemHardFloorMB: 100, MemReserveMB: 768, MaxLoadPerCPU: 1.0, DFFreeFloorMB: 5120,
		StaleAfterS: 45, QueueFreshS: 600,
		SpawnSuccessFloor: 0.70, SpawnSuccessRise: 0.20,
		LongStopCeiling: 0.50, LongStopRise: 0.20,
		OOMDecrease: true, Model429Decrease: true,
		CanaryReserve: 1, BacktestShare: 2,
		SubqLimit: 10, DS2Limit: 2,
		QueueTruth: "auto", Shadow: true,
	}
}

// Normalize fills zero-valued tuning fields from defaults. HardMax/UserMax are
// deliberately not back-filled: 0 means unlimited, and a positive value is an
// explicit measured hard limit. Min/UserMin are water marks only and never
// truncate or raise a target.
func (p Policy) Normalize() Policy {
	d := DefaultPolicy()
	if p.Baseline <= 0 {
		p.Baseline = d.Baseline
	}
	if p.Min <= 0 {
		p.Min = d.Min
	}
	if p.HardMax < 0 {
		p.HardMax = 0
	}
	if p.UserMin < 0 {
		p.UserMin = 0
	}
	if p.UserMax < 0 {
		p.UserMax = 0
	}
	if p.AIMDIncrease <= 0 {
		p.AIMDIncrease = d.AIMDIncrease
	}
	if p.AIMDDecreaseFactor <= 0 || p.AIMDDecreaseFactor >= 1 {
		p.AIMDDecreaseFactor = d.AIMDDecreaseFactor
	}
	if p.AIMDDecreaseMin <= 0 {
		p.AIMDDecreaseMin = d.AIMDDecreaseMin
	}
	if p.CooldownS <= 0 {
		p.CooldownS = d.CooldownS
	}
	if p.BacklogHigh <= 0 {
		p.BacklogHigh = d.BacklogHigh
	}
	if p.BacklogLow < 0 {
		p.BacklogLow = d.BacklogLow
	}
	if p.P0Priority <= 0 {
		p.P0Priority = d.P0Priority
	}
	if p.WaitTimeoutS <= 0 {
		p.WaitTimeoutS = d.WaitTimeoutS
	}
	if p.MemHardFloorMB <= 0 {
		p.MemHardFloorMB = d.MemHardFloorMB
	}
	if p.MemReserveMB <= 0 {
		p.MemReserveMB = d.MemReserveMB
	}
	if p.MaxLoadPerCPU <= 0 {
		p.MaxLoadPerCPU = d.MaxLoadPerCPU
	}
	if p.DFFreeFloorMB < 0 {
		p.DFFreeFloorMB = d.DFFreeFloorMB
	}
	if p.StaleAfterS <= 0 {
		p.StaleAfterS = d.StaleAfterS
	}
	if p.QueueFreshS <= 0 {
		p.QueueFreshS = d.QueueFreshS
	}
	if p.SpawnSuccessFloor <= 0 || p.SpawnSuccessFloor > 1 {
		p.SpawnSuccessFloor = d.SpawnSuccessFloor
	}
	if p.SpawnSuccessRise <= 0 {
		p.SpawnSuccessRise = d.SpawnSuccessRise
	}
	if p.LongStopCeiling <= 0 || p.LongStopCeiling > 1 {
		p.LongStopCeiling = d.LongStopCeiling
	}
	if p.LongStopRise <= 0 {
		p.LongStopRise = d.LongStopRise
	}
	if p.CanaryReserve < 0 {
		p.CanaryReserve = d.CanaryReserve
	}
	if p.BacktestShare < 0 {
		p.BacktestShare = d.BacktestShare
	}
	if p.SubqLimit <= 0 {
		p.SubqLimit = d.SubqLimit
	}
	if p.DS2Limit <= 0 {
		p.DS2Limit = d.DS2Limit
	}
	switch strings.ToLower(strings.TrimSpace(p.QueueTruth)) {
	case "on", "off", "auto":
		p.QueueTruth = strings.ToLower(strings.TrimSpace(p.QueueTruth))
	default:
		p.QueueTruth = d.QueueTruth
	}
	// Only an explicit positive cap may truncate the baseline. Watermarks do
	// not act as a floor.
	if upper := p.Upper(); upper > 0 && p.Baseline > upper {
		p.Baseline = upper
	}
	if p.Baseline < 1 {
		p.Baseline = 1
	}
	if p.Revision <= 0 {
		p.Revision = 1
	}
	return p
}

// Lower is the absolute safety floor: a target is never below one slot.
func (p Policy) Lower() int { return 1 }

// Watermark returns the low-water warning level. It is not a floor.
func (p Policy) Watermark() int { return maxInt(p.Min, p.UserMin) }

// Upper returns the tightest explicitly configured positive hard limit, or 0
// when no cap is configured (unlimited).
func (p Policy) Upper() int {
	upper := 0
	for _, c := range []int{p.HardMax, p.UserMax} {
		if c > 0 && (upper == 0 || c < upper) {
			upper = c
		}
	}
	return upper
}

// HasUpper reports whether any explicit hard limit is configured.
func (p Policy) HasUpper() bool { return p.Upper() > 0 }

// EscapeTarget is the fixed safe setpoint used by the escape switch.
const EscapeTarget = 13

// Clamp applies only an explicitly configured hard limit. With no cap, v is
// returned unchanged (except for the absolute one-slot safety floor).
func (p Policy) Clamp(v int) int {
	if v < p.Lower() {
		v = p.Lower()
	}
	if upper := p.Upper(); upper > 0 && v > upper {
		v = upper
	}
	return v
}

// ParsePolicyJSON decodes a policy document over the defaults.
func ParsePolicyJSON(raw []byte) (Policy, error) {
	p := DefaultPolicy()
	if len(strings.TrimSpace(string(raw))) == 0 {
		return p.Normalize(), nil
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return Policy{}, fmt.Errorf("dynconc: decode policy: %w", err)
	}
	p = p.Normalize()
	if !p.Shadow {
		return Policy{}, fmt.Errorf("dynconc: enforce mode is not implemented; shadow must remain true")
	}
	return p, nil
}

// ApplySettings updates dotted key=value settings ("escape=true",
// "backlog_high=6") and returns the normalized policy. Unknown keys are an
// error so a typo cannot silently leave a threshold unchanged.
func (p Policy) ApplySettings(settings []string) (Policy, error) {
	p = p.Normalize()
	for _, raw := range settings {
		k, v, ok := strings.Cut(raw, "=")
		if !ok {
			return Policy{}, fmt.Errorf("dynconc: setting %q must be key=value", raw)
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		if err := p.set(k, v); err != nil {
			return Policy{}, err
		}
	}
	return p.Normalize(), nil
}

func (p *Policy) set(key, val string) error {
	intVal := func(dst *int) error {
		n, err := strconv.Atoi(val)
		if err != nil {
			return fmt.Errorf("dynconc: %s=%q is not an integer", key, val)
		}
		*dst = n
		return nil
	}
	int64Val := func(dst *int64) error {
		n, err := strconv.ParseInt(val, 10, 64)
		if err != nil {
			return fmt.Errorf("dynconc: %s=%q is not an integer", key, val)
		}
		*dst = n
		return nil
	}
	floatVal := func(dst *float64) error {
		f, err := strconv.ParseFloat(val, 64)
		if err != nil {
			return fmt.Errorf("dynconc: %s=%q is not a number", key, val)
		}
		*dst = f
		return nil
	}
	boolVal := func(dst *bool) error {
		b, err := strconv.ParseBool(val)
		if err != nil {
			return fmt.Errorf("dynconc: %s=%q is not a bool", key, val)
		}
		*dst = b
		return nil
	}
	switch key {
	case "revision":
		return intVal(&p.Revision)
	case "baseline":
		return intVal(&p.Baseline)
	case "min":
		return intVal(&p.Min)
	case "hard_max", "hardmax":
		return intVal(&p.HardMax)
	case "user_min":
		return intVal(&p.UserMin)
	case "user_max":
		return intVal(&p.UserMax)
	case "aimd_increase":
		return intVal(&p.AIMDIncrease)
	case "aimd_decrease_factor":
		return floatVal(&p.AIMDDecreaseFactor)
	case "aimd_decrease_min":
		return intVal(&p.AIMDDecreaseMin)
	case "cooldown_s":
		return intVal(&p.CooldownS)
	case "backlog_high":
		return intVal(&p.BacklogHigh)
	case "backlog_low":
		return intVal(&p.BacklogLow)
	case "p0_priority":
		return intVal(&p.P0Priority)
	case "wait_timeout_s":
		return intVal(&p.WaitTimeoutS)
	case "mem_hard_floor_mb":
		return int64Val(&p.MemHardFloorMB)
	case "mem_reserve_mb":
		return int64Val(&p.MemReserveMB)
	case "max_load_per_cpu":
		return floatVal(&p.MaxLoadPerCPU)
	case "df_free_floor_mb":
		return int64Val(&p.DFFreeFloorMB)
	case "stale_after_s":
		return intVal(&p.StaleAfterS)
	case "queue_fresh_s":
		return intVal(&p.QueueFreshS)
	case "spawn_success_floor":
		return floatVal(&p.SpawnSuccessFloor)
	case "spawn_success_rise":
		return floatVal(&p.SpawnSuccessRise)
	case "long_stop_ceiling":
		return floatVal(&p.LongStopCeiling)
	case "long_stop_rise":
		return floatVal(&p.LongStopRise)
	case "oom_decrease":
		return boolVal(&p.OOMDecrease)
	case "model_429_decrease":
		return boolVal(&p.Model429Decrease)
	case "canary_reserve":
		return intVal(&p.CanaryReserve)
	case "backtest_share":
		return intVal(&p.BacktestShare)
	case "subq_limit":
		return intVal(&p.SubqLimit)
	case "ds2_limit":
		return intVal(&p.DS2Limit)
	case "queue_truth":
		p.QueueTruth = val
		return nil
	case "escape":
		return boolVal(&p.Escape)
	case "shadow":
		b, err := strconv.ParseBool(val)
		if err != nil {
			return fmt.Errorf("dynconc: shadow=%q is not a bool", val)
		}
		if !b {
			return fmt.Errorf("dynconc: enforce mode is not implemented; shadow must remain true")
		}
		p.Shadow = true
		return nil
	default:
		return fmt.Errorf("dynconc: unknown policy key %q", key)
	}
}

func clampInt(v, lo, hi int) int {
	if hi < lo {
		hi = lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
