// Colab replenish planner (plan-6a5cd1cf, folder91 colab-lab). Pure function, no IO/secrets.
// Go candidate mirroring colab_replenish.py plan(): starts budget 20/24h, POST
// threshold <=18, pause window <=1800s covering needed expiries, exactly <=1
// POST, missing fields = UNKNOWN blocked (nil pointer, never 0).
package replenish

import (
	"fmt"
	"sort"
)

const (
	Budget     = 20
	Threshold  = 18
	PauseMax   = 1800
	Guard      = 60
	HoursFrac  = 0.7
	daySeconds = 86400
)

type Account struct {
	Slug                *string  `json:"slug"`
	Enabled             *bool    `json:"enabled"`
	TokenPresent        *bool    `json:"token_present"`
	State               *string  `json:"state"`
	CooldownUntil       *int64   `json:"cooldown_until"`
	Hours24h            *float64 `json:"hours_24h"`
	HoursCap            *float64 `json:"hours_cap"`
	StartsTimestamps24h *[]int64 `json:"starts_timestamps_24h"`
}

type Input struct {
	Now                    *int64     `json:"now"`
	TargetPool             *int64     `json:"target_pool"`
	ActivePool             *int64     `json:"active_pool"`
	AdminAuthenticated     *bool      `json:"admin_authenticated"`
	PinHealthy             *bool      `json:"pin_healthy"`
	BuildEnabled           *bool      `json:"build_enabled"`
	RotationPausedVerified *bool      `json:"rotation_paused_verified"`
	ExcludePrimary         *bool      `json:"exclude_primary"`
	Accounts               *[]Account `json:"accounts"`
}

type Filtered struct {
	Slug   *string `json:"slug"`
	Reason string  `json:"reason"`
}

type Result struct {
	Action     string     `json:"action"`
	PostCount  int        `json:"post_count"`
	Slug       *string    `json:"slug"`
	PostAt     *int64     `json:"post_at,omitempty"`
	PauseBy    *int64     `json:"pause_by,omitempty"`
	Starts     *int       `json:"starts,omitempty"`
	NextExpiry *int64     `json:"next_expiry,omitempty"`
	Reasons    []string   `json:"reasons"`
	Filtered   []Filtered `json:"filtered"`
}

func blocked(reasons []string, filtered []Filtered) Result {
	if filtered == nil {
		filtered = []Filtered{}
	}
	return Result{Action: "BLOCKED", PostCount: 0, Reasons: reasons, Filtered: filtered}
}

func isTrue(b *bool) bool  { return b != nil && *b }
func isFalse(b *bool) bool { return b != nil && !*b }

