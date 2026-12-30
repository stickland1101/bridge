package deployptr

import "strings"

// Pointer is the deploy pointer, decoupled from build: building an image
// never moves it; only Flip with CI-ok + digest pin does.
type Pointer struct {
	SHA    string
	Digest string
	Train  string // "A" or "B" manual train
}

type Candidate struct {
	SHA       string
	Digest    string
	CIOk      bool
	TrafficOK bool
	DiskOK    bool
}

const digestPrefix = "sha256:"

func validDigest(d string) bool {
	return strings.HasPrefix(d, digestPrefix) && len(d) > len(digestPrefix)
}

// NextTrain alternates manual trains A<->B; unknown starts at A.
func NextTrain(cur string) string {
	if cur == "A" {
		return "B"
	}
	return "A"
}

// Flip moves pointer to candidate on the next train iff all gates pass.
func Flip(cur Pointer, c Candidate) (Pointer, string) {
	gates := []struct {
		bad    bool
		reason string
	}{
		{c.SHA == "", "missing_sha"},
		{!validDigest(c.Digest), "missing_digest_pin"},
		{!c.CIOk, "ci_not_ok"},
		{!c.TrafficOK, "traffic_budget"},
		{!c.DiskOK, "disk_budget"},
		{c.SHA == cur.SHA && c.Digest == cur.Digest, "noop_same_pointer"},
	}
	for _, g := range gates {
		if g.bad {
			return cur, g.reason
		}
	}
	return Pointer{SHA: c.SHA, Digest: c.Digest, Train: NextTrain(cur.Train)}, "flipped"
}

// Rollback restores previous pointer only if it is fully pinned.
func Rollback(cur, prev Pointer) (Pointer, string) {
	switch {
	case prev.SHA == "" || !validDigest(prev.Digest):
		return cur, "prev_not_pinned"
	case prev.SHA == cur.SHA:
		return cur, "noop_same_pointer"
	default:
		return prev, "rolled_back"
	}
}
