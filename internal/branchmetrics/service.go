package branchmetrics

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// Options configures one reconciliation pass.
type Options struct {
	Repos     []RepoSpec
	Observer  Observer
	Now       func() time.Time
	MaxAge    time.Duration
	SLA       time.Duration
	OrphanAge time.Duration
	Every     time.Duration
	Force     bool
	Logf      func(format string, args ...any)
}

// Result is the machine-readable outcome of one reconciliation pass. Per-repo
// failures are reported, not fatal: one unreachable remote must not erase the
// other repos' observations.
type Result struct {
	AtMS    int64     `json:"at_ms"`
	Repos   int       `json:"repos"`
	Written int       `json:"written"`
	Skipped int       `json:"skipped"`
	Errors  []string  `json:"errors,omitempty"`
	Metrics []Metrics `json:"metrics,omitempty"`
}

func (o Options) now() time.Time {
	if o.Now != nil {
		return o.Now().UTC()
	}
	return time.Now().UTC()
}

func (o Options) logf(format string, args ...any) {
	if o.Logf != nil {
		o.Logf(format, args...)
	}
}

var pipelineTerminalStates = map[string]bool{
	"merged": true, "deployed": true, "done": true, "closed": true,
	"cancelled": true, "canceled": true, "failed": true, "abandoned": true,
	"rejected": true, "superseded": true,
}

func isTerminalPipelineState(s string) bool {
	return pipelineTerminalStates[strings.ToLower(strings.TrimSpace(s))]
}

func isPendingMergeState(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || isTerminalPipelineState(s) {
		return false
	}
	return strings.Contains(s, "merge") || s == "awaiting-review" || s == "ready"
}

type pipelineFlags struct {
	InFlight     bool
	PendingMerge bool
}

func pipelineByBranch(changes []bridgedb.PipelineChange, trains []bridgedb.PipelineTrain) map[string]pipelineFlags {
	out := map[string]pipelineFlags{}
	key := func(repo, branch string) string {
		return strings.TrimSpace(repo) + "\x00" + strings.TrimPrefix(strings.TrimSpace(branch), "refs/heads/")
	}
	merge := func(k string, f pipelineFlags) {
		cur := out[k]
		cur.InFlight = cur.InFlight || f.InFlight
		cur.PendingMerge = cur.PendingMerge || f.PendingMerge
		out[k] = cur
	}
	for _, c := range changes {
		if c.Branch == "" {
			continue
		}
		terminal := isTerminalPipelineState(c.State)
		merge(key(c.Repo, c.Branch), pipelineFlags{
			InFlight:     !terminal,
			PendingMerge: isPendingMergeState(c.State),
		})
	}
	for _, t := range trains {
		if t.Branch == "" {
			continue
		}
		terminal := isTerminalPipelineState(t.State) || isTerminalPipelineState(t.Phase)
		merge(key(t.Repo, t.Branch), pipelineFlags{
			InFlight:     !terminal,
			PendingMerge: isPendingMergeState(t.State) || isPendingMergeState(t.Phase),
		})
	}
	return out
}

// MetricsFromRow converts a stored projection to the evaluation shape.
func MetricsFromRow(r bridgedb.BranchMetrics) Metrics {
	m := Metrics{
		Repo: r.Repo, ObservedAtMS: r.ObservedAtMS, Source: r.Source,
		Total: r.Total, InFlight: r.InFlight, PendingMerge: r.PendingMerge,
		OldestAgeS: r.OldestAgeS, OldestBranch: r.OldestBranch,
		MergedNotDeleted: r.MergedNotDeleted, MergedOldestAgeS: r.MergedOldestAgeS,
		Orphans: r.Orphans, OverSLA: r.OverSLA, DeleteRecreateEvents: r.DeleteRecreateEvents,
		RemoteObservedAtMS: r.RemoteObservedAtMS, ManifestObservedAtMS: r.ManifestObservedAtMS,
		KeeperAlert: r.KeeperAlert, KeeperPointer: r.KeeperPointer, DetailJSON: r.DetailJSON,
	}
	m.RemoteFreshness = Freshness{Source: "ls-remote", Status: r.RemoteFreshness}
	if r.RemoteObservedAtMS > 0 {
		v := r.RemoteObservedAtMS
		m.RemoteFreshness.ObservedAtMS = &v
	}
	m.ManifestFreshness = Freshness{Source: "branch_deletions", Status: r.ManifestFreshness}
	if r.ManifestObservedAtMS > 0 {
		v := r.ManifestObservedAtMS
		m.ManifestFreshness.ObservedAtMS = &v
	}
	return m
}