func pick(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

type candidate struct {
	slug       string
	postAt     *int64
	pauseBy    *int64
	starts     int
	nextExpiry *int64
}

func Plan(inp Input) Result {
	if inp.Now == nil || inp.TargetPool == nil || inp.ActivePool == nil {
		return blocked([]string{"UNKNOWN: now/target_pool/active_pool missing"}, nil)
	}
	now := *inp.Now
	if *inp.TargetPool-*inp.ActivePool <= 0 {
		return Result{Action: "NOOP", PostCount: 0, Reasons: []string{"deficit<=0"}, Filtered: []Filtered{}}
	}
	// blue: table-driven gates, same order/reasons as the nested form
	var gates []string
	for _, g := range []struct {
		bad    bool
		reason string
	}{
		{!isTrue(inp.AdminAuthenticated), pick(isFalse(inp.AdminAuthenticated), "admin_not_authenticated", "UNKNOWN: admin_authenticated")},
		{!isTrue(inp.PinHealthy), pick(isFalse(inp.PinHealthy), "pin_not_healthy", "UNKNOWN: pin_healthy")},
		{!isFalse(inp.BuildEnabled), pick(isTrue(inp.BuildEnabled), "build_enabled", "UNKNOWN: build_enabled")},
	} {
		if g.bad {
			gates = append(gates, g.reason)
		}
	}
	if len(gates) > 0 {
		return blocked(gates, nil)
	}
	if inp.Accounts == nil {
		return blocked([]string{"UNKNOWN: accounts"}, nil)
	}
	excludePrimary := inp.ExcludePrimary == nil || *inp.ExcludePrimary
	filtered := []Filtered{}
	var candidates []candidate
	for _, a := range *inp.Accounts {
		filt := func(reason string) { filtered = append(filtered, Filtered{Slug: a.Slug, Reason: reason}) }
		if a.Slug == nil {
			filt("UNKNOWN: slug")
			continue
		}
		slug := *a.Slug
		state := "None"
		if a.State != nil {
			state = *a.State
		}
		// blue: table-driven, first hit names the filter (mirrors Python)
		checks := []struct {
			bad    bool
			reason string
		}{
			{excludePrimary && slug == "primary", "primary_excluded"},
			{!isTrue(a.Enabled), "disabled_or_UNKNOWN"},
			{!isTrue(a.TokenPresent), "token_missing_or_UNKNOWN"},
			{state != "none" && state != "idle", "state_" + state},
			{a.CooldownUntil != nil && *a.CooldownUntil > now, cooldownReason(a.CooldownUntil)},
			{a.Hours24h == nil || a.HoursCap == nil, "UNKNOWN: hours"},
			{a.HoursCap != nil && *a.HoursCap != 0 && a.Hours24h != nil && *a.Hours24h >= HoursFrac**a.HoursCap, "hours_24h>=0.7cap"},
		}
		hit := ""
		for _, c := range checks {
			if c.bad {
				hit = c.reason
				break
			}
		}
		if hit != "" {
			filt(hit)
			continue
		}
		if a.StartsTimestamps24h == nil {
			filt("UNKNOWN: starts_timestamps_24h")
			continue
		}
		var expiries []int64
		for _, t := range *a.StartsTimestamps24h {
			if now-daySeconds < t && t <= now {
				expiries = append(expiries, t+daySeconds)
			}
		}
		sort.Slice(expiries, func(i, j int) bool { return expiries[i] < expiries[j] })
		starts := len(expiries)
		need := starts - Threshold
		if need <= 0 {
			postAt, pauseBy := now, now
			candidates = append(candidates, candidate{slug, &postAt, &pauseBy, starts, nil})
			continue
		}
		var foundPost, foundPause *int64
		for i := 0; i+need-1 < len(expiries); i++ {
			first, last := expiries[i], expiries[i+need-1]
			// pause must start before first expiry, hold to last; span incl guard
			if last-(first-Guard) <= PauseMax {
				pause := first - Guard
				if last-now <= PauseMax {
					pause = now
				}
				post := last
				foundPost, foundPause = &post, &pause
				break
			}
		}
		if foundPost != nil {
			candidates = append(candidates, candidate{slug, foundPost, foundPause, starts, nil})
		} else {
			// need > 0 implies starts > Threshold, so expiries is non-empty
			next := expiries[0]
			filt(fmt.Sprintf("no_pause_window<=1800s next_expiry_%d", next))
			candidates = append(candidates, candidate{slug, nil, nil, starts, &next})
		}
	}
	var viable []candidate
	for _, c := range candidates {
		if c.postAt != nil {
			viable = append(viable, c)
		}
	}
	if len(viable) == 0 {
		if len(candidates) > 0 {
			var nxt *int64
			for _, c := range candidates {
				if c.nextExpiry != nil && (nxt == nil || *c.nextExpiry < *nxt) {
					nxt = c.nextExpiry
				}
			}
			return Result{Action: "WAIT", PostCount: 0, NextExpiry: nxt,
				Reasons: []string{"no candidate within pause window"}, Filtered: filtered}
		}
		return blocked([]string{"no eligible account"}, filtered)
	}
	sort.Slice(viable, func(i, j int) bool {
		if *viable[i].postAt != *viable[j].postAt {
			return *viable[i].postAt < *viable[j].postAt
		}
		return viable[i].slug < viable[j].slug
	})
	best := viable[0]
	base := Result{Slug: &best.slug, PostAt: best.postAt, PauseBy: best.pauseBy,
		Starts: &best.starts, Filtered: filtered}
	if *best.postAt > now {
		if *best.pauseBy <= now {
			base.Action, base.PostCount = "PREPARE_PAUSE", 0
			base.Reasons = []string{"pause now, POST at post_at after starts<=18 recheck"}
			return base
		}
		base.Action, base.PostCount = "WAIT_UNTIL", 0
		base.Reasons = []string{"pause at pause_by, POST at post_at"}
		return base
	}
	if !isTrue(inp.RotationPausedVerified) {
		base.Action, base.PostCount = "PREPARE_PAUSE", 0
		base.Reasons = []string{"rotation pause not verified (config/state/no-CreateLease)"}
		return base
	}
	base.Action, base.PostCount = "POST_ONE", 1
	base.Reasons = []string{"exactly 1 POST, no retry/second slug; recheck starts<=18 immediately before"}
	return base
}

func cooldownReason(cd *int64) string {
	if cd == nil || *cd == 0 {
		return ""
	}
	return fmt.Sprintf("cooldown_until_%d", *cd)
}
