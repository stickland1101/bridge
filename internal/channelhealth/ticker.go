package channelhealth

// Probe ticker: one ProbeAll pass persisted as one channel_probe_ticks row
// plus per-channel channel_probe_results rows. Persistence is shadow-only:
// it records breaker observations and never dispatches work, rewrites the
// STABLE_MODEL binding or changes the lane queue.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// TickerOptions controls one tick or a bounded ticker loop.
type TickerOptions struct {
	// Interval is the wait between ticks in RunProbeTicker.
	Interval time.Duration
	// Ticks bounds RunProbeTicker; <= 0 runs until ctx is cancelled.
	Ticks int
	// TickID is an optional base id. RunProbeTicker suffixes it with -1, -2...
	TickID string
	// Probe carries clock, credential lookup, timeout and inbox plumbing.
	Probe ProbeOptions
}

// RunProbeTick runs one ProbeAll pass and records it in the unified DB. The
// returned ProbeReport is the live decision view; the tick is the persisted
// shadow record. Probe errors are still recorded before being returned.
func RunProbeTick(ctx context.Context, cfg *Config, statePath string, store *bridgedb.Store, opts TickerOptions) (ProbeReport, bridgedb.ChannelProbeTick, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if store == nil {
		return ProbeReport{}, bridgedb.ChannelProbeTick{}, fmt.Errorf("nil channel probe store")
	}
	started := opts.Probe.now()
	rep, probeErr := ProbeAll(cfg, statePath, opts.Probe)
	finished := opts.Probe.now()

	decisions, decisionWarn := probeDecisions(cfg, statePath, finished, opts.Probe.lookup())
	warnings := append([]string(nil), rep.Warnings...)
	if decisionWarn != "" {
		warnings = append(warnings, decisionWarn)
	}

	tickID := strings.TrimSpace(opts.TickID)
	if tickID == "" {
		tickID = fmt.Sprintf("probe-%d", started.UTC().UnixNano())
	}
	tick := bridgedb.ChannelProbeTick{
		TickID:       tickID,
		StartedAtMS:  nowMS(started),
		FinishedAtMS: nowMS(finished),
		IntervalMS:   opts.Interval.Milliseconds(),
		Mode:         "shadow",
		StatePath:    statePath,
		SummaryJSON:  bridgedb.MarshalChannelProbeSummary(warnings, rep.Errors, decisions),
		Decisions:    decisions,
		Results:      make([]bridgedb.ChannelProbeResult, 0, len(rep.Results)),
	}
	for _, r := range rep.Results {
		tick.Results = append(tick.Results, bridgedb.ChannelProbeResult{
			TickID:              tickID,
			Channel:             r.Channel,
			State:               string(r.State),
			Classification:      string(r.Classification),
			HTTPStatus:          r.HTTPStatus,
			Code:                r.Code,
			Stage:               r.Stage,
			DurationMS:          r.DurationMS,
			Requests:            r.Requests,
			Skipped:             r.Skipped,
			ConsecutiveFailures: r.ConsecutiveFailures,
			ObservedPass:        r.ObservedPass,
			Quota:               r.Quota,
			CooldownUntilMS:     r.CooldownUntilMS,
			EventPath:           r.EventPath,
		})
	}
	recErr := store.RecordChannelProbeTick(ctx, tick)
	if probeErr != nil || recErr != nil {
		switch {
		case probeErr != nil && recErr != nil:
			return rep, tick, fmt.Errorf("%v; record probe tick: %w", probeErr, recErr)
		case probeErr != nil:
			return rep, tick, probeErr
		default:
			return rep, tick, recErr
		}
	}
	return rep, tick, nil
}

// probeDecisions snapshots the current breaker state and records the routing
// recommendation for every task class. It is best effort: a state read error
// becomes a bounded warning and the empty state still yields explicit rows.
func probeDecisions(cfg *Config, statePath string, now time.Time, lookup func(string) (string, bool)) ([]bridgedb.ChannelProbeDecision, string) {
	st, err := LoadState(statePath)
	warn := ""
	if err != nil {
		st = newState()
		warn = "decision state: " + err.Error()
	}
	out := make([]bridgedb.ChannelProbeDecision, 0, 3)
	for _, class := range []TaskClass{TaskP0, TaskNormal, TaskVolume} {
		dec := Decide(cfg, st, class, now, lookup)
		out = append(out, bridgedb.ChannelProbeDecision{
			Class:        string(dec.Class),
			Action:       dec.Action,
			Channel:      dec.Channel,
			ChannelState: dec.ChannelState,
			Reason:       dec.Reason,
			Alert:        dec.Alert,
			Degraded:     dec.Degraded,
			Chain:        dec.Chain,
			Rejected:     dec.Rejected,
		})
	}
	return out, warn
}

// RunProbeTicker runs Ticks probe passes (or until ctx is cancelled), waiting
// Interval between them. Each pass is persisted independently.
func RunProbeTicker(ctx context.Context, cfg *Config, statePath string, store *bridgedb.Store, opts TickerOptions) ([]bridgedb.ChannelProbeTick, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Interval <= 0 {
		opts.Interval = time.Minute
	}
	var out []bridgedb.ChannelProbeTick
	for i := 0; opts.Ticks <= 0 || i < opts.Ticks; i++ {
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		default:
		}
		one := opts
		if base := strings.TrimSpace(opts.TickID); base != "" {
			one.TickID = fmt.Sprintf("%s-%d", base, i+1)
		} else {
			one.TickID = ""
		}
		_, tick, err := RunProbeTick(ctx, cfg, statePath, store, one)
		if err != nil {
			return out, err
		}
		out = append(out, tick)
		if opts.Ticks > 0 && i+1 >= opts.Ticks {
			break
		}
		timer := time.NewTimer(opts.Interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return out, ctx.Err()
		case <-timer.C:
		}
	}
	return out, nil
}
