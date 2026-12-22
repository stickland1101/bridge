package branchdelete

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Options configures one shadow manifest build.
type Options struct {
	Repo       string
	TargetRef  string
	TargetHead string
	Now        time.Time
	Events     map[string]EventState
	Compare    func(targetHead, candidateHead string) (ahead, behind int, err error)
}

// CandidateInput is one live branch observation supplied by the caller.
type CandidateInput struct {
	Branch       string
	ExpectedHead string
	LiveHead     string
}

// Restore records how a locked branch head could be restored if a future
// execution lane ever deletes it. The shadow surface only records the plan.
type Restore struct {
	Ref     string `json:"ref"`
	Head    string `json:"head"`
	Command string `json:"command"`
}

// Candidate is one classified branch in a manifest.
type Candidate struct {
	Branch         string  `json:"branch"`
	Ref            string  `json:"ref"`
	ExpectedHead   string  `json:"expected_head,omitempty"`
	LiveHead       string  `json:"live_head,omitempty"`
	Tier           string  `json:"tier"`
	TierLabel      string  `json:"tier_label"`
	Classification string  `json:"classification"`
	Deletable      bool    `json:"deletable"`
	BehindBy       int     `json:"behind_by"`
	AheadBy        int     `json:"ahead_by"`
	Reason         string  `json:"reason,omitempty"`
	Restore        Restore `json:"restore"`
}

// Manifest is the read-only shadow proposal. Execute is always false.
type Manifest struct {
	ManifestID  string            `json:"manifest_id"`
	Version     int               `json:"version"`
	Repo        string            `json:"repo"`
	TargetRef   string            `json:"target_ref"`
	TargetHead  string            `json:"target_head"`
	CreatedAt   time.Time         `json:"created_at"`
	ExpiresAt   time.Time         `json:"expires_at"`
	TTLSeconds  int64             `json:"ttl_seconds"`
	Shadow      bool              `json:"shadow"`
	Execute     bool              `json:"execute"`
	KillSwitch  bool              `json:"kill_switch_default_off"`
	Total       int               `json:"total"`
	Deletable   int               `json:"deletable"`
	Held        int               `json:"held"`
	Unknown     int               `json:"unknown"`
	Tiers       map[string]int    `json:"tiers"`
	HeadLock    map[string]string `json:"head_lock"`
	Candidates  []Candidate       `json:"candidates"`
	Policy      string            `json:"policy"`
	RestoreNote string            `json:"restore_note"`
}

// Expired reports whether the manifest TTL has elapsed at now.
func (m Manifest) Expired(now time.Time) bool {
	if m.ExpiresAt.IsZero() {
		return true
	}
	return !now.Before(m.ExpiresAt)
}

// BuildManifest classifies all candidates without mutating anything. The
// comparison callback is invoked once per distinct non-empty candidate head
// and must return (ahead, behind, err) relative to the target head; negative
// counts are treated as an unknown proof.
func BuildManifest(opts Options, inputs []CandidateInput) Manifest {
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	targetRef := normalizeRef(opts.TargetRef)
	targetHead := strings.TrimSpace(opts.TargetHead)
	m := Manifest{
		Version:     ManifestVersion,
		Repo:        strings.TrimSpace(opts.Repo),
		TargetRef:   targetRef,
		TargetHead:  targetHead,
		CreatedAt:   now,
		ExpiresAt:   now.Add(DefaultTTL),
		TTLSeconds:  int64(DefaultTTL / time.Second),
		Shadow:      true,
		Execute:     false,
		KillSwitch:  true,
		Tiers:       map[string]int{},
		HeadLock:    map[string]string{},
		Policy:      "shadow-only; no ref deletion or push path exists",
		RestoreNote: "restore command is recorded for a future gated lane; shadow never executes it",
	}
	for _, tier := range AllTiers {
		m.Tiers[tier] = 0
	}

	type cmpResult struct {
		behind, ahead int
		err           error
	}
	cache := map[string]cmpResult{}
	compareHead := func(liveHead string) cmpResult {
		if res, ok := cache[liveHead]; ok {
			return res
		}
		var res cmpResult
		if opts.Compare == nil {
			res.err = errors.New("compare callback unavailable")
		} else {
			res.ahead, res.behind, res.err = opts.Compare(targetHead, liveHead)
			if res.err == nil && (res.behind < 0 || res.ahead < 0) {
				res.err = errors.New("negative ancestry counts")
			}
		}
		cache[liveHead] = res
		return res
	}

	for _, in := range inputs {
		branch := normalizeBranch(in.Branch)
		ref := "refs/heads/" + branch
		expected := strings.TrimSpace(in.ExpectedHead)
		live := strings.TrimSpace(in.LiveHead)
		c := Candidate{
			Branch:       branch,
			Ref:          ref,
			ExpectedHead: expected,
			LiveHead:     live,
			Restore: Restore{
				Ref:  ref,
				Head: expected,
			},
		}
		if expected != "" {
			c.Restore.Command = fmt.Sprintf("git push origin %s:%s", expected, ref)
			m.HeadLock[ref] = expected
		}
		switch {
		case protectedBranch(branch):
			c.Tier, c.Classification, c.Reason = TierProtected, "protected", "protected branch pattern"
		case targetHead == "":
			c.Tier, c.Classification, c.Reason = TierUnknown, "unknown", "target head unavailable; ancestry cannot be verified"
		case expected == "":
			c.Tier, c.Classification, c.Reason = TierUnknown, "unknown", "expected_head lock missing"
		case live == "":
			c.Tier, c.Classification, c.Reason = TierAbsent, "already-absent", "branch not present upstream"
		case eventRecreated(opts.Events, branch, live):
			c.Tier, c.Classification, c.Reason = TierRecreated, "recreated", "delete/recreate event invalidates the old incarnation"
		case eventRecentCreate(opts.Events, branch, live, now):
			c.Tier, c.Classification, c.Reason = TierInFlight, "in-flight", "recently created within in-flight window"
		case expected != live:
			c.Tier, c.Classification, c.Reason = TierHeadMoved, "head-moved", "live head differs from locked expected_head"
		default:
			res := compareHead(live)
			if res.err != nil {
				c.Tier, c.Classification, c.Reason = TierUnknown, "unknown", "ancestry proof failed: "+res.err.Error()
				break
			}
			c.BehindBy, c.AheadBy = res.behind, res.ahead
			if res.ahead == 0 {
				c.Tier, c.Classification, c.Deletable = TierMerged, "merged-eligible", true
				c.Reason = fmt.Sprintf("ancestor of %s (behind=%d)", targetRef, res.behind)
			} else {
				c.Tier, c.Classification, c.Reason = TierUnmerged, "unmerged", fmt.Sprintf("not an ancestor (ahead=%d behind=%d)", res.ahead, res.behind)
			}
		}
		c.TierLabel = TierLabels[c.Tier]
		m.Tiers[c.Tier]++
		m.Total++
		if c.Deletable {
			m.Deletable++
		} else {
			m.Held++
			if c.Tier == TierUnknown {
				m.Unknown++
			}
		}
		m.Candidates = append(m.Candidates, c)
	}
	m.ManifestID = manifestID(m)
	return m
}

