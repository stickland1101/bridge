package branchdelete

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/branchcleanup"
)

// integrationProtectedExtra keeps every integration ref out of the deletion
// namespace. crawl is the okx integration branch and shares the same protection
// as main/beta/backup.
var integrationProtectedExtra = []string{"crawl", "crawl/*"}

// ManifestID is deterministic for one proposal instance. created_at is part of
// the identity on purpose: a re-proposal creates a new manifest and the old one
// stays invalid instead of being resurrected by a repeated request.
func ManifestID(repo, targetRef, targetHead, createdAt string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		"v1", strings.ToLower(repo), targetRef, targetHead, createdAt,
	}, "\x00")))
	return hex.EncodeToString(sum[:8])
}

type compareResult struct {
	ahead  int
	behind int
	err    error
}

// BuildManifest classifies candidates without any side effect. It never
// returns Deletable for head-moved, unmerged, unknown, absent, protected,
// recreated or in-flight candidates. Comparisons are cached by candidate head,
// so several branches pointing at the same commit cost one compare.
func BuildManifest(opts Options, candidates []CandidateInput) Manifest {
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	window := opts.InFlightWindow
	if window <= 0 {
		window = DefaultInFlightWindow
	}
	remote := strings.TrimSpace(opts.Remote)
	if remote == "" {
		remote = "origin"
	}
	targetRef := BranchRef(opts.TargetRef)
	extra := append(append([]string{}, opts.ProtectedExtra...), integrationProtectedExtra...)

	m := Manifest{
		ManifestID: ManifestID(opts.Repo, targetRef, opts.TargetHead, now.Format(time.RFC3339Nano)),
		Version:    ManifestVersion,
		Repo:       opts.Repo,
		TargetRef:  targetRef,
		TargetHead: opts.TargetHead,
		Remote:     remote,
		Shadow:     true,
		Execute:    false,
		KillSwitch: true,
		TTLSeconds: int64(DefaultTTL / time.Second),
		CreatedAt:  now,
		ExpiresAt:  now.Add(DefaultTTL),
		HeadLock:   map[string]string{},
		Tiers:      map[string]int{},
	}
	for _, tier := range AllTiers {
		m.Tiers[tier] = 0
	}

	cache := map[string]compareResult{}
	for _, in := range candidates {
		branch := strings.TrimSpace(in.Branch)
		ref := BranchRef(branch)
		dec := Decision{
			Branch:       branch,
			Ref:          ref,
			ExpectedHead: strings.TrimSpace(in.ExpectedHead),
			LiveHead:     strings.TrimSpace(in.LiveHead),
		}
		if dec.ExpectedHead != "" {
			m.HeadLock[ref] = dec.ExpectedHead
			dec.Restore = Restore{
				Ref:     ref,
				Head:    dec.ExpectedHead,
				Command: fmt.Sprintf("git push %s %s:%s", remote, dec.ExpectedHead, ref),
				Note:    "shadow only: no branch is deleted; restore is informational",
			}
		}

		tier, reason := decide(opts, targetRef, branch, ref, dec.LiveHead, dec.ExpectedHead, extra, now, window, cache)
		dec.Tier = tier
		dec.Classification = TierLabels[tier]
		dec.Reason = reason
		dec.Deletable = tier == TierMerged
		if tier == TierMerged {
			dec.AncestorOf = ShortBranch(targetRef)
		}
		if cr, ok := cache[dec.LiveHead]; ok && dec.LiveHead != "" {
			dec.AheadBy, dec.BehindBy = cr.ahead, cr.behind
		}
		m.Candidates = append(m.Candidates, dec)
		m.Tiers[tier]++
		switch {
		case dec.Deletable:
			m.Deletable++
		case tier == TierUnknown:
			m.Unknown++
			m.Held++
		default:
			m.Held++
		}
	}
	return m
}

func decide(opts Options, targetRef, branch, ref, liveHead, expectedHead string, extra []string, now time.Time, window time.Duration, cache map[string]compareResult) (tier, reason string) {
	if branch == "" || ref == "refs/heads/" {
		return TierUnknown, "empty branch name"
	}
	if ref == targetRef {
		return TierProtected, "candidate is the integration target"
	}
	if branchcleanup.ProtectedBranch(branch, ref, extra) {
		return TierProtected, "protected branch namespace"
	}
	if liveHead == "" {
		return TierAbsent, "branch is not advertised by ls-remote"
	}
	if expectedHead == "" {
		return TierUnknown, "expected_head is missing; head is not locked"
	}
	if !strings.EqualFold(liveHead, expectedHead) {
		return TierHeadMoved, "live head changed since the manifest lock"
	}
	ev := opts.Events[branch]
	if ev.LatestHead == "" {
		ev = opts.Events[ref]
	}
	if ev.LatestKind == "delete" {
		return TierRecreated, "branch reappeared after a delete event (same-name recreate)"
	}
	if ev.LatestKind == "recreate" {
		return TierRecreated, "latest event is a same-name recreate; older manifests are invalid"
	}
	if !ev.LatestAt.IsZero() && ev.LatestAt.After(now.Add(-window)) && ev.LatestKind != "" && ev.LatestKind != KindPropose {
		return TierInFlight, "branch had a recent event inside the in-flight window"
	}
	cr, ok := cache[liveHead]
	if !ok {
		if opts.Compare == nil {
			cr = compareResult{err: fmt.Errorf("no compare implementation")}
		} else {
			ahead, behind, err := opts.Compare(opts.TargetHead, liveHead)
			cr = compareResult{ahead: ahead, behind: behind, err: err}
		}
		cache[liveHead] = cr
	}
	if cr.err != nil {
		return TierUnknown, "compare failed; zero judgment (fail-closed)"
	}
	if cr.ahead > 0 {
		return TierUnmerged, fmt.Sprintf("candidate is ahead of target by %d commit(s)", cr.ahead)
	}
	return TierMerged, fmt.Sprintf("ahead_by=0 (behind_by=%d); candidate is an ancestor of the target", cr.behind)
}
