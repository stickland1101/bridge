// Package branchmetrics reconciles remote branch state (ls-remote) with the
// unified bridge database and exposes a DB-only read view for dash.
//
// The projection never invents zeros: a metric that was not observed is nil
// (JSON null) and carries an explicit freshness envelope. Missing data is
// UNKNOWN, an observed empty set is a real 0.
package branchmetrics

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/branchcleanup"
)

// Freshness values. They match the dash/keeper vocabulary.
const (
	FreshnessFresh   = "fresh"
	FreshnessStale   = "stale"
	FreshnessUnknown = "unknown"
)

const (
	// DefaultMaxAge is how long an observation stays fresh for the dash read
	// view and the keeper pointer. Older data is shown as stale, never 0.
	DefaultMaxAge = 5 * time.Minute
	// DefaultSLA is the branch age at which a branch is counted over SLA.
	// It mirrors the branch naming policy maximum for fix/feat branches.
	DefaultSLA = 14 * 24 * time.Hour
	// DefaultOrphanAge is when an open branch with no lane/manifest owner is
	// considered an orphan.
	DefaultOrphanAge = 24 * time.Hour
	// DefaultEvery throttles the owner's ls-remote reconciliation.
	DefaultEvery = 5 * time.Minute
)

const (
	// KeeperOverSLACount is the over-SLA count that names a repo in keeper.
	KeeperOverSLACount int64 = 5
	// KeeperOldestAge is the oldest-branch age that names a repo in keeper.
	KeeperOldestAge = 24 * time.Hour
)

const (
	// DefaultRepoList is the five-repo branch surface shown by dash when no
	// deployment-specific list is configured.
	DefaultRepoList = "bridge,colab-lab,one-agent,newapi,okx"
	// DefaultRepoRoot is the workspace root the default repo dirs resolve in.
	DefaultRepoRoot = "/work"
)

// RepoSpec is one repository name and its checkout directory.
type RepoSpec struct {
	Name string `json:"name"`
	Dir  string `json:"dir"`
}

// ParseRepoSpecs parses "name[,name=dir...]" with root used for bare names.
// Empty input means DefaultRepoList. Duplicate names are rejected.
func ParseRepoSpecs(raw, root string) ([]RepoSpec, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = DefaultRepoList
	}
	if strings.TrimSpace(root) == "" {
		root = DefaultRepoRoot
	}
	seen := map[string]bool{}
	var out []RepoSpec
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, dir := part, ""
		if i := strings.Index(part, "="); i >= 0 {
			name, dir = strings.TrimSpace(part[:i]), strings.TrimSpace(part[i+1:])
		}
		if name == "" || strings.ContainsAny(name, " \t\r\n/\\") || name == "." || name == ".." {
			return nil, fmt.Errorf("branch metrics: invalid repo name %q", name)
		}
		if seen[name] {
			return nil, fmt.Errorf("branch metrics: duplicate repo %q", name)
		}
		seen[name] = true
		if dir == "" {
			dir = filepath.Join(root, name)
		}
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(root, dir)
		}
		out = append(out, RepoSpec{Name: name, Dir: filepath.Clean(dir)})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("branch metrics: no repos configured")
	}
	return out, nil
}

// DefaultRepoSpecs returns the five default repos rooted at root.
func DefaultRepoSpecs(root string) []RepoSpec {
	specs, err := ParseRepoSpecs(DefaultRepoList, root)
	if err != nil {
		return nil
	}
	return specs
}

// Branch is one remote branch observation.
type Branch struct {
	Name                  string `json:"name"`
	HeadSHA               string `json:"head_sha"`
	CommitAtMS            *int64 `json:"commit_at_ms,omitempty"`
	InFlight              bool   `json:"in_flight,omitempty"`
	PendingMerge          bool   `json:"pending_merge,omitempty"`
	MergedIntoIntegration *bool  `json:"merged_into_integration,omitempty"`
}

// DeletionEvidence is the subset of a manifest row needed to detect a
// deleted-then-recreated branch.
type DeletionEvidence struct {
	Branch      string `json:"branch"`
	HeadSHA     string `json:"head_sha"`
	DeletedAtMS int64  `json:"deleted_at_ms"`
}

