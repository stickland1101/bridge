// Package branchdelete implements the shadow-only branch-deletion proposal
// protocol. It never deletes a ref: a proposal is a dry-run manifest with a
// 24h TTL, a locked head per candidate and restore coordinates. Real deletion
// stays in the existing trusted broker endpoints; this package has no execute
// path at all.
package branchdelete

import (
	"strings"
	"time"
)

const (
	// EnvEnabled is the kill switch for the propose/shadow surface. Default
	// off: an empty or unknown value refuses every propose request.
	EnvEnabled = "BRANCH_DELETE_ENABLED"

	// DefaultTTL is the manifest lifetime. A manifest older than this is
	// expired and can never be treated as a live proposal.
	DefaultTTL = 24 * time.Hour

	// DefaultInFlightWindow marks a branch whose latest event is recent as
	// in-flight. In-flight branches are never proposed for deletion.
	DefaultInFlightWindow = 12 * time.Hour

	ManifestVersion = 1
)

// Tier is the A-H shadow classification. The letters are stable output; the
// labels explain them and are stored in the unified DB next to the letter.
const (
	TierProtected = "A"
	TierMerged    = "B"
	TierHeadMoved = "C"
	TierUnmerged  = "D"
	TierAbsent    = "E"
	TierUnknown   = "F"
	TierRecreated = "G"
	TierInFlight  = "H"
)

// TierLabels is the single A-H taxonomy shared by propose and the shadow
// classification table.
var TierLabels = map[string]string{
	TierProtected: "protected",
	TierMerged:    "merged-eligible",
	TierHeadMoved: "head-moved",
	TierUnmerged:  "unmerged",
	TierAbsent:    "absent",
	TierUnknown:   "unknown-fail-closed",
	TierRecreated: "recreated-same-name",
	TierInFlight:  "in-flight",
}

// AllTiers is the canonical output order.
var AllTiers = []string{TierProtected, TierMerged, TierHeadMoved, TierUnmerged, TierAbsent, TierUnknown, TierRecreated, TierInFlight}

// Enabled reports whether the kill switch explicitly enables the shadow
// surface. Only explicit truthy values count; the default is off.
func Enabled(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(getenv(EnvEnabled))) {
	case "1", "true", "on", "yes", "shadow":
		return true
	default:
		return false
	}
}

// CandidateInput is one branch to judge. LiveHead is the value read from
// ls-remote (empty means the branch is absent). ExpectedHead is the caller's
// locked head; a different live head is head-moved.
type CandidateInput struct {
	Branch       string `json:"branch"`
	ExpectedHead string `json:"expected_head"`
	LiveHead     string `json:"live_head,omitempty"`
}

// EventState is the latest branch event known for one branch. It is the only
// event information the classifier needs, so callers can supply it from the
// unified DB or from an empty map.
type EventState struct {
	LatestKind string    `json:"latest_kind,omitempty"`
	LatestHead string    `json:"latest_head,omitempty"`
	LatestAt   time.Time `json:"latest_at,omitempty"`
}

// CompareFunc returns how far a candidate head is ahead of / behind the target
// head. aheadBy==0 means the candidate is an ancestor of the target (the
// GitHub compare ahead_by=0 proof). An error is UNKNOWN and fails closed.
type CompareFunc func(targetHead, candidateHead string) (aheadBy, behindBy int, err error)

// Options are the inputs shared by every candidate in one proposal.
type Options struct {
	Repo           string
	TargetRef      string
	TargetHead     string
	Remote         string
	Now            time.Time
	InFlightWindow time.Duration
	// ProtectedExtra extends the branchcleanup keep patterns. The propose
	// surface always adds crawl/crawl/* because crawl is an integration ref.
	ProtectedExtra []string
	Events         map[string]EventState
	Compare        CompareFunc
}

// Restore is the information needed to recreate a branch if a future execute
// step ever deleted it. This package only writes it; it never runs it.
type Restore struct {
	Ref     string `json:"ref"`
	Head    string `json:"head"`
	Command string `json:"command"`
	Note    string `json:"note"`
}

// Decision is one candidate's shadow verdict. Deletable is only true for tier
// B (merged, head locked, no unknown/error). Every other tier is a hold.
type Decision struct {
	Branch         string  `json:"branch"`
	Ref            string  `json:"ref"`
	ExpectedHead   string  `json:"expected_head"`
	LiveHead       string  `json:"live_head,omitempty"`
	Tier           string  `json:"tier"`
	Classification string  `json:"classification"`
	Deletable      bool    `json:"deletable"`
	AheadBy        int     `json:"ahead_by"`
	BehindBy       int     `json:"behind_by"`
	AncestorOf     string  `json:"ancestor_of,omitempty"`
	Reason         string  `json:"reason,omitempty"`
	Restore        Restore `json:"restore"`
}

// Manifest is the dry-run proposal. Execute is always false and is present so
// a reader never has to infer that this is shadow-only.
type Manifest struct {
	ManifestID string            `json:"manifest_id"`
	Version    int               `json:"version"`
	Repo       string            `json:"repo"`
	TargetRef  string            `json:"target_ref"`
	TargetHead string            `json:"target_head"`
	Remote     string            `json:"remote,omitempty"`
	Shadow     bool              `json:"shadow"`
	Execute    bool              `json:"execute"`
	KillSwitch bool              `json:"kill_switch_enabled"`
	TTLSeconds int64             `json:"ttl_seconds"`
	CreatedAt  time.Time         `json:"created_at"`
	ExpiresAt  time.Time         `json:"expires_at"`
	HeadLock   map[string]string `json:"head_lock"`
	Candidates []Decision        `json:"candidates"`
	Tiers      map[string]int    `json:"tiers"`
	Deletable  int               `json:"deletable"`
	Held       int               `json:"held"`
	Unknown    int               `json:"unknown"`
}

// Expired reports whether the manifest TTL has elapsed at now.
func (m Manifest) Expired(now time.Time) bool {
	return !m.ExpiresAt.IsZero() && !now.Before(m.ExpiresAt)
}

// BranchRef normalizes a bare branch or refs/heads/... to refs/heads/....
func BranchRef(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "refs/heads/") {
		return raw
	}
	return "refs/heads/" + strings.TrimPrefix(raw, "heads/")
}

// ShortBranch is the name without refs/heads/.
func ShortBranch(ref string) string {
	return strings.TrimPrefix(BranchRef(ref), "refs/heads/")
}
