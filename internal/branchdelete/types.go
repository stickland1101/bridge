// Package branchdelete implements the shadow-only branch-delete proposal
// surface. It classifies candidate branches into A-H tiers, locks the expected
// head and proves ancestry, persists manifests/events/metrics for dashboards,
// and has no execution path that can delete or force-push any ref.
package branchdelete

import "time"

// EnvEnabled is the kill switch for the branch-delete shadow surface. It is
// default OFF: only an explicit truthy value enables classification,
// proposal persistence and metrics writes.
const EnvEnabled = "BRANCH_DELETE_ENABLED"

const (
	DefaultTTL            = 24 * time.Hour
	DefaultInFlightWindow = 12 * time.Hour
	ManifestVersion       = 1
	ShadowMetricSource    = "branch-delete-shadow"
	ManifestStateShadow   = "shadow"
	ManifestStateInvalid  = "invalid"
	ManifestStateExpired  = "expired"
	KindCreate            = "create"
	KindDelete            = "delete"
	KindRecreate          = "recreate"
	KindPropose           = "propose"
	SourceWebhook         = "webhook"
	SourcePoll            = "poll"
	SourceBroker          = "broker"
)

// TierProtected..TierInFlight are the stable A-H classification buckets.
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

var TierLabels = map[string]string{
	TierProtected: "protected",
	TierMerged:    "merged",
	TierHeadMoved: "head-moved",
	TierUnmerged:  "unmerged",
	TierAbsent:    "already-absent",
	TierUnknown:   "unknown",
	TierRecreated: "recreated",
	TierInFlight:  "in-flight",
}

var AllTiers = []string{
	TierProtected, TierMerged, TierHeadMoved, TierUnmerged,
	TierAbsent, TierUnknown, TierRecreated, TierInFlight,
}

// Enabled reports whether the shadow surface is explicitly enabled. Unset,
// empty, false/0/no/off/disabled and unrecognized values all fail closed.
func Enabled(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	switch normalizedSwitch(getenv(EnvEnabled)) {
	case "1", "true", "yes", "on", "shadow":
		return true
	default:
		return false
	}
}

func normalizedSwitch(raw string) string {
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			continue
		}
		out = append(out, c)
	}
	return string(out)
}

// EventState is the latest observed incarnation event for a branch.
type EventState struct {
	LatestKind string    `json:"latest_kind"`
	LatestHead string    `json:"latest_head,omitempty"`
	LatestAt   time.Time `json:"latest_at"`
}