// RepoObservation is one ls-remote pass plus the local manifest state. Present
// distinguishes an observed empty branch set from a failed/unobserved repo.
type RepoObservation struct {
	Repo                 string             `json:"repo"`
	Source               string             `json:"source"`
	ObservedAtMS         int64              `json:"observed_at_ms"`
	Present              bool               `json:"present"`
	Err                  string             `json:"err,omitempty"`
	IntegrationRef       string             `json:"integration_ref,omitempty"`
	IntegrationSHA       string             `json:"integration_sha,omitempty"`
	Branches             []Branch           `json:"branches,omitempty"`
	ManifestPresent      bool               `json:"manifest_present"`
	ManifestObservedAtMS int64              `json:"manifest_observed_at_ms"`
	Deletions            []DeletionEvidence `json:"deletions,omitempty"`
}

// Freshness is the provenance envelope of one link.
type Freshness struct {
	Source       string `json:"source"`
	Status       string `json:"status"`
	ObservedAtMS *int64 `json:"observed_at_ms,omitempty"`
	AgeS         *int64 `json:"age_s,omitempty"`
	MaxAgeS      int64  `json:"max_age_s"`
}

// Metrics is the evaluated per-repo projection. Numeric pointers are nil for
// UNKNOWN; they are never coerced to zero.
type Metrics struct {
	Repo                 string    `json:"repo"`
	ObservedAtMS         int64     `json:"observed_at_ms"`
	Source               string    `json:"source,omitempty"`
	Total                *int64    `json:"total"`
	InFlight             *int64    `json:"in_flight"`
	PendingMerge         *int64    `json:"pending_merge"`
	OldestAgeS           *int64    `json:"oldest_age_s"`
	OldestBranch         string    `json:"oldest_branch,omitempty"`
	MergedNotDeleted     *int64    `json:"merged_not_deleted"`
	MergedOldestAgeS     *int64    `json:"merged_oldest_age_s"`
	Orphans              *int64    `json:"orphans"`
	OverSLA              *int64    `json:"over_sla"`
	DeleteRecreateEvents *int64    `json:"delete_recreate_events"`
	RemoteObservedAtMS   int64     `json:"remote_observed_at_ms"`
	RemoteFreshness      Freshness `json:"remote_freshness"`
	ManifestObservedAtMS int64     `json:"manifest_observed_at_ms"`
	ManifestFreshness    Freshness `json:"manifest_freshness"`
	KeeperAlert          string    `json:"keeper_alert,omitempty"`
	KeeperPointer        string    `json:"keeper_pointer,omitempty"`
	DetailJSON           string    `json:"detail_json,omitempty"`
}

// Input configures one Evaluate call. Previous is the last stored projection;
// it keeps last-known counts visible (with stale/unknown freshness) when a new
// observation fails.
type Input struct {
	Now         time.Time
	MaxAge      time.Duration
	SLA         time.Duration
	OrphanAge   time.Duration
	Repo        RepoSpec
	Observation RepoObservation
	Previous    *Metrics
}

func int64p(v int64) *int64 { return &v }

func freshnessAt(source string, observedMS int64, present bool, now time.Time, maxAge time.Duration) Freshness {
	if maxAge <= 0 {
		maxAge = DefaultMaxAge
	}
	f := Freshness{Source: source, Status: FreshnessUnknown, MaxAgeS: int64(maxAge / time.Second)}
	if !present || observedMS <= 0 {
		return f
	}
	at := observedMS
	age := (now.UnixMilli() - at) / 1000
	if age < 0 {
		age = 0
	}
	f.ObservedAtMS, f.AgeS = &at, &age
	f.Status = FreshnessFresh
	if age > f.MaxAgeS {
		f.Status = FreshnessStale
	}
	return f
}

// unknownFreshnessAt keeps the last successful observation timestamp visible
// without claiming the link is fresh. A failed reobserve stays UNKNOWN even
// when the carried-forward timestamp is recent.
func unknownFreshnessAt(source string, observedMS int64, now time.Time, maxAge time.Duration) Freshness {
	if maxAge <= 0 {
		maxAge = DefaultMaxAge
	}
	f := Freshness{Source: source, Status: FreshnessUnknown, MaxAgeS: int64(maxAge / time.Second)}
	if observedMS <= 0 {
		return f
	}
	at := observedMS
	age := (now.UnixMilli() - at) / 1000
	if age < 0 {
		age = 0
	}
	f.ObservedAtMS, f.AgeS = &at, &age
	return f
}

func ageSeconds(nowMS, atMS int64) (int64, bool) {
	if atMS <= 0 {
		return 0, false
	}
	age := (nowMS - atMS) / 1000
	if age < 0 {
		age = 0
	}
	return age, true
}

