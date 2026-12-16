package main

import (
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

func hasLease(l sched.ColabLease) bool { return l.ID != "" || l.Backend != "" }

func brokerDispatchGeneration(l sched.ColabLease) leaseGeneration {
	return migrationLeaseGeneration(preflight.Target{Lease: l})
}

func (r *acpRunner) markDispatchAttempt(t preflight.Target) {
	if hasLease(t.Lease) {
		if r.dispatchTried == nil {
			r.dispatchTried = make(map[leaseGeneration]bool)
		}
		r.dispatchTried[brokerDispatchGeneration(t.Lease)] = true
	} else {
		if r.dispatchResidentTried == nil {
			r.dispatchResidentTried = make(map[string]bool)
		}
		r.dispatchResidentTried[t.Backend.Name] = true
	}
}

// Filter before scoring so an excluded winner doesn't hide every other lease.
func (r *acpRunner) dispatchOptions() preflight.Options {
	opts := r.opts
	prior := opts.SkipLease
	opts.SkipLease = func(l sched.ColabLease) bool {
		return r.dispatchTried[brokerDispatchGeneration(l)] || (prior != nil && prior(l))
	}
	return opts
}

func (r *acpRunner) distinctDispatchTargets(targets []preflight.Target) []preflight.Target {
	var out []preflight.Target
	seen := map[leaseGeneration]int{}
	skip := r.dispatchOptions().SkipLease
	for _, t := range targets {
		if hasLease(t.Lease) {
			if skip(t.Lease) {
				continue
			}
			gen := brokerDispatchGeneration(t.Lease)
			if i, ok := seen[gen]; ok {
				// Retain the earliest routing row even if an alias owns its claim.
				if out[i].Inflight == "" {
					out[i].Inflight = t.Inflight
				}
				continue
			}
			seen[gen] = len(out)
		}
		out = append(out, t)
	}
	releaseUnusedClaims(r.mgr, targets, out)
	return out
}

func releaseUnusedClaims(mgr *sched.Manager, targets, kept []preflight.Target) {
	seen := map[string]bool{"": true}
	for _, t := range kept {
		seen[t.Inflight] = true
	}
	for _, t := range targets {
		if !seen[t.Inflight] {
			seen[t.Inflight] = true
			mgr.ReleaseColabInflight(t.Inflight)
		}
	}
}

func (r *acpRunner) readmitDispatch() []preflight.Target {
	if len(r.dispatchTried) == 0 || r.ctx.Err() != nil || r.deferHandshakeOn() {
		return nil // deferred dispatch readmits through the FIFO/deadline
	}
	opts := r.dispatchOptions()
	// Explicit -fallback may still use its original resident alternatives.
	opts.LeasedOnly = r.f.backend == "" || !r.f.fallback
	var targets []preflight.Target
	if r.admitFn != nil {
		targets = r.admitFn(opts)
	} else if r.cfg.rt != nil {
		targets, _ = remoteTargets(r.cfg.rt, r.ctx, r.f.backend, opts, r.f.fallback, r.cfg.trace)
	}
	if r.ctx.Err() != nil {
		releaseUnusedClaims(r.mgr, targets, nil)
		return nil
	}
	admissible, _ := dispatchAdmissible(targets, time.Now())
	kept := admissible[:0]
	for _, t := range admissible {
		if hasLease(t.Lease) || (!opts.LeasedOnly && !r.dispatchResidentTried[t.Backend.Name]) {
			kept = append(kept, t)
		}
	}
	releaseUnusedClaims(r.mgr, targets, kept)
	return r.distinctDispatchTargets(kept)
}