func manifestID(m Manifest) string {
	h := sha256.New()
	fmt.Fprintf(h, "v%d\n%s\n%s\n%s\n%s\n", m.Version, m.Repo, m.TargetRef, m.TargetHead, m.CreatedAt.UTC().Format(time.RFC3339Nano))
	branches := make([]string, 0, len(m.Candidates))
	for _, c := range m.Candidates {
		branches = append(branches, c.Branch)
	}
	sort.Strings(branches)
	for _, b := range branches {
		for _, c := range m.Candidates {
			if c.Branch == b {
				fmt.Fprintf(h, "%s|%s|%s|%s\n", c.Branch, c.ExpectedHead, c.LiveHead, c.Tier)
				break
			}
		}
	}
	return "bdm_" + hex.EncodeToString(h.Sum(nil))[:24]
}

func normalizeBranch(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "refs/heads/")
	return s
}

func normalizeRef(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "refs/heads/beta"
	}
	if strings.HasPrefix(s, "refs/") {
		return s
	}
	return "refs/heads/" + strings.TrimPrefix(s, "refs/heads/")
}

func protectedBranch(branch string) bool {
	b := strings.ToLower(strings.TrimSpace(branch))
	switch b {
	case "main", "master", "beta":
		return true
	}
	if strings.HasPrefix(b, "crawl/") || strings.HasPrefix(b, "crawl-") || strings.HasPrefix(b, "crawl") {
		return true
	}
	if strings.HasPrefix(b, "backup/") || strings.HasPrefix(b, "backup-") || strings.HasPrefix(b, "backup") {
		return true
	}
	if strings.HasPrefix(b, "live/") || strings.HasPrefix(b, "live-") {
		return true
	}
	return strings.HasSuffix(b, "-keep") || strings.HasSuffix(b, "/keep")
}

func eventRecreated(events map[string]EventState, branch, live string) bool {
	ev, ok := events[branch]
	if !ok {
		return false
	}
	if ev.LatestKind == KindRecreate || ev.LatestKind == KindDelete {
		return true
	}
	if ev.LatestKind == KindCreate && ev.LatestHead != "" && live != "" && ev.LatestHead != live {
		return true
	}
	return false
}

func eventRecentCreate(events map[string]EventState, branch, live string, now time.Time) bool {
	ev, ok := events[branch]
	if !ok || ev.LatestKind != KindCreate || ev.LatestAt.IsZero() {
		return false
	}
	if now.Sub(ev.LatestAt) >= DefaultInFlightWindow {
		return false
	}
	return ev.LatestHead == "" || live == "" || ev.LatestHead == live
}

// MarshalJSON keeps the manifest JSON stable for storage and wire responses.
func (m Manifest) MarshalJSON() ([]byte, error) {
	type alias Manifest
	return json.Marshal(alias(m))
}