// RowFromMetrics converts an evaluated projection to the stored row.
func RowFromMetrics(m Metrics) bridgedb.BranchMetrics {
	return bridgedb.BranchMetrics{
		Repo: m.Repo, ObservedAtMS: m.ObservedAtMS, Source: m.Source,
		Total: m.Total, InFlight: m.InFlight, PendingMerge: m.PendingMerge,
		OldestAgeS: m.OldestAgeS, OldestBranch: m.OldestBranch,
		MergedNotDeleted: m.MergedNotDeleted, MergedOldestAgeS: m.MergedOldestAgeS,
		Orphans: m.Orphans, OverSLA: m.OverSLA, DeleteRecreateEvents: m.DeleteRecreateEvents,
		RemoteObservedAtMS: m.RemoteObservedAtMS, RemoteFreshness: m.RemoteFreshness.Status,
		ManifestObservedAtMS: m.ManifestObservedAtMS, ManifestFreshness: m.ManifestFreshness.Status,
		KeeperAlert: m.KeeperAlert, KeeperPointer: m.KeeperPointer, DetailJSON: m.DetailJSON,
	}
}

// Reconcile runs one pass against an already-open owner store. The caller keeps
// single-writer ownership; this function never opens a second writer.
func Reconcile(ctx context.Context, store *bridgedb.Store, opts Options) (Result, error) {
	if store == nil {
		return Result{}, fmt.Errorf("branch metrics: store required")
	}
	now := opts.now()
	res := Result{AtMS: now.UnixMilli(), Repos: len(opts.Repos)}
	if len(opts.Repos) == 0 {
		opts.Repos = DefaultRepoSpecs(DefaultRepoRoot)
		res.Repos = len(opts.Repos)
	}
	observer := opts.Observer
	if observer == nil {
		observer = GitObserver{IntegrationRef: "refs/heads/beta", FetchIntegration: true}
	}
	changes, _ := store.ListPipelineChanges(ctx, 0)
	trains, _ := store.ListPipelineTrains(ctx, 0)
	pipeline := pipelineByBranch(changes, trains)
	for _, spec := range opts.Repos {
		prevRow, err := store.GetBranchMetrics(ctx, spec.Name)
		hasPrev := err == nil
		if err != nil && !errors.Is(err, bridgedb.ErrNotFound) {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: read previous metrics: %v", spec.Name, err))
			continue
		}
		if hasPrev && !opts.Force && opts.Every > 0 && prevRow.ObservedAtMS > 0 &&
			now.UnixMilli()-prevRow.ObservedAtMS < int64(opts.Every/time.Millisecond) {
			res.Skipped++
			continue
		}
		obs := observer.Observe(ctx, spec, now)
		obs.Repo = spec.Name
		if dels, err := store.ListBranchDeletions(ctx, spec.Name, 0); err == nil {
			obs.ManifestPresent = true
			obs.ManifestObservedAtMS = now.UnixMilli()
			for _, d := range dels {
				obs.Deletions = append(obs.Deletions, DeletionEvidence{
					Branch: d.Branch, HeadSHA: d.HeadSHA, DeletedAtMS: d.DeletedAtMS,
				})
			}
		} else {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: read deletion manifest: %v", spec.Name, err))
		}
		for i := range obs.Branches {
			if f, ok := pipeline[spec.Name+"\x00"+strings.TrimPrefix(obs.Branches[i].Name, "refs/heads/")]; ok {
				obs.Branches[i].InFlight = obs.Branches[i].InFlight || f.InFlight
				obs.Branches[i].PendingMerge = obs.Branches[i].PendingMerge || f.PendingMerge
			}
		}
		in := Input{
			Now: now, MaxAge: opts.MaxAge, SLA: opts.SLA, OrphanAge: opts.OrphanAge,
			Repo: spec, Observation: obs,
		}
		if hasPrev {
			prev := MetricsFromRow(prevRow)
			in.Previous = &prev
		}
		m := Evaluate(in)
		row, err := store.RecordBranchMetrics(ctx, RowFromMetrics(m))
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: record metrics: %v", spec.Name, err))
			continue
		}
		res.Written++
		res.Metrics = append(res.Metrics, Refresh(MetricsFromRow(row), now, opts.MaxAge))
		if obs.Err != "" {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: ls-remote: %s", spec.Name, obs.Err))
		}
		opts.logf("branch-metrics repo=%s observed=%v branches=%d keeper=%q", spec.Name, obs.Present, len(obs.Branches), m.KeeperAlert)
	}
	return res, nil
}