func copyCounts(dst *Metrics, src Metrics) {
	dst.Total, dst.InFlight, dst.PendingMerge = src.Total, src.InFlight, src.PendingMerge
	dst.OldestAgeS, dst.OldestBranch = src.OldestAgeS, src.OldestBranch
	dst.MergedNotDeleted, dst.MergedOldestAgeS = src.MergedNotDeleted, src.MergedOldestAgeS
	dst.Orphans, dst.OverSLA = src.Orphans, src.OverSLA
	dst.DeleteRecreateEvents = src.DeleteRecreateEvents
}

func keeperFields(repo string, overSLA, oldest *int64, oldestBranch string) (alert, pointer string) {
	var parts []string
	if overSLA != nil && *overSLA >= KeeperOverSLACount {
		parts = append(parts, fmt.Sprintf("over_sla=%d", *overSLA))
		pointer = fmt.Sprintf("branch-metrics/%s/over_sla", repo)
	}
	if oldest != nil && *oldest > int64(KeeperOldestAge/time.Second) {
		subject := oldestBranch
		if subject == "" {
			subject = "unknown"
		}
		parts = append(parts, fmt.Sprintf("oldest_age_s=%d branch=%s", *oldest, subject))
		if pointer == "" {
			pointer = fmt.Sprintf("branch-metrics/%s/oldest_age/%s", repo, subject)
		}
	}
	return strings.Join(parts, ","), pointer
}

// Evaluate turns one observation into the metrics projection.
func Evaluate(in Input) Metrics {
	if in.Now.IsZero() {
		in.Now = time.Now()
	}
	nowMS := in.Now.UnixMilli()
	sla := in.SLA
	if sla <= 0 {
		sla = DefaultSLA
	}
	orphanAge := in.OrphanAge
	if orphanAge <= 0 {
		orphanAge = DefaultOrphanAge
	}
	obs := in.Observation
	out := Metrics{
		Repo:                 in.Repo.Name,
		Source:               obs.Source,
		ObservedAtMS:         obs.ObservedAtMS,
		RemoteObservedAtMS:   obs.ObservedAtMS,
		ManifestObservedAtMS: obs.ManifestObservedAtMS,
		RemoteFreshness:      freshnessAt("ls-remote", obs.ObservedAtMS, obs.Present, in.Now, in.MaxAge),
		ManifestFreshness:    freshnessAt("branch_deletions", obs.ManifestObservedAtMS, obs.ManifestPresent, in.Now, in.MaxAge),
	}
	detail := map[string]any{
		"repo": in.Repo.Name, "dir": in.Repo.Dir,
		"integration_ref": obs.IntegrationRef, "integration_sha": obs.IntegrationSHA,
		"observed": obs.Present, "ls_remote_error": obs.Err,
		"keeper_over_sla_threshold": KeeperOverSLACount,
		"keeper_oldest_age_s":       int64(KeeperOldestAge / time.Second),
	}
	if !obs.Present {
		if in.Previous != nil {
			copyCounts(&out, *in.Previous)
			out.RemoteObservedAtMS = in.Previous.RemoteObservedAtMS
			out.RemoteFreshness = unknownFreshnessAt("ls-remote", in.Previous.RemoteObservedAtMS, in.Now, in.MaxAge)
			if !obs.ManifestPresent {
				out.ManifestObservedAtMS = in.Previous.ManifestObservedAtMS
				out.ManifestFreshness = unknownFreshnessAt("branch_deletions", in.Previous.ManifestObservedAtMS, in.Now, in.MaxAge)
			}
			out.ObservedAtMS = in.Previous.ObservedAtMS
			detail["carried_forward"] = true
		}
		out.KeeperAlert, out.KeeperPointer = keeperFields(out.Repo, out.OverSLA, out.OldestAgeS, out.OldestBranch)
		out.DetailJSON = marshalDetail(detail)
		return out
	}

	total := int64(len(obs.Branches))
	out.Total = &total
	var inFlight, pending, merged, orphans, overSLA int64
	var oldest int64
	var oldestBranch string
	var mergedOldest int64
	var haveOldest, haveMergedOldest bool
	unknownAge, unknownMerge, protected := 0, 0, 0
	orphanUnknown, overUnknown, mergedAgeUnknown := false, false, false
	heads := map[string]string{}
	for _, b := range obs.Branches {
		heads[b.Name] = b.HeadSHA
		if branchcleanup.IsProtectedBranch(b.Name, nil) {
			protected++
			continue
		}
		var commitMS int64
		if b.CommitAtMS != nil {
			commitMS = *b.CommitAtMS
		}
		age, ageKnown := ageSeconds(nowMS, commitMS)
		if !ageKnown {
			unknownAge++
		}
		if b.InFlight {
			inFlight++
		}
		if b.PendingMerge {
			pending++
		}
		m := b.MergedIntoIntegration
		if m == nil {
			unknownMerge++
		}
		if m != nil && *m {
			merged++
			if ageKnown {
				if !haveMergedOldest || age > mergedOldest {
					mergedOldest, haveMergedOldest = age, true
				}
			} else {
				mergedAgeUnknown = true
			}
			continue
		}
		if ageKnown {
			if !haveOldest || age > oldest {
				oldest, oldestBranch, haveOldest = age, b.Name, true
			}
			if age > int64(sla/time.Second) {
				overSLA++
			}
		} else {
			overUnknown = true
		}
		if !b.InFlight && !b.PendingMerge {
			if ageKnown {
				if age > int64(orphanAge/time.Second) {
					orphans++
				}
			} else {
				orphanUnknown = true
			}
		}
	}
	out.InFlight, out.PendingMerge = int64p(inFlight), int64p(pending)
	if haveOldest {
		out.OldestAgeS, out.OldestBranch = int64p(oldest), oldestBranch
	}
	if unknownMerge == 0 {
		out.MergedNotDeleted = int64p(merged)
	}
	if merged > 0 && !mergedAgeUnknown {
		out.MergedOldestAgeS = int64p(mergedOldest)
	}
	if !orphanUnknown {
		out.Orphans = int64p(orphans)
	}
	if !overUnknown {
		out.OverSLA = int64p(overSLA)
	}
	if obs.ManifestPresent {
		ev := deletionRecreateEvents(obs.Deletions, heads)
		out.DeleteRecreateEvents = &ev
	}
	out.KeeperAlert, out.KeeperPointer = keeperFields(out.Repo, out.OverSLA, out.OldestAgeS, out.OldestBranch)
	detail["branches"] = len(obs.Branches)
	detail["protected_branches"] = protected
	detail["unknown_age_branches"] = unknownAge
	detail["unknown_merge_branches"] = unknownMerge
	detail["sla_s"] = int64(sla / time.Second)
	detail["orphan_age_s"] = int64(orphanAge / time.Second)
	detail["keeper_alert"] = out.KeeperAlert
	out.DetailJSON = marshalDetail(detail)
	return out
}

