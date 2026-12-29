// Package verdict is the single judging entry for bounded task rows:
// Sign maps an evidence-handle set to exactly one of deliverable /
// blocked / unverified. Reports are not evidence; a claimed-done row
// without L2 true-row + L3 chain-window handles is always unverified
// (fake done). Same evidence set => same fingerprint => judged once.
package verdict

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
)

type State string

const (
	Deliverable State = "deliverable"
	Blocked     State = "blocked"
	Unverified  State = "unverified"
)

type Kind string

const (
	KindReport    Kind = "report" // never evidence
	KindPackage   Kind = "package"
	KindCommit    Kind = "commit"
	KindDeploy    Kind = "deploy"
	KindTrueRowL2 Kind = "truerow_l2"
	KindChainL3   Kind = "chain_l3"
)

type Handle struct {
	Kind Kind
	ID   string
}

type Blocker struct {
	Reason   string
	Owner    string
	Deadline string
}

type Claim struct {
	ClaimedDone bool
	Handles     []Handle
	Blocker     *Blocker
}

type Verdict struct {
	State       State
	Reasons     []string
	Fingerprint string
}

// requiredKinds is the deliverable evidence gate: L2+L3, nothing less.
var requiredKinds = []struct {
	kind   Kind
	reason string
}{
	{KindTrueRowL2, "missing L2 true-row handle"},
	{KindChainL3, "missing L3 chain-window handle"},
}

func (b *Blocker) named() bool {
	return b != nil && b.Reason != "" && b.Owner != "" && b.Deadline != ""
}

func Sign(c Claim) Verdict {
	kinds := map[Kind]bool{}
	for _, h := range c.Handles {
		if h.ID != "" && h.Kind != KindReport {
			kinds[h.Kind] = true
		}
	}
	v := Verdict{Fingerprint: fingerprint(c)}
	var missing []string
	for _, r := range requiredKinds {
		if !kinds[r.kind] {
			missing = append(missing, r.reason)
		}
	}
	switch {
	case len(missing) == 0:
		v.State = Deliverable
		v.Reasons = []string{"L2 true-row + L3 chain-window handles present"}
	case c.Blocker.named():
		v.State = Blocked
		v.Reasons = []string{"blocked: " + c.Blocker.Reason + " owner=" + c.Blocker.Owner + " deadline=" + c.Blocker.Deadline}
	default:
		v.State = Unverified
		v.Reasons = missing
		if c.Blocker != nil {
			v.Reasons = append(v.Reasons, "blocker unnamed (reason/owner/deadline required)")
		}
	}
	return v
}

// Fingerprint is the single evidence-set identity: same set, same
// fingerprint, judged once. Sign stamps it on every verdict.
func Fingerprint(c Claim) string { return fingerprint(c) }

func fingerprint(c Claim) string {
	parts := make([]string, 0, len(c.Handles)+2)
	for _, h := range c.Handles {
		parts = append(parts, string(h.Kind)+"="+h.ID)
	}
	slices.Sort(parts)
	if c.ClaimedDone {
		parts = append(parts, "claimed_done")
	}
	if c.Blocker != nil {
		parts = append(parts, "blocker="+c.Blocker.Reason+"|"+c.Blocker.Owner+"|"+c.Blocker.Deadline)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:])
}