func deletionRecreateEvents(ev []DeletionEvidence, heads map[string]string) int64 {
	byBranch := map[string][]DeletionEvidence{}
	var order []string
	for _, d := range ev {
		if _, ok := byBranch[d.Branch]; !ok {
			order = append(order, d.Branch)
		}
		byBranch[d.Branch] = append(byBranch[d.Branch], d)
	}
	sort.Strings(order)
	var n int64
	for _, branch := range order {
		rows := byBranch[branch]
		if len(rows) > 1 {
			n += int64(len(rows) - 1)
		}
		if head, ok := heads[branch]; ok && head != "" {
			for _, r := range rows {
				if r.HeadSHA != "" && r.HeadSHA != head {
					n++
					break
				}
			}
		}
	}
	return n
}

func marshalDetail(v map[string]any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// Refresh recomputes the dual-link freshness and keeper pointer from stored
// timestamps at read time. dash uses it so an old row turns stale without any
// new write (and without probing git).
func Refresh(m Metrics, now time.Time, maxAge time.Duration) Metrics {
	if now.IsZero() {
		now = time.Now()
	}
	m.RemoteFreshness = refreshFreshness(m.RemoteFreshness, "ls-remote", m.RemoteObservedAtMS, now, maxAge)
	m.ManifestFreshness = refreshFreshness(m.ManifestFreshness, "branch_deletions", m.ManifestObservedAtMS, now, maxAge)
	m.KeeperAlert, m.KeeperPointer = keeperFields(m.Repo, m.OverSLA, m.OldestAgeS, m.OldestBranch)
	return m
}

// refreshFreshness ages a stored envelope without upgrading a recorded failure
// (UNKNOWN) back to fresh just because a last-success timestamp exists.
func refreshFreshness(cur Freshness, source string, observedMS int64, now time.Time, maxAge time.Duration) Freshness {
	if cur.Status == FreshnessUnknown {
		return unknownFreshnessAt(source, observedMS, now, maxAge)
	}
	return freshnessAt(source, observedMS, observedMS > 0, now, maxAge)
}
